package api

// POST /retry: run a stopped project again. Either token opens it (the
// dashboard offers it), the researcher decides, and the project is queued
// only once its file says requested.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/queue"
	"github.com/scheff-of-staff/scheff-runner/internal/research"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

type fakeRetrier struct {
	calls  []string // "<slug> <budget or ->"
	refuse error
}

func (f *fakeRetrier) Retry(slug string, budget *float64) error {
	b := "-"
	if budget != nil {
		b = strconv.FormatFloat(*budget, 'f', -1, 64)
	}
	f.calls = append(f.calls, slug+" "+b)
	return f.refuse
}

func retrySetup(tokens ...string) (*fakeRetrier, *[]string, http.Handler) {
	if tokens == nil {
		tokens = []string{"main-token", "answer-token"}
	}
	fr := &fakeRetrier{}
	var queued []string
	mux := http.NewServeMux()
	Retries{R: fr, Enqueue: func(s string) bool { queued = append(queued, s); return true }, Tokens: tokens}.Register(mux)
	return fr, &queued, mux
}

func TestRetryNeedsAToken(t *testing.T) {
	fr, queued, h := retrySetup()
	for _, tok := range []string{"", "wrong", "main-token ", "answer"} {
		if w := call(h, "POST", "/retry", tok, `{"slug":"metro"}`); w.Code != 401 {
			t.Fatalf("token %q: %d", tok, w.Code)
		}
	}
	if len(fr.calls) != 0 || len(*queued) != 0 {
		t.Fatalf("a request without a token got through: %v %v", fr.calls, *queued)
	}
	for _, tok := range []string{"main-token", "answer-token"} {
		if w := call(h, "POST", "/retry", tok, `{"slug":"metro"}`); w.Code != 200 {
			t.Fatalf("token %q: %d %s", tok, w.Code, w.Body)
		}
	}
}

// A runner started without tokens (local development) leaves them empty:
// an empty header must not match an empty token.
func TestRetryAnUnsetTokenOpensNothing(t *testing.T) {
	fr, _, h := retrySetup("", "")
	if w := call(h, "POST", "/retry", "", `{"slug":"metro"}`); w.Code != 401 || len(fr.calls) != 0 {
		t.Fatalf("an empty token opened the route: %d %v", w.Code, fr.calls)
	}
}

func TestRetryQueuesTheProject(t *testing.T) {
	fr, queued, h := retrySetup()
	w := call(h, "POST", "/retry", "answer-token", `{"slug":"metro"}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		Slug      string `json:"slug"`
		Requested bool   `json:"requested"`
		Queued    bool   `json:"queued"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Slug != "metro" || !out.Requested || !out.Queued {
		t.Fatalf("reply: %s", w.Body)
	}
	if strings.Join(fr.calls, "|") != "metro -" || strings.Join(*queued, "|") != "metro" {
		t.Fatalf("retried %v, queued %v", fr.calls, *queued)
	}
}

func TestRetryPassesTheBudgetOn(t *testing.T) {
	fr, _, h := retrySetup()
	if w := call(h, "POST", "/retry", "answer-token", `{"slug":"metro","budget_usd":12.5}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Join(fr.calls, "|") != "metro 12.5" {
		t.Fatalf("retried %v", fr.calls)
	}
}

func TestARefusedRetryIsA409WithTheReason(t *testing.T) {
	fr, queued, h := retrySetup()
	fr.refuse = errors.New("metro isn't stopped: it is researching")
	w := call(h, "POST", "/retry", "answer-token", `{"slug":"metro"}`)
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 409 || err != nil || out.Error != "metro isn't stopped: it is researching" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(*queued) != 0 {
		t.Fatalf("a refused project was queued: %v", *queued)
	}
}

func TestRetryBadBodies(t *testing.T) {
	fr, queued, h := retrySetup()
	for _, body := range []string{
		``, `not json`, `[]`, `{}`, `{"slug":""}`, `{"slug":"../x"}`, `{"slug":"Metro"}`,
		`{"slug":"metro","budget_usd":"lots"}`,
		`{"slug":"metro","budget":30}`,                      // a misspelt budget must not pass as "no budget"
		`{"slug":"metro"` + strings.Repeat(" ", 5000) + `}`, // well formed, and past the size limit
	} {
		w := call(h, "POST", "/retry", "answer-token", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), "budget_usd") {
			t.Fatalf("body %.40q: %d %s", body, w.Code, w.Body)
		}
	}
	if len(fr.calls) != 0 || len(*queued) != 0 {
		t.Fatalf("a bad body got through: %v %v", fr.calls, *queued)
	}
}

func TestRetryIsAPost(t *testing.T) {
	fr, _, h := retrySetup()
	if w := call(h, "GET", "/retry", "answer-token", ""); w.Code != 405 || len(fr.calls) != 0 {
		t.Fatalf("GET /retry: %d %v", w.Code, fr.calls)
	}
}

type runFunc func(ctx context.Context, slug string) error

func (f runFunc) Run(ctx context.Context, slug string) error { return f(ctx, slug) }

// The real researcher and the real queue behind the route: the worker
// runs only a project whose file says requested, so the file must say so
// before the project is queued.
func TestRetryTheWorkerRunsTheProjectAgain(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "04_Projects")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "metro.md")
	project := "---\ntype: project\nkind: research\nstatus: paused\nresearch_status: failed\nbudget_usd: 5\nspend_usd: 0.1570\n---\n\n# Metro\n\n## Log\n\n- intake\n"
	if err := os.WriteFile(file, []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	v := vaultfs.New(root)
	ran := make(chan string, 1)
	q := queue.New(v, runFunc(func(_ context.Context, slug string) error { ran <- slug; return nil }), time.Hour, time.Minute, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	mux := http.NewServeMux()
	Retries{R: &research.Researcher{Vault: v}, Enqueue: q.Enqueue, Tokens: []string{"main-token", "answer-token"}}.Register(mux)

	if w := call(mux, "POST", "/retry", "answer-token", `{"slug":"metro","budget_usd":0.1}`); w.Code != 409 || !strings.Contains(w.Body.String(), "$0.16") {
		t.Fatalf("a budget under the spend: %d %s", w.Code, w.Body)
	}
	select {
	case slug := <-ran:
		t.Fatalf("a refused project ran: %s", slug)
	case <-time.After(50 * time.Millisecond):
	}

	if w := call(mux, "POST", "/retry", "answer-token", `{"slug":"metro"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	select {
	case slug := <-ran:
		if slug != "metro" {
			t.Fatalf("ran %q", slug)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the worker never ran the project")
	}
	b, _ := os.ReadFile(file)
	if !strings.Contains(string(b), "research_status: requested\n") || !strings.Contains(string(b), "asked to run again (was failed)") {
		t.Fatalf("project file:\n%s", b)
	}
}
