package forager

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The gather request carries the run's usage labels to forager (its
// contract 0.6), so forager's own model calls are charged to the same
// project and run. Without labels the fields are absent, as before.

func foragerServer(t *testing.T) (*Client, *[]map[string]any, *[]string) {
	t.Helper()
	var bodies []map[string]any
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		tokens = append(tokens, r.Header.Get("X-Forager-Token"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"metro-1","docs":[],"errors":[]}`)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "forager-secret")
	c.HTTP = srv.Client()
	return c, &bodies, &tokens
}

func TestGather_SendsTheUsageLabels(t *testing.T) {
	c, bodies, tokens := foragerServer(t)
	_, err := c.Gather(context.Background(), Request{ID: "metro-1", Directive: "what", Queries: []string{"q"},
		Tags: []string{"service:runner", "kind:research", "project:metro"}, Session: "research/metro/20261115T140000Z"})
	if err != nil {
		t.Fatal(err)
	}
	body := (*bodies)[0]
	raw, _ := body["tags"].([]any)
	tags := make([]string, 0, len(raw))
	for _, v := range raw {
		tags = append(tags, v.(string))
	}
	if strings.Join(tags, ",") != "service:runner,kind:research,project:metro" {
		t.Errorf("tags = %v", body["tags"])
	}
	if body["session"] != "research/metro/20261115T140000Z" || body["id"] != "metro-1" || body["directive"] != "what" {
		t.Errorf("body = %v", body)
	}
	if (*tokens)[0] != "forager-secret" {
		t.Errorf("token = %q", (*tokens)[0])
	}
}

func TestGather_OmitsTheLabelsWhenThereAreNone(t *testing.T) {
	c, bodies, _ := foragerServer(t)
	if _, err := c.Gather(context.Background(), Request{ID: "metro-1", Directive: "what", Queries: []string{"q"}}); err != nil {
		t.Fatal(err)
	}
	body := (*bodies)[0]
	for _, k := range []string{"tags", "session"} {
		if _, has := body[k]; has {
			t.Errorf("%q sent without labels: %v", k, body[k])
		}
	}
}
