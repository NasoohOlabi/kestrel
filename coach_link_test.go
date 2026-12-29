package main

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf16"
)

const firstKey = "0123456789abcdef0123456789abcdef"
const secondKey = "fedcba9876543210fedcba9876543210"
const finalEvent = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"text\":\"استرح\"}]}],\"usage\":{\"input_tokens\":15,\"output_tokens\":6}}}\n\n"

func testLink(t testing.TB, f fixtureTransport) (*gateway, string) {
	t.Helper()
	g, _ := fixtureGateway(t, f)
	g.slots = make(chan struct{}, 3)
	g.clients["setlist"] = "callback"
	token, err := g.issue("setlist")
	if err != nil {
		t.Fatal(err)
	}
	return g, "Bearer " + token
}

func linkRequest(auth, key, base string, data []byte) *http.Request {
	r := httptest.NewRequest("POST", coachPath, bytes.NewReader(data))
	r.Header.Set("Authorization", auth)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Setlist-Turn", key)
	if base != "" {
		r.Header.Set("Setlist-Base", base)
		r.Header.Set("Content-Encoding", "deflate")
	} else {
		r.Header.Set("Content-Encoding", "gzip")
	}
	return r
}

func delta(t testing.TB, previous, next string) []byte {
	t.Helper()
	var b bytes.Buffer
	z, err := zlib.NewWriterLevelDict(&b, 6, []byte(previous))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = z.Write([]byte(next)); err != nil {
		t.Fatal(err)
	}
	if err = z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func eventResponse(body io.Reader) *http.Response {
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}}, Body: io.NopCloser(body)}
}

func TestCoachPreviewBudget(t *testing.T) {
	// A mobile display holds 500 UTF-16 code units. Flushing gzip, HTTP/2
	// and TLS for every small token can cost more than the reply itself.
	synctest.Test(t, func(t *testing.T) {
		for _, chunk := range []string{"1234567890", "راحة💪", "x"} {
			in, out := io.Pipe()
			g := &gateway{http: &http.Client{Transport: fixtureTransport(func(*http.Request) (*http.Response, error) {
				return eventResponse(in), nil
			})}}
			req, err := http.NewRequest("POST", "https://fixture/", nil)
			if err != nil {
				t.Fatal(err)
			}
			previews := make(chan []byte, 200)
			go func() {
				defer out.Close()
				for i := 0; i < 100; i++ {
					fmt.Fprintf(out, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", chunk)
					time.Sleep(100 * time.Millisecond)
				}
				io.WriteString(out, finalEvent)
			}()
			_, status := g.streamModel(req, &coachTurn{}, previews)
			in.Close()
			count := len(previews)
			if status != 200 || count < 2 || count > 14 {
				t.Fatalf("chunk %q, status %d, %d preview flushes in 10 s", chunk, status, count)
			}
			close(previews)
			var text string
			for line := range previews {
				var fragment string
				if err := json.Unmarshal(line, &fragment); err != nil {
					t.Fatal(err)
				}
				if text == "" && fragment != chunk {
					t.Fatalf("first fragment was withheld: %q", fragment)
				}
				text += fragment
			}
			if len(utf16.Encode([]rune(text))) > 500 || len(text) > 1024 || !strings.HasPrefix(strings.Repeat(chunk, 100), text) {
				t.Fatalf("invalid preview for %q: %d bytes", chunk, len(text))
			}
		}
	})
}

func TestCoachThrottleWaitsForQuota(t *testing.T) {
	g, auth := testLink(t, func(*http.Request) (*http.Response, error) {
		t.Error("throttled request reached the model")
		return nil, fmt.Errorf("unexpected request")
	})
	id := g.sessionID(auth)
	now := time.Now().Unix()
	for range 12 {
		if g.reserve(id, now, http.Header{}) != 200 {
			t.Fatal("could not seed quota")
		}
	}
	w := httptest.NewRecorder()
	g.trace(w, linkRequest(auth, firstKey, "", packed(t, message)))
	delay := w.Header().Get("Retry-After")
	if w.Code != 429 || (delay != "59" && delay != "60") {
		t.Fatalf("got status %d and wait %q", w.Code, delay)
	}
}

func TestCoachLink(t *testing.T) {
	var calls atomic.Int32
	g, auth := testLink(t, func(r *http.Request) (*http.Response, error) {
		var m object
		if json.NewDecoder(r.Body).Decode(&m) != nil || m["stream"] != true || m["store"] != false {
			t.Error("wrong upstream request")
		}
		if calls.Add(1) == 2 && !strings.Contains(m["input"].([]any)[1].(object)["content"].(string), "Next") {
			t.Error("dictionary altered request")
		}
		return eventResponse(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"استرح\"}\n\ndata: {\"type\":\"response.function_call_arguments.delta\",\"delta\":\"private\"}\n\n" + finalEvent)), nil
	})
	send := func(r *http.Request, code int) string {
		t.Helper()
		w := httptest.NewRecorder()
		g.trace(w, r)
		if w.Code != code {
			t.Fatalf("expected %d, got %d", code, w.Code)
		}
		if code != 200 {
			return ""
		}
		if !w.Flushed || w.Header().Get("Content-Type") != "application/x-ndjson" {
			t.Fatal("missing early receipt")
		}
		content := w.Body.String()
		if w.Header().Get("Content-Encoding") == "gzip" {
			z, err := gzip.NewReader(w.Body)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(z)
			if err != nil {
				t.Fatal(err)
			}
			z.Close()
			content = string(b)
		}
		if strings.Contains(content, "private") || strings.Contains(content, "usage") || !strings.Contains(content, "\"output\"") {
			t.Fatalf("bad stream %q", content)
		}
		return content
	}
	request := linkRequest(auth, firstKey, "", packed(t, message))
	request.Header.Set("Accept-Encoding", "gzip")
	send(request, 200)
	send(linkRequest(auth, firstKey, "", packed(t, message)), 200)
	if calls.Load() != 1 || g.state.Input != 15 || g.state.Output != 6 {
		t.Fatal("charged twice")
	}
	next := strings.Replace(message, "كم أستريح؟", "Next", 1)
	encoded := delta(t, message, next)
	if len(encoded) >= len(packed(t, next)) {
		t.Fatal("no differential saving")
	}
	send(linkRequest(auth, secondKey, firstKey, encoded), 200)
	send(linkRequest(auth, firstKey, "", packed(t, next)), 422)
	send(linkRequest(auth, "bad", "", packed(t, next)), 400)
	other, err := g.issue("setlist")
	if err != nil {
		t.Fatal(err)
	}
	send(linkRequest("Bearer "+other, secondKey, firstKey, encoded), 409)
	send(linkRequest(auth, secondKey, "00000000000000000000000000000000", encoded), 409)
	encoded[len(encoded)-1] ^= 1
	send(linkRequest(auth, secondKey, firstKey, encoded), 400)
	send(linkRequest(auth, secondKey, firstKey, delta(t, message, strings.Repeat("x", coachLimit+1))), 413)
	if calls.Load() != 2 {
		t.Fatal("invalid input reached model")
	}
}

func TestCoachReconnectDuringGeneration(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	g, auth := testLink(t, func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-r.Context().Done():
			t.Error("radio drop canceled paid generation")
		case <-time.After(5 * time.Second):
			t.Error("upstream hung")
		case <-finish:
		}
		return eventResponse(strings.NewReader(finalEvent)), nil
	})
	original, cancel := context.WithCancel(context.Background())
	defer cancel()
	replies := make(chan *httptest.ResponseRecorder, 2)
	request := func(ctx context.Context) {
		r := linkRequest(auth, firstKey, "", packed(t, message)).WithContext(ctx)
		w := httptest.NewRecorder()
		g.trace(w, r)
		replies <- w
	}
	go request(original)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no upstream")
	}
	cancel()
	go request(context.Background())
	close(finish)
	success := false
	for range 2 {
		select {
		case w := <-replies:
			success = success || strings.Contains(w.Body.String(), "استرح")
		case <-time.After(5 * time.Second):
			t.Fatal("reconnect hung")
		}
	}
	if !success || calls.Load() != 1 || g.state.Input != 15 {
		t.Fatal("no recovery or duplicate charge")
	}
}

func TestCoachInterruptedUpstream(t *testing.T) {
	var calls atomic.Int32
	g, auth := testLink(t, func(*http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return eventResponse(strings.NewReader("data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")), nil
		}
		return eventResponse(strings.NewReader(finalEvent)), nil
	})
	for i := range 2 {
		w := httptest.NewRecorder()
		g.trace(w, linkRequest(auth, firstKey, "", packed(t, message)))
		if i == 0 && (!strings.Contains(w.Body.String(), "\"error\":502") || strings.Contains(w.Body.String(), "\"output\"")) {
			t.Fatal("accepted incomplete reply")
		}
		if i == 1 && !strings.Contains(w.Body.String(), "\"output\"") {
			t.Fatal("failed generation was cached")
		}
	}
}

func TestCoachDroppedListenerReleasesSlot(t *testing.T) {
	g, auth := testLink(t, nil)
	key := turnKey{g.sessionID(auth), firstKey}
	turn, owner, _ := g.joinTurn(key, []byte(message))
	if !owner {
		t.Fatal("expected to start a turn")
	}
	defer g.finishTurn(key, turn)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request := linkRequest(auth, firstKey, "", packed(t, message)).WithContext(ctx)
	gone := make(chan struct{})
	go func() {
		defer close(gone)
		g.trace(httptest.NewRecorder(), request)
	}()
	select {
	case <-gone:
		if len(g.slots) != 0 {
			t.Fatal("listener held onto a slot")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disconnected listener waited for the owner")
	}
}

func TestCoachPublicDictionary(t *testing.T) {
	var calls atomic.Int32
	g, auth := testLink(t, func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return eventResponse(strings.NewReader(finalEvent)), nil
	})
	if !json.Valid(coachDictionary) || len(coachDictionary) > 32768 || len(dictionaryVersion) != 13 {
		t.Fatal("invalid public vocabulary")
	}
	w := httptest.NewRecorder()
	g.trace(w, linkRequest(auth, firstKey, "", packed(t, message)))
	if w.Header().Get("Setlist-Dictionary") != dictionaryVersion {
		t.Fatal("missing vocabulary version")
	}
	data := delta(t, string(coachDictionary), message)
	w = httptest.NewRecorder()
	g.trace(w, linkRequest(auth, secondKey, "v000000000000", data))
	if w.Code != 409 || calls.Load() != 1 {
		t.Fatal("outdated vocabulary reached inference")
	}
	w = httptest.NewRecorder()
	g.trace(w, linkRequest(auth, secondKey, dictionaryVersion, data))
	if w.Code != 200 || calls.Load() != 2 || !strings.Contains(w.Body.String(), "\"output\"") {
		t.Fatal("public vocabulary failed to reconstruct input")
	}
}

func TestCoachOnlyLinkedPhonesUseCurrentCatalog(t *testing.T) {
	var calls atomic.Int32
	g, auth := testLink(t, func(r *http.Request) (*http.Response, error) {
		var m struct {
			Stream       bool
			Instructions string
			Tools        []struct {
				Name       string
				Parameters json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
			return nil, err
		}
		if len(m.Tools) != 2 || m.Tools[1].Name != "plan" {
			t.Error("wrong live tools")
			return nil, fmt.Errorf("wrong tools")
		}
		mobile := calls.Add(1) == 2
		if mobile != m.Stream || strings.Contains(m.Instructions, "[MANAGE_WORKOUT]") != mobile ||
			bytes.Contains(m.Tools[1].Parameters, []byte(`"pureCalf"`)) != mobile ||
			bytes.Contains(m.Tools[1].Parameters, []byte(`"completedId"`)) != mobile {
			t.Error("wrong API version for phone")
		}
		if mobile {
			return eventResponse(strings.NewReader(finalEvent)), nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"output":[]}`))}, nil
	})
	for _, k := range []string{"", firstKey} {
		w := httptest.NewRecorder()
		g.trace(w, linkRequest(auth, k, "", packed(t, message)))
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("missing call")
	}
}

func TestCoachIncompleteChargesOnceWithoutApplyingPlan(t *testing.T) {
	for _, kind := range []string{"response.incomplete", "response.completed"} {
		t.Run(kind, func(t *testing.T) {
			g, auth := testLink(t, func(*http.Request) (*http.Response, error) {
				event := fmt.Sprintf(`data: {"type":"%s","response":{"status":"incomplete","output":[{"type":"function_call","name":"plan","arguments":"unfinished"}],"usage":{"input_tokens":31,"output_tokens":27}}}`, kind)
				return eventResponse(strings.NewReader(event + "\n\n")), nil
			})
			w := httptest.NewRecorder()
			g.trace(w, linkRequest(auth, firstKey, "", packed(t, message)))
			if w.Body.String() != "\n{\"error\":422}\n" || g.state.Input != 31 || g.state.Output != 27 {
				t.Fatalf("expected a terminal error with usage, got %q and %d/%d", w.Body.String(), g.state.Input, g.state.Output)
			}
		})
	}
}

func TestCoachTurnIsolationAndEviction(t *testing.T) {
	g, auth := testLink(t, nil)
	id := g.sessionID(auth)
	key := turnKey{id, firstKey}
	raw := bytes.Repeat([]byte("abcd"), 11000)
	turn, owner, status := g.joinTurn(key, raw)
	if status != 200 || !owner || !bytes.Equal(g.dictionary(key), raw[len(raw)-32768:]) {
		t.Fatal("invalid dictionary window")
	}
	for n := 0; n < maxTurns; n++ {
		k := turnKey{id, fmt.Sprintf("%032x", n)}
		entry, owner, status := g.joinTurn(k, raw)
		if !owner || status != 200 {
			t.Fatal("failed to evict a completed entry")
		}
		entry.status = 200
		g.finishTurn(k, entry)
		if n == 0 {
			// Time resolution varies, so make this unambiguously the oldest.
			g.mu.Lock()
			entry.expires = time.Now().Add(time.Minute)
			g.mu.Unlock()
		}
	}
	if len(g.turns) != maxTurns || g.dictionary(key) == nil || g.dictionary(turnKey{id, strings.Repeat("0", 32)}) != nil {
		t.Fatal("in-flight request evicted or cache unbounded")
	}
	turn.status = 200
	g.finishTurn(key, turn)
	g.mu.Lock()
	turn.expires = time.Now().Add(-time.Second)
	g.mu.Unlock()
	if g.dictionary(key) != nil {
		t.Fatal("expired bytes were served")
	}
	fresh, owner, _ := g.joinTurn(key, raw)
	if !owner || fresh == turn {
		t.Fatal("rejoined expired result")
	}
	if g.manageSession(id, "delete", "") != http.StatusSeeOther {
		t.Fatal("could not revoke")
	}
	fresh.status = 200
	g.finishTurn(key, fresh)
	if len(g.turns) != 0 || g.dictionary(key) != nil {
		t.Fatal("reintroduced revoked data")
	}
	if _, _, status := g.joinTurn(key, raw); status != 401 {
		t.Fatal("revoked session could join")
	}
}

func TestCoachReceiptsAndPreviewsBeforeCompletion(t *testing.T) {
	in, out := io.Pipe()
	defer out.Close()
	g, auth := testLink(t, func(*http.Request) (*http.Response, error) { return eventResponse(in), nil })
	server := httptest.NewServer(http.HandlerFunc(g.trace))
	defer server.Close()
	defer in.Close()
	req := linkRequest(auth, firstKey, "", packed(t, message))
	req.URL.Scheme, req.URL.Host, req.RequestURI = "http", server.Listener.Addr().String(), ""
	client := server.Client()
	client.Timeout = 5 * time.Second
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if !res.Uncompressed {
		t.Fatal("expected transparent stream decompression")
	}
	check := func(expected string) {
		t.Helper()
		b := make([]byte, len(expected))
		if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != expected {
			t.Fatalf("got %q, %v, want %q", b, err, expected)
		}
	}
	check("\n")
	fmt.Fprintln(out, `data: {"type":"response.reasoning_text.delta","delta":"private"}`)
	fmt.Fprintln(out, `data: {"type":"response.output_text.delta","delta":"استرح"}`)
	check("\"استرح\"\n")
	fmt.Fprintln(out, `data: {"type":"response.output_item.added","item":{"type":"function_call","name":"plan"}}`)
	check("{\"card\":\"plan\"}\n")
	io.WriteString(out, finalEvent)
	rest, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Contains(rest, []byte(`"output"`)) {
		t.Fatalf("missing final message: %v", err)
	}
}
