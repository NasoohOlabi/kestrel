package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type coachTransport func(*http.Request) (*http.Response, error)

func (f coachTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func packed(t testing.TB, data string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	if _, err := io.WriteString(z, data); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

const message = `{"date":"2026-12-26","live":true,"edit":true,"input":[{"role":"user","content":"{}"},{"role":"user","content":"كم أستريح؟"}]}`

func TestCoachRoundTrip(t *testing.T) {
	g := &gateway{secret: random(), slots: make(chan struct{}, 3), clients: map[string]string{"setlist": "app.setlist:/oauth2redirect", "other": "app.other:/oauth2redirect"}}
	token, err := g.issue("setlist")
	if err != nil {
		t.Fatal(err)
	}
	other, err := g.issue("other")
	if err != nil {
		t.Fatal(err)
	}
	const reply = `{"output":[{"type":"reasoning","summary":[]},{"type":"message","id":"private","content":[{"type":"output_text","text":"Rest"}]},{"type":"function_call","name":"plan","arguments":"{}"}],"usage":{"input_tokens":111,"output_tokens":22},"instructions":"private"}`
	var requests []object
	g.http = &http.Client{Transport: coachTransport(func(r *http.Request) (*http.Response, error) {
		var payload object
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, payload)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})}
	send := func(path, key string, b []byte, encoding string, expected int) string {
		t.Helper()
		r := httptest.NewRequest("POST", path, bytes.NewReader(b))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Content-Encoding", encoding)
		w := httptest.NewRecorder()
		g.trace(w, r)
		if w.Code != expected || w.Header().Get("X-Request-ID") == "" {
			t.Fatalf("status %d expected %d", w.Code, expected)
		}
		return w.Body.String()
	}
	send(coachPath, other, packed(t, message), "gzip", 403)
	send(coachPath, "bad", nil, "gzip", 401)
	send(coachPath, token, []byte("not compressed"), "gzip", 400)
	send(coachPath, token, packed(t, strings.Repeat("x", coachLimit+1)), "gzip", 413)
	send(coachPath, token, []byte(strings.ReplaceAll(message, "user", "system")), "", 400)
	send(coachPath, token, []byte(strings.ReplaceAll(message, "2026-12-26", "not a date")), "", 400)
	if len(requests) != 0 {
		t.Fatal("invalid input reached upstream")
	}
	out := send(coachPath, token, packed(t, message), "gzip", 200)
	if out != `{"output":[{"type":"message","content":[{"text":"Rest"}]},{"type":"function_call","name":"plan","arguments":"{}"}]}` {
		t.Fatal(out)
	}
	m := requests[0]
	if m["model"] != "gpt-5.4-mini" {
		t.Fatal("legacy default changed")
	}
	prompt := m["instructions"].(string)
	if !strings.Contains(prompt, "2026-12-26") || !strings.Contains(prompt, "LIVE SESSION") || !strings.Contains(prompt, "selected Edit plan") || strings.Contains(prompt, "كم") {
		t.Fatal("instructions")
	}
	tools := m["tools"].([]any)
	if len(tools) != 2 || tools[0].(object)["name"] != "propose_memory" || tools[1].(object)["name"] != "plan" || m["store"] != false || m["max_output_tokens"] != float64(2400) || m["input"].([]any)[1].(object)["content"] != "كم أستريح؟" {
		t.Fatal("live payload")
	}
	send(coachPath, token, []byte(strings.ReplaceAll(message, "true", "false")), "", 200)
	if len(requests[1]["tools"].([]any)) != 4 || strings.Contains(requests[1]["instructions"].(string), "LIVE SESSION") {
		t.Fatal("normal chat")
	}
	legacy := send("/v1/responses", other, []byte(`{"model":"gpt-5.4-mini","input":"hello"}`), "", 200)
	if legacy != reply || g.state.Input != 333 || g.state.Output != 66 {
		t.Fatal("legacy or metering changed")
	}
	withModel := func(model string) []byte {
		return packed(t, `{"model":"`+model+`",`+message[1:])
	}
	for _, model := range []string{"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol"} {
		send(coachPath, token, withModel(model), "gzip", 200)
		if requests[len(requests)-1]["model"] != model {
			t.Fatalf("did not forward %s", model)
		}
	}
	if _, ok := requests[len(requests)-1]["service_tier"]; ok {
		t.Fatal("standard request changed tier")
	}
	send(coachPath, token, packed(t, `{"model":"gpt-6.1-terra","fast":true,`+message[1:]), "gzip", 200)
	if requests[len(requests)-1]["service_tier"] != "fast" {
		t.Fatal("missing fast tier")
	}
	count := len(requests)
	send("/v1/responses", other, []byte(`{"model":"gpt-6.1-terra","input":"hello","service_tier":"fast"}`), "", 400)
	send(coachPath, token, withModel("unknown"), "gzip", 400)
	send("/v1/responses", other, []byte(`{"model":"gpt-6.2-sol","input":"hello"}`), "", 400)
	if len(requests) != count {
		t.Fatal("unsupported model reached upstream")
	}
}

func TestCoachLargeReply(t *testing.T) {
	r := httptest.NewRequest("POST", coachPath, nil)
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	args := strings.Repeat("ج", 600)
	raw := `[{"type":"function_call","name":"plan","arguments":"` + args + `"}]`
	writeCoachReply(w, r, []byte(raw))
	if w.Header().Get("Content-Encoding") != "gzip" || w.Body.Len() >= len(raw) {
		t.Fatal("not compressed")
	}
	z, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	got, err := io.ReadAll(z)
	if err != nil || string(got) != `{"output":`+raw+`}` {
		t.Fatal("corrupt card")
	}
}
