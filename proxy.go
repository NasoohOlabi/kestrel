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

func allowed(m object, coach bool) bool {
	for k := range m {
		switch k {
		case "input", "instructions", "model", "store", "tools", "parallel_tool_calls", "max_output_tokens", "reasoning", "text":
		default:
			return false
		}
	}
	switch m["model"] {
	case "gpt-5.4-mini", "gpt-6-luna", "gpt-6.1-terra":
	case "gpt-6.2-sol":
		if !coach {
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
func (g *gateway) proxy(w http.ResponseWriter, r *http.Request) {
	coach := r.URL.Path == coachPath
	if !g.valid(r.Header.Get("Authorization")) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401)
		return
	}
	if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
		fail(w, 415)
		return
	}
	id := g.sessionID(r.Header.Get("Authorization"))
	if coach {
		g.mu.Lock()
		client := g.state.Sessions[id].Client
		g.mu.Unlock()
		if client != "setlist" && client != "setlist-dev" {
			fail(w, 403)
			return
		}
	}
	if status := g.reserve(id, time.Now().Unix()); status != 200 {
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
	var m object
	if coach {
		var status int
		m, status = coachRequest(w, r)
		if status != 200 {
			fail(w, status)
			return
		}
	} else {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 12<<20))
		if err != nil {
			fail(w, 413)
			return
		}
		if json.Unmarshal(b, &m) != nil {
			fail(w, 400)
			return
		}
	}
	if !allowed(m, coach) {
		fail(w, 400)
		return
	}
	body, err := json.Marshal(m)
	if err != nil {
		fail(w, 400)
		return
	}
	req, _ := http.NewRequestWithContext(r.Context(), "POST", "https://api.openai.com/v1/responses", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+g.key)
	req.Header.Set("Content-Type", "application/json")
	res, err := g.http.Do(req)
	if err != nil {
		fail(w, 502)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		switch res.StatusCode {
		case 400, 413, 429:
			fail(w, res.StatusCode)
		default:
			fail(w, 502)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	data, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	var result struct {
		Output json.RawMessage `json:"output"`
		Usage  struct {
			Input  int64 `json:"input_tokens"`
			Output int64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err != nil || len(data) > 8<<20 || json.Unmarshal(data, &result) != nil {
		fail(w, 502)
		return
	}
	g.mu.Lock()
	next := g.state
	next.Input += result.Usage.Input
	next.Output += result.Usage.Output
	if g.save(next) != nil {
		slog.Error("failed to record token totals")
	}
	g.mu.Unlock()
	slog.Info("usage", "request", w.Header().Get("X-Request-ID"), "session", id[:16], "model", m["model"], "input_tokens", result.Usage.Input, "output_tokens", result.Usage.Output)
	if coach {
		writeCoachReply(w, r, result.Output)
		return
	}
	w.Write(data)
}
