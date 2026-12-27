// Package queue serializes research runs.
//
// The vault is the source of truth: a project with
// research_status: requested IS a queued job. POST /jobs is only a
// nudge to look now; the periodic scan guarantees a missed webhook can
// never strand a request, and re-checking the status right before a
// run guarantees a nudge plus a scan can never run a project twice.
package queue

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// Runner executes one project.
type Runner interface {
	Run(ctx context.Context, slug string) error
}

// Queue is a single-worker FIFO with dedupe.
type Queue struct {
	Vault        *vaultfs.Vault
	Runner       Runner
	ScanInterval time.Duration
	RunTimeout   time.Duration
	Logger       *slog.Logger
	// Now is the clock for Log lines; nil means time.Now.
	Now func() time.Time

	mu      sync.Mutex
	pending map[string]bool
	current string
	ch      chan string
}

// New builds a queue. Concurrency is deliberately 1 (design doc §4):
// one project at a time keeps spend observable while tuning.
func New(v *vaultfs.Vault, r Runner, scan, timeout time.Duration, logger *slog.Logger) *Queue {
	if scan <= 0 {
		scan = 2 * time.Minute
	}
	if timeout <= 0 {
		timeout = 20 * time.Minute
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Queue{Vault: v, Runner: r, ScanInterval: scan, RunTimeout: timeout, Logger: logger,
		pending: map[string]bool{}, ch: make(chan string, 256)}
}

// Enqueue adds slug unless it is already pending or running. Returns
// whether it was newly queued.
func (q *Queue) Enqueue(slug string) bool {
	if !vaultfs.SlugRe.MatchString(slug) {
		return false
	}
	q.mu.Lock()
	if q.pending[slug] || q.current == slug {
		q.mu.Unlock()
		return false
	}
	q.pending[slug] = true
	q.mu.Unlock()
	select {
	case q.ch <- slug:
		return true
	default:
		q.mu.Lock()
		delete(q.pending, slug)
		q.mu.Unlock()
		q.Logger.Warn("runner.queue_full", "slug", slug)
		return false
	}
}

// State reports the running slug and pending count.
func (q *Queue) State() (current string, pending int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.current, len(q.pending)
}

// Scan enqueues every requested project in the vault.
func (q *Queue) Scan() int {
	slugs, err := q.Vault.ListRequested()
	if err != nil {
		q.Logger.Error("runner.scan", "err", err.Error())
		return 0
	}
	n := 0
	for _, s := range slugs {
		if q.Enqueue(s) {
			n++
		}
	}
	return n
}

// Run processes jobs until ctx is done. It first closes the runs a
// previous instance left unfinished (Recover).
func (q *Queue) Run(ctx context.Context) {
	q.Recover()
	go func() {
		q.Scan()
		t := time.NewTicker(q.ScanInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if n := q.Scan(); n > 0 {
					q.Logger.Info("runner.scan_enqueued", "count", n)
				}
			}
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case slug := <-q.ch:
			q.mu.Lock()
			delete(q.pending, slug)
			q.current = slug
			q.mu.Unlock()
			q.runOne(ctx, slug)
			q.mu.Lock()
			q.current = ""
			q.mu.Unlock()
		}
	}
}

func (q *Queue) runOne(ctx context.Context, slug string) {
	if ctx.Err() != nil {
		return // stopping: the project stays requested for the next start
	}
	p, err := q.Vault.Load(slug)
	if err != nil {
		q.Logger.Warn("runner.skip", "slug", slug, "err", err.Error())
		return
	}
	if p.FM["research_status"] != vaultfs.StatusRequested {
		return // already handled by an earlier nudge or scan
	}
	rctx, cancel := context.WithTimeout(ctx, q.RunTimeout)
	defer cancel()
	q.Logger.Info("runner.start", "slug", slug, "level", p.Level)
	if err := q.Runner.Run(rctx, slug); err != nil {
		q.Logger.Warn("runner.end", "slug", slug, "result", "error")
		return
	}
	// A run that stops to ask the operator (R4) also returns nil; the
	// project's status tells a pause from a finished report.
	result := "done"
	if after, err := q.Vault.Load(slug); err == nil && after.FM["research_status"] == vaultfs.StatusAwaiting {
		result = "paused"
	}
	q.Logger.Info("runner.end", "slug", slug, "result", result)
}
