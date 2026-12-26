package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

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
		if allowed(m, false) != tc.want {
			t.Errorf("limit %v: want allowed=%v", tc.limit, tc.want)
		}
	}
}
