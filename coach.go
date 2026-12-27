package main

import (
	"bytes"
	_ "embed"
	"encoding/json"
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

var coachInstructions = template.Must(template.New("coach").Parse(strings.TrimSpace(coachPrompt)))

// These server-owned schemas are read-only. Build the two lists once, with
// separate backing arrays so live sessions cannot change the full list.
var allTools, liveTools = loadCoachTools()

func loadCoachTools() (all, live []any) {
	if err := json.Unmarshal(coachTools, &all); err != nil {
		panic(err)
	}
	for _, tool := range all {
		name := tool.(object)["name"]
		if name == "plan" || name == "propose_memory" {
			live = append(live, tool)
		}
	}
	return all, live
}

// All user content travels as text input. Only the date and mode flags
// participate in rendering the fixed instructions.
func coachRequest(b []byte) (object, int) {
	var req struct {
		Date  string `json:"date"`
		Model string `json:"model"`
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
	if err := coachInstructions.Execute(&instructions, req); err != nil {
		return nil, 500
	}
	tools := allTools
	if req.Live {
		tools = liveTools
	}
	// Existing v1 clients omit the model. Preserve their original behavior.
	if req.Model == "" {
		req.Model = "gpt-5.4-mini"
	}
	return object{"model": req.Model, "input": input, "instructions": instructions.String(),
		"tools": tools, "parallel_tool_calls": false, "max_output_tokens": float64(2400)}, 200
}

// Keep only the fields needed to render text, cards and proposals.
func writeCoachReply(w http.ResponseWriter, r *http.Request, raw json.RawMessage) {
	var items []struct {
		Type      string `json:"type"`
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
		Content   []struct {
			Text    string `json:"text,omitempty"`
			Refusal string `json:"refusal,omitempty"`
		} `json:"content,omitempty"`
	}
	if json.Unmarshal(raw, &items) != nil {
		fail(w, 502)
		return
	}
	output := items[:0]
	for _, item := range items {
		if item.Type == "message" || item.Type == "function_call" {
			output = append(output, item)
		}
	}
	data, err := json.Marshal(object{"output": output})
	if err != nil {
		fail(w, 502)
		return
	}
	writePayload(w, r, data)
}
