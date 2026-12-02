// Package store implements complete wallet operations in SQLite transactions.
package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/aabbcc333/wallet-api/internal/wallet"
	"modernc.org/sqlite"
)

//go:embed schema.sql
var schema string

type Store struct{ db *sql.DB }

func Open(ctx context.Context, path string) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, err
	}
	// Pre-create privately; SQLite otherwise uses the process umask.
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("database must be a regular file accessible only to its owner")
	}
	u := url.URL{Scheme: "file", Path: abs}
	q := url.Values{"_txlock": {"immediate"}, "_pragma": {
		"busy_timeout(3000)", "foreign_keys(ON)", "journal_mode(WAL)", "synchronous(FULL)",
	}}
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	s := &Store{db: db}
	if err = s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err = tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > 1 {
		return errors.New("database schema is newer than this application")
	}
	if version == 0 {
		if _, err = tx.ExecContext(ctx, schema); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error in Go 1.26.
	return hex.EncodeToString(b[:])
}

func databaseError(err error) error {
	var e *sqlite.Error
	if errors.As(err, &e) && (e.Code()&255 == 5 || e.Code()&255 == 6) {
		return wallet.ErrBusy
	}
	return err
}

func (s *Store) Balance(ctx context.Context, actor wallet.Actor, id string) (wallet.Balance, error) {
	if !wallet.ValidPrincipal(actor.ID) {
		return wallet.Balance{}, wallet.ErrForbidden
	}
	if !wallet.ValidID(id) {
		return wallet.Balance{}, wallet.ErrInvalid
	}
	result := wallet.Balance{AccountID: id}
	err := s.db.QueryRowContext(ctx,
		"SELECT balance_paise FROM accounts WHERE id = ? AND owner_id = ?", id, actor.ID).Scan(&result.BalancePaise)
	if errors.Is(err, sql.ErrNoRows) {
		return wallet.Balance{}, wallet.ErrNotFound
	}
	return result, databaseError(err)
}

// Apply commits the mutation and its original response together. Keys are scoped
// to the authenticated principal across all write endpoints, with no expiry.
func (s *Store) Apply(ctx context.Context, actor wallet.Actor, key string, cmd wallet.Command) (result wallet.Result, err error) {
	defer func() { err = databaseError(err) }()
	if !wallet.ValidPrincipal(actor.ID) {
		return result, wallet.ErrForbidden
	}
	if !wallet.ValidKey(key) {
		return result, wallet.ErrInvalid
	}
	if err = cmd.Validate(); err != nil {
		return result, err
	}
	if cmd.Kind == "deposit" && !actor.CanDeposit {
		return result, wallet.ErrForbidden
	}
	canonical, err := json.Marshal(cmd)
	if err != nil {
		return result, err
	}
	fingerprint := fmt.Sprintf("%x", sha256.Sum256(canonical))
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()

	// Authorize before replay too. A key must never bypass current permissions.
	if cmd.Kind == "transfer" {
		var owner string
		err = tx.QueryRowContext(ctx, "SELECT owner_id FROM accounts WHERE id = ?", cmd.From).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return result, wallet.ErrNotFound
		}
		if err != nil {
			return result, err
		}
		if owner != actor.ID {
			return result, wallet.ErrNotFound
		}
	}
	var savedHash string
	var savedBody []byte
	err = tx.QueryRowContext(ctx,
		"SELECT fingerprint, response_body FROM idempotency WHERE principal_id = ? AND key = ?", actor.ID, key).Scan(&savedHash, &savedBody)
	if err == nil {
		if savedHash != fingerprint {
			return result, wallet.ErrKeyConflict
		}
		return wallet.Result{Body: savedBody, Replayed: true}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return result, err
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	var response any
	if cmd.Kind == "create" {
		account := wallet.Account{ID: newID(), CreatedAt: now}
		_, err = tx.ExecContext(ctx, "INSERT INTO accounts(id, owner_id, balance_paise, created_at) VALUES (?, ?, 0, ?)", account.ID, actor.ID, now)
		response = account
	} else {
		response, err = move(ctx, tx, cmd, now)
	}
	if err != nil {
		return result, err
	}
	body, err := json.Marshal(response)
	if err != nil {
		return result, err
	}
	body = append(body, '\n')
	_, err = tx.ExecContext(ctx,
		"INSERT INTO idempotency(principal_id, key, fingerprint, response_body, created_at) VALUES (?, ?, ?, ?, ?)",
		actor.ID, key, fingerprint, string(body), now)
	if err != nil {
		return result, err
	}
	if err = tx.Commit(); err != nil {
		return result, err
	}
	return wallet.Result{Body: body}, nil
}

func move(ctx context.Context, tx *sql.Tx, cmd wallet.Command, now string) (wallet.Operation, error) {
	op := wallet.Operation{ID: newID(), Kind: cmd.Kind, FromAccountID: cmd.From, ToAccountID: cmd.To, AmountPaise: cmd.Amount, CreatedAt: now}
	var destination int64
	err := tx.QueryRowContext(ctx, "SELECT balance_paise FROM accounts WHERE id = ?", cmd.To).Scan(&destination)
	if errors.Is(err, sql.ErrNoRows) {
		return op, wallet.ErrNotFound
	}
	if err != nil {
		return op, err
	}
	if cmd.Kind == "transfer" {
		res, err := tx.ExecContext(ctx,
			"UPDATE accounts SET balance_paise = balance_paise - ? WHERE id = ? AND balance_paise >= ?", cmd.Amount, cmd.From, cmd.Amount)
		if err != nil {
			return op, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return op, err
		}
		if n != 1 {
			return op, wallet.ErrInsufficient
		}
	}
	res, err := tx.ExecContext(ctx,
		"UPDATE accounts SET balance_paise = balance_paise + ? WHERE id = ? AND balance_paise <= ?", cmd.Amount, cmd.To, math.MaxInt64-cmd.Amount)
	if err != nil {
		return op, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return op, err
	}
	if n != 1 {
		return op, wallet.ErrOverflow
	}
	var source any
	if cmd.From != "" {
		source = cmd.From
	}
	_, err = tx.ExecContext(ctx,
		"INSERT INTO operations(id, kind, from_account_id, to_account_id, amount_paise, created_at) VALUES (?, ?, ?, ?, ?, ?)",
		op.ID, op.Kind, source, op.ToAccountID, op.AmountPaise, now)
	if cmd.Kind == "deposit" {
		balance := destination + cmd.Amount
		op.BalancePaise = &balance
	}
	return op, err
}
