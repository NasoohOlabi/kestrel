package main

import (
	_ "embed"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"time"
)

const saddlebagPath = "/v1/saddlebag/responses"

// Generated from Saddlebag's local fallback. Keep this version immutable so
// old phones can reconstruct exactly the same request after a server update.
//
//go:embed assets/saddlebag-v1.json
var saddlebagAsset []byte

type saddlebagProtocol struct {
	Vocabulary string            `json:"vocabulary"`
	Profiles   map[string]object `json:"profiles"`
}

var saddlebag = func() saddlebagProtocol {
	var p saddlebagProtocol
	if err := json.Unmarshal(saddlebagAsset, &p); err != nil {
		panic(err)
	}
	return p
}()

// Expand only the fixed profiles. No input text becomes an instruction,
// a tool definition, a model choice or a request for a higher service tier.
func saddlebagRequest(data []byte) (request object, remember bool) {
	var fields object
	if json.Unmarshal(data, &fields) != nil {
		return nil, false
	}
	profile, _ := fields["profile"].(string)
	model, _ := fields["model"].(string)
	input, _ := fields["input"].([]any)
	template := saddlebag.Profiles[profile]
	if template == nil || len(input) == 0 {
		return nil, false
	}
	m := maps.Clone(template)
	m["model"], m["input"] = model, input
	if profile == "chat" || profile == "explain" {
		date, _ := fields["date"].(string)
		effort, _ := fields["effort"].(string)
		if _, err := time.Parse(time.DateOnly, date); err != nil || len(input) > 49 ||
			(effort != "low" && effort != "medium" && effort != "high") {
			return nil, false
		}
		if fast, ok := fields["fast"]; ok {
			if fast != true {
				return nil, false
			}
			m["service_tier"] = "fast"
			delete(fields, "fast")
		}
		if len(fields) != 5 {
			return nil, false
		}
		m["reasoning"] = object{"effort": effort}
		m["instructions"] = strings.Replace(template["instructions"].(string), "{date}", date, 1)
		return m, plainChat(input)
	}
	// Scratch text always uses Mini. Images keep the selected OCR model,
	// high detail and medium effort. Neither path can opt in to Fast mode.
	if len(fields) != 3 || len(input) != 1 {
		return nil, false
	}
	image := profile == "photo" || profile == "receipt"
	item, _ := input[0].(object)
	parts, _ := item["content"].([]any)
	if len(item) != 2 || item["role"] != "user" || len(parts) == 0 || image != (len(parts) > 1) ||
		(image && model != "gpt-6-luna" && model != "gpt-6.1-terra") || (!image && model != "gpt-5.4-mini") {
		return nil, false
	}
	for i, part := range parts {
		p, _ := part.(object)
		if i == 0 {
			if _, ok := p["text"].(string); !ok || p["type"] != "input_text" {
				return nil, false
			}
		} else if p["type"] != "input_image" || p["detail"] != "high" {
			return nil, false
		}
	}
	return m, false
}

// Never retain a lookup result, developer event, draft list or receipt.
// Only ordinary user/assistant text can become the next compression base.
func plainChat(input []any) bool {
	for _, value := range input {
		item, _ := value.(object)
		text, ok := item["content"].(string)
		if !ok || len(item) != 2 || (item["role"] != "user" && item["role"] != "assistant") ||
			strings.Contains(text, "photoTranscript") {
			return false
		}
	}
	return true
}

const (
	saddlebagTTL      = 2 * time.Minute
	maxSaddlebagBases = 16
)

type saddlebagBase struct {
	key        string
	dictionary []byte
	expires    time.Time
}

func (g *gateway) saddlebagUpload(h http.Header, id, client string) ([]byte, int) {
	if client != "saddlebag" {
		return nil, 403
	}
	key := h.Get("Saddlebag-Base")
	deflate := strings.EqualFold(strings.TrimSpace(h.Get("Content-Encoding")), "deflate")
	if key != "" && (len(key) != 16 || !deflate) {
		return nil, 400
	}
	if !deflate {
		return nil, 200
	}
	dictionary := g.saddlebagDictionary(id, key)
	if dictionary == nil {
		return nil, 409
	}
	return dictionary, 200
}

func (g *gateway) saddlebagDictionary(id, key string) []byte {
	if key == "" {
		return []byte(saddlebag.Vocabulary)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	base := g.bases[id]
	if base.key == key && time.Now().Before(base.expires) {
		return base.dictionary
	}
	return nil
}

// One bounded dictionary per authenticated installation. No response cache.
// The timer only captures IDs, never the body.
func (g *gateway) rememberChat(id, key string, body []byte) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state.Sessions[id].Client != "saddlebag" {
		return false
	}
	if g.bases == nil {
		g.bases = make(map[string]saddlebagBase)
	}
	if _, exists := g.bases[id]; !exists && len(g.bases) >= maxSaddlebagBases {
		return false
	}
	const window = 32768
	tail := body[max(0, len(body)-window):]
	v := saddlebag.Vocabulary
	dict := make([]byte, 0, min(window, len(v)+len(tail)))
	dict = append(dict, v[max(0, len(v)+len(tail)-window):]...)
	dict = append(dict, tail...)
	g.bases[id] = saddlebagBase{key, dict, time.Now().Add(saddlebagTTL)}
	time.AfterFunc(saddlebagTTL, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.bases[id].key == key {
			delete(g.bases, id)
		}
	})
	return true
}

// Preserve the validation fields, call IDs and argument strings verbatim.
// In particular, never turn a malformed or incomplete output into a draft.
func (g *gateway) writeSaddlebag(w http.ResponseWriter, r *http.Request, result minimalReply, id string, body []byte, remember bool) {
	var items []struct {
		Type      json.RawMessage `json:"type"`
		Name      json.RawMessage `json:"name,omitempty"`
		CallID    json.RawMessage `json:"call_id,omitempty"`
		Arguments json.RawMessage `json:"arguments,omitempty"`
		Content   *[]struct {
			Type    json.RawMessage `json:"type"`
			Text    json.RawMessage `json:"text,omitempty"`
			Refusal json.RawMessage `json:"refusal,omitempty"`
		} `json:"content,omitempty"`
	}
	if err := json.Unmarshal(result.Output, &items); err != nil {
		fail(w, 502)
		return
	}
	data, err := json.Marshal(object{"status": result.Status, "output": items})
	if err != nil {
		fail(w, 502)
		return
	}
	if remember {
		key := random()[:16]
		if g.rememberChat(id, key, body) {
			w.Header().Set("Saddlebag-Base", key)
		}
	}
	// Compact receipts and draft batches often fit in 256–512 bytes and
	// still compress well. Include the gzip header in the savings test.
	writeCompressed(w, r, data, 256, len("Content-Encoding: gzip\r\n"))
}
