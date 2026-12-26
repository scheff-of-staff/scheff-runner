package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// A run that a restart cut off leaves its project in a state only a
// live run holds. Nothing would ever move it on, and Run again takes
// only stopped projects, so the queue closes those runs when it starts.

const strandedProject = `---
type: project
kind: %s
status: active
research_status: %s
level: deep
budget_usd: 20
spend_usd: 0.1570
notified_status: failed
---

# A title to keep out of the log

## Request

Something to look into.

## Log

- intake
`

// nineAM is the queue's clock in these tests: a local time, so the Log
// line shows whether it was turned into UTC.
func nineAM() time.Time {
	return time.Date(2026, 12, 25, 9, 0, 0, 0, time.FixedZone("local", -5*3600))
}

// vaultOf writes one project per slug, in the state given. A slug that
// starts with "coding-" is another kind of project.
func vaultOf(t *testing.T, states map[string]string) (*vaultfs.Vault, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, vaultfs.ProjectsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for slug, state := range states {
		kind := "research"
		if strings.HasPrefix(slug, "coding-") {
			kind = "coding"
		}
		if err := os.WriteFile(filepath.Join(dir, slug+".md"), []byte(fmt.Sprintf(strandedProject, kind, state)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return vaultfs.New(root), root
}

func projectText(t *testing.T, root, slug string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, vaultfs.ProjectsDir, slug+".md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// logged returns the records a queue wrote with one message.
func logged(buf *bytes.Buffer, msg string) []map[string]any {
	var out []map[string]any
	for _, line := range bytes.Split(buf.Bytes(), []byte("\n")) {
		var rec map[string]any
		if json.Unmarshal(line, &rec) == nil && rec["msg"] == msg {
			out = append(out, rec)
		}
	}
	return out
}

var everyState = map[string]string{
	"was-researching": vaultfs.StatusResearching,
	"was-validating":  vaultfs.StatusValidating,
	"was-revising":    vaultfs.StatusRevising,
	"was-reporting":   vaultfs.StatusReporting,
	"is-requested":    vaultfs.StatusRequested,
	"is-awaiting":     vaultfs.StatusAwaiting,
	"is-parked":       vaultfs.StatusParkedBudget,
	"is-done":         vaultfs.StatusDone,
	"is-failed":       vaultfs.StatusFailed,
	"coding-working":  vaultfs.StatusResearching,
}

func TestRecover_ClosesWhatARestartStranded(t *testing.T) {
	v, root := vaultOf(t, everyState)
	before := map[string]string{}
	for slug := range everyState {
		before[slug] = projectText(t, root, slug)
	}
	var buf bytes.Buffer
	q := New(v, nil, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&buf, nil)))
	q.Now = nineAM

	closed := q.Recover()
	if got := strings.Join(closed, ","); got != "was-researching,was-validating,was-revising,was-reporting" {
		t.Fatalf("closed = %s", got)
	}
	for slug, state := range everyState {
		got := projectText(t, root, slug)
		if !strings.HasPrefix(slug, "was-") {
			if got != before[slug] {
				t.Errorf("%s (%s) was touched:\n%s", slug, state, got)
			}
			continue
		}
		// Failed and paused, the reason in the Log, every other line as it was.
		want := strings.NewReplacer(
			"\nstatus: active", "\nstatus: paused",
			"\nresearch_status: "+state, "\nresearch_status: failed",
		).Replace(before[slug]) +
			"- **2026-12-25T14:00:00Z** — runner: interrupted while " + state + ": the runner restarted before this run finished. Run it again.\n"
		if got != want {
			t.Errorf("%s:\n%s\nwant:\n%s", slug, got, want)
		}
	}

	// The runner's log names each project and the state it was left in,
	// and nothing from the project's text.
	recs := logged(&buf, "runner.recovered")
	if len(recs) != 4 {
		t.Fatalf("runner.recovered lines = %d, want 4:\n%s", len(recs), buf.String())
	}
	for _, rec := range recs {
		slug, _ := rec["slug"].(string)
		if rec["was"] != everyState[slug] || !strings.HasPrefix(slug, "was-") {
			t.Errorf("log line %v", rec)
		}
	}
	for _, private := range []string{"A title", "Something to look into"} {
		if strings.Contains(buf.String(), private) {
			t.Errorf("the log carries the project's text (%q):\n%s", private, buf.String())
		}
	}

	// A second start finds nothing to do.
	after := map[string]string{}
	for slug := range everyState {
		after[slug] = projectText(t, root, slug)
	}
	if again := q.Recover(); len(again) != 0 {
		t.Errorf("second Recover closed %v", again)
	}
	for slug := range everyState {
		if projectText(t, root, slug) != after[slug] {
			t.Errorf("second Recover changed %s", slug)
		}
	}
}

// peekRunner finishes any project and says which state "stuck" was in
// at that moment.
type peekRunner struct {
	v   *vaultfs.Vault
	saw chan string
}

func (p peekRunner) Run(_ context.Context, slug string) error {
	state := "unreadable"
	if stuck, err := p.v.Load("stuck"); err == nil {
		state = stuck.FM["research_status"]
	}
	_ = p.v.SetFields(slug, map[string]string{"research_status": vaultfs.StatusDone}, "")
	p.saw <- slug + " ran while stuck was " + state
	return nil
}

func TestRun_ClosesStrandedRunsBeforeItStartsOne(t *testing.T) {
	v, root := vaultOf(t, map[string]string{"stuck": vaultfs.StatusReporting, "alpha": vaultfs.StatusRequested})
	pr := peekRunner{v: v, saw: make(chan string, 4)}
	q := New(v, pr, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	q.Now = nineAM
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx)

	select {
	case got := <-pr.saw:
		if got != "alpha ran while stuck was failed" {
			t.Fatal(got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the requested project never ran")
	}
	// The stranded project is closed, not run: running it is the
	// operator's call.
	select {
	case got := <-pr.saw:
		t.Fatalf("a second run started: %s", got)
	case <-time.After(150 * time.Millisecond):
	}
	if text := projectText(t, root, "stuck"); !strings.Contains(text, "\nresearch_status: failed\n") || !strings.Contains(text, "\nstatus: paused\n") ||
		!strings.Contains(text, "runner: interrupted while reporting") {
		t.Errorf("stuck:\n%s", text)
	}
}

func TestRecover_AVaultWithNoProjectsIsNothingToDo(t *testing.T) {
	var buf bytes.Buffer
	q := New(vaultfs.New(t.TempDir()), nil, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&buf, nil)))
	if closed := q.Recover(); len(closed) != 0 {
		t.Errorf("closed = %v", closed)
	}
	if buf.Len() != 0 {
		t.Errorf("logged:\n%s", buf.String())
	}
}

func TestRecover_SaysWhenItCannotReadTheVault(t *testing.T) {
	root := t.TempDir()
	// The projects folder is a file: listing it fails.
	if err := os.WriteFile(filepath.Join(root, vaultfs.ProjectsDir), []byte("not a folder"), 0o644); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	q := New(vaultfs.New(root), nil, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&buf, nil)))
	if closed := q.Recover(); len(closed) != 0 {
		t.Errorf("closed = %v", closed)
	}
	recs := logged(&buf, "runner.recover")
	if len(recs) == 0 || recs[0]["level"] != "ERROR" {
		t.Errorf("no error in the log:\n%s", buf.String())
	}
}

func TestRecover_AProjectItCannotWriteIsNotReportedClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a read-only folder")
	}
	v, root := vaultOf(t, map[string]string{"stuck": vaultfs.StatusResearching})
	before := projectText(t, root, "stuck")
	dir := filepath.Join(root, vaultfs.ProjectsDir)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	var buf bytes.Buffer
	q := New(v, nil, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&buf, nil)))

	if closed := q.Recover(); len(closed) != 0 {
		t.Errorf("closed = %v", closed)
	}
	if projectText(t, root, "stuck") != before {
		t.Error("the project changed")
	}
	recs := logged(&buf, "runner.recover_write")
	if len(recs) != 1 || recs[0]["slug"] != "stuck" || recs[0]["level"] != "ERROR" {
		t.Errorf("log:\n%s", buf.String())
	}
	if len(logged(&buf, "runner.recovered")) != 0 {
		t.Errorf("logged as recovered:\n%s", buf.String())
	}
}

// A queue that is stopping picks up nothing new: the project stays
// requested for the next start, with no run to interrupt.
func TestRunOne_StartsNothingOnceTheQueueIsStopping(t *testing.T) {
	v, root := vaultOf(t, map[string]string{"alpha": vaultfs.StatusRequested})
	before := projectText(t, root, "alpha")
	pr := peekRunner{v: v, saw: make(chan string, 1)}
	q := New(v, pr, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	q.runOne(ctx, "alpha")

	select {
	case got := <-pr.saw:
		t.Fatalf("a run started on a stopping queue: %s", got)
	default:
	}
	if projectText(t, root, "alpha") != before {
		t.Error("the project changed")
	}
}
