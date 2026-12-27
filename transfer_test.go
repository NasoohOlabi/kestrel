package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func unpack(t *testing.T, w *httptest.ResponseRecorder) []byte {
	t.Helper()
	if w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Content-Length") != strconv.Itoa(w.Body.Len()) {
		t.Fatal(w.Header())
	}
	z, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	data, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestResponseEncodings(t *testing.T) {
	request, reply := chatFixture(t)
	g, auth := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		var m object
		if r.Header.Get("Content-Encoding") != "" || r.Header.Get("Prefer") != "" ||
			json.NewDecoder(r.Body).Decode(&m) != nil || m["store"] != false || m["instructions"] != coachPrompt {
			t.Fatal("incorrect upstream request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(reply))}, nil
	})
	for _, tc := range []struct {
		accept string
		gzip   bool
	}{
		{"", false}, {"br", false}, {"br, GZip; q=0.8", true}, {"gzip;q=0, *", false},
		{"gzip;q=bad", false}, {"identity;q=1, gzip;q=0.2", false}, {"*", true},
	} {
		r := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(packed(t, string(request))))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Content-Encoding", "GZip")
		r.Header.Set("Accept-Encoding", tc.accept)
		r.Header.Set("Prefer", "return=representation")
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		g.trace(w, r)
		got := w.Body.Bytes()
		if tc.gzip {
			got = unpack(t, w)
		} else if w.Header().Get("Content-Encoding") != "" {
			t.Fatal("unexpected encoding", tc.accept)
		}
		if w.Code != 200 || !bytes.Equal(got, reply) || !strings.Contains(strings.Join(w.Header().Values("Vary"), ","), "Accept-Encoding") {
			t.Fatal("full response changed", tc.accept, w.Code)
		}
	}
}

func TestMinimalResponseAndMetrics(t *testing.T) {
	const output = `[{"type":"function_call","call_id":"c","name":"lookup","arguments":"{}"},{"type":"message","content":[{"type":"output_text","text":"private result"}]}]`
	reply := `{"status":"incomplete","output":` + output + `,"instructions":"private prompt","usage":{"input_tokens":4,"output_tokens":5}}`
	g, auth := fixtureGateway(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	body := packed(t, fixtureRequest)
	r := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(body))
	r.ContentLength = -1
	r.Header.Set("Authorization", auth)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Content-Encoding", "gzip")
	r.Header.Set("Prefer", "return=minimal")
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	g.trace(w, r)
	if w.Code != 200 || w.Header().Get("Preference-Applied") != "return=minimal" || w.Header().Get("Content-Encoding") != "" ||
		w.Body.String() != `{"status":"incomplete","output":`+output+`}` || g.state.Input != 4 || g.state.Output != 5 {
		t.Fatal("minimal response or usage changed", w.Body)
	}
	for _, secret := range []string{auth[7:], g.key, "rehearsal", "private"} {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("request or response data leaked to logs")
		}
	}
	var fields object
	lines := bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n"))
	if err := json.Unmarshal(lines[len(lines)-1], &fields); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int{"request_bytes": len(body), "decoded_bytes": len(fixtureRequest),
		"response_bytes": w.Body.Len(), "upstream_bytes": len(reply), "upstream_status": 200} {
		if fields[name] != float64(want) {
			t.Errorf("%s got %v, want %d", name, fields[name], want)
		}
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	read, write time.Time
}

func (w *deadlineRecorder) SetReadDeadline(t time.Time) error  { w.read = t; return nil }
func (w *deadlineRecorder) SetWriteDeadline(t time.Time) error { w.write = t; return nil }

func TestSlowUploadAllowance(t *testing.T) {
	g, auth := fixtureGateway(t, func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(fixtureReply))}, nil
	})
	for _, bearer := range []string{"", auth} {
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(fixtureRequest))
		r.Header.Set("Authorization", bearer)
		r.Header.Set("Content-Type", "application/json")
		start := time.Now()
		g.trace(w, r)
		if bearer == "" {
			if w.Code != 401 || !w.read.IsZero() || !w.write.IsZero() {
				t.Fatal("unauthenticated client received extended deadlines")
			}
		} else if w.Code != 200 || w.read.Sub(start) < 64*time.Second || w.write.Sub(w.read) < 90*time.Second {
			t.Fatal("insufficient time for a 500 KiB upload at 64 kbit/s followed by an upstream request")
		}
	}
}

func TestUploadBoundaries(t *testing.T) {
	g, auth := fixtureGateway(t, func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid upload reached upstream")
		return nil, nil
	})
	bad := packed(t, fixtureRequest)
	bad[len(bad)-1] ^= 1
	for _, tc := range []struct {
		encoding string
		body     []byte
		want     int
	}{
		{"br", []byte(fixtureRequest), 415},
		{"gzip, gzip", packed(t, fixtureRequest), 415},
		{"gzip", []byte("invalid"), 400},
		{"gzip", bad, 400},
		{"gzip", bad[:len(bad)-8], 400},
		{"gzip", packed(t, fixtureRequest+strings.Repeat(" ", 12<<20)), 413},
		{"gzip", packed(t, `{"model":"bad","input":"test"}`), 400},
	} {
		r := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Content-Encoding", tc.encoding)
		r.Header.Set("Authorization", auth)
		w := httptest.NewRecorder()
		g.trace(w, r)
		if w.Code != tc.want || len(g.slots) != 0 {
			t.Errorf("got %d, want %d", w.Code, tc.want)
		}
	}
	// With a chunked body, enforce the wire cap even if decoded bytes fit.
	body := packed(t, "abc")
	for _, delta := range []int{0, -1} {
		r := httptest.NewRequest("POST", "/", bytes.NewReader(body))
		r.ContentLength = -1
		r.Header.Set("Content-Encoding", "gzip")
		got, status := readPayload(httptest.NewRecorder(), r, int64(len(body)+delta))
		if delta == 0 && (status != 200 || string(got) != "abc") || delta < 0 && status != 413 {
			t.Errorf("wire limit delta %d, status %d", delta, status)
		}
	}
}

func TestCompressedPages(t *testing.T) {
	g := &gateway{origin: "https://example.com", user: "test", salt: random(), hash: random(), secret: random(), key: "dummy"}
	for _, path := range []string{"/", "/dashboard"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Accept-Encoding", "gzip")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Body.Len() > 6000 ||
			!bytes.Contains(unpack(t, w), []byte("</html>")) {
			t.Fatal("bad compressed page", path)
		}
	}
}
