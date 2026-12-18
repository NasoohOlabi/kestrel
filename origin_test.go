package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboardFormOrigin(t *testing.T) {
	g := &gateway{origin: "https://test", user: "owner", salt: random(), hash: random(), secret: random(), key: "dummy"}
	request := func(method, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, g.origin+"/dashboard", strings.NewReader("username=owner&password=test"))
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	if w := request("GET", ""); w.Code != 200 || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatal("form must preserve same-origin POST origin")
	}
	for _, origin := range []string{"", "null", "https://other.example"} {
		if request("POST", origin).Code != 403 {
			t.Fatalf("accepted %q", origin)
		}
	}
	g.hash = password("test", g.salt)
	if w := request("POST", g.origin); w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login failed: %d", w.Code)
	}
}
func TestPrivateForm(t *testing.T) {
	g := &gateway{origin: "https://test", user: "owner", salt: random(), secret: random()}
	g.hash = password("test", g.salt)
	page := httptest.NewRecorder()
	g.dashboard(page, httptest.NewRequest("GET", "/dashboard", nil))
	cookie := page.Result().Cookies()[0]
	_, rest, ok := strings.Cut(page.Body.String(), `name="csrf" value="`)
	if !ok {
		t.Fatal("missing form token")
	}
	token, _, _ := strings.Cut(rest, `"`)
	for _, tc := range []struct {
		origin, csrf string
		status       int
	}{{"null", token, 303}, {"", token, 303}, {"null", "wrong", 403}, {"https://other.example", token, 403}} {
		r := httptest.NewRequest("POST", "/dashboard", strings.NewReader("username=owner&password=test&csrf="+tc.csrf))
		r.AddCookie(cookie)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		g.dashboard(w, r)
		if w.Code != tc.status || (tc.status == 403 && !strings.Contains(w.Body.String(), "Sign-in failed")) {
			t.Fatalf("origin %q got %d", tc.origin, w.Code)
		}
	}
}
