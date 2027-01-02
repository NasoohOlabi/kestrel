package main

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

type object = map[string]any

type minimalReply struct {
	Status json.RawMessage `json:"status"`
	Output json.RawMessage `json:"output"`
}

type modelResult struct {
	minimalReply
	Usage struct {
		Input  int64 `json:"input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"usage"`
}

func allowed(m object, coach bool, client string) bool {
	for k := range m {
		switch k {
		case "service_tier":
			// Coach constructs its own request. On the generic route, only
			// the stable Saddlebag session can opt in to the higher rate.
			if m[k] != "fast" || (!coach && client != "saddlebag") {
				return false
			}
		case "input", "instructions", "model", "store", "tools", "parallel_tool_calls", "max_output_tokens", "reasoning", "text":
		default:
			return false
		}
	}
	switch m["model"] {
	case "gpt-5.4-mini", "gpt-6-luna", "gpt-6.1-terra":
	case "gpt-6.3-astra":
		if client != "saddlebag" {
			return false
		}
	case "gpt-6.2-sol":
		if !coach && client != "saddlebag" {
			return false
		}
	default:
		return false
	}
	m["store"] = false
	if _, ok := m["max_output_tokens"]; !ok {
		m["max_output_tokens"] = float64(1200)
	}
	if n, ok := m["max_output_tokens"].(float64); !ok || n < 1 || n > 4096 {
		return false
	}
	if t, ok := m["tools"]; ok {
		tools, ok := t.([]any)
		if !ok {
			return false
		}
		for _, item := range tools {
			tool, _ := item.(object)
			if tool["type"] != "function" {
				return false
			}
		}
	}
	switch in := m["input"].(type) {
	case string:
		return in != ""
	case []any:
		for _, item := range in {
			a, ok := item.(object)
			if !ok {
				return false
			}
			switch a["type"] {
			case "function_call":
				continue
			case "function_call_output":
				if _, ok := a["output"].(string); !ok {
					return false
				}
				continue
			case nil, "message":
			default:
				return false
			}
			switch content := a["content"].(type) {
			case string:
			case []any:
				for _, part := range content {
					p, _ := part.(object)
					switch p["type"] {
					case "input_text":
					case "input_image":
						url, _ := p["image_url"].(string)
						if !strings.HasPrefix(url, "data:image/") || p["file_id"] != nil {
							return false
						}
					default:
						return false
					}
				}
			default:
				return false
			}
		}
		return len(in) > 0
	}
	return false
}

func (g *gateway) proxy(w *audit, r *http.Request, id string) {
	coach := r.URL.Path == coachPath
	assistant := r.URL.Path == saddlebagPath
	client := g.sessionClient(id)
	if client == "" {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401)
		return
	}
	if media, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); media != "application/json" {
		fail(w, 415)
		return
	}
	limit := int64(12 << 20)
	if coach {
		limit = coachLimit
		if client != "setlist" && client != "setlist-dev" {
			fail(w, 403)
			return
		}
	}
	var dictionary []byte
	if assistant {
		var status int
		dictionary, status = g.saddlebagUpload(r.Header, id, client)
		if status != 200 {
			// A dictionary miss precedes both quota reservation and inference.
			if status == 409 {
				w.Header().Set("Saddlebag-Base", "missing")
			}
			fail(w, status)
			return
		}
	}
	if status := g.reserve(id, time.Now().Unix(), w.Header()); status != 200 {
		fail(w, status)
		return
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		fail(w, 429)
		return
	}
	// A 500 KiB photo takes over a minute at 64 kbit/s. Extend only
	// admitted uploads, leaving room for the 90s upstream timeout.
	start := time.Now()
	rc := http.NewResponseController(w.ResponseWriter)
	_ = rc.SetReadDeadline(start.Add(2 * time.Minute))
	_ = rc.SetWriteDeadline(start.Add(4 * time.Minute))
	var turn string
	if coach {
		turn = r.Header.Get("Setlist-Turn")
		if turn != "" && !validTurn.MatchString(turn) {
			fail(w, 400)
			return
		}
		if base := r.Header.Get("Setlist-Base"); base != "" {
			if turn == "" || r.Header.Get("Content-Encoding") != "deflate" {
				fail(w, 400)
				return
			}
			switch {
			case base == dictionaryVersion:
				dictionary = coachDictionary
			case validTurn.MatchString(base):
				dictionary = g.dictionary(turnKey{id, base})
			case !strings.HasPrefix(base, "v"):
				fail(w, 400)
				return
			}
			if dictionary == nil {
				fail(w, 409)
				return
			}
		}
	}
	b, status := readEncoded(w.ResponseWriter, r, limit, dictionary)
	w.readTime = time.Since(start)
	w.decoded = len(b)
	if status != 200 {
		fail(w, status)
		return
	}
	var m object
	var remember bool
	if coach {
		protocol := &legacyCoach
		if turn != "" {
			protocol = &mobileCoach
		}
		m, status = protocol.request(b)
		if status != 200 {
			fail(w, status)
			return
		}
	} else if assistant {
		m, remember = saddlebagRequest(b)
	} else if json.Unmarshal(b, &m) != nil {
		fail(w, 400)
		return
	}
	if m == nil || !allowed(m, coach, client) {
		fail(w, 400)
		return
	}
	if turn != "" {
		m["stream"] = true
	}
	body, err := json.Marshal(m)
	if err != nil {
		fail(w, 400)
		return
	}
	if assistant && int64(len(body)) > limit {
		fail(w, 413)
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", "https://api.openai.com/v1/responses", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.key)
	req.Header.Set("Content-Type", "application/json")
	if turn != "" {
		g.linkedCoach(w, r, turnKey{id, turn}, b, req, m["model"].(string))
		return
	}
	start = time.Now()
	data, status := g.fetch(w, req)
	w.upstreamTime = time.Since(start)
	w.upstreamBytes = len(data)
	if status != 200 {
		fail(w, status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	var result modelResult
	if json.Unmarshal(data, &result) != nil {
		fail(w, 502)
		return
	}
	g.recordUsage(id, w.Header().Get("X-Request-ID"), m["model"].(string), result)
	if coach {
		writeCoachReply(w, r, result.Output)
		return
	}
	if assistant {
		g.writeSaddlebag(w, r, result.minimalReply, id, b, remember)
		return
	}
	w.Header().Add("Vary", "Prefer")
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Prefer")), "return=minimal") {
		data, err = json.Marshal(result.minimalReply)
		if err != nil {
			fail(w, 502)
			return
		}
		w.Header().Set("Preference-Applied", "return=minimal")
	}
	writePayload(w, r, data)
}

func (g *gateway) recordUsage(id, request, model string, result modelResult) {
	g.mu.Lock()
	next := g.state
	next.Input += result.Usage.Input
	next.Output += result.Usage.Output
	if g.save(next) != nil {
		slog.Error("failed to record token totals")
	}
	g.mu.Unlock()
	slog.Info("usage", "request", request, "session", id[:16], "model", model, "input_tokens", result.Usage.Input, "output_tokens", result.Usage.Output)
}

func (g *gateway) fetch(w *audit, req *http.Request) ([]byte, int) {
	res, err := g.http.Do(req)
	if err != nil {
		return nil, 502
	}
	defer res.Body.Close()
	w.upstreamStatus = res.StatusCode
	switch res.StatusCode {
	case 200:
	case 400, 413, 429:
		return nil, res.StatusCode
	default:
		return nil, 502
	}
	const limit = 8 << 20
	var data bytes.Buffer
	if res.ContentLength > 0 && res.ContentLength <= limit {
		data.Grow(int(res.ContentLength) + bytes.MinRead)
	}
	if n, err := data.ReadFrom(io.LimitReader(res.Body, limit+1)); err != nil || n > limit {
		return nil, 502
	}
	return data.Bytes(), 200
}
