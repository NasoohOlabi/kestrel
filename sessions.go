package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

type session struct {
	Label    string `json:",omitempty"`
	Client   string
	Requests []int64
}
type ledger struct {
	Input, Output int64
	Sessions      map[string]session
	Requests      []int64
}

func (g *gateway) load() error {
	b, err := os.ReadFile(g.path)
	if errors.Is(err, os.ErrNotExist) {
		return g.save(ledger{Sessions: map[string]session{}})
	}
	if err != nil {
		return err
	}
	if json.Unmarshal(b, &g.state) != nil || g.state.Sessions == nil {
		return errors.New("invalid session store")
	}
	return nil
}

// Caller holds mu or is initializing the gateway.
func (g *gateway) save(next ledger) error {
	if g.path != "" {
		b, err := json.Marshal(next)
		if err != nil {
			return err
		}
		tmp := g.path + ".tmp"
		if err = os.WriteFile(tmp, b, 0600); err != nil {
			return err
		}
		if err = os.Rename(tmp, g.path); err != nil {
			return err
		}
	}
	g.state = next
	return nil
}
func (g *gateway) issue(client string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	token := random()
	id := g.sign(token)
	next := g.state
	if next.Sessions == nil {
		next.Sessions = map[string]session{}
	}
	next.Sessions[id] = session{Client: client}
	if err := g.save(next); err != nil {
		delete(next.Sessions, id)
		return "", err
	}
	slog.Info("session issued", "client", client, "session", id[:16])
	return token, nil
}
func (g *gateway) sessionID(auth string) string {
	if len(auth) != 50 || auth[:7] != "Bearer " || !challenge.MatchString(auth[7:]) {
		return ""
	}
	return g.sign(auth[7:])
}
func (g *gateway) valid(auth string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.clients[g.state.Sessions[g.sessionID(auth)].Client] != ""
}
func (g *gateway) revoke(w http.ResponseWriter, r *http.Request) {
	id := g.sessionID(r.Header.Get("Authorization"))
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.state.Sessions[id]
	if !ok {
		fail(w, 401)
		return
	}
	delete(g.state.Sessions, id)
	if g.save(g.state) != nil {
		g.state.Sessions[id] = s
		fail(w, 503)
		return
	}
	slog.Info("session revoked", "session", id[:16])
	w.WriteHeader(204)
}

func (g *gateway) manageSession(id, action, label string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.state.Sessions[id]
	if !ok {
		return http.StatusNotFound
	}
	next := g.state
	next.Sessions = maps.Clone(next.Sessions)
	switch action {
	case "rename":
		label = strings.TrimSpace(label)
		if !utf8.ValidString(label) || utf8.RuneCountInString(label) > 60 || strings.ContainsAny(label, "\r\n") {
			return http.StatusBadRequest
		}
		s.Label = label
		next.Sessions[id] = s
	case "reset":
		s.Requests = nil
		next.Sessions[id] = s
	case "delete":
		delete(next.Sessions, id)
	default:
		return http.StatusBadRequest
	}
	if g.save(next) != nil {
		return http.StatusServiceUnavailable
	}
	return http.StatusSeeOther
}

func recent(times []int64, cutoff int64) []int64 {
	for len(times) > 0 && times[0] <= cutoff {
		times = times[1:]
	}
	return times
}
func (g *gateway) reserve(id string, now int64) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := g.state
	s, ok := next.Sessions[id]
	if !ok || g.clients[s.Client] == "" {
		return 401
	}
	minute := recent(s.Requests, now-60)
	day := recent(next.Requests, now-86400)
	if len(minute) >= 12 || len(recent(day, now-60)) >= 20 || len(day) >= 300 {
		slog.Warn("usage limited", "session", id[:16], "minute", len(minute), "day", len(day))
		return 429
	}
	old := s
	s.Requests = append(minute, now)
	next.Sessions[id] = s
	next.Requests = append(day, now)
	if g.save(next) != nil {
		next.Sessions[id] = old
		return 503
	}
	if len(day) == 239 || len(day) == 269 {
		slog.Warn("daily quota approaching limit", "requests", len(day)+1)
	}
	return 200
}

type audit struct {
	http.ResponseWriter
	status int
}

func (a *audit) WriteHeader(n int) { a.status = n; a.ResponseWriter.WriteHeader(n) }
func (g *gateway) trace(w http.ResponseWriter, r *http.Request) {
	a := &audit{w, 200}
	start := time.Now()
	id := g.sessionID(r.Header.Get("Authorization"))
	if id != "" {
		id = id[:16]
	}
	request := random()
	w.Header().Set("X-Request-ID", request)
	g.proxy(a, r)
	slog.Info("response request", "request", request, "session", id, "status", a.status, "elapsed_ms", time.Since(start).Milliseconds())
}
