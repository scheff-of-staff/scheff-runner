package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestJSON_ParsesContentCostAndUsage(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" || r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(401)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Header().Set("x-litellm-response-cost", "0.0123")
		_, _ = w.Write([]byte("{\"choices\":[{\"message\":{\"content\":\"```json\\n{\\\"a\\\":1}\\n```\"}}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}"))
	}))
	defer srv.Close()
	r, err := New(srv.URL+"/", "k").JSON(context.Background(), "claude-best", "sys", "usr", 100, answer)
	if err != nil {
		t.Fatal(err)
	}
	if r.Content != `{"a":1}` || r.CostUSD != 0.0123 || r.InputTokens != 10 || r.OutputTokens != 5 {
		t.Fatalf("reply = %+v", r)
	}
	if got["model"] != "claude-best" || got["temperature"].(float64) != 0 {
		t.Fatalf("request = %+v", got)
	}
}

func TestJSON_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_, _ = w.Write([]byte(`{"error":"Invalid model name"}`))
	}))
	defer srv.Close()
	_, err := New(srv.URL, "").JSON(context.Background(), "x", "s", "u", 10, answer)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") || !strings.Contains(err.Error(), "Invalid model") {
		t.Fatalf("err = %v", err)
	}
}
