package httpapi

import (
	"embed"
	"encoding/json"
	"net/http"
)

//go:embed web/*
var publicFiles embed.FS

func (a *API) servePublic(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	file, contentType := "", ""
	switch r.URL.Path {
	case "/":
		file, contentType = "index.html", "text/html; charset=utf-8"
	case "/app.css":
		file, contentType = "app.css", "text/css; charset=utf-8"
	case "/app.js":
		file, contentType = "app.js", "text/javascript; charset=utf-8"
	case "/api-info", "/healthz":
		r.Pattern = r.Method + " " + r.URL.Path
		if r.Method != http.MethodHead {
			a.publicInfo(w, r)
		}
		return true
	default:
		return false
	}
	r.Pattern = r.Method + " " + r.URL.Path
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	if r.Method != http.MethodHead {
		body, _ := publicFiles.ReadFile("web/" + file)
		_, _ = w.Write(body)
	}
	return true
}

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
