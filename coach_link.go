package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"
	"unicode/utf16"
)

// Only Setlist clients explicitly sending a turn key use this protocol.
// The ledger, legacy Coach and general Responses traffic never store chat.
const turnTTL = 5 * time.Minute
const maxTurns = 16

var validTurn = regexp.MustCompile("^[0-9a-f]{32}$")

type turnKey struct{ session, key string }

type coachTurn struct {
	hash       [32]byte
	dictionary []byte
	done       chan struct{}
	expires    time.Time // protected by gateway.mu
	// One producer publishes these fields by closing done.
	reply                                 []byte
	status, upstreamStatus, upstreamBytes int
	upstreamTime                          time.Duration
}

// Caller holds g.mu. In-flight requests may finish accounting, but their
// entries cannot be reinserted after a session is revoked.
func (g *gateway) forgetTurns(id string) {
	for key := range g.turns {
		if key.session == id {
			delete(g.turns, key)
		}
	}
}
func (g *gateway) dictionary(key turnKey) []byte {
	g.mu.Lock()
	defer g.mu.Unlock()
	if t := g.turns[key]; t != nil && (t.expires.IsZero() || time.Now().Before(t.expires)) {
		return t.dictionary
	}
	return nil
}

// Coalesce only identical requests. The same key with changed context can
// never apply a previously generated workout to the new state.
func (g *gateway) joinTurn(key turnKey, body []byte) (*coachTurn, bool, int) {
	hash := sha256.Sum256(body)
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.state.Sessions[key.session]; !ok {
		return nil, false, 401
	}
	if t := g.turns[key]; t != nil && (t.expires.IsZero() || time.Now().Before(t.expires)) {
		if t.hash != hash {
			return nil, false, 422
		}
		return t, false, 200
	}
	if g.turns == nil {
		g.turns = make(map[turnKey]*coachTurn)
	}
	if len(g.turns) >= maxTurns {
		var oldest turnKey
		for k, t := range g.turns {
			if !t.expires.IsZero() && (oldest.key == "" || t.expires.Before(g.turns[oldest].expires)) {
				oldest = k
			}
		}
		if oldest.key == "" {
			return nil, false, 429
		}
		delete(g.turns, oldest)
	}
	// DEFLATE can reference only the last 32 KiB.
	t := &coachTurn{hash: hash, dictionary: bytes.Clone(body[max(0, len(body)-32768):]), done: make(chan struct{})}
	g.turns[key] = t
	return t, true, 200
}

func (g *gateway) finishTurn(key turnKey, t *coachTurn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	defer close(t.done)
	if g.turns[key] != t {
		return
	}
	if t.status != 200 || len(t.reply) > 128<<10 {
		delete(g.turns, key)
		return
	}
	expires := time.Now().Add(turnTTL)
	t.expires = expires
	// Do not capture the payload in the timer. Revocation and eviction can
	// free it immediately, even when the phone stays offline.
	time.AfterFunc(turnTTL, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if current := g.turns[key]; current != nil && current.expires == expires {
			delete(g.turns, key)
		}
	})
}

func (g *gateway) linkedCoach(w *audit, r *http.Request, key turnKey, raw []byte, req *http.Request, model string) {
	t, owner, status := g.joinTurn(key, raw)
	if status != 200 {
		fail(w, status)
		return
	}
	var previews chan []byte
	var leave <-chan struct{}
	if owner {
		previews = make(chan []byte, 4)
		requestID := w.Header().Get("X-Request-ID")
		// The admitted handler keeps its concurrency slot until the bounded
		// generation finishes, even if mobile reception drops mid-request.
		go func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), 90*time.Second)
			defer cancel()
			defer g.finishTurn(key, t)
			start := time.Now()
			result, status := g.streamModel(req.WithContext(ctx), t, previews)
			t.upstreamTime = time.Since(start)
			t.status = status
			// A terminal response can be billed even if generation hit its
			// output limit. Never retry that as a broken connection.
			if status == 200 || result.Usage.Input != 0 || result.Usage.Output != 0 {
				g.recordUsage(key.session, requestID, model, result)
			}
			if status != 200 {
				return
			}
			reply, err := compactCoachReply(result.Output)
			if err != nil {
				t.status = 502
				return
			}
			t.reply = reply
		}()
	} else {
		// A disconnected listener holds no upstream work. Release its slot
		// immediately so repeated radio drops cannot crowd out a reconnect.
		leave = r.Context().Done()
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	if r.Header.Get("Setlist-Base") == "" {
		w.Header().Set("Setlist-Dictionary", dictionaryVersion)
	}
	w.Header().Add("Vary", "Accept-Encoding")
	w.Header().Set("X-Accel-Buffering", "no")
	var output io.Writer = w
	var z *gzip.Writer
	if acceptsGzip(r.Header) {
		w.Header().Set("Content-Encoding", "gzip")
		z = gzipWriters.Get().(*gzip.Writer)
		z.Reset(w)
		defer func() { _ = z.Close(); z.Reset(io.Discard); gzipWriters.Put(z) }()
		output = z
	}
	rc := http.NewResponseController(w.ResponseWriter)
	send := func(line []byte, flush bool) {
		if r.Context().Err() != nil {
			return
		}
		_, _ = output.Write(line)
		_, _ = io.WriteString(output, "\n")
		if flush {
			if z != nil {
				_ = z.Flush()
			}
			_ = rc.Flush()
		}
	}
	send(nil, true)
	heartbeat := time.NewTicker(4 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-leave:
			return
		case <-t.done:
			w.streamStatus = t.status
			if owner {
				w.upstreamTime, w.upstreamBytes, w.upstreamStatus = t.upstreamTime, t.upstreamBytes, t.upstreamStatus
			}
			if t.status != 200 {
				send(fmt.Appendf(nil, `{"error":%d}`, t.status), false)
			} else {
				send(t.reply, false)
			}
			return
		case line := <-previews:
			send(line, true)
			heartbeat.Reset(4 * time.Second)
		case <-heartbeat.C:
			send(nil, true)
		}
	}
}

// The phone receives occasional short text previews, never individual model
// events, reasoning, unvalidated tool arguments or a partial workout card.
func (g *gateway) streamModel(req *http.Request, turn *coachTurn, previews chan<- []byte) (modelResult, int) {
	var result modelResult
	res, err := g.http.Do(req)
	if err != nil {
		return result, 502
	}
	defer res.Body.Close()
	turn.upstreamStatus = res.StatusCode
	switch res.StatusCode {
	case 200:
	case 400, 413, 429:
		return result, res.StatusCode
	default:
		return result, 502
	}
	const limit = 8 << 20
	body := &io.LimitedReader{R: res.Body, N: limit + 1}
	defer func() { turn.upstreamBytes = int(limit + 1 - body.N) }()
	scan := bufio.NewScanner(body)
	scan.Buffer(make([]byte, 4096), limit)
	var pending bytes.Buffer
	last := time.Time{}
	// Match the phone's 500 UTF-16 code unit preview and limit wire size.
	// Once the next delta no longer fits, only the final reply is useful.
	bytesLeft, unitsLeft := 1024, 500
	for scan.Scan() {
		line, ok := bytes.CutPrefix(scan.Bytes(), []byte("data:"))
		if !ok {
			continue
		}
		var event struct {
			Type     string                      `json:"type"`
			Delta    string                      `json:"delta"`
			Item     struct{ Type, Name string } `json:"item"`
			Response modelResult                 `json:"response"`
		}
		if body.N == 0 || json.Unmarshal(line, &event) != nil {
			return result, 502
		}
		switch event.Type {
		case "response.completed":
			if string(event.Response.Status) != `"completed"` || len(event.Response.Output) == 0 {
				return event.Response, 422
			}
			return event.Response, 200
		case "response.incomplete":
			return event.Response, 422
		case "response.failed", "error":
			return event.Response, 502
		case "response.output_item.added":
			if event.Item.Type == "function_call" && event.Item.Name == "plan" {
				select {
				case previews <- []byte(`{"card":"plan"}`):
				default:
				}
			}
		case "response.output_text.delta":
			if event.Delta == "" || unitsLeft <= 0 || bytesLeft <= 0 {
				continue
			}
			bytesLeft -= len(event.Delta)
			if bytesLeft < 0 {
				continue
			}
			for _, r := range event.Delta {
				unitsLeft -= utf16.RuneLen(r)
			}
			if unitsLeft < 0 {
				continue
			}
			pending.WriteString(event.Delta)
			// Show the first token immediately. Batch later tokens so each
			// gzip flush and HTTP/TLS frame carries a readable phrase.
			elapsed := time.Since(last)
			if elapsed < 750*time.Millisecond || (pending.Len() < 64 && elapsed < 1500*time.Millisecond) {
				continue
			}
			line, _ := json.Marshal(pending.String())
			select {
			case previews <- line:
				last = time.Now()
				pending.Reset()
			default:
			}
		}
	}
	return result, 502
}
