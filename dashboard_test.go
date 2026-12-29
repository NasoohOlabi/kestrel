package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDashboard(t *testing.T) {
	g := &gateway{origin: "https://test", user: "owner", salt: random(), secret: random()}
	g.hash = password("test", g.salt)
	g.state.Input = 1234567
	w := httptest.NewRecorder()
	g.dashboard(w, httptest.NewRequest("GET", "/dashboard", nil))
	loginHTML := w.Body.String()
	if strings.Contains(loginHTML, "1234567") {
		t.Fatal("public usage")
	}
	for _, want := range []string{
		`action="/dashboard"`,
		`<label for="username">Username</label>`,
		`id="username" name="username" type="text"`,
		`autocomplete="username"`,
		`<label for="password">Password</label>`,
		`id="password" name="password" type="password"`,
		`autocomplete="current-password"`,
		`<button type="submit"`,
		`/favicon.ico`,
		`/favicon.svg`,
	} {
		if !strings.Contains(loginHTML, want) {
			t.Errorf("dashboard login missing %q", want)
		}
	}
	r := httptest.NewRequest("POST", "/dashboard", strings.NewReader("username=owner&password=test"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", g.origin)
	w = httptest.NewRecorder()
	g.dashboard(w, r)
	if w.Code != 303 {
		t.Fatal(w.Code)
	}
	c := w.Result().Cookies()[0]
	if !c.Secure || !c.HttpOnly {
		t.Fatal("cookie flags")
	}
	r = httptest.NewRequest("GET", "/dashboard", nil)
	r.AddCookie(c)
	w = httptest.NewRecorder()
	g.dashboard(w, r)
	if !strings.Contains(w.Body.String(), "1234567") || !strings.Contains(w.Body.String(), "</html>") || strings.Contains(w.Body.String(), "ZgotmplZ") {
		t.Fatal("render")
	}
}

func TestManageSessions(t *testing.T) {
	g := &gateway{origin: "https://test", secret: random(), path: filepath.Join(t.TempDir(), "state.json"), clients: map[string]string{"app": "callback"}}
	token, err := g.issue("app")
	if err != nil {
		t.Fatal(err)
	}
	id := g.sign(token)
	other, err := g.issue("app")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if g.reserve(id, now, http.Header{}) != 200 || g.reserve(g.sign(other), now, http.Header{}) != 200 {
		t.Fatal("reserve")
	}
	w := httptest.NewRecorder()
	g.setBrowserSession(w, true)
	auth := w.Result().Cookies()[0]
	nonce := &http.Cookie{Name: "__Host-kestrel-form", Value: random()}
	csrf := g.sign("dashboard-form:" + nonce.Value)
	request := func(method string, data url.Values, signed bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, g.origin+"/dashboard?manage=1", strings.NewReader(data.Encode()))
		r.Header.Set("Origin", g.origin)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.AddCookie(nonce)
		if signed {
			r.AddCookie(auth)
		}
		w := httptest.NewRecorder()
		g.dashboard(w, r)
		return w
	}
	data := url.Values{"session": {id}, "action": {"rename"}, "label": {"Phone <1>"}, "csrf": {csrf}}
	if request("POST", data, false).Code != 403 {
		t.Fatal("anonymous edit")
	}
	data.Set("csrf", "bad")
	if request("POST", data, true).Code != 403 {
		t.Fatal("missing CSRF protection")
	}
	data.Set("csrf", csrf)
	if request("POST", data, true).Code != 303 || g.load() != nil {
		t.Fatal("rename")
	}
	page := request("GET", nil, true)
	for _, want := range []string{"Phone &lt;1&gt;", id, csrf, "Reset usage", "Confirm deletion"} {
		if !strings.Contains(page.Body.String(), want) {
			t.Fatalf("missing %s", want)
		}
	}
	if page.Header().Get("Refresh") != "" || strings.Contains(page.Body.String(), token) {
		t.Fatal("unsafe management page")
	}
	data.Set("action", "reset")
	if request("POST", data, true).Code != 303 || g.load() != nil {
		t.Fatal("reset")
	}
	if len(g.state.Sessions[id].Requests) != 0 || g.state.Sessions[id].Label != "Phone <1>" || len(g.state.Requests) != 2 || len(g.state.Sessions[g.sign(other)].Requests) != 1 {
		t.Fatal("reset scope")
	}
	data.Set("action", "delete")
	if request("POST", data, true).Code != 400 || !g.valid("Bearer "+token) {
		t.Fatal("unconfirmed deletion")
	}
	data.Set("confirm", "yes")
	if request("POST", data, true).Code != 303 || g.load() != nil || g.valid("Bearer "+token) || !g.valid("Bearer "+other) {
		t.Fatal("revocation")
	}
	if request("POST", data, true).Code != 404 {
		t.Fatal("stale session")
	}
}
