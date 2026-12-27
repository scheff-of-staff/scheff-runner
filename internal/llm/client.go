// Package llm is the runner's chat client: OpenAI-compatible
// chat-completions against a LiteLLM proxy, by model ALIAS, returning
// the content plus the USD cost LiteLLM reports for the call so the
// runner can enforce each project's budget.
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Reply is one completion.
type Reply struct {
	Content      string
	CostUSD      float64 // from LiteLLM's x-litellm-response-cost header; 0 if absent
	InputTokens  int
	OutputTokens int
}

// Schema is the JSON Schema a reply must match. It goes out as
// response_format json_schema: LiteLLM turns that into Anthropic's
// structured output (a forced tool call on a model without it) and
// hands it to OpenAI as strict mode, so the reply always parses. Plain
// json_object mode does nothing for Claude models: a stray quote in a
// long reply broke the JSON. Schema is sent as written, so properties
// keep their order, which is the order the model writes them in.
type Schema struct {
	Name   string          // letters, digits, _ and -, at most 64 (OpenAI's rule)
	Schema json.RawMessage // a JSON object
}

var schemaName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// check rejects a schema the gateway couldn't use, before any spend.
func (s Schema) check() error {
	if !schemaName.MatchString(s.Name) {
		return fmt.Errorf("llm: schema name %q: want 1 to 64 letters, digits, _ or -", s.Name)
	}
	var obj map[string]any
	if err := json.Unmarshal(s.Schema, &obj); err != nil || obj == nil {
		return fmt.Errorf("llm: schema %s is not a JSON object", s.Name)
	}
	return nil
}

// Client is what roles depend on (faked in tests).
type Client interface {
	// JSON asks model for a single JSON object that matches schema
	// (temperature 0). A reply cut off at maxTokens is an error that
	// still returns the reply, so its cost can be counted.
	JSON(ctx context.Context, model, system, user string, maxTokens int, schema Schema) (Reply, error)
}

// LiteLLM is the production client.
type LiteLLM struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// New returns a LiteLLM client. Research synthesis on a large context
// can take minutes, hence the generous timeout.
func New(baseURL, apiKey string) *LiteLLM {
	return &LiteLLM{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{Timeout: 5 * time.Minute},
	}
}

type msg struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// JSON implements Client.
func (c *LiteLLM) JSON(ctx context.Context, model, system, user string, maxTokens int, schema Schema) (Reply, error) {
	if err := schema.check(); err != nil {
		return Reply{}, err
	}
	body, err := json.Marshal(map[string]any{
		"model":       model,
		"messages":    []msg{{"system", system}, {"user", user}},
		"temperature": 0,
		"max_tokens":  maxTokens,
		"response_format": map[string]any{
			"type": "json_schema",
			"json_schema": map[string]any{
				"name":   schema.Name,
				"strict": true,
				"schema": schema.Schema,
			},
		},
	})
	if err != nil {
		return Reply{}, fmt.Errorf("llm: encode: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	// Usage labels, as headers: the gateway records them with the call.
	if l := LabelsFrom(ctx); len(l.Tags) > 0 {
		req.Header.Set("x-litellm-tags", strings.Join(l.Tags, ","))
	}
	if l := LabelsFrom(ctx); l.Session != "" {
		req.Header.Set("x-litellm-session-id", l.Session)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return Reply{}, fmt.Errorf("llm: post: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return Reply{}, fmt.Errorf("llm: read: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s := string(raw)
		if len(s) > 300 {
			s = s[:300]
		}
		return Reply{}, fmt.Errorf("llm: HTTP %d: %s", resp.StatusCode, s)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return Reply{}, fmt.Errorf("llm: decode: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return Reply{}, errors.New("llm: empty choices")
	}
	out := Reply{
		Content:      StripFence(parsed.Choices[0].Message.Content),
		InputTokens:  parsed.Usage.PromptTokens,
		OutputTokens: parsed.Usage.CompletionTokens,
	}
	if v := resp.Header.Get("x-litellm-response-cost"); v != "" {
		out.CostUSD, _ = strconv.ParseFloat(v, 64)
	}
	if parsed.Choices[0].FinishReason == "length" {
		return out, fmt.Errorf("llm: reply cut off at max_tokens (%d)", maxTokens)
	}
	return out, nil
}

// StripFence removes a ```json fence a model may put around its JSON.
func StripFence(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}
