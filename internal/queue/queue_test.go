package queue

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

type countRunner struct {
	mu   sync.Mutex
	runs []string
	v    *vaultfs.Vault
	done chan struct{}
}

func (c *countRunner) Run(_ context.Context, slug string) error {
	c.mu.Lock()
	c.runs = append(c.runs, slug)
	c.mu.Unlock()
	_ = c.v.SetFields(slug, map[string]string{"research_status": "done"}, "")
	c.done <- struct{}{}
	return nil
}

func TestQueue_ScanRunsOnceDespiteNudges(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "04_Projects")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "alpha.md"), []byte("---\nkind: research\nresearch_status: requested\n---\n# A\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "beta.md"), []byte("---\nkind: research\nresearch_status: done\n---\n# B\n"), 0o644)
	v := vaultfs.New(root)
	cr := &countRunner{v: v, done: make(chan struct{}, 4)}
	q := New(v, cr, time.Hour, time.Minute, nil)

	if q.Enqueue("bad slug") {
		t.Fatal("invalid slug enqueued")
	}
	if !q.Enqueue("alpha") || q.Enqueue("alpha") {
		t.Fatal("dedupe failed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go q.Run(ctx) // startup scan also sees alpha; must not double-run
	select {
	case <-cr.done:
	case <-time.After(3 * time.Second):
		t.Fatal("job never ran")
	}
	time.Sleep(100 * time.Millisecond)
	q.Enqueue("alpha") // status is now done → skipped
	time.Sleep(100 * time.Millisecond)
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if len(cr.runs) != 1 || cr.runs[0] != "alpha" {
		t.Fatalf("runs = %v", cr.runs)
	}
}
