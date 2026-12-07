package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// statusRunner leaves the project at a given research_status and returns err.
type statusRunner struct {
	v      *vaultfs.Vault
	status string
	err    error
}

func (s statusRunner) Run(_ context.Context, slug string) error {
	_ = s.v.SetFields(slug, map[string]string{"research_status": s.status}, "")
	return s.err
}

// endResult runs one requested project and returns the result its
// runner.end log line reports.
func endResult(t *testing.T, status string, err error) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "04_Projects")
	if e := os.MkdirAll(dir, 0o755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(dir, "alpha.md"), []byte("---\nkind: research\nresearch_status: requested\n---\n# A\n"), 0o644); e != nil {
		t.Fatal(e)
	}
	v := vaultfs.New(root)
	var buf bytes.Buffer
	q := New(v, statusRunner{v: v, status: status, err: err}, time.Hour, time.Minute, slog.New(slog.NewJSONHandler(&buf, nil)))
	q.runOne(context.Background(), "alpha")
	for _, line := range bytes.Split(buf.Bytes(), []byte("\n")) {
		var rec map[string]any
		if json.Unmarshal(line, &rec) == nil && rec["msg"] == "runner.end" {
			return rec["result"].(string)
		}
	}
	t.Fatalf("no runner.end line in %q", buf.String())
	return ""
}

func TestRunnerEnd_ReportsPausedWhenAwaitingAnswers(t *testing.T) {
	if got := endResult(t, vaultfs.StatusAwaiting, nil); got != "paused" {
		t.Fatalf("result = %q, want paused", got)
	}
}

func TestRunnerEnd_ReportsDoneWhenFinished(t *testing.T) {
	if got := endResult(t, vaultfs.StatusDone, nil); got != "done" {
		t.Fatalf("result = %q, want done", got)
	}
}

func TestRunnerEnd_ReportsErrorWhenRunFails(t *testing.T) {
	if got := endResult(t, vaultfs.StatusFailed, errors.New("boom")); got != "error" {
		t.Fatalf("result = %q, want error", got)
	}
}
