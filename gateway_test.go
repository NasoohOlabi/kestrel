package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const fixtureReply = `{"output":[{"type":"message"}],"usage":{"input_tokens":17,"output_tokens":5}}`
const fixtureRequest = `{"model":"gpt-5.4-mini","store":true,"input":[{"role":"user","content":[{"type":"input_text","text":"Summarize the rehearsal notes."}]}]}`

// Approximate the observed 16-20 KB chat uploads and 34-41 KB replies with
// public schemas, synthetic instructions and a short tool call. No user data.
func chatFixture(t testing.TB) (request, reply []byte) {
	t.Helper()
	var tools []object
	if err := json.Unmarshal(coachTools, &tools); err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		tools = append(tools, object{"type": "function", "name": "other_" + tool["name"].(string), "parameters": tool["parameters"]})
	}
	schema := object{"model": "gpt-6.1-terra", "tools": tools, "instructions": coachPrompt}
	schema["input"] = "Show my totals for this month."
	request, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	delete(schema, "input")
	schema["status"] = "completed"
	schema["output"] = []object{{"type": "function_call", "name": "plan", "call_id": "call_1", "arguments": `{"month":"2026-12"}`}}
	schema["usage"] = object{"input_tokens": 4751, "output_tokens": 113}
	reply, err = json.MarshalIndent(schema, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return request, reply
}

func fixtureGateway(t testing.TB, transport fixtureTransport) (*gateway, string) {
	t.Helper()
	g := &gateway{secret: random(), key: "test-key", clients: map[string]string{"app": "callback"}, slots: make(chan struct{}, 1), http: &http.Client{Transport: transport}}
	token, err := g.issue("app")
	if err != nil {
		t.Fatal(err)
	}
	return g, "Bearer " + token
}

func exerciseProxy(g *gateway, auth, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(body))
	r.Header.Set("Authorization", auth)
	r.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	g.trace(w, r)
	return w
}

func BenchmarkGateway(b *testing.B) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(old)
	b.Run("Proxy", func(b *testing.B) {
		var size int64
		g, auth := fixtureGateway(b, func(r *http.Request) (*http.Response, error) {
			var err error
			size, err = io.Copy(io.Discard, r.Body)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixtureReply))}, err
		})
		id := g.sessionID(auth)
		for b.Loop() {
			// Isolate each request from the preceding iteration's quota.
			g.state.Requests = nil
			g.state.Sessions[id] = session{Client: "app"}
			size = 0
			w := exerciseProxy(g, auth, fixtureRequest)
			if w.Code != 200 || size == 0 || w.Body.String() != fixtureReply {
				b.Fatal("unexpected proxy result", w.Code)
			}
		}
		b.ReportMetric(float64(size), "upstream-B/op")
	})
	b.Run("Chat", func(b *testing.B) {
		request, reply := chatFixture(b)
		benchmarkReply(b, "/v1/responses", request, reply)
	})
	b.Run("Coach", func(b *testing.B) {
		request := []byte(`{"date":"2026-12-26","input":[{"role":"user","content":"{}"},{"role":"user","content":"Plan my workout."}]}`)
		reply := []byte(`{"output":[{"type":"message","content":[{"text":"` + strings.Repeat("Rest for one minute. ", 50) + `"}]}]}`)
		benchmarkReply(b, coachPath, request, reply)
	})
	site := &gateway{origin: "https://example.com", user: "app", salt: random(), hash: random(), secret: random(), key: "dummy"}
	for name, render := range map[string]func(http.ResponseWriter, *http.Request){
		"Home": site.ServeHTTP,
		"Login": func(w http.ResponseWriter, r *http.Request) {
			renderHTML(w, r, 200, loginPage, loginView{Client: "app", Action: "/oauth/authorize"})
		},
	} {
		b.Run(name, func(b *testing.B) {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("X-Forwarded-Proto", "https")
			var size int
			for b.Loop() {
				w := httptest.NewRecorder()
				render(w, r)
				size = w.Body.Len()
				if w.Code != 200 || size == 0 {
					b.Fatal("unexpected page", w.Code)
				}
			}
			b.ReportMetric(float64(size), "response-B/op")
		})
	}
}

func benchmarkReply(b *testing.B, path string, request, reply []byte) {
	g, _ := fixtureGateway(b, func(r *http.Request) (*http.Response, error) {
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(reply))}, err
	})
	g.clients["setlist"] = "callback"
	token, err := g.issue("setlist")
	if err != nil {
		b.Fatal(err)
	}
	auth := "Bearer " + token
	id := g.sessionID(auth)
	var size int
	for b.Loop() {
		g.state.Requests = nil
		g.state.Sessions[id] = session{Client: "setlist"}
		r := httptest.NewRequest("POST", path, bytes.NewReader(request))
		r.Header.Set("Authorization", auth)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept-Encoding", "gzip")
		r.Header.Set("Prefer", "return=minimal")
		w := httptest.NewRecorder()
		g.trace(w, r)
		size = w.Body.Len()
		if w.Code != 200 || size == 0 {
			b.Fatal("unexpected reply", w.Code)
		}
	}
	b.ReportMetric(float64(size), "response-B/op")
}

func TestProxyForwarding(t *testing.T) {
	calls := 0
	g, auth := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "POST" || r.URL.String() != "https://api.openai.com/v1/responses" || r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong upstream request")
		}
		var m object
		if json.NewDecoder(r.Body).Decode(&m) != nil || m["store"] != false || m["max_output_tokens"] != 1200.0 || m["model"] != "gpt-5.4-mini" || m["input"] == nil {
			t.Errorf("unexpected payload %v", m)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixtureReply))}, nil
	})
	w := exerciseProxy(g, auth, fixtureRequest)
	if calls != 1 || w.Code != 200 || w.Body.String() != fixtureReply || g.state.Input != 17 || g.state.Output != 5 || len(g.slots) != 0 {
		t.Fatal("forwarding or accounting failed", w.Code, g.state)
	}
}
