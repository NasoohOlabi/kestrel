package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (g *gateway) valid(auth string) bool {
	token, ok := strings.CutPrefix(auth, "Bearer ")
	p := strings.Split(token, ".")
	if !ok || len(p) != 4 || !equal(g.sign(strings.Join(p[:3], ".")), p[3]) {
		return false
	}
	id, err := enc.DecodeString(p[1])
	exp, e := strconv.ParseInt(p[0], 10, 64)
	return err == nil && e == nil && g.clients[string(id)] != "" && time.Now().Unix() < exp
}

type object = map[string]any

func allowed(m object) bool {
	for k := range m {
		switch k {
		case "input", "instructions", "model", "store", "tools", "parallel_tool_calls", "max_output_tokens", "reasoning", "text":
		default:
			return false
		}
	}
	switch m["model"] {
	case "gpt-5.4-mini", "gpt-6-luna", "gpt-6.1-terra":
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
	if !g.valid(r.Header.Get("Authorization")) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(w, 401)
		return
	}
	if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
		fail(w, 415)
		return
	}
	if !g.requests.allow(20, time.Minute) || !g.daily.allow(300, 24*time.Hour) {
		fail(w, 429)
		return
	}
	select {
	case g.slots <- struct{}{}:
		defer func() { <-g.slots }()
	default:
		fail(w, 429)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 12<<20))
	if err != nil {
		fail(w, 413)
		return
	}
	var m object
	if json.Unmarshal(b, &m) != nil || !allowed(m) {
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
	io.Copy(w, io.LimitReader(res.Body, 8<<20))
}
