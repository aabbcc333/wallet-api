package httpapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aabbcc333/wallet-api/internal/wallet"
)

type demoResponse struct {
	ID        string    `json:"id"`
	BasePath  string    `json:"base_path"`
	ExpiresAt time.Time `json:"expires_at"`
	Clients   []Client  `json:"clients"`
}

func newPlayground(t *testing.T, logs io.Writer) *API {
	t.Helper()
	a := testAPI(t, logs)
	if err := a.EnablePlayground(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(a.ClosePlayground)
	return a
}

func startSession(t *testing.T, a *API) demoResponse {
	t.Helper()
	w := request(a, -1, "POST", "/demo/sessions", "", "{}")
	requireStatus(t, w, 201)
	var session demoResponse
	if err := json.Unmarshal(w.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if len(session.Clients) != 3 || !session.ExpiresAt.After(time.Now()) {
		t.Fatal("invalid session")
	}
	return session
}

func demoRequest(a *API, session demoResponse, client int, method, path, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, session.BasePath+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if client >= 0 {
		r.Header.Set("Authorization", "Bearer "+session.Clients[client].Token)
	}
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	return w
}

func TestPlaygroundIsolationAndConcurrentReplay(t *testing.T) {
	var logs bytes.Buffer
	// Concurrent requests use a synchronized slog handler, so its writes serialize.
	a := newPlayground(t, &logs)
	session := startSession(t, a)
	second := startSession(t, a)
	productionID := create(t, a, 0)
	ids := make([]string, 2)
	for i := range ids {
		w := demoRequest(a, session, i, "POST", "/accounts", "create", "{}")
		requireStatus(t, w, 201)
		var account wallet.Account
		if err := json.Unmarshal(w.Body.Bytes(), &account); err != nil {
			t.Fatal(err)
		}
		ids[i] = account.ID
	}
	requireStatus(t, demoRequest(a, session, 2, "POST", "/accounts/"+ids[0]+"/deposits", "deposit", `{"amount_paise":10000}`), 201)
	body := fmt.Sprintf(`{"from_account_id":%q,"to_account_id":%q,"amount_paise":2500}`, ids[0], ids[1])
	responses := make([]*httptest.ResponseRecorder, 4)
	var wg sync.WaitGroup
	for i := range responses {
		wg.Go(func() { responses[i] = demoRequest(a, session, 0, "POST", "/transfers", "transfer", body) })
	}
	wg.Wait()
	replayed := 0
	for _, response := range responses {
		requireStatus(t, response, 201)
		if response.Body.String() != responses[0].Body.String() {
			t.Fatal("concurrent retries did not return the same committed response")
		}
		if response.Header().Get("Idempotency-Replayed") == "true" {
			replayed++
		}
	}
	if replayed != 3 {
		t.Fatalf("replays=%d, want 3", replayed)
	}
	for i, expected := range []int64{7500, 2500} {
		w := demoRequest(a, session, i, "GET", "/accounts/"+ids[i]+"/balance", "", "")
		requireStatus(t, w, 200)
		var balance wallet.Balance
		if err := json.Unmarshal(w.Body.Bytes(), &balance); err != nil || balance.BalancePaise != expected {
			t.Fatalf("unexpected balance: %s", w.Body)
		}
	}
	// Same principal IDs cannot cross a database or credential boundary.
	requireStatus(t, demoRequest(a, session, 1, "GET", "/accounts/"+ids[0]+"/balance", "", ""), 404)
	requireStatus(t, demoRequest(a, session, 0, "GET", "/accounts/"+productionID+"/balance", "", ""), 404)
	requireStatus(t, demoRequest(a, session, 2, "POST", "/accounts/"+productionID+"/deposits", "cross-deposit", `{"amount_paise":100}`), 404)
	requireStatus(t, demoRequest(a, session, 0, "POST", "/accounts/"+ids[0]+"/deposits", "owner-deposit", `{"amount_paise":100}`), 403)
	requireStatus(t, demoRequest(a, second, 0, "GET", "/accounts/"+ids[0]+"/balance", "", ""), 404)
	stolenRoute := session
	stolenRoute.BasePath = second.BasePath
	requireStatus(t, demoRequest(a, stolenRoute, 0, "POST", "/accounts", "cross", "{}"), 401)
	stolenRoute.BasePath = ""
	requireStatus(t, demoRequest(a, stolenRoute, 2, "POST", "/accounts/"+productionID+"/deposits", "cross", `{"amount_paise":100}`), 401)
	requireStatus(t, request(a, 0, "GET", session.BasePath+"/accounts/"+ids[0]+"/balance", "", ""), 401)
	production := request(a, 0, "GET", "/accounts/"+productionID+"/balance", "", "")
	requireStatus(t, production, 200)
	if !strings.Contains(production.Body.String(), `"balance_paise":0`) {
		t.Fatal("demo modified persistent wallet data")
	}
	for _, client := range append(session.Clients, testClients...) {
		if strings.Contains(logs.String(), client.Token) {
			t.Fatal("logs leaked a credential")
		}
	}
	if strings.Contains(logs.String(), session.ID) {
		t.Fatal("logs included a session routing ID")
	}
}

func TestPlaygroundLimitsExpiryAndDeletion(t *testing.T) {
	a := newPlayground(t, io.Discard)
	session := startSession(t, a)
	p := a.playground
	p.sessions[session.ID].requests.Store(demoMaxRequests)
	requireStatus(t, demoRequest(a, session, 0, "POST", "/accounts", "limited", "{}"), 429)
	requireStatus(t, demoRequest(a, session, -1, "DELETE", "", "", ""), 403)
	dir := p.sessions[session.ID].dir
	requireStatus(t, demoRequest(a, session, 0, "DELETE", "", "", ""), 200)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("deleted session directory still exists")
	}
	requireStatus(t, demoRequest(a, session, 0, "POST", "/accounts", "deleted", "{}"), 410)

	session = startSession(t, a)
	p.mu.Lock()
	p.sessions[session.ID].expires = time.Now().Add(-time.Second)
	dir = p.sessions[session.ID].dir
	p.mu.Unlock()
	requireStatus(t, demoRequest(a, session, 0, "POST", "/accounts", "expired", "{}"), 410)
	p.mu.Lock()
	p.expire(time.Now())
	p.credits = 0
	p.refilled = time.Now()
	p.mu.Unlock()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expired session directory still exists")
	}
	limited := request(a, -1, "POST", "/demo/sessions", "", "{}")
	requireStatus(t, limited, 429)
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("missing retry guidance")
	}
	// Playground limits do not disable the persistent API.
	create(t, a, 0)
	root := p.root
	a.ClosePlayground()
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("shutdown did not remove playground files")
	}
}

func TestPlaygroundOriginValidationAndPublicAssets(t *testing.T) {
	a := newPlayground(t, io.Discard)
	for _, headers := range []map[string]string{
		{"Origin": "https://evil.example"}, {"Sec-Fetch-Site": "cross-site"}, {"Sec-Fetch-Site": "same-site"},
	} {
		r := httptest.NewRequest("POST", "/demo/sessions", strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		for key, value := range headers {
			r.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		requireStatus(t, w, 403)
	}
	requireStatus(t, request(a, -1, "POST", "/demo/sessions", "", `{"owner":"alice"}`), 400)
	r := httptest.NewRequest("POST", "/demo/sessions", strings.NewReader("{}"))
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	requireStatus(t, w, 415)
	for path, contentType := range map[string]string{"/": "text/html", "/app.js": "text/javascript", "/app.css": "text/css"} {
		response := request(a, -1, "GET", path, "", "")
		if response.Code != 200 || !strings.HasPrefix(response.Header().Get("Content-Type"), contentType) {
			t.Fatalf("incorrect asset response for %s", path)
		}
		if !strings.Contains(response.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Fatal("missing restrictive CSP")
		}
		for _, client := range testClients {
			if strings.Contains(response.Body.String(), client.Token) {
				t.Fatal("asset leaked a persistent credential")
			}
		}
		head := request(a, -1, "HEAD", path, "", "")
		if head.Code != 200 || head.Body.Len() != 0 {
			t.Fatal("incorrect HEAD response")
		}
	}
	requireStatus(t, request(a, -1, "GET", "/web/index.html", "", ""), 401)
	for i := 0; i < cap(a.slots); i++ {
		a.slots <- struct{}{}
	}
	requireStatus(t, request(a, -1, "POST", "/demo/sessions", "", "{}"), http.StatusServiceUnavailable)
}
