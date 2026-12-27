package queue

import (
	"fmt"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// working lists the states only a live run holds, in the order a run
// passes through them.
var working = []string{vaultfs.StatusResearching, vaultfs.StatusValidating, vaultfs.StatusRevising, vaultfs.StatusReporting}

// Recover marks the projects a previous instance left mid-run as failed.
// A project in a working state either has a run in flight or will never
// move again: nothing else changes that state, and Run again takes only
// stopped projects. When the queue starts no run is in flight (one
// runner serves a vault, one run at a time), so every such project is a
// leftover.
//
// It is closed, not run again: spending on it a second time is the
// operator's call. Its saved answers stay where they are, and its spend
// is what the run last recorded.
//
// Run calls it before it starts anything. Returns the slugs it closed.
func (q *Queue) Recover() []string {
	var closed []string
	for _, state := range working {
		slugs, err := q.Vault.ListWithStatus(state)
		if err != nil {
			q.Logger.Error("runner.recover", "err", err.Error())
			return closed
		}
		for _, slug := range slugs {
			fields := map[string]string{
				"research_status": vaultfs.StatusFailed,
				"status":          vaultfs.CoarseStatus(vaultfs.StatusFailed),
			}
			line := fmt.Sprintf("**%s** — runner: interrupted while %s: the runner restarted before this run finished. Run it again.",
				q.now().Format(time.RFC3339), state)
			if err := q.Vault.SetFields(slug, fields, line); err != nil {
				q.Logger.Error("runner.recover_write", "slug", slug, "was", state, "err", err.Error())
				continue
			}
			q.Logger.Warn("runner.recovered", "slug", slug, "was", state)
			closed = append(closed, slug)
		}
	}
	return closed
}

func (q *Queue) now() time.Time {
	if q.Now != nil {
		return q.Now().UTC()
	}
	return time.Now().UTC()
}
