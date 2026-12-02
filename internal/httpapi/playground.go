package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aabbcc333/wallet-api/internal/store"
	"github.com/aabbcc333/wallet-api/internal/wallet"
)

const (
	demoTTL         = 20 * time.Minute
	demoMaxSessions = 32
	demoMaxRequests = 600
	demoCreateBurst = 6 // Refill one creation every five seconds, globally.
)

type demoSession struct {
	api      *API
	dir      string
	expires  time.Time
	requests atomic.Int64
}

// An entirely separate database per session keeps anonymous demo credentials
// outside the persistent wallet's trust boundary. The read lock stays held for
// a request so cleanup can never close a database that is still in use.
type playground struct {
	mu       sync.RWMutex
	sessions map[string]*demoSession
	root     string
	logger   *slog.Logger
	credits  float64
	refilled time.Time
	stop     chan struct{}
	done     chan struct{}
	once     sync.Once
}

// EnablePlayground must be called before serving requests. It does not change
// the configured persistent database or its principals.
func (a *API) EnablePlayground() error {
	if a.playground != nil {
		return nil
	}
	root, err := os.MkdirTemp("", "wallet-playground-")
	if err != nil {
		return err
	}
	p := &playground{sessions: make(map[string]*demoSession), root: root,
		logger: a.logger, credits: demoCreateBurst, refilled: time.Now(),
		stop: make(chan struct{}), done: make(chan struct{})}
	a.playground = p
	go func() {
		defer close(p.done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				p.mu.Lock()
				p.expire(now)
				p.mu.Unlock()
			case <-p.stop:
				return
			}
		}
	}()
	return nil
}

// ClosePlayground is called after HTTP shutdown, and is safe to repeat.
func (a *API) ClosePlayground() {
	if a.playground == nil {
		return
	}
	p := a.playground
	p.once.Do(func() {
		close(p.stop)
		<-p.done
		p.mu.Lock()
		defer p.mu.Unlock()
		for id, session := range p.sessions {
			p.remove(id, session)
		}
		if err := os.RemoveAll(p.root); err != nil {
			p.logger.Error("playground cleanup failed")
		}
	})
}

func (p *playground) remove(id string, session *demoSession) {
	if err := session.api.store.Close(); err != nil {
		p.logger.Error("playground database close failed")
	}
	if err := os.RemoveAll(session.dir); err != nil {
		p.logger.Error("playground session cleanup failed")
	}
	delete(p.sessions, id)
}

func (p *playground) expire(now time.Time) {
	for id, session := range p.sessions {
		if !now.Before(session.expires) {
			p.remove(id, session)
		}
	}
}

func randomHex(size int) string {
	b := make([]byte, size)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func sameOrigin(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	if site != "" && site != "same-origin" && site != "none" {
		return false
	}
	origin := r.Header.Get("Origin")
	return origin == "" || origin == "https://"+r.Host || origin == "http://"+r.Host
}

func (p *playground) create(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		writeError(w, 403, "forbidden", "Start the playground from this website.")
		return
	}
	var body struct{}
	if !decode(w, r, &body) {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.expire(now)
	p.credits = min(demoCreateBurst, p.credits+now.Sub(p.refilled).Seconds()/5)
	p.refilled = now
	if p.credits < 1 || len(p.sessions) >= demoMaxSessions {
		w.Header().Set("Retry-After", "30")
		writeError(w, 429, "demo_busy", "The playground is busy. Please try again in 30 seconds.")
		return
	}
	p.credits--
	id := randomHex(16)
	dir := filepath.Join(p.root, id)
	s, err := store.Open(r.Context(), filepath.Join(dir, "wallet.db"))
	if err != nil {
		_ = os.RemoveAll(dir)
		writeError(w, 503, "unavailable", "Could not start the playground. Please try again.")
		return
	}
	clients := []Client{
		{ID: "alice", Token: randomHex(32)},
		{ID: "bob", Token: randomHex(32)},
		{ID: "cashier", Token: randomHex(32), CanDeposit: true},
	}
	api, err := New(s, clients, p.logger)
	if err != nil {
		_ = s.Close()
		_ = os.RemoveAll(dir)
		writeError(w, 503, "unavailable", "Could not start the playground. Please try again.")
		return
	}
	expires := now.Add(demoTTL)
	p.sessions[id] = &demoSession{api: api, dir: dir, expires: expires}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": id, "base_path": "/demo/" + id, "expires_at": expires,
		"clients": clients, "request_limit": demoMaxRequests,
	})
}

func (p *playground) serveHTTP(w http.ResponseWriter, r *http.Request) {
	r.Pattern = r.Method + " /demo/{session}/{resource}"
	if r.URL.Path == "/demo/sessions" {
		r.Pattern = r.Method + " /demo/sessions"
		if r.Method != http.MethodPost {
			writeError(w, 405, "method_not_allowed", "Use POST to start a playground session.")
			return
		}
		p.create(w, r)
		return
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/demo/"), "/")
	if !wallet.ValidID(id) {
		writeError(w, 404, "not_found", "Playground session not found.")
		return
	}
	if rest == "" && r.Method == http.MethodDelete {
		p.mu.Lock()
		defer p.mu.Unlock()
		session := p.sessions[id]
		if session == nil || !time.Now().Before(session.expires) {
			writeError(w, 410, "demo_expired", "This session ended. Start a new demo.")
			return
		}
		if _, ok := session.api.authenticate(r); !ok || !sameOrigin(r) {
			writeError(w, 403, "forbidden", "Valid session credentials are required.")
			return
		}
		p.remove(id, session)
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ended"})
		return
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	session := p.sessions[id]
	if session == nil || !time.Now().Before(session.expires) {
		writeError(w, 410, "demo_expired", "This session ended. Start a new demo.")
		return
	}
	if _, ok := session.api.authenticate(r); !ok {
		writeError(w, 401, "unauthorized", "Valid session credentials are required.")
		return
	}
	if session.requests.Add(1) > demoMaxRequests {
		writeError(w, 429, "demo_limit", "This session reached its request limit. Start a new demo.")
		return
	}
	// StripPrefix clones the request; neither tokens nor session IDs enter logs.
	http.StripPrefix("/demo/"+id, session.api).ServeHTTP(w, r)
}
