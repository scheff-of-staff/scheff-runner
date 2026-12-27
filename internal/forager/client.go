// Package forager is a thin client for the forager gather service
// (github.com/scheff-of-staff/scheff-forager). The types mirror forager's public
// contract (docs/contract.md, v0.2); only the fields the runner uses
// are declared, and unknown fields are ignored on decode.
package forager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Scope mirrors forager's Scope.
type Scope struct {
	MaxDocs        int `json:"max_docs,omitempty"`
	TimeWindowDays int `json:"time_window_days,omitempty"`
}

// Request mirrors forager's GatherRequest.
type Request struct {
	ID        string   `json:"id"`
	Directive string   `json:"directive"`
	Queries   []string `json:"queries,omitempty"`
	Seeds     []string `json:"seeds,omitempty"`
	Scope     Scope    `json:"scope"`
	Providers []string `json:"providers,omitempty"`
	// Tags and Session are the run's usage labels (forager contract 0.6):
	// forager forwards them on the model calls it makes for this request.
	Tags    []string `json:"tags,omitempty"`
	Session string   `json:"session,omitempty"`
}

// Doc mirrors forager's EvidenceDoc.
type Doc struct {
	ID     string `json:"id"`
	Source struct {
		Provider string `json:"provider"`
		URL      string `json:"url"`
		Via      string `json:"via"`
	} `json:"source"`
	Title       string   `json:"title"`
	MIME        string   `json:"mime"`
	Text        string   `json:"text"`
	Summary     string   `json:"summary"`
	People      []string `json:"people"`
	PublishedAt string   `json:"published_at"`
	Weight      float64  `json:"weight"`
	Validity    float64  `json:"validity"`
}

// Error mirrors forager's GatherError.
type Error struct {
	URL     string `json:"url"`
	Stage   string `json:"stage"`
	Message string `json:"message"`
}

// Result mirrors forager's GatherResult.
type Result struct {
	ID     string  `json:"id"`
	Docs   []Doc   `json:"docs"`
	Errors []Error `json:"errors"`
	Stats  struct {
		Discovered int   `json:"discovered"`
		Fetched    int   `json:"fetched"`
		Processed  int   `json:"processed"`
		ElapsedMS  int64 `json:"elapsed_ms"`
	} `json:"stats"`
}

// Gatherer is what the researcher depends on (faked in tests).
type Gatherer interface {
	Gather(ctx context.Context, req Request) (*Result, error)
}

// Client calls forager synchronously.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// New returns a client; forager runs can take minutes on a large
// candidate set, so the timeout matches forager's own 5m ceiling plus
// slack.
func New(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 6 * time.Minute}}
}

// Gather implements Gatherer.
func (c *Client) Gather(ctx context.Context, req Request) (*Result, error) {
	body, _ := json.Marshal(req)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/gather", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if c.Token != "" {
		hreq.Header.Set("X-Forager-Token", c.Token)
	}
	resp, err := c.HTTP.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("forager: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, fmt.Errorf("forager: read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		s := string(raw)
		if len(s) > 300 {
			s = s[:300]
		}
		return nil, fmt.Errorf("forager: HTTP %d: %s", resp.StatusCode, s)
	}
	var out Result
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("forager: decode: %w", err)
	}
	return &out, nil
}
