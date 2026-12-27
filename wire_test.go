package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type wireCase struct {
	name, path             string
	request, reply         []byte
	acceptGzip, uploadGzip bool
}

func wireCases(t testing.TB) []wireCase {
	chat, reply := chatFixture(t)
	// High-entropy bytes model an already compressed photo inside a data URL.
	photo := make([]byte, 375<<10)
	_, _ = rand.New(rand.NewSource(42)).Read(photo)
	image := []byte(`{"model":"gpt-6-luna","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/jpeg;base64,` +
		base64.StdEncoding.EncodeToString(photo) + `"}]}]}`)
	text := []byte(`{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"Total 43.20"}]}]}`)
	context, err := json.Marshal(coachPrompt)
	if err != nil {
		t.Fatal(err)
	}
	coach := `{"date":"2026-12-26","input":[{"role":"user","content":` + string(context) + `},{"role":"user","content":"How long should I rest?"}]}`
	const responses = "/v1/responses"
	return []wireCase{
		{"ChatPlain", responses, chat, reply, false, false},
		{"ChatGzipReply", responses, chat, reply, true, false},
		{"ChatCompact", responses, packed(t, string(chat)), reply, true, true},
		{"PhotoPlain", responses, image, text, false, false},
		{"PhotoCompact", responses, packed(t, string(image)), text, true, true},
		{"Coach", coachPath, packed(t, coach), reply, true, true},
	}
}

// Count the complete HTTP/1.1 messages on a persistent loopback connection.
// Neither side transparently decodes gzip. Excludes TLS and TCP/IP overhead.
func wireExchange(t testing.TB, tc wireCase) func() (int, int) {
	g, auth := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		_, err := io.Copy(io.Discard, r.Body)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(tc.reply))}, err
	})
	g.origin, g.user, g.salt, g.hash = "https://test", "user", random(), random()
	g.clients["setlist"] = "callback"
	server := httptest.NewServer(g)
	t.Cleanup(server.Close)
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req, err := http.NewRequest("POST", "http://test"+tc.path, bytes.NewReader(tc.request))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", auth)
	req.Header.Set("Content-Type", "application/json")
	if tc.acceptGzip {
		req.Header.Set("Accept-Encoding", "gzip")
	}
	if tc.uploadGzip {
		req.Header.Set("Content-Encoding", "gzip")
		if tc.path != coachPath {
			req.Header.Set("Prefer", "return=minimal")
		}
	}
	var sent, received bytes.Buffer
	if err := req.Write(&sent); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(io.TeeReader(conn, &received))
	id := g.sessionID(auth)
	return func() (int, int) {
		g.mu.Lock()
		g.state.Requests = nil
		g.state.Sessions[id] = session{Client: "setlist"}
		g.mu.Unlock()
		received.Reset()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write(sent.Bytes()); err != nil {
			t.Fatal(err)
		}
		res, err := http.ReadResponse(reader, req)
		if err != nil {
			t.Fatal(err)
		}
		n, err := io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if err != nil || n == 0 || res.StatusCode != 200 {
			t.Fatal(res.Status, n, err)
		}
		return sent.Len(), received.Len()
	}
}

func TestWireBudgets(t *testing.T) {
	budgets := map[string][2]int{
		"ChatPlain": {21000, 42000}, "ChatGzipReply": {21000, 6000}, "ChatCompact": {5500, 900},
		"PhotoPlain": {514000, 900}, "PhotoCompact": {395000, 900}, "Coach": {4200, 900},
	}
	for _, tc := range wireCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			up, down := wireExchange(t, tc)()
			t.Logf("%d bytes up, %d down, %.3fs at 64 kbit/s", up, down, float64(up+down)/8000)
			if budget := budgets[tc.name]; up > budget[0] || down > budget[1] {
				t.Errorf("wire budget exceeded: want at most %d up and %d down", budget[0], budget[1])
			}
		})
	}
}

func BenchmarkWire(b *testing.B) {
	old := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	defer slog.SetDefault(old)
	for _, tc := range wireCases(b) {
		b.Run(tc.name, func(b *testing.B) {
			exchange := wireExchange(b, tc)
			var up, down int
			for b.Loop() {
				up, down = exchange()
			}
			b.ReportMetric(float64(up), "upload-B/op")
			b.ReportMetric(float64(down), "download-B/op")
			b.ReportMetric(float64(up+down)/8, "ms-at-64kbit/op")
		})
	}
}
