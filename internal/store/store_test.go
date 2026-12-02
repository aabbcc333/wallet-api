package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sync"
	"testing"

	"github.com/aabbcc333/wallet-api/internal/wallet"
)

var (
	alice   = wallet.Actor{ID: "alice"}
	bob     = wallet.Actor{ID: "bob"}
	cashier = wallet.Actor{ID: "cashier", CanDeposit: true}
)

func openTest(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wallet.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func apply(t *testing.T, s *Store, actor wallet.Actor, key string, cmd wallet.Command) wallet.Result {
	t.Helper()
	r, err := s.Apply(t.Context(), actor, key, cmd)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func account(t *testing.T, s *Store, actor wallet.Actor) string {
	t.Helper()
	r := apply(t, s, actor, "create", wallet.Command{Kind: "create"})
	var a wallet.Account
	if err := json.Unmarshal(r.Body, &a); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func fund(t *testing.T, s *Store, id string, amount int64) {
	t.Helper()
	apply(t, s, cashier, "fund-"+id, wallet.Command{Kind: "deposit", To: id, Amount: amount})
}

func balance(t *testing.T, s *Store, actor wallet.Actor, id string, want int64) {
	t.Helper()
	b, err := s.Balance(t.Context(), actor, id)
	if err != nil || b.BalancePaise != want {
		t.Fatalf("balance: got %+v, %v; want %d", b, err, want)
	}
}

func count(t *testing.T, s *Store, table string, want int) {
	t.Helper()
	queries := map[string]string{"operations": "SELECT count(*) FROM operations", "idempotency": "SELECT count(*) FROM idempotency", "accounts": "SELECT count(*) FROM accounts"}
	var got int
	if err := s.db.QueryRow(queries[table]).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("%s count = %d, want %d", table, got, want)
	}
}

func TestTransferSuccessRefusalAndExactBalance(t *testing.T) {
	s, _ := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	fund(t, s, a, 100)
	apply(t, s, alice, "transfer", wallet.Command{Kind: "transfer", From: a, To: b, Amount: 40})
	balance(t, s, alice, a, 60)
	balance(t, s, bob, b, 40)
	_, err := s.Apply(t.Context(), alice, "refused", wallet.Command{Kind: "transfer", From: a, To: b, Amount: 61})
	if !errors.Is(err, wallet.ErrInsufficient) {
		t.Fatalf("got %v", err)
	}
	balance(t, s, alice, a, 60)
	balance(t, s, bob, b, 40)
	count(t, s, "operations", 2)
	count(t, s, "idempotency", 4)
	apply(t, s, alice, "exact", wallet.Command{Kind: "transfer", From: a, To: b, Amount: 60})
	balance(t, s, alice, a, 0)
	balance(t, s, bob, b, 100)
}

func TestRejectedInputsAndOwnership(t *testing.T) {
	s, _ := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	fund(t, s, a, 100)
	missing := "00000000000000000000000000000000"
	tests := []struct {
		name  string
		actor wallet.Actor
		cmd   wallet.Command
		want  error
	}{
		{"zero", alice, wallet.Command{Kind: "transfer", From: a, To: b}, wallet.ErrInvalid},
		{"negative", alice, wallet.Command{Kind: "deposit", To: a, Amount: -1}, wallet.ErrInvalid},
		{"same account", alice, wallet.Command{Kind: "transfer", From: a, To: a, Amount: 1}, wallet.ErrInvalid},
		{"missing destination", alice, wallet.Command{Kind: "transfer", From: a, To: missing, Amount: 1}, wallet.ErrNotFound},
		{"missing source", alice, wallet.Command{Kind: "transfer", From: missing, To: b, Amount: 1}, wallet.ErrNotFound},
		{"foreign source", bob, wallet.Command{Kind: "transfer", From: a, To: b, Amount: 1}, wallet.ErrNotFound},
		{"unprivileged deposit", alice, wallet.Command{Kind: "deposit", To: a, Amount: 1}, wallet.ErrForbidden},
		{"invalid actor", wallet.Actor{}, wallet.Command{Kind: "create"}, wallet.ErrForbidden},
		{"injection", alice, wallet.Command{Kind: "transfer", From: a, To: "' OR 1=1 --", Amount: 1}, wallet.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := s.Apply(t.Context(), tt.actor, "rejected", tt.cmd)
			if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := s.Balance(t.Context(), bob, a); !errors.Is(err, wallet.ErrNotFound) {
		t.Fatalf("foreign balance: %v", err)
	}
	balance(t, s, alice, a, 100)
	balance(t, s, bob, b, 0)
	count(t, s, "operations", 1)
	count(t, s, "idempotency", 3)
}

func TestOverflowRollsBackDebit(t *testing.T) {
	s, _ := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	fund(t, s, a, 10)
	fund(t, s, b, math.MaxInt64)
	for _, cmd := range []wallet.Command{
		{Kind: "transfer", From: a, To: b, Amount: 1},
		{Kind: "deposit", To: b, Amount: 1},
	} {
		actor := alice
		if cmd.Kind == "deposit" {
			actor = cashier
		}
		_, err := s.Apply(t.Context(), actor, "overflow", cmd)
		if !errors.Is(err, wallet.ErrOverflow) {
			t.Fatalf("got %v", err)
		}
	}
	balance(t, s, alice, a, 10)
	balance(t, s, bob, b, math.MaxInt64)
	count(t, s, "operations", 2)
	count(t, s, "idempotency", 4)
}

func TestFailureAfterBalanceUpdatesRollsBackEverything(t *testing.T) {
	for _, target := range []string{"operations", "idempotency"} {
		t.Run(target, func(t *testing.T) {
			s, _ := openTest(t)
			a, b := account(t, s, alice), account(t, s, bob)
			fund(t, s, a, 100)
			trigger := "CREATE TRIGGER fail_write BEFORE INSERT ON " + target + " BEGIN SELECT RAISE(ABORT, 'injected failure'); END"
			if _, err := s.db.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			cmd := wallet.Command{Kind: "transfer", From: a, To: b, Amount: 10}
			if _, err := s.Apply(t.Context(), alice, "rollback", cmd); err == nil {
				t.Fatal("expected injected failure")
			}
			balance(t, s, alice, a, 100)
			balance(t, s, bob, b, 0)
			count(t, s, "operations", 1)
			count(t, s, "idempotency", 3)
			if _, err := s.db.Exec("DROP TRIGGER fail_write"); err != nil {
				t.Fatal(err)
			}
			apply(t, s, alice, "rollback", cmd)
			balance(t, s, alice, a, 90)
			balance(t, s, bob, b, 10)
		})
	}
}

func TestIdempotencyScopeConflictAndRestart(t *testing.T) {
	s, path := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	if a == b {
		t.Fatal("same key across principals must create distinct accounts")
	}
	cmd := wallet.Command{Kind: "deposit", To: a, Amount: 100}
	first := apply(t, s, cashier, "deposit", cmd)
	replay := apply(t, s, cashier, "deposit", cmd)
	if first.Replayed || !replay.Replayed || !bytes.Equal(first.Body, replay.Body) {
		t.Fatal("response not replayed exactly")
	}
	changed := cmd
	changed.Amount++
	if _, err := s.Apply(t.Context(), cashier, "deposit", changed); !errors.Is(err, wallet.ErrKeyConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if _, err := s.Apply(t.Context(), wallet.Actor{ID: cashier.ID}, "deposit", cmd); !errors.Is(err, wallet.ErrForbidden) {
		t.Fatalf("revoked deposit permission: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	replay = apply(t, reopened, cashier, "deposit", cmd)
	if !replay.Replayed || !bytes.Equal(first.Body, replay.Body) {
		t.Fatal("replay did not survive restart")
	}
	balance(t, reopened, alice, a, 100)
	count(t, reopened, "operations", 1)
	count(t, reopened, "accounts", 2)
	create := apply(t, reopened, alice, "create", wallet.Command{Kind: "create"})
	var original wallet.Account
	json.Unmarshal(create.Body, &original)
	if !create.Replayed || original.ID != a || original.BalancePaise != 0 {
		t.Fatal("create must return original response, not current balance")
	}
}

func TestFailedRequestDoesNotConsumeKey(t *testing.T) {
	s, _ := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	cmd := wallet.Command{Kind: "transfer", From: a, To: b, Amount: 10}
	if _, err := s.Apply(t.Context(), alice, "retry", cmd); !errors.Is(err, wallet.ErrInsufficient) {
		t.Fatal(err)
	}
	fund(t, s, a, 10)
	if r := apply(t, s, alice, "retry", cmd); r.Replayed {
		t.Fatal("failed operation consumed key")
	}
	balance(t, s, alice, a, 0)
	balance(t, s, bob, b, 10)
}

func TestConcurrentTransfersAcrossDatabaseHandles(t *testing.T) {
	s, path := openTest(t)
	other, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	a, b := account(t, s, alice), account(t, s, bob)
	fund(t, s, a, 100)
	start := make(chan struct{})
	errs := make(chan error, 40)
	for i := 0; i < 40; i++ {
		go func(i int) {
			<-start
			db := s
			if i%2 == 0 {
				db = other
			}
			_, err := db.Apply(t.Context(), alice, fmt.Sprintf("parallel-%d", i), wallet.Command{Kind: "transfer", From: a, To: b, Amount: 7})
			errs <- err
		}(i)
	}
	close(start)
	success := 0
	for i := 0; i < 40; i++ {
		err := <-errs
		if err == nil {
			success++
		} else if !errors.Is(err, wallet.ErrInsufficient) {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if success != 14 {
		t.Fatalf("successes = %d, want 14", success)
	}
	balance(t, s, alice, a, 2)
	balance(t, s, bob, b, 98)
	count(t, s, "operations", 15)
}

func TestConcurrentIdenticalKeyAppliesOnce(t *testing.T) {
	for _, kind := range []string{"deposit", "transfer"} {
		t.Run(kind, func(t *testing.T) {
			s, path := openTest(t)
			other, err := Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			a, b := account(t, s, alice), account(t, s, bob)
			cmd := wallet.Command{Kind: kind, To: b, Amount: 10}
			who := cashier
			if kind == "transfer" {
				fund(t, s, a, 100)
				cmd.From = a
				who = alice
			}
			type outcome struct {
				result wallet.Result
				err    error
			}
			out := make(chan outcome, 24)
			start := make(chan struct{})
			for i := 0; i < 24; i++ {
				go func(i int) {
					<-start
					db := s
					if i%2 == 0 {
						db = other
					}
					r, err := db.Apply(t.Context(), who, "duplicate", cmd)
					out <- outcome{r, err}
				}(i)
			}
			close(start)
			var body []byte
			originals := 0
			for i := 0; i < 24; i++ {
				o := <-out
				if o.err != nil {
					t.Fatal(o.err)
				}
				if body == nil {
					body = o.result.Body
				}
				if !bytes.Equal(body, o.result.Body) {
					t.Fatal("replay response differs")
				}
				if !o.result.Replayed {
					originals++
				}
			}
			if originals != 1 {
				t.Fatalf("originals = %d", originals)
			}
			balance(t, s, bob, b, 10)
			if kind == "transfer" {
				balance(t, s, alice, a, 90)
				count(t, s, "operations", 2)
			} else {
				count(t, s, "operations", 1)
			}
		})
	}
}

func TestOpposingTransfersConserveMoney(t *testing.T) {
	s, _ := openTest(t)
	a, b := account(t, s, alice), account(t, s, bob)
	fund(t, s, a, 1000)
	fund(t, s, b, 1000)
	var wg sync.WaitGroup
	errs := make(chan error, 60)
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			who, from, to := alice, a, b
			if i%2 == 0 {
				who, from, to = bob, b, a
			}
			_, err := s.Apply(t.Context(), who, fmt.Sprintf("opposing-%d", i), wallet.Command{Kind: "transfer", From: from, To: to, Amount: 5})
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	balance(t, s, alice, a, 1000)
	balance(t, s, bob, b, 1000)
	count(t, s, "operations", 62)
}

func TestDatabaseConstraintsAndCanceledRequest(t *testing.T) {
	s, _ := openTest(t)
	a := account(t, s, alice)
	for _, query := range []string{
		"UPDATE accounts SET balance_paise = -1 WHERE id = ?",
		"UPDATE accounts SET balance_paise = 1.5 WHERE id = ?",
	} {
		if _, err := s.db.Exec(query, a); err == nil {
			t.Fatal("database accepted invalid balance")
		}
	}
	_, err := s.db.Exec("INSERT INTO operations VALUES (?, 'deposit', NULL, ?, 1, 'now')", newID(), "00000000000000000000000000000000")
	if err == nil {
		t.Fatal("foreign key not enforced")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = s.Apply(ctx, cashier, "canceled", wallet.Command{Kind: "deposit", To: a, Amount: 1}); err == nil {
		t.Fatal("canceled request succeeded")
	}
	balance(t, s, alice, a, 0)
	count(t, s, "operations", 0)
}
