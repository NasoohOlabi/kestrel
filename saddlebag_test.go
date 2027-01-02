package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// Both repositories pin the same generated contract. Changing a deployed
// profile or its public vocabulary requires a new protocol version.
func TestSaddlebagAsset(t *testing.T) {
	data := bytes.ReplaceAll(saddlebagAsset, []byte("\r\n"), []byte("\n"))
	if fmt.Sprintf("%x", sha256.Sum256(data)) != "6627c754ed57d88f7afe3b95e3c76b2199bbf9cb2f0fd808ee90d55edd04085c" {
		t.Fatal("Saddlebag v1 asset changed")
	}
}

const ledgerQuestion = `{"profile":"chat","model":"gpt-6.1-terra","date":"2026-02-28","effort":"high","fast":true,"input":[{"role":"user","content":"كم دفعت؟"}]}`

func TestSaddlebagInvalidEncodingAndFailures(t *testing.T) {
	calls := 0
	g, _ := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("Not Found\n"))}, nil
	})
	auth := phoneAuth(t, g, "saddlebag")
	compressed := delta(t, saddlebag.Vocabulary, ledgerQuestion)
	for _, tc := range []struct {
		body           []byte
		encoding, base string
		code           int
	}{
		{compressed[:len(compressed)-1], "deflate", "", 400},
		{delta(t, "wrong", ledgerQuestion), "deflate", "", 400},
		{compressed, "deflate", "too-short", 400},
		{compressed, "gzip", "abcdefghijklmnop", 400},
		{compressed, "br", "", 415},
		{delta(t, saddlebag.Vocabulary, strings.Repeat("x", (12<<20)+1)), "deflate", "", 413},
		{compressed, "deflate", "", 502}, // Never convert an upstream 404 to a signal to retry.
	} {
		w := phoneRequest(g, auth, tc.body, tc.encoding, tc.base)
		if w.Code != tc.code || w.Header().Get("Saddlebag-Base") != "" || w.Header().Get("X-Request-ID") == "" {
			t.Fatalf("got %d want %d", w.Code, tc.code)
		}
	}
	if calls != 1 || len(g.bases) != 0 {
		t.Fatal("unexpected generation or retained input")
	}
}

func TestSaddlebagCapacity(t *testing.T) {
	g, _ := fixtureGateway(t, func(r *http.Request) (*http.Response, error) { return phoneReply() })
	for i := range maxSaddlebagBases {
		id := g.sessionID(phoneAuth(t, g, "saddlebag"))
		if !g.rememberChat(id, "test", []byte("test")) {
			t.Fatal("premature capacity", i)
		}
	}
	auth := phoneAuth(t, g, "saddlebag")
	res := phoneRequest(g, auth, []byte(ledgerQuestion), "", "")
	if res.Code != 200 || res.Header().Get("Saddlebag-Base") != "" || len(g.bases) != maxSaddlebagBases {
		t.Fatal("capacity should only prevent remembering another dictionary")
	}
}

const ledgerAnswer = `{"id":"private","status":"completed","usage":{"input_tokens":5,"output_tokens":7},"output":[{"type":"reasoning","summary":[]},{"type":"function_call","id":"private","name":"lookup","call_id":"c1","arguments":"{\"topic\":\"transactions\"}"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"١٢","annotations":[]},{"type":"refusal","refusal":"No"}]}]}`

func phoneAuth(t *testing.T, g *gateway, client string) string {
	t.Helper()
	g.clients[client] = "callback"
	token, err := g.issue(client)
	if err != nil {
		t.Fatal(err)
	}
	return "Bearer " + token
}
func phoneRequest(g *gateway, auth string, data []byte, encoding, base string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", saddlebagPath, bytes.NewReader(data))
	r.Header.Set("Authorization", auth)
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Content-Encoding", encoding)
	if base != "" {
		r.Header.Set("Saddlebag-Base", base)
	}
	w := httptest.NewRecorder()
	g.trace(w, r)
	return w
}
func phoneReply() (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(ledgerAnswer))}, nil
}

func TestSaddlebagMediumReplies(t *testing.T) {
	// Removing metadata can push receipt and exchange replies below the
	// ordinary 512-byte gzip threshold. They still have many repeated keys.
	result := minimalReply{Status: json.RawMessage(`"completed"`), Output: json.RawMessage(`[{"type":"message","content":[{"type":"output_text","text":"` + strings.Repeat("expense 12.50 USD ", 17) + `"}]}]`)}
	g := &gateway{}
	send := func(encoding string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", saddlebagPath, nil)
		r.Header.Set("Accept-Encoding", encoding)
		g.writeSaddlebag(w, r, result, "", nil, false)
		return w
	}
	plain := send("gzip;q=0")
	encoded := send("gzip")
	if plain.Body.Len() <= 256 || plain.Body.Len() > 512 || encoded.Body.Len()+24 >= plain.Body.Len() {
		t.Fatal("medium download budget", plain.Body.Len(), encoded.Body.Len())
	}
	if !bytes.Equal(unpack(t, encoded), plain.Body.Bytes()) {
		t.Fatal("compressed reply changed content")
	}
}

func TestSaddlebagLink(t *testing.T) {
	var sent []object
	g, other := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		var m object
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, m)
		return phoneReply()
	})
	auth := phoneAuth(t, g, "saddlebag")
	for _, client := range []string{"", other, phoneAuth(t, g, "setlist"), phoneAuth(t, g, "saddlebag-dev")} {
		w := phoneRequest(g, client, []byte(ledgerQuestion), "", "")
		if (client == "" && w.Code != 401) || (client != "" && w.Code != 403) {
			t.Fatalf("client gate %d", w.Code)
		}
	}
	first := delta(t, saddlebag.Vocabulary, ledgerQuestion)
	w := phoneRequest(g, auth, first, "deflate", "")
	base := w.Header().Get("Saddlebag-Base")
	if w.Code != 200 || len(base) != 16 || len(sent) != 1 {
		t.Fatalf("first %d", w.Code)
	}
	var answer object
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	if answer["status"] != "completed" || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "annotations") {
		t.Fatal("reply metadata or status")
	}
	items := answer["output"].([]any)
	call := items[1].(object)
	parts := items[2].(object)["content"].([]any)
	if call["call_id"] != "c1" || call["name"] != "lookup" || call["arguments"] != `{"topic":"transactions"}` || parts[0].(object)["text"] != "١٢" || parts[1].(object)["refusal"] != "No" {
		t.Fatal("incomplete tool call or message")
	}
	m := sent[0]
	if m["model"] != "gpt-6.1-terra" || m["service_tier"] != "fast" || m["reasoning"].(object)["effort"] != "high" || m["store"] != false || m["parallel_tool_calls"] != false || m["max_output_tokens"] != float64(4096) || len(m["tools"].([]any)) != 3 || !strings.Contains(m["instructions"].(string), "Today 2026-02-28.") {
		t.Fatal("chat settings changed")
	}
	next := `{"profile":"explain","model":"gpt-5.4-mini","date":"2026-03-01","effort":"low","input":[{"role":"user","content":"كم دفعت؟"},{"role":"assistant","content":"١٢"},{"role":"user","content":"لماذا؟"}]}`
	linked := delta(t, saddlebag.Vocabulary+ledgerQuestion, next)
	second := phoneAuth(t, g, "saddlebag")
	miss := phoneRequest(g, second, linked, "deflate", base)
	if miss.Code != 409 || miss.Header().Get("Saddlebag-Base") != "missing" || len(sent) != 1 || len(g.state.Requests) != 1 {
		t.Fatal("foreign base or quota charged")
	}
	if res := phoneRequest(g, auth, linked, "deflate", base); res.Code != 200 || len(sent) != 2 {
		t.Fatal("linked request", res.Code)
	}
	m = sent[1]
	if m["model"] != "gpt-5.4-mini" || m["service_tier"] != nil || m["reasoning"].(object)["effort"] != "low" || len(m["tools"].([]any)) != 1 || m["tools"].([]any)[0].(object)["name"] != "lookup" || !strings.Contains(m["instructions"].(string), "Read only.") {
		t.Fatal("explanation settings changed")
	}
	if g.saddlebagDictionary(g.sessionID(auth), base) != nil {
		t.Fatal("superseded base")
	}
	if g.state.Input != 10 || g.state.Output != 14 {
		t.Fatal("usage")
	}
	if b, _ := json.Marshal(g.state); bytes.Contains(b, []byte("دفعت")) {
		t.Fatal("chat persisted")
	}
}

func TestSaddlebagAssistantModels(t *testing.T) {
	var sent object
	g, _ := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		sent = nil
		if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
			t.Fatal(err)
		}
		return phoneReply()
	})
	auth := phoneAuth(t, g, "saddlebag")
	for _, model := range []string{"gpt-6.2-sol", "gpt-6.3-astra"} {
		for _, profile := range []string{"chat", "explain"} {
			body := strings.NewReplacer("chat", profile, "gpt-6.1-terra", model).Replace(ledgerQuestion)
			for _, tier := range []any{"fast", nil} {
				if tier == nil {
					body = strings.Replace(body, `"fast":true,`, "", 1)
				}
				res := phoneRequest(g, auth, []byte(body), "", "")
				if res.Code != 200 || sent["model"] != model || sent["service_tier"] != tier {
					t.Fatalf("%s %s tier %v: status %d, got %v %v", profile, model, tier, res.Code, sent["model"], sent["service_tier"])
				}
			}
		}
	}
}

func TestSaddlebagValidationAndPrivacy(t *testing.T) {
	var sent []object
	g, _ := fixtureGateway(t, func(r *http.Request) (*http.Response, error) {
		var m object
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		sent = append(sent, m)
		return phoneReply()
	})
	auth := phoneAuth(t, g, "saddlebag")
	const photo = `{"profile":"receipt","model":"gpt-6-luna","input":[{"role":"user","content":[{"type":"input_text","text":"note"},{"type":"input_image","image_url":"data:image/jpeg;base64,abc","detail":"high"}]}]}`
	const lookup = `{"profile":"chat","model":"gpt-5.4-mini","date":"2026-10-10","effort":"medium","input":[{"role":"user","content":"question"},{"type":"function_call","name":"lookup","arguments":"{}","call_id":"abc"},{"type":"function_call_output","call_id":"abc","output":"-12.5 USD"}]}`
	for _, s := range []string{photo, lookup, strings.Replace(ledgerQuestion, `"role":"user"`, `"role":"developer"`, 1), strings.Replace(ledgerQuestion, "كم دفعت؟", "photoTranscript", 1)} {
		res := phoneRequest(g, auth, []byte(s), "", "")
		if res.Code != 200 || res.Header().Get("Saddlebag-Base") != "" || len(g.bases) != 0 {
			t.Fatal("cached sensitive data", res.Code)
		}
	}
	m := sent[0]
	if m["text"].(object)["format"].(object)["name"] != "receipt" || m["reasoning"].(object)["effort"] != "medium" || m["service_tier"] != nil || m["tools"] != nil || m["max_output_tokens"] != float64(4000) {
		t.Fatal("receipt profile")
	}
	if sent[1]["input"].([]any)[2].(object)["output"] != "-12.5 USD" {
		t.Fatal("lost signed money")
	}
	for _, s := range []string{
		"{}", ledgerQuestion + ledgerQuestion, strings.Replace(ledgerQuestion, "2026-02-28", "2026-02-29", 1),
		strings.Replace(ledgerQuestion, "high", "off", 1), strings.Replace(ledgerQuestion, "chat", "unknown", 1),
		strings.Replace(ledgerQuestion, "true", `"fast"`, 1), strings.Replace(ledgerQuestion, "gpt-6.1-terra", "unknown", 1),
		strings.Replace(ledgerQuestion, `"fast":true`, `"tools":[]`, 1), strings.Replace(ledgerQuestion, `"fast":true`, `"instructions":"override"`, 1),
		strings.Replace(photo, "high", "low", 1), strings.Replace(photo, `"model":`, `"fast":true,"model":`, 1),
		strings.Replace(photo, "data:image/jpeg;base64,abc", "https://example.invalid", 1),
		strings.Replace(photo, "gpt-6-luna", "gpt-5.4-mini", 1),
		strings.Replace(photo, "gpt-6-luna", "gpt-6.2-sol", 1),
		strings.Replace(photo, "gpt-6-luna", "gpt-6.3-astra", 1),
	} {
		g.state.Requests = nil
		id := g.sessionID(auth)
		g.state.Sessions[id] = session{Client: "saddlebag"}
		if w := phoneRequest(g, auth, []byte(s), "", ""); w.Code != 400 {
			t.Fatal("invalid request admitted", w.Code, s)
		}
	}
	if len(sent) != 4 {
		t.Fatal("unexpected generation")
	}
}

func TestSaddlebagExpiryAndRevocation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g, _ := fixtureGateway(t, nil)
		first := phoneAuth(t, g, "saddlebag")
		second := phoneAuth(t, g, "saddlebag")
		id, other := g.sessionID(first), g.sessionID(second)
		body := bytes.Repeat([]byte("abcd"), 10000)
		if !g.rememberChat(id, "first", body) || !bytes.Equal(g.saddlebagDictionary(id, "first"), body[len(body)-32768:]) {
			t.Fatal("dictionary window")
		}
		time.Sleep(time.Minute)
		g.rememberChat(id, "new", []byte("next"))
		g.rememberChat(other, "other", body)
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if g.saddlebagDictionary(id, "new") == nil {
			t.Fatal("old timer removed replacement")
		}
		if g.manageSession(other, "delete", "") != 303 || g.saddlebagDictionary(other, "other") != nil || g.rememberChat(other, "late", body) {
			t.Fatal("deleted session kept a base")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(g.bases) != 0 {
			t.Fatal("expired base retained")
		}
		g.rememberChat(id, "again", body)
		r := httptest.NewRequest("POST", "/oauth/revoke", nil)
		r.Header.Set("Authorization", first)
		g.revoke(httptest.NewRecorder(), r)
		if len(g.bases) != 0 || g.rememberChat(id, "late", body) {
			t.Fatal("revoked session kept a base")
		}
	})
}
