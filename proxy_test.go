package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSaddlebagFastMode(t *testing.T) {
	var sent []object
	g, other := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		var payload object
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, payload)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixtureReply))}, nil
	})
	issue := func(client string) string {
		t.Helper()
		g.clients[client] = "callback"
		token, err := g.issue(client)
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + token
	}
	stable := issue("saddlebag")
	if w := exerciseProxy(g, stable, fixtureRequest); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if _, ok := sent[0]["service_tier"]; ok {
		t.Fatal("standard request changed tier")
	}
	fast := func(model string) string {
		return `{"model":"` + model + `","input":"hello","reasoning":{"effort":"high"},"service_tier":"fast"}`
	}
	for _, model := range []string{"gpt-5.4-mini", "gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"} {
		if w := exerciseProxy(g, stable, fast(model)); w.Code != 200 {
			t.Fatalf("%s: status %d", model, w.Code)
		}
		m := sent[len(sent)-1]
		if m["model"] != model || m["service_tier"] != "fast" || m["store"] != false || m["reasoning"].(object)["effort"] != "high" {
			t.Error("changed Fast mode request", model)
		}
	}
	for _, auth := range []string{other, issue("setlist"), issue("saddlebag-dev")} {
		for _, model := range []string{"gpt-6.2-sol", "gpt-6.3-astra"} {
			if w := exerciseProxy(g, auth, `{"model":"`+model+`","input":"hello"}`); w.Code != 400 {
				t.Error("unexpected model access", model, w.Code)
			}
		}
		if w := exerciseProxy(g, auth, fast("gpt-6.1-terra")); w.Code != 400 {
			t.Error("unexpected tier access on generic route", w.Code)
		}
	}
	for _, body := range []string{
		fast("unknown"),
		`{"model":"gpt-6.1-terra","input":"hello","service_tier":"ultrafast"}`,
		`{"model":"gpt-6.1-terra","input":"hello","service_tier":true}`,
		`{"model":"gpt-6.1-terra","input":"hello","service_tier":null}`,
		`{"model":"gpt-6.1-terra","input":"hello","service_tier":"fast","stream":true}`,
	} {
		if w := exerciseProxy(g, stable, body); w.Code != 400 {
			t.Error("unexpected response", w.Code)
		}
	}
	if len(sent) != 6 || g.state.Input != 6*17 || g.state.Output != 6*5 {
		t.Error("unexpected upstream calls or token accounting")
	}
}

func TestProxyFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   int
	}{
		{"transport", 0, "", 502}, {"bad request", 400, "private", 400}, {"too large", 413, "private", 413}, {"rate limit", 429, "private", 429}, {"credentials", 401, "private", 502}, {"outage", 503, "private", 502}, {"malformed", 200, "private", 502}, {"oversized", 200, strings.Repeat(" ", 8<<20) + "{}", 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, auth := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
				if tc.status == 0 {
					return nil, errors.New("private")
				}
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			w := exerciseProxy(g, auth, fixtureRequest)
			if w.Code != tc.want || w.Body.String() != http.StatusText(tc.want)+"\n" || len(g.slots) != 0 || g.state.Input != 0 || g.state.Output != 0 {
				t.Fatal("unexpected failure handling", w.Code)
			}
		})
	}
}

func TestProxyRejectsLocally(t *testing.T) {
	g, auth := fixtureGateway(t, func(*http.Request) (*http.Response, error) { t.Fatal("unexpected upstream call"); return nil, nil })
	for _, tc := range []struct {
		auth, body string
		want       int
	}{
		{"", fixtureRequest, 401}, {auth, "{", 400}, {auth, `{"model":"unsupported","input":"test"}`, 400}, {auth, strings.Repeat("x", (12<<20)+1), 413},
	} {
		if w := exerciseProxy(g, tc.auth, tc.body); w.Code != tc.want || len(g.slots) != 0 {
			t.Errorf("got %d want %d", w.Code, tc.want)
		}
	}
	g.slots <- struct{}{}
	if w := exerciseProxy(g, auth, fixtureRequest); w.Code != 429 {
		t.Error(w.Code)
	}
}

func TestConcurrentProxyAccounting(t *testing.T) {
	const requests = 12
	g, auth := fixtureGateway(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixtureReply))}, nil
	})
	g.slots = make(chan struct{}, requests)
	results := make(chan int, requests+1)
	for range requests + 1 {
		go func() { results <- exerciseProxy(g, auth, fixtureRequest).Code }()
	}
	counts := map[int]int{}
	for range requests + 1 {
		counts[<-results]++
	}
	if counts[200] != requests || counts[429] != 1 || g.state.Input != 17*requests || g.state.Output != 5*requests || len(g.slots) != 0 {
		t.Fatal(counts, g.state)
	}
}

func TestProxyTokenLimits(t *testing.T) {
	for _, tc := range []struct {
		limit any
		want  bool
	}{
		{0.0, false}, {1.0, true}, {4096.0, true}, {4097.0, false}, {"1200", false}, {nil, false},
	} {
		m := object{"model": "gpt-5.4-mini", "input": "hello", "max_output_tokens": tc.limit}
		if allowed(m, false, "app") != tc.want {
			t.Errorf("limit %v: want allowed=%v", tc.limit, tc.want)
		}
	}
}
