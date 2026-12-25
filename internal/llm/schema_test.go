package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

var answer = Schema{Name: "answer", Schema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"integer"}},"required":["a"],"additionalProperties":false}`)}

// The reply is held to a schema. Through LiteLLM, json_schema becomes
// Anthropic's structured output (or a forced tool call on a model
// without it) and OpenAI's strict mode. Plain json_object mode does
// nothing for Claude models, which let a stray quote in a long report
// reach the parser and fail the run.
func TestJSON_HoldsTheReplyToItsSchema(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"a\":1}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	rep, err := New(srv.URL, "").JSON(context.Background(), "claude-best", "s", "u", 100, answer)
	if err != nil || rep.Content != `{"a":1}` {
		t.Fatalf("reply = %+v, err = %v", rep, err)
	}
	rf, _ := got["response_format"].(map[string]any)
	js, _ := rf["json_schema"].(map[string]any)
	if rf["type"] != "json_schema" || js["name"] != "answer" || js["strict"] != true {
		t.Fatalf("response_format = %v", rf)
	}
	schema, _ := js["schema"].(map[string]any)
	if schema["type"] != "object" || schema["additionalProperties"] != false {
		t.Fatalf("schema = %v", schema)
	}
}

// The schema goes out as written: its properties keep their order,
// which is the order the model writes them in.
func TestJSON_KeepsTheSchemasOrder(t *testing.T) {
	var raw []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	ordered := Schema{Name: "ordered", Schema: json.RawMessage(`{"type":"object","properties":{"zeta":{"type":"string"},"alpha":{"type":"string"}},"required":["zeta","alpha"],"additionalProperties":false}`)}
	if _, err := New(srv.URL, "").JSON(context.Background(), "m", "s", "u", 10, ordered); err != nil {
		t.Fatal(err)
	}
	if z, a := strings.Index(string(raw), `"zeta"`), strings.Index(string(raw), `"alpha"`); z < 0 || a < 0 || z > a {
		t.Fatalf("property order lost:\n%s", raw)
	}
}

// A reply cut off at max_tokens can't be whole JSON: the error says so,
// and the reply keeps its cost, so the project's budget still counts it.
func TestJSON_ACutOffReplyIsAnErrorThatKeepsItsCost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("x-litellm-response-cost", "0.25")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"a\":"},"finish_reason":"length"}],"usage":{"prompt_tokens":10,"completion_tokens":100}}`))
	}))
	defer srv.Close()
	rep, err := New(srv.URL, "").JSON(context.Background(), "claude-best", "s", "u", 100, answer)
	if err == nil || !strings.Contains(err.Error(), "cut off at max_tokens (100)") {
		t.Fatalf("err = %v", err)
	}
	if rep.CostUSD != 0.25 || rep.OutputTokens != 100 {
		t.Fatalf("reply = %+v", rep)
	}
}

// A schema that can't be used is a bug in the caller, caught before the
// call spends anything.
func TestJSON_RefusesAnUnusableSchemaBeforeCalling(t *testing.T) {
	called := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer srv.Close()
	obj := json.RawMessage(`{"type":"object"}`)
	for _, s := range []Schema{
		{},
		{Name: "answer"},
		{Schema: obj},
		{Name: "has space", Schema: obj},
		{Name: strings.Repeat("n", 65), Schema: obj},
		{Name: "answer", Schema: json.RawMessage(`{"type":`)},
		{Name: "answer", Schema: json.RawMessage(`["not","an","object"]`)},
	} {
		if _, err := New(srv.URL, "").JSON(context.Background(), "m", "s", "u", 10, s); err == nil {
			t.Errorf("schema %q %s accepted", s.Name, s.Schema)
		}
	}
	if called {
		t.Fatal("an unusable schema reached the gateway")
	}
}
