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

// Usage labels ride the context into the one place the runner talks to a
// model, and leave as the gateway's headers: x-litellm-tags and
// x-litellm-session-id. Without labels, neither header is sent. The stage
// is the one tag that changes between calls of a run, so it has its own
// helper that replaces the stage rather than adding a second.

type seen struct {
	tags, session, body string
}

func labelServer(t *testing.T) (*LiteLLM, *[]seen) {
	t.Helper()
	var calls []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		calls = append(calls, seen{tags: r.Header.Get("x-litellm-tags"), session: r.Header.Get("x-litellm-session-id"), body: string(b)})
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-litellm-response-cost", "0.001")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"{\"ok\":true}"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}))
	t.Cleanup(srv.Close)
	c := New(srv.URL, "sk-test")
	c.HTTP = srv.Client()
	return c, &calls
}

var okSchema = Schema{Name: "ok", Schema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`)}

func TestJSON_SendsTheLabelsAsGatewayHeaders(t *testing.T) {
	c, calls := labelServer(t)
	ctx := WithLabels(context.Background(), Labels{Tags: []string{"service:runner", "kind:research", "project:metro"}, Session: "research/metro/20261115T140000Z"})
	ctx = WithStage(ctx, "plan")
	if _, err := c.JSON(ctx, "research-utility", "sys", "user", 100, okSchema); err != nil {
		t.Fatal(err)
	}
	got := (*calls)[0]
	if got.tags != "service:runner,kind:research,project:metro,stage:plan" {
		t.Errorf("x-litellm-tags = %q", got.tags)
	}
	if got.session != "research/metro/20261115T140000Z" {
		t.Errorf("x-litellm-session-id = %q", got.session)
	}
	// Headers, not body: a body field would reach the model.
	if strings.Contains(got.body, "metro") || strings.Contains(got.body, "stage:") {
		t.Errorf("labels leaked into the request body: %s", got.body)
	}
}

func TestJSON_SendsNoLabelHeadersWithoutLabels(t *testing.T) {
	c, calls := labelServer(t)
	if _, err := c.JSON(context.Background(), "research-utility", "sys", "user", 100, okSchema); err != nil {
		t.Fatal(err)
	}
	if got := (*calls)[0]; got.tags != "" || got.session != "" {
		t.Errorf("headers without labels: tags=%q session=%q", got.tags, got.session)
	}
}

func TestWithStage_ReplacesTheStageTag(t *testing.T) {
	base := WithLabels(context.Background(), Labels{Tags: []string{"service:runner", "kind:research", "project:metro"}, Session: "research/metro/1"})
	plan := LabelsFrom(WithStage(base, "plan"))
	if got := strings.Join(plan.Tags, ","); got != "service:runner,kind:research,project:metro,stage:plan" {
		t.Errorf("after plan: %q", got)
	}
	validate := LabelsFrom(WithStage(WithStage(base, "plan"), "validate"))
	if got := strings.Join(validate.Tags, ","); got != "service:runner,kind:research,project:metro,stage:validate" {
		t.Errorf("after plan then validate: %q (one stage tag, the latest)", got)
	}
	if validate.Session != "research/metro/1" {
		t.Errorf("session lost: %q", validate.Session)
	}
	// The base context is untouched: a later stage does not see an earlier one.
	if got := strings.Join(LabelsFrom(base).Tags, ","); got != "service:runner,kind:research,project:metro" {
		t.Errorf("base changed: %q", got)
	}
	// A stage on a bare context is just the stage.
	if got := strings.Join(LabelsFrom(WithStage(context.Background(), "report")).Tags, ","); got != "stage:report" {
		t.Errorf("bare stage: %q", got)
	}
}
