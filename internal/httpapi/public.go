package httpapi

import (
	"encoding/json"
	"net/http"
)

// Public discovery and liveness expose no account data or credentials. All
// wallet reads and writes continue through authentication and authorization.
func (a *API) publicInfo(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/healthz" {
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"service":        "Wallet API",
		"status":         "running",
		"money_unit":     "INR paise (100 paise = 1 rupee)",
		"authentication": "Wallet endpoints require Authorization: Bearer <token>. Obtain a reviewer token from the project owner.",
		"idempotency":    "Every POST requires an Idempotency-Key. Reuse the same key when retrying the same request.",
		"endpoints": []map[string]string{
			{"method": "POST", "path": "/accounts", "body": "{}"},
			{"method": "POST", "path": "/accounts/{id}/deposits", "body": `{"amount_paise":10000}`, "permission": "deposit role"},
			{"method": "POST", "path": "/transfers", "body": `{"from_account_id":"...","to_account_id":"...","amount_paise":2500}`},
			{"method": "GET", "path": "/accounts/{id}/balance", "permission": "account owner"},
		},
	})
}
