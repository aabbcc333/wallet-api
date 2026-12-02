package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aabbcc333/wallet-api/internal/store"
	"github.com/aabbcc333/wallet-api/internal/wallet"
)

// Deliberately predictable credentials exist only in isolated tests.
var testClients = []Client{
	{ID: "alice", Token: strings.Repeat("a", 64)},
	{ID: "bob", Token: strings.Repeat("b", 64)},
	{ID: "cashier", Token: strings.Repeat("c", 64), CanDeposit: true},
}

func testAPI(t *testing.T, logs io.Writer) *API {
	t.Helper()
	s, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "wallet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	api, err := New(s, testClients, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return api
}

func request(api *API, client int, method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if client >= 0 {
		r.Header.Set("Authorization", "Bearer "+testClients[client].Token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	return w
}

func requireStatus(t *testing.T, r *httptest.ResponseRecorder, want int) {
	t.Helper()
	if r.Code != want {
		t.Fatalf("status=%d, want=%d, body=%s", r.Code, want, r.Body.String())
	}
	if !json.Valid(r.Body.Bytes()) {
		t.Fatalf("not JSON: %s", r.Body.String())
	}
}

func create(t *testing.T, api *API, client int) string {
	t.Helper()
	r := request(api, client, "POST", "/accounts", "create", "{}")
	requireStatus(t, r, 201)
	var a wallet.Account
	if err := json.Unmarshal(r.Body.Bytes(), &a); err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func TestHTTPWalletFlowAndSemanticReplay(t *testing.T) {
	api := testAPI(t, io.Discard)
	a, b := create(t, api, 0), create(t, api, 1)
	deposit := request(api, 2, "POST", "/accounts/"+a+"/deposits", "deposit", `{"amount_paise":100}`)
	requireStatus(t, deposit, 201)
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount_paise":40}`, a, b)
	first := request(api, 0, "POST", "/transfers", "transfer", body)
	requireStatus(t, first, 201)
	// Whitespace and property order do not change a request's meaning.
	reordered := fmt.Sprintf(`{ "amount_paise":40, "to_account_id":%q, "from_account_id":%q }`, b, a)
	replay := request(api, 0, "POST", "/transfers", "transfer", reordered)
	requireStatus(t, replay, 201)
	if replay.Header().Get("Idempotency-Replayed") != "true" || !bytes.Equal(first.Body.Bytes(), replay.Body.Bytes()) {
		t.Fatal("original response not replayed")
	}
	conflict := strings.Replace(body, ":40", ":41", 1)
	requireStatus(t, request(api, 0, "POST", "/transfers", "transfer", conflict), 409)
	refused := strings.Replace(body, ":40", ":61", 1)
	requireStatus(t, request(api, 0, "POST", "/transfers", "refused", refused), 409)
	for _, tt := range []struct {
		client int
		id     string
		amount int64
	}{{0, a, 60}, {1, b, 40}} {
		r := request(api, tt.client, "GET", "/accounts/"+tt.id+"/balance", "", "")
		requireStatus(t, r, 200)
		var balance wallet.Balance
		json.Unmarshal(r.Body.Bytes(), &balance)
		if balance.BalancePaise != tt.amount {
			t.Fatalf("got %+v", balance)
		}
		if r.Header().Get("Cache-Control") != "no-store" || r.Header().Get("X-Content-Type-Options") != "nosniff" || r.Header().Get("X-Request-ID") == "" {
			t.Fatal("security headers missing")
		}
	}
}

func TestAuthenticationAndAccountAuthorization(t *testing.T) {
	api := testAPI(t, io.Discard)
	a, b := create(t, api, 0), create(t, api, 1)
	requireStatus(t, request(api, -1, "POST", "/accounts", "x", "{}"), 401)
	for _, header := range []string{"Basic abc", "Bearer wrong", "Bearer " + strings.Repeat("d", 64)} {
		r := httptest.NewRequest("GET", "/accounts/"+a+"/balance", nil)
		r.Header.Set("Authorization", header)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		requireStatus(t, w, 401)
	}
	r := httptest.NewRequest("GET", "/accounts/"+a+"/balance", nil)
	r.Header.Add("Authorization", "Bearer "+testClients[0].Token)
	r.Header.Add("Authorization", "Bearer "+testClients[1].Token)
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	requireStatus(t, w, 401)
	requireStatus(t, request(api, 1, "GET", "/accounts/"+a+"/balance", "", ""), 404)
	requireStatus(t, request(api, 0, "POST", "/accounts/"+a+"/deposits", "x", `{"amount_paise":10}`), 403)
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount_paise":1}`, a, b)
	requireStatus(t, request(api, 1, "POST", "/transfers", "x", body), 404)
	// The deposit role is not permission to spend or inspect other users' funds.
	requireStatus(t, request(api, 2, "POST", "/transfers", "x", body), 404)
	requireStatus(t, request(api, 2, "GET", "/accounts/"+a+"/balance", "", ""), 404)
	requireStatus(t, request(api, 0, "POST", "/accounts", "x", `{"owner_id":"bob"}`), 400)
}

func TestStrictJSONAndRequestLimits(t *testing.T) {
	api := testAPI(t, io.Discard)
	a := create(t, api, 0)
	path := "/accounts/" + a + "/deposits"
	for _, body := range []string{
		``, `null`, `[]`, `{}`, `{"amount_paise":null}`, `{"amount_paise":0}`, `{"amount_paise":-1}`,
		`{"amount_paise":1.5}`, `{"amount_paise":"1"}`, `{"amount_paise":1e2}`,
		`{"amount_paise":9223372036854775808}`, `{"amount_paise":1,"amount_paise":2}`,
		`{"amount_paise":1,"Amount_Paise":2}`, `{"amount_paise":1,"extra":true}`,
		`{"amount_paise":1} {}`, `{"amount_paise":1} null`, `{"amount_paise":`,
	} {
		t.Run(body, func(t *testing.T) { requireStatus(t, request(api, 2, "POST", path, "invalid", body), 400) })
	}
	requireStatus(t, request(api, 2, "POST", path, "large", strings.Repeat(" ", 4097)), 413)
	r := httptest.NewRequest("POST", path, strings.NewReader(`{"amount_paise":1}`))
	r.Header.Set("Authorization", "Bearer "+testClients[2].Token)
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	api.ServeHTTP(w, r)
	requireStatus(t, w, 415)
	for _, key := range []string{"", "has space", strings.Repeat("k", 129), "invalid/character"} {
		requireStatus(t, request(api, 2, "POST", path, key, `{"amount_paise":1}`), 400)
	}
	r = httptest.NewRequest("POST", path, strings.NewReader(`{"amount_paise":1}`))
	r.Header.Set("Authorization", "Bearer "+testClients[2].Token)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Add("Idempotency-Key", "one")
	r.Header.Add("Idempotency-Key", "two")
	w = httptest.NewRecorder()
	api.ServeHTTP(w, r)
	requireStatus(t, w, 400)
	b := request(api, 0, "GET", "/accounts/"+a+"/balance", "", "")
	if !strings.Contains(b.Body.String(), `"balance_paise":0`) {
		t.Fatal("invalid requests changed balance")
	}
}

func TestLogsAndInternalErrorsDoNotLeakSecrets(t *testing.T) {
	var logs bytes.Buffer
	api := testAPI(t, &logs)
	a := create(t, api, 0)
	key := "sensitive-idempotency-key"
	r := request(api, 2, "POST", "/accounts/"+a+"/deposits", key, `{"amount_paise":12345}`)
	requireStatus(t, r, 201)
	api.store.Close()
	r = request(api, 0, "GET", "/accounts/"+a+"/balance", "", "")
	requireStatus(t, r, 500)
	for _, secret := range []string{testClients[0].Token, testClients[2].Token, key, a, "12345", "database is closed"} {
		if strings.Contains(logs.String(), secret) || strings.Contains(r.Body.String(), secret) {
			t.Fatalf("sensitive data leaked: %q", secret)
		}
	}
	if !strings.Contains(logs.String(), `"status":500`) {
		t.Fatal("failure not logged")
	}
}

func TestCredentialValidation(t *testing.T) {
	for _, clients := range [][]Client{
		nil,
		{{ID: "alice", Token: "weak"}},
		{{ID: "invalid id", Token: testClients[0].Token}},
		{testClients[0], testClients[0]},
		{testClients[0], {ID: "bob", Token: testClients[0].Token}},
	} {
		if _, err := New(nil, clients, slog.New(slog.DiscardHandler)); err == nil {
			t.Fatal("invalid credential configuration accepted")
		}
	}
}

func TestRoutingErrorsAndAdmissionLimit(t *testing.T) {
	api := testAPI(t, io.Discard)
	requireStatus(t, request(api, 0, "GET", "/missing", "", ""), 404)
	requireStatus(t, request(api, 0, "DELETE", "/accounts", "", ""), 405)
	for i := 0; i < cap(api.slots); i++ {
		api.slots <- struct{}{}
	}
	requireStatus(t, request(api, 0, http.MethodPost, "/accounts", "new", "{}"), 503)
}

func TestPublicDiscoveryDoesNotExposeWalletAccess(t *testing.T) {
	api := testAPI(t, io.Discard)
	for _, path := range []string{"/api-info", "/healthz"} {
		r := request(api, -1, "GET", path, "", "")
		requireStatus(t, r, 200)
		for _, client := range testClients {
			if strings.Contains(r.Body.String(), client.Token) {
				t.Fatal("public endpoint exposed a credential")
			}
		}
	}
	a := create(t, api, 0)
	requireStatus(t, request(api, -1, "GET", "/accounts/"+a+"/balance", "", ""), 401)
	requireStatus(t, request(api, -1, "POST", "/accounts", "public", "{}"), 401)
	requireStatus(t, request(api, -1, "POST", "/healthz", "", "{}"), 401)
}
