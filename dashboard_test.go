package main

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDashboard(t *testing.T) {
	g := &gateway{origin: "https://test", user: "owner", salt: random(), secret: random()}
	g.hash = password("test", g.salt)
	g.state.Input = 1234567
	w := httptest.NewRecorder()
	g.dashboard(w, httptest.NewRequest("GET", "/dashboard", nil))
	if strings.Contains(w.Body.String(), "1234567") {
		t.Fatal("public usage")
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
