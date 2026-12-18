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
