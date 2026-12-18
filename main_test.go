package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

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
	if !allowed(m) || m["store"] != false {
		t.Fatal("storage")
	}
	for k, v := range (object{"tools": []any{object{"type": "web_search"}}, "max_output_tokens": 5000.0, "previous_response_id": "id", "input": []any{object{"content": []any{object{"type": "input_image", "image_url": "https://example.com"}}}}}) {
		m[k] = v
		if allowed(m) {
			t.Error(k)
		}
		delete(m, k)
		m["input"] = "hello"
	}
}
