package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/forager"
	"github.com/scheff-of-staff/scheff-runner/internal/llm"
	"github.com/scheff-of-staff/scheff-runner/internal/queue"
	"github.com/scheff-of-staff/scheff-runner/internal/research"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// slowToStopLLM is a model call in flight when the runner is told to
// stop: it returns only once the run's context has ended, and a moment
// after that, the way a real client unwinds.
type slowToStopLLM struct {
	once    sync.Once
	started chan struct{}
}

func (s *slowToStopLLM) JSON(ctx context.Context, _, _, _ string, _ int, _ llm.Schema) (llm.Reply, error) {
	s.once.Do(func() { close(s.started) })
	<-ctx.Done()
	time.Sleep(150 * time.Millisecond)
	return llm.Reply{}, ctx.Err()
}

type noForager struct{}

func (noForager) Gather(context.Context, forager.Request) (*forager.Result, error) {
	return nil, errors.New("the run should not get as far as gathering")
}

// The runner used to exit as soon as its API had closed, with the run
// in flight still unwinding: the project stayed in a working state until
// the next start. It now waits for that run to record its stop.
func TestShutdown_WaitsForTheRunToRecordThatItWasInterrupted(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "04_Projects", "metro.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("---\ntype: project\nkind: research\nstatus: active\nresearch_status: requested\nbudget_usd: 5\nspend_usd: 0\n---\n\n# Metro\n\n## Request\n\nA question.\n\n## Log\n\n- intake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	v := vaultfs.New(root)
	model := &slowToStopLLM{started: make(chan struct{})}
	res := &research.Researcher{Vault: v, LLM: model, Forager: noForager{}, PlanModel: "plan", ResearchModel: "research", Logger: quiet}
	q := queue.New(v, res, time.Hour, time.Minute, quiet)
	ctx, cancel := context.WithCancel(context.Background())
	worker := runQueue(ctx, q)
	select {
	case <-model.started:
	case <-time.After(3 * time.Second):
		t.Fatal("the run never started")
	}

	began := time.Now()
	shutdown(cancel, &http.Server{}, worker, 5*time.Second)
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("shutdown took %s: it waited out its grace, not for the run", took.Round(time.Millisecond))
	}

	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	if !strings.Contains(text, "\nresearch_status: failed\n") || !strings.Contains(text, "\nstatus: paused\n") ||
		!strings.Contains(text, "runner: interrupted at plan: the runner was stopping. Run it again.") {
		t.Fatalf("the run had not recorded its stop when shutdown returned:\n%s", text)
	}
}

// A run that will not end must not hold the runner past its grace: the
// next start closes what is left (queue.Recover).
func TestShutdown_DoesNotWaitPastItsGrace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	never := make(chan struct{})
	done := make(chan struct{})
	go func() {
		shutdown(cancel, &http.Server{}, never, 50*time.Millisecond)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("shutdown is still waiting for a run that never ends")
	}
	if ctx.Err() == nil {
		t.Error("the queue was not told to stop")
	}
}
