package main

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"strconv"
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
func (g *gateway) sessionClient(id string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	client := g.state.Sessions[id].Client
	if g.clients[client] == "" {
		return ""
	}
	return client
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
	g.forgetTurns(id)
	delete(g.bases, id)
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
	if action == "delete" {
		g.forgetTurns(id)
		delete(g.bases, id)
	}
	return http.StatusSeeOther
}

func recent(times []int64, cutoff int64) []int64 {
	for len(times) > 0 && times[0] <= cutoff {
		times = times[1:]
	}
	return times
}
func (g *gateway) reserve(id string, now int64, headers http.Header) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	next := g.state
	s, ok := next.Sessions[id]
	if !ok || g.clients[s.Client] == "" {
		return 401
	}
	minute := recent(s.Requests, now-60)
	day := recent(next.Requests, now-86400)
	account := recent(day, now-60)
	// Each rolling window has its own next opening. Tell the phone when all
	// three will allow a request, so it needn't spend retries probing us.
	var wait int64
	if len(minute) >= 12 {
		wait = minute[len(minute)-12] + 60 - now
	}
	if len(account) >= 20 {
		wait = max(wait, account[len(account)-20]+60-now)
	}
	if len(day) >= 300 {
		wait = max(wait, day[len(day)-300]+86400-now)
	}
	if wait > 0 {
		headers.Set("Retry-After", strconv.FormatInt(wait, 10))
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
	status, upstreamStatus, streamStatus int
	sent, decoded, upstreamBytes         int
	readTime, upstreamTime               time.Duration
}

func (a *audit) WriteHeader(n int) { a.status = n; a.ResponseWriter.WriteHeader(n) }
func (a *audit) Write(p []byte) (int, error) {
	n, err := a.ResponseWriter.Write(p)
	a.sent += n
	return n, err
}

type upload struct {
	io.ReadCloser
	received int
}

func (u *upload) Read(p []byte) (int, error) {
	n, err := u.ReadCloser.Read(p)
	u.received += n
	return n, err
}

func (g *gateway) trace(w http.ResponseWriter, r *http.Request) {
	a := &audit{ResponseWriter: w, status: 200}
	body := &upload{ReadCloser: r.Body}
	r.Body = body
	start := time.Now()
	id := g.sessionID(r.Header.Get("Authorization"))
	request := random()
	w.Header().Set("X-Request-ID", request)
	g.proxy(a, r, id)
	if id != "" {
		id = id[:16]
	}
	slog.Info("response request", "request", request, "session", id, "route", r.URL.Path,
		"status", a.status, "elapsed_ms", time.Since(start).Milliseconds(),
		"stream_status", a.streamStatus,
		"request_bytes", body.received, "decoded_bytes", a.decoded, "response_bytes", a.sent,
		"read_ms", a.readTime.Milliseconds(), "upstream_ms", a.upstreamTime.Milliseconds(),
		"upstream_status", a.upstreamStatus, "upstream_bytes", a.upstreamBytes,
		"canceled", r.Context().Err() != nil)
}
