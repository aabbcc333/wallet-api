// Package httpapi exposes the authenticated JSON wallet API.
package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aabbcc333/wallet-api/internal/store"
	"github.com/aabbcc333/wallet-api/internal/wallet"
)

type Client struct {
	ID         string `json:"id"`
	Token      string `json:"token"`
	CanDeposit bool   `json:"can_deposit"`
}

type credential struct {
	digest [32]byte
	actor  wallet.Actor
}
type actorKey struct{}

type API struct {
	store       *store.Store
	credentials []credential
	logger      *slog.Logger
	mux         *http.ServeMux
	slots       chan struct{}
	playground  *playground
}

func New(s *store.Store, clients []Client, logger *slog.Logger) (*API, error) {
	if len(clients) == 0 || len(clients) > 100 {
		return nil, errors.New("configure between 1 and 100 clients")
	}
	a := &API{store: s, logger: logger, mux: http.NewServeMux(), slots: make(chan struct{}, 64)}
	ids := make(map[string]bool)
	digests := make(map[[32]byte]bool)
	for _, c := range clients {
		decoded, err := hex.DecodeString(c.Token)
		if !wallet.ValidPrincipal(c.ID) || ids[c.ID] || err != nil || len(decoded) != 32 {
			return nil, errors.New("each client needs a unique valid ID and a 64-character hex token")
		}
		hash := sha256.Sum256([]byte(c.Token))
		if digests[hash] {
			return nil, errors.New("clients must have distinct tokens")
		}
		ids[c.ID], digests[hash] = true, true
		a.credentials = append(a.credentials, credential{hash, wallet.Actor{ID: c.ID, CanDeposit: c.CanDeposit}})
	}
	a.mux.HandleFunc("POST /accounts", a.create)
	a.mux.HandleFunc("GET /accounts/{id}/balance", a.balance)
	a.mux.HandleFunc("POST /accounts/{id}/deposits", a.deposit)
	a.mux.HandleFunc("POST /transfers", a.transfer)
	return a, nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	var id [16]byte
	_, _ = rand.Read(id[:])
	requestID := hex.EncodeToString(id[:])
	w.Header().Set("X-Request-ID", requestID)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	sw := &statusWriter{ResponseWriter: w, status: 200}
	defer func() {
		a.logger.Info("request", "request_id", requestID, "method", r.Method,
			"route", r.Pattern, "status", sw.status, "duration_ms", time.Since(start).Milliseconds())
	}()
	if a.servePublic(sw, r) {
		return
	}
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	default:
		writeError(sw, 503, "unavailable", "The service is busy; retry with the same idempotency key.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	r = r.WithContext(ctx)
	if a.playground != nil && strings.HasPrefix(r.URL.Path, "/demo/") {
		a.playground.serveHTTP(sw, r)
		return
	}
	actor, ok := a.authenticate(r)
	if !ok {
		sw.Header().Set("WWW-Authenticate", "Bearer")
		writeError(sw, 401, "unauthorized", "Valid bearer credentials are required.")
		return
	}
	r = r.WithContext(context.WithValue(r.Context(), actorKey{}, actor))
	// Resolve first to keep even routing errors in the JSON error contract.
	handler, pattern := a.mux.Handler(r)
	if pattern == "" {
		if r.URL.Path == "/accounts" || r.URL.Path == "/transfers" ||
			(strings.HasPrefix(r.URL.Path, "/accounts/") && (strings.HasSuffix(r.URL.Path, "/balance") || strings.HasSuffix(r.URL.Path, "/deposits"))) {
			writeError(sw, 405, "method_not_allowed", "This HTTP method is not supported.")
		} else {
			writeError(sw, 404, "not_found", "The requested resource was not found.")
		}
		return
	}
	_ = handler // ServeMux sets PathValue and Pattern when dispatching.
	a.mux.ServeHTTP(sw, r)
}

func (a *API) authenticate(r *http.Request) (wallet.Actor, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 || len(values[0]) > 128 {
		return wallet.Actor{}, false
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || len(token) != 64 {
		return wallet.Actor{}, false
	}
	hash := sha256.Sum256([]byte(token))
	var actor wallet.Actor
	found := false
	for _, c := range a.credentials {
		if subtle.ConstantTimeCompare(hash[:], c.digest[:]) == 1 {
			actor, found = c.actor, true
		}
	}
	return actor, found
}

func actor(r *http.Request) wallet.Actor { return r.Context().Value(actorKey{}).(wallet.Actor) }

// decode accepts exactly one object with exact field names, rejecting duplicate
// keys (including ambiguous casing), unknown fields, nulls and oversized bodies.
func decode(w http.ResponseWriter, r *http.Request, dst any, fields ...string) bool {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		writeError(w, 415, "unsupported_media_type", "Use Content-Type: application/json.")
		return false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			writeError(w, 413, "body_too_large", "Request bodies must not exceed 4096 bytes.")
		} else {
			writeError(w, 400, "invalid_request", "Could not read the request body.")
		}
		return false
	}
	bad := func() bool {
		writeError(w, 400, "invalid_request", "Provide one JSON object with the documented fields and integer amounts.")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return bad()
	}
	allowed := make(map[string]bool, len(fields))
	for _, f := range fields {
		allowed[f] = true
	}
	seen := make(map[string]bool)
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return bad()
		}
		key, ok := tok.(string)
		if !ok || !allowed[key] || seen[key] {
			return bad()
		}
		seen[key] = true
		var value json.RawMessage
		if err = dec.Decode(&value); err != nil || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return bad()
		}
	}
	if _, err = dec.Token(); err != nil {
		return bad()
	}
	var trailing any
	if err = dec.Decode(&trailing); err != io.EOF {
		return bad()
	}
	if len(seen) != len(fields) || json.Unmarshal(body, dst) != nil {
		return bad()
	}
	return true
}

func (a *API) create(w http.ResponseWriter, r *http.Request) {
	var request struct{}
	if !decode(w, r, &request) {
		return
	}
	a.apply(w, r, wallet.Command{Kind: "create"})
}

func (a *API) deposit(w http.ResponseWriter, r *http.Request) {
	if !actor(r).CanDeposit {
		a.fail(w, wallet.ErrForbidden)
		return
	}
	var request struct {
		Amount int64 `json:"amount_paise"`
	}
	if !decode(w, r, &request, "amount_paise") {
		return
	}
	a.apply(w, r, wallet.Command{Kind: "deposit", To: r.PathValue("id"), Amount: request.Amount})
}

func (a *API) transfer(w http.ResponseWriter, r *http.Request) {
	var request struct {
		From   string `json:"from_account_id"`
		To     string `json:"to_account_id"`
		Amount int64  `json:"amount_paise"`
	}
	if !decode(w, r, &request, "from_account_id", "to_account_id", "amount_paise") {
		return
	}
	a.apply(w, r, wallet.Command{Kind: "transfer", From: request.From, To: request.To, Amount: request.Amount})
}

func (a *API) apply(w http.ResponseWriter, r *http.Request, cmd wallet.Command) {
	keys := r.Header.Values("Idempotency-Key")
	if len(keys) != 1 || !wallet.ValidKey(keys[0]) {
		writeError(w, 400, "invalid_idempotency_key", "Supply one Idempotency-Key of 1-128 letters, digits, dots, underscores, colons or hyphens.")
		return
	}
	result, err := a.store.Apply(r.Context(), actor(r), keys[0], cmd)
	if err != nil {
		a.fail(w, err)
		return
	}
	w.Header().Set("Idempotency-Replayed", strconv.FormatBool(result.Replayed))
	w.WriteHeader(http.StatusCreated)
	_, _ = w.Write(result.Body)
}

func (a *API) balance(w http.ResponseWriter, r *http.Request) {
	result, err := a.store.Balance(r.Context(), actor(r), r.PathValue("id"))
	if err != nil {
		a.fail(w, err)
		return
	}
	_ = json.NewEncoder(w).Encode(result)
}

func (a *API) fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, wallet.ErrInvalid):
		writeError(w, 400, "invalid_request", "Check account IDs and provide a positive integer amount in paise.")
	case errors.Is(err, wallet.ErrNotFound):
		writeError(w, 404, "account_not_found", "Account not found.")
	case errors.Is(err, wallet.ErrForbidden):
		writeError(w, 403, "forbidden", "You do not have permission to perform this operation.")
	case errors.Is(err, wallet.ErrInsufficient):
		writeError(w, 409, "insufficient_funds", "The source account has insufficient funds.")
	case errors.Is(err, wallet.ErrOverflow):
		writeError(w, 409, "balance_limit_exceeded", "The destination balance would exceed the supported limit.")
	case errors.Is(err, wallet.ErrKeyConflict):
		writeError(w, 409, "idempotency_conflict", "This idempotency key was already used with different parameters.")
	case errors.Is(err, wallet.ErrBusy), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		writeError(w, 503, "unavailable", "The operation could not complete; retry with the same idempotency key.")
	default:
		writeError(w, 500, "internal_error", "The operation could not complete; retry with the same idempotency key.")
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}
