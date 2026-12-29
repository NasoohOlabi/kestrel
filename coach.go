package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"text/template"
	"time"
)

const coachPath = "/v1/setlist/coach"
const coachLimit = 1 << 20

//go:embed assets/setlist-v1.tmpl
var coachPrompt string

//go:embed assets/setlist-tools-v1.json
var coachTools []byte

//go:embed assets/setlist-v2.tmpl
var mobilePrompt string

//go:embed assets/setlist-tools-v2.json
var mobileTools []byte

// Generated only from public Setlist prompt text and empty example fields.
// The fingerprint lets either side upgrade independently with gzip fallback.
//
//go:embed assets/setlist-dictionary.json
var coachDictionary []byte

var dictionaryVersion = fmt.Sprintf("v%.6x", sha256.Sum256(coachDictionary))

type coachProtocol struct {
	instructions *template.Template
	all, live    []any
}

var legacyCoach = loadCoach(coachPrompt, coachTools)
var mobileCoach = loadCoach(mobilePrompt, mobileTools)

// These server-owned schemas are read-only. Build the two lists once, with
// separate backing arrays so live sessions cannot change the full list.
func loadCoach(prompt string, tools []byte) coachProtocol {
	c := coachProtocol{instructions: template.Must(template.New("coach").Parse(strings.TrimSpace(prompt)))}
	if err := json.Unmarshal(tools, &c.all); err != nil {
		panic(err)
	}
	for _, tool := range c.all {
		name := tool.(object)["name"]
		if name == "plan" || name == "propose_memory" {
			c.live = append(c.live, tool)
		}
	}
	return c
}

// All user content travels as text input. Only the date and mode flags
// participate in rendering the fixed instructions.
func (c *coachProtocol) request(b []byte) (object, int) {
	var req struct {
		Date  string `json:"date"`
		Model string `json:"model"`
		Fast  bool   `json:"fast"`
		Live  bool   `json:"live"`
		Edit  bool   `json:"edit"`
		Input []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"input"`
	}
	if json.Unmarshal(b, &req) != nil || len(req.Input) < 2 || len(req.Input) > 11 {
		return nil, 400
	}
	if _, err := time.Parse(time.DateOnly, req.Date); err != nil {
		return nil, 400
	}
	input := make([]any, 0, len(req.Input))
	for _, msg := range req.Input {
		if msg.Role != "user" && msg.Role != "assistant" {
			return nil, 400
		}
		input = append(input, object{"role": msg.Role, "content": msg.Content})
	}
	last := req.Input[len(req.Input)-1]
	if last.Role != "user" || strings.TrimSpace(last.Content) == "" {
		return nil, 400
	}
	var instructions bytes.Buffer
	if err := c.instructions.Execute(&instructions, req); err != nil {
		return nil, 500
	}
	tools := c.all
	if req.Live {
		tools = c.live
	}
	// Existing v1 clients omit the model. Preserve their original behavior.
	if req.Model == "" {
		req.Model = "gpt-5.4-mini"
	}
	request := object{"model": req.Model, "input": input, "instructions": instructions.String(),
		"tools": tools, "parallel_tool_calls": false, "max_output_tokens": float64(2400)}
	if req.Fast {
		request["service_tier"] = "fast"
	}
	return request, 200
}

// Keep only the fields needed to render text, cards and proposals.
func writeCoachReply(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	data, err := compactCoachReply(raw)
	if err != nil {
		fail(w, 502)
		return
	}
	writePayload(w, r, data)
}

func compactCoachReply(raw json.RawMessage) ([]byte, error) {
	var items []struct {
		Type      string `json:"type"`
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
		Content   []struct {
			Text    string `json:"text,omitempty"`
			Refusal string `json:"refusal,omitempty"`
		} `json:"content,omitempty"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	output := items[:0]
	for _, item := range items {
		if item.Type == "message" || item.Type == "function_call" {
			output = append(output, item)
		}
	}
	return json.Marshal(object{"output": output})
}
