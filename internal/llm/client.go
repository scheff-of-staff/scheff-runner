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

// Client is what roles depend on (faked in tests).
type Client interface {
	// JSON asks model for a single JSON object (temperature 0).
	JSON(ctx context.Context, model, system, user string, maxTokens int) (Reply, error)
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
func (c *LiteLLM) JSON(ctx context.Context, model, system, user string, maxTokens int) (Reply, error) {
	body, _ := json.Marshal(map[string]any{
		"model":           model,
		"messages":        []msg{{"system", system}, {"user", user}},
		"temperature":     0,
		"max_tokens":      maxTokens,
		"response_format": map[string]string{"type": "json_object"},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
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
	return out, nil
}

// StripFence removes a ```json fence some models add despite
// json_object mode.
func StripFence(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	return strings.TrimSpace(s)
}
