package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func (g *gateway) valid(auth string) bool {
	return g.sessionClient(g.sessionID(auth)) != ""
}

func TestLogin(t *testing.T) {
	g := &gateway{origin: "https://test", user: "test", salt: random(), secret: random(), key: "dummy", clients: map[string]string{"app": "test.app:/oauth2redirect"}, codes: map[string]grant{}}
	g.hash = password("test", g.salt)
	post := func(path string, data url.Values, status int) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", g.origin+path, strings.NewReader(data.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", g.origin)
		r.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s got %d expected %d", path, w.Code, status)
		}
		return w
	}
	post("/v1/responses", nil, http.StatusUnauthorized)
	v := random()
	path := "/oauth/authorize?client_id=app&redirect_uri=test.app:/oauth2redirect&response_type=code&state=" + random() + "&code_challenge_method=S256&code_challenge=" + digest(v)
	login := url.Values{"username": {"test"}, "password": {"test"}}
	post(strings.Replace(path, "test.app", "evil.app", 1), login, 400)
	post(path, nil, 401)
	u, _ := url.Parse(post(path, login, 303).Header().Get("Location"))
	data := url.Values{"client_id": {"app"}, "redirect_uri": {g.clients["app"]}, "code": {u.Query().Get("code")}, "grant_type": {"authorization_code"}, "code_verifier": {random()}}
	post("/oauth/token", data, 400)
	data.Set("code_verifier", v)
	var out map[string]any
	json.Unmarshal(post("/oauth/token", data, 200).Body.Bytes(), &out)
	post("/oauth/token", data, 400)
	auth := "Bearer " + out["access_token"].(string)
	if !g.valid(auth) || g.valid(auth+"x") {
		t.Fatal("token signature")
	}
}
func TestRestrictions(t *testing.T) {
	m := object{"model": "gpt-5.4-mini", "input": "hello", "store": true}
	if !allowed(m, false, "app") || m["store"] != false {
		t.Fatal("storage")
	}
	for k, v := range (object{"tools": []any{object{"type": "web_search"}}, "max_output_tokens": 5000.0, "previous_response_id": "id", "input": []any{object{"content": []any{object{"type": "input_image", "image_url": "https://example.com"}}}}}) {
		m[k] = v
		if allowed(m, false, "app") {
			t.Error(k)
		}
		delete(m, k)
		m["input"] = "hello"
	}
}

func TestPersistentSessions(t *testing.T) {
	path := t.TempDir() + "/state.json"
	secret := random()
	open := func() *gateway {
		g := &gateway{path: path, secret: secret, clients: map[string]string{"app": "callback"}}
		if err := g.load(); err != nil {
			t.Fatal(err)
		}
		return g
	}
	g := open()
	token, err := g.issue("app")
	if err != nil {
		t.Fatal(err)
	}
	auth := "Bearer " + token
	id := g.sessionID(auth)
	headers := http.Header{}
	for i := 0; i < 12; i++ {
		if g.reserve(id, 100, headers) != 200 {
			t.Fatal(i)
		}
	}
	g = open()
	if !g.valid(auth) || g.reserve(id, 159, headers) != 429 || headers.Get("Retry-After") != "1" || g.reserve(id, 160, headers) != 200 {
		t.Fatal("minute window")
	}
	other, err := g.issue("app")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 19; i++ {
		key := id
		if i >= 11 {
			key = g.sign(other)
		}
		if g.reserve(key, 160, headers) != 200 {
			t.Fatal(i)
		}
	}
	if g.reserve(g.sign(other), 160, headers) != 429 || headers.Get("Retry-After") != "60" {
		t.Fatal("account minute limit")
	}
	for i := 0; i < 268; i++ {
		if g.reserve(id, int64(220+i*60), headers) != 200 {
			t.Fatal(i)
		}
	}
	g = open()
	if g.reserve(id, 20000, headers) != 429 || headers.Get("Retry-After") != "66500" || g.reserve(id, 86500, headers) != 200 {
		t.Fatal("daily window")
	}
	r := httptest.NewRequest("POST", "/oauth/revoke", nil)
	r.Header.Set("Authorization", auth)
	w := httptest.NewRecorder()
	g.revoke(w, r)
	g = open()
	if w.Code != 204 || g.valid(auth) || !g.valid("Bearer "+other) {
		t.Fatal("revocation")
	}
	g.secret = random()
	if g.valid("Bearer " + other) {
		t.Fatal("secret rotation")
	}
}

func TestLoginUIAndIcons(t *testing.T) {
	g := &gateway{
		origin:  "https://test",
		user:    "alice",
		salt:    random(),
		secret:  random(),
		key:     "dummy",
		clients: map[string]string{"saddlebag": "app.saddlebag:/oauth2redirect"},
		codes:   map[string]grant{},
	}
	g.hash = password("correct-horse-battery-staple", g.salt)

	req := func(method, path string, form url.Values) *httptest.ResponseRecorder {
		var body *strings.Reader
		if form != nil {
			body = strings.NewReader(form.Encode())
		} else {
			body = strings.NewReader("")
		}
		r := httptest.NewRequest(method, g.origin+path, body)
		r.Header.Set("X-Forwarded-Proto", "https")
		if method == "POST" {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Header.Set("Origin", g.origin)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}

	// Verify GET /oauth/authorize login UI & password vault attributes.
	v := random()
	authPath := "/oauth/authorize?client_id=saddlebag&redirect_uri=app.saddlebag:/oauth2redirect&response_type=code&state=" + random() + "&code_challenge_method=S256&code_challenge=" + digest(v)
	w := req("GET", authPath, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET authorize got %d", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("unexpected Content-Type: %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("unexpected Cache-Control: %q", cc)
	}
	html := w.Body.String()
	for _, want := range []string{
		"<!DOCTYPE html>",
		`<html lang="en">`,
		`<link rel="icon" href="/favicon.ico"`,
		`<link rel="icon" href="/favicon.svg" type="image/svg+xml"`,
		`<link rel="apple-touch-icon" href="/apple-touch-icon.png"`,
		`<link rel="manifest" href="/site.webmanifest"`,
		`<form id="login-form" name="login" method="post" action="/oauth/authorize?`,
		`<label for="username">Username</label>`,
		`id="username" name="username" type="text"`,
		`autocomplete="username"`,
		`<label for="password">Password</label>`,
		`id="password" name="password" type="password"`,
		`autocomplete="current-password"`,
		`<button type="submit"`,
		"saddlebag",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("login HTML missing %q", want)
		}
	}
	for _, forbid := range []string{"ZgotmplZ", "<script", `autocomplete="off"`} {
		if strings.Contains(html, forbid) {
			t.Errorf("login HTML must not contain %q", forbid)
		}
	}

	// Verify 401 re-renders login UI with error alert and preserves username (not password).
	w = req("POST", authPath, url.Values{"username": {"alice"}, "password": {"wrong-secret-value"}})
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad login got %d expected 401", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("401 Content-Type got %q", ct)
	}
	errHTML := w.Body.String()
	if !strings.Contains(errHTML, `role="alert"`) || !strings.Contains(errHTML, `value="alice"`) {
		t.Errorf("401 HTML missing alert or preserved username")
	}
	if strings.Contains(errHTML, "wrong-secret-value") {
		t.Errorf("401 HTML leaked submitted password")
	}

	// Exhaust remaining 5 attempts in the 6/min window and check 429 HTML UI.
	for i := 0; i < 5; i++ {
		if code := req("POST", authPath, url.Values{"username": {"alice"}, "password": {"bad"}}).Code; code != http.StatusUnauthorized {
			t.Fatalf("attempt %d got %d", i+2, code)
		}
	}
	w = req("POST", authPath, url.Values{"username": {"alice"}, "password": {"bad"}})
	if w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), `role="alert"`) {
		t.Fatalf("rate limit got %d without alert HTML", w.Code)
	}

	// Verify brand landing page and all icon/manifest endpoints.
	for _, tc := range []struct {
		path, ct string
		cache    string
	}{
		{"/", "text/html; charset=utf-8", "no-store"},
		{"/favicon.ico", "image/x-icon", "public, max-age=86400"},
		{"/favicon.svg", "image/svg+xml", "public, max-age=86400"},
		{"/favicon-32.png", "image/png", "public, max-age=86400"},
		{"/apple-touch-icon.png", "image/png", "public, max-age=86400"},
		{"/icon-192.png", "image/png", "public, max-age=86400"},
		{"/icon-512.png", "image/png", "public, max-age=86400"},
		{"/site.webmanifest", "application/manifest+json", "public, max-age=86400"},
	} {
		w := req("GET", tc.path, nil)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s got %d", tc.path, w.Code)
		}
		if ct := w.Header().Get("Content-Type"); ct != tc.ct {
			t.Errorf("GET %s Content-Type got %q want %q", tc.path, ct, tc.ct)
		}
		if cc := w.Header().Get("Cache-Control"); cc != tc.cache {
			t.Errorf("GET %s Cache-Control got %q want %q", tc.path, cc, tc.cache)
		}
		if w.Body.Len() == 0 {
			t.Errorf("GET %s returned empty body", tc.path)
		}
		if tc.path == "/site.webmanifest" {
			var m map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil || m["name"] != "Kestrel" {
				t.Errorf("invalid manifest: %v", err)
			}
		}
		hw := req("HEAD", tc.path, nil)
		if hw.Code != http.StatusOK || hw.Body.Len() != 0 {
			t.Errorf("HEAD %s got %d len=%d", tc.path, hw.Code, hw.Body.Len())
		}
	}
}

func TestBrowserApproval(t *testing.T) {
	g := &gateway{origin: "https://test", user: "test", salt: random(), secret: random(), key: "dummy", clients: map[string]string{"app": "test.app:/oauth2redirect"}, codes: map[string]grant{}}
	g.hash = password("test", g.salt)
	request := func(method, path, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, g.origin+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		r.Header.Set("X-Forwarded-Proto", "https")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	login := request("POST", "/dashboard", "username=test&password=test", nil, g.origin)
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatal("missing browser session")
	}
	cookie := cookies[0]
	for _, method := range []string{"GET", "HEAD"} {
		home := request(method, "/", "", cookie, "")
		if home.Code != http.StatusFound || home.Header().Get("Location") != "/dashboard" || home.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s signed-in launch: %d %v", method, home.Code, home.Header())
		}
	}
	for _, visitor := range []*http.Cookie{nil, {Name: cookie.Name, Value: cookie.Value + "x"}} {
		home := request("GET", "/", "", visitor, "")
		if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "Kestrel Gateway") {
			t.Fatal("expected public landing page")
		}
	}
	path := "/oauth/authorize?client_id=app&redirect_uri=test.app:/oauth2redirect&response_type=code&state=" + random() + "&code_challenge_method=S256&code_challenge=" + digest(random())
	page := request("GET", path, "", cookie, "")
	if !strings.Contains(page.Body.String(), ">Allow</button>") || strings.Contains(page.Body.String(), `name="password"`) || len(g.codes) != 0 {
		t.Fatal("expected consent only")
	}
	if request("POST", path, "action=allow", nil, g.origin).Code != 401 || request("POST", path, "action=allow", cookie, "https://other").Code != 403 {
		t.Fatal("untrusted approval")
	}
	if request("POST", path, "action=allow", cookie, g.origin).Code != 303 || len(g.codes) != 1 {
		t.Fatal("approval failed")
	}
	cookie.Value += "x"
	if request("POST", path, "action=allow", cookie, g.origin).Code != 401 {
		t.Fatal("accepted forged session")
	}

	failed := request("POST", path, "username=test&password=bad", nil, g.origin)
	if failed.Code != 401 || len(failed.Result().Cookies()) != 0 {
		t.Fatal("failed login set a session")
	}
	auth := request("POST", path, "username=test&password=test", nil, g.origin)
	sessions := auth.Result().Cookies()
	if auth.Code != 303 || len(sessions) != 1 {
		t.Fatal("OAuth login did not remember browser")
	}
	session := sessions[0]
	if !session.Secure || !session.HttpOnly || session.MaxAge <= 0 || session.SameSite != http.SameSiteLaxMode {
		t.Fatal("invalid session attributes")
	}
	next := path[:strings.LastIndex(path, "=")+1] + digest(random())
	if !strings.Contains(request("GET", next, "", session, "").Body.String(), ">Allow</button>") {
		t.Fatal("OAuth session did not skip credentials")
	}
	logout := request("POST", "/dashboard", "action=logout", session, g.origin).Result().Cookies()
	if len(logout) != 1 || logout[0].Name != session.Name || logout[0].Path != session.Path || logout[0].MaxAge >= 0 {
		t.Fatal("logout did not clear OAuth session")
	}
}
