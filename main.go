package main

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

var enc = base64.RawURLEncoding

func random() string         { b := make([]byte, 32); rand.Read(b); return enc.EncodeToString(b) }
func digest(s string) string { d := sha256.Sum256([]byte(s)); return enc.EncodeToString(d[:]) }
func password(p, salt string) string {
	b, err := pbkdf2.Key(sha256.New, p, []byte(salt), 600000, 32)
	if err != nil {
		panic(err)
	}
	return enc.EncodeToString(b)
}
func equal(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }

type grant struct {
	client, challenge string
	until             time.Time
}
type limit struct {
	sync.Mutex
	until time.Time
	n     int
}

func (l *limit) allow(max int, period time.Duration) bool {
	l.Lock()
	defer l.Unlock()
	if time.Now().After(l.until) {
		l.until = time.Now().Add(period)
		l.n = 0
	}
	l.n++
	return l.n <= max
}

type gateway struct {
	origin, user, salt, hash, secret, key string
	clients                               map[string]string
	mu                                    sync.Mutex
	codes                                 map[string]grant
	path                                  string
	state                                 ledger
	turns                                 map[turnKey]*coachTurn
	bases                                 map[string]saddlebagBase
	login, exchanges                      limit
	slots                                 chan struct{}
	http                                  *http.Client
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "hash" {
		b, _ := io.ReadAll(io.LimitReader(os.Stdin, 1025))
		p := strings.TrimRight(string(b), "\r\n")
		if len(p) < 16 || len(p) > 1024 {
			log.Fatal("password must be 16-1024 bytes")
		}
		s := random()
		fmt.Println(s + "." + password(p, s))
		return
	}
	// Railway treats plain stderr lines as errors, even for successful calls.
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, nil)))
	log.SetOutput(os.Stderr) // keep fatal startup errors on stderr
	env := os.Getenv
	salt, hash, _ := strings.Cut(env("PASSWORD_HASH"), ".")
	g := &gateway{origin: "https://" + env("RAILWAY_PUBLIC_DOMAIN"), user: env("LOGIN_USER"), salt: salt, hash: hash, secret: env("TOKEN_SECRET"), key: env("OPENAI_API_KEY"),
		clients: map[string]string{"saddlebag": "app.saddlebag:/oauth2redirect"}, codes: map[string]grant{}, slots: make(chan struct{}, 3),
		http: &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	if raw := env("CLIENTS"); raw != "" {
		g.clients = nil
		if json.Unmarshal([]byte(raw), &g.clients) != nil {
			log.Fatal("invalid CLIENTS")
		}
	}
	for id, uri := range g.clients {
		u, err := url.Parse(uri)
		if err != nil || id == "" || u.Scheme != strings.ToLower(u.Scheme) || !strings.Contains(u.Scheme, ".") || u.Host != "" || u.Path != "/oauth2redirect" || uri != u.Scheme+":/oauth2redirect" {
			log.Fatal("invalid callback")
		}
	}
	g.path = env("STATE_FILE")
	if g.path == "" {
		log.Fatal("STATE_FILE must point to a writable persistent volume")
	}
	if err := g.load(); err != nil {
		log.Fatal(err)
	}
	port := env("PORT")
	if port == "" {
		port = "8080"
	}
	srv := http.Server{Addr: ":" + port, Handler: g, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 125 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16384}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		log.Fatal(err)
	}
	if err := serve(ctx, &srv, ln); err != nil {
		log.Fatal(err)
	}
	slog.Info("shutdown complete")
}

func serve(ctx context.Context, srv *http.Server, ln net.Listener) error {
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		slog.Info("shutdown requested, draining requests")
		drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(drain); err != nil {
			log.Printf("forcing shutdown after drain: %v", err)
			return srv.Close()
		}
		return nil
	}
}
func fail(w http.ResponseWriter, n int) { http.Error(w, http.StatusText(n), n) }
func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	if r.URL.Path == "/healthz" && r.Method == "GET" {
		w.WriteHeader(200)
		return
	}
	if g.origin == "https://" || g.user == "" || len(g.salt) != 43 || len(g.hash) != 43 || len(g.secret) < 43 || g.key == "" {
		fail(w, 503)
		return
	}
	if "https://"+r.Host != g.origin || r.Header.Get("X-Forwarded-Proto") != "https" {
		fail(w, 403)
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		switch r.URL.Path {
		case "/":
			if g.browserSignedIn(r) {
				http.Redirect(w, r, "/dashboard", http.StatusFound)
				return
			}
			h.Set("Content-Type", "text/html; charset=utf-8")
			h.Set("Content-Security-Policy", htmlCSP)
			writePayload(w, r, homePage)
			return
		case "/favicon.ico":
			serveAsset(w, r, "image/x-icon", iconICO)
			return
		case "/favicon.svg":
			serveAsset(w, r, "image/svg+xml", iconSVG)
			return
		case "/favicon-32.png":
			serveAsset(w, r, "image/png", icon32PNG)
			return
		case "/apple-touch-icon.png":
			serveAsset(w, r, "image/png", appleTouchIconPNG)
			return
		case "/icon-192.png":
			serveAsset(w, r, "image/png", icon192PNG)
			return
		case "/icon-512.png":
			serveAsset(w, r, "image/png", icon512PNG)
			return
		case "/site.webmanifest":
			serveAsset(w, r, "application/manifest+json", siteManifest)
			return
		}
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /oauth/authorize", "POST /oauth/authorize":
		g.authorize(w, r)
	case "GET /dashboard", "POST /dashboard":
		g.dashboard(w, r)
	case "POST /oauth/token":
		g.token(w, r)
	case "POST /v1/responses", "POST " + coachPath, "POST " + saddlebagPath:
		g.trace(w, r)
	case "POST /oauth/revoke":
		g.revoke(w, r)
	default:
		fail(w, 404)
	}
}

var safe = regexp.MustCompile("^[A-Za-z0-9._~-]{16,256}$")
var challenge = regexp.MustCompile("^[A-Za-z0-9_-]{43}$")

func form(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	return strings.Split(r.Header.Get("Content-Type"), ";")[0] == "application/x-www-form-urlencoded" && r.ParseForm() == nil
}
func (g *gateway) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := q.Get("client_id")
	uri := g.clients[id]
	c := q.Get("code_challenge")
	if uri == "" || uri != q.Get("redirect_uri") || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || !challenge.MatchString(c) || !safe.MatchString(q.Get("state")) {
		fail(w, 400)
		return
	}
	if r.Method == "GET" {
		renderHTML(w, r, http.StatusOK, loginPage, loginView{Client: id, Action: r.URL.RequestURI(), Signed: g.browserSignedIn(r)})
		return
	}
	if r.Header.Get("Origin") != g.origin || !form(w, r) {
		fail(w, 403)
		return
	}
	if r.PostForm.Get("action") == "allow" {
		if !g.browserSignedIn(r) {
			renderHTML(w, r, http.StatusUnauthorized, loginPage, loginView{Client: id, Action: r.URL.RequestURI(), Error: "Your session ended. Sign in to continue."})
			return
		}
	} else {
		username := r.PostForm.Get("username")
		if !g.login.allow(6, time.Minute) {
			renderHTML(w, r, http.StatusTooManyRequests, loginPage, loginView{
				Client:   id,
				Action:   r.URL.RequestURI(),
				Username: username,
				Error:    "Too many sign-in attempts. Wait one minute and try again.",
			})
			return
		}
		if !equal(password(r.PostForm.Get("password"), g.salt), g.hash) || !equal(username, g.user) {
			renderHTML(w, r, http.StatusUnauthorized, loginPage, loginView{
				Client:   id,
				Action:   r.URL.RequestURI(),
				Username: username,
				Error:    "Incorrect username or password. Check your credentials and try again.",
			})
			return
		}
		g.setBrowserSession(w, true)
	}
	code := random()
	g.mu.Lock()
	for k, a := range g.codes {
		if time.Now().After(a.until) {
			delete(g.codes, k)
		}
	}
	g.codes[code] = grant{id, c, time.Now().Add(time.Minute)}
	g.mu.Unlock()
	http.Redirect(w, r, uri+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), 303)
}
func (g *gateway) sign(s string) string {
	m := hmac.New(sha256.New, []byte(g.secret))
	m.Write([]byte(s))
	return enc.EncodeToString(m.Sum(nil))
}
func (g *gateway) token(w http.ResponseWriter, r *http.Request) {
	if !form(w, r) {
		fail(w, 400)
		return
	}
	f := r.PostForm.Get
	if !g.exchanges.allow(30, time.Minute) {
		fail(w, 429)
		return
	}
	code := f("code")
	v := f("code_verifier")
	g.mu.Lock()
	a, ok := g.codes[code]
	if ok && time.Now().Before(a.until) && a.client == f("client_id") && g.clients[a.client] == f("redirect_uri") && f("grant_type") == "authorization_code" && len(v) >= 43 && len(v) <= 128 && safe.MatchString(v) && equal(digest(v), a.challenge) {
		delete(g.codes, code)
		g.mu.Unlock()
		token, err := g.issue(a.client)
		if err != nil {
			fail(w, 503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer"})
		return
	}
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(400)
	io.WriteString(w, `{"error":"invalid_grant"}`)
}
