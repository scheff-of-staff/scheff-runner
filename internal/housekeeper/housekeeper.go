// Package housekeeper is the runner's scheduled cleanup (H0,
// docs/research-network.md §4.5). It tidies only what the runner itself
// made:
//
//   - saved state of paused projects (R4) older than the retention limit
//     (14 days, docs/research-network.md §6); a project still waiting on
//     its answers is marked failed, saying why, so it never just vanishes;
//   - once a report is a few days old, findings the validator classified
//     irrelevant are deleted, and spurious-noted ones are folded into an
//     appendix of the report, then deleted.
//
// What it may do is set by a scope file, not code, and each job runs only
// if its directory is on the scope's allowlist. It runs as a dry run
// (reporting what it would do) until the scope says otherwise. Deletes
// go through vaultfs, which refuses anything outside a project's
// research subtree, or are direct children of the state directory.
package housekeeper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// The only directories a scope can allow.
const (
	AllowState    = "state"                  // the runner's saved-state directory
	AllowResearch = "04_Projects/*/research" // each research project's own subtree
)

// Scope is the housekeeper's config file (JSON).
type Scope struct {
	// DryRun reports without changing anything. Default true.
	DryRun bool `json:"dry_run"`
	// EveryHours between runs. Default 24.
	EveryHours int `json:"every_hours"`
	// Allow lists the directories it may change: "state" and/or
	// "04_Projects/*/research". A job whose directory isn't listed is off.
	Allow []string `json:"allow"`
	State struct {
		// MaxAgeDays: saved state older than this is removed. Default 14.
		MaxAgeDays int `json:"max_age_days"`
	} `json:"state"`
	Findings struct {
		// AfterDays: clean up once the report is this many days old. Default 3.
		AfterDays int `json:"after_days"`
		// DeleteIrrelevant removes findings classified irrelevant. Default true.
		DeleteIrrelevant bool `json:"delete_irrelevant"`
		// FoldNoted moves spurious-noted findings into the report's
		// appendix and removes their files. Default true.
		FoldNoted bool `json:"fold_noted"`
	} `json:"findings"`
}

// DefaultScope is a dry run allowed both directories.
func DefaultScope() Scope {
	var s Scope
	s.DryRun, s.EveryHours = true, 24
	s.Allow = []string{AllowState, AllowResearch}
	s.State.MaxAgeDays = 14
	s.Findings.AfterDays = 3
	s.Findings.DeleteIrrelevant, s.Findings.FoldNoted = true, true
	return s
}

// LoadScope reads a scope file. Fields left out keep their defaults;
// unknown fields and directories outside the two known ones are errors.
func LoadScope(path string) (Scope, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Scope{}, err
	}
	s := DefaultScope()
	s.Allow = nil
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Scope{}, fmt.Errorf("%s: %w", path, err)
	}
	for _, a := range s.Allow {
		if a != AllowState && a != AllowResearch {
			return Scope{}, fmt.Errorf("%s: allow may list only %q and %q, not %q", path, AllowState, AllowResearch, a)
		}
	}
	if s.EveryHours < 1 || s.State.MaxAgeDays < 1 || s.Findings.AfterDays < 0 {
		return Scope{}, fmt.Errorf("%s: every_hours and state.max_age_days must be at least 1, findings.after_days at least 0", path)
	}
	return s, nil
}

func (s Scope) allows(dir string) bool {
	for _, a := range s.Allow {
		if a == dir {
			return true
		}
	}
	return false
}

// Action is one thing a run did, or would do in a dry run.
type Action struct {
	Kind   string `json:"kind"` // prune-state | expire-waiting | delete-finding | fold-finding
	Slug   string `json:"slug,omitempty"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

// Report is one run's outcome.
type Report struct {
	At      time.Time      `json:"at"`
	DryRun  bool           `json:"dry_run"`
	Allow   []string       `json:"allow"`
	Actions []Action       `json:"actions"`
	Counts  map[string]int `json:"counts"`
	Errors  []string       `json:"errors,omitempty"`
}

// Housekeeper runs the jobs.
type Housekeeper struct {
	Vault    *vaultfs.Vault
	StateDir string
	Scope    Scope
	Now      func() time.Time
	Logger   *slog.Logger

	mu   sync.Mutex
	last *Report
}

func (h *Housekeeper) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

func (h *Housekeeper) log() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

// Last is the most recent run's report, or nil before the first.
func (h *Housekeeper) Last() *Report {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last
}

// Run does one pass and returns (and keeps) its report.
func (h *Housekeeper) Run() Report {
	r := Report{At: h.now(), DryRun: h.Scope.DryRun, Allow: h.Scope.Allow, Actions: []Action{}, Counts: map[string]int{}}
	if h.Scope.allows(AllowState) && h.StateDir != "" {
		h.pruneState(&r)
	}
	if h.Scope.allows(AllowResearch) && (h.Scope.Findings.DeleteIrrelevant || h.Scope.Findings.FoldNoted) {
		h.cleanFindings(&r)
	}
	for _, a := range r.Actions {
		r.Counts[a.Kind]++
	}
	h.log().Info("runner.housekeeper", "dry_run", r.DryRun, "prune_state", r.Counts["prune-state"],
		"expire_waiting", r.Counts["expire-waiting"], "delete_finding", r.Counts["delete-finding"],
		"fold_finding", r.Counts["fold-finding"], "errors", len(r.Errors))
	h.mu.Lock()
	h.last = &r
	h.mu.Unlock()
	return r
}

func (r *Report) fail(what string, err error) {
	r.Errors = append(r.Errors, what+": "+err.Error())
}

// stateSlug returns the slug a state-directory entry belongs to: a saved
// state "<slug>.json" or a crashed save's temp file ".<slug>.*".
func stateSlug(name string) (string, bool) {
	if strings.HasSuffix(name, ".json") && !strings.HasPrefix(name, ".") {
		slug := strings.TrimSuffix(name, ".json")
		return slug, vaultfs.SlugRe.MatchString(slug)
	}
	if strings.HasPrefix(name, ".") {
		if i := strings.Index(name[1:], "."); i > 0 {
			slug := name[1 : 1+i]
			return slug, vaultfs.SlugRe.MatchString(slug)
		}
	}
	return "", false
}

func (h *Housekeeper) pruneState(r *Report) {
	entries, err := os.ReadDir(h.StateDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.fail("read state dir", err)
		}
		return
	}
	cutoff := r.At.Add(-time.Duration(h.Scope.State.MaxAgeDays) * 24 * time.Hour)
	for _, e := range entries {
		slug, ok := stateSlug(e.Name())
		if !ok || !e.Type().IsRegular() {
			continue
		}
		path := filepath.Join(h.StateDir, e.Name())
		fi, err := os.Lstat(path)
		if err != nil || !fi.Mode().IsRegular() || !fi.ModTime().Before(cutoff) {
			continue
		}
		age := int(r.At.Sub(fi.ModTime()).Hours() / 24)
		r.Actions = append(r.Actions, Action{Kind: "prune-state", Slug: slug, Path: "state/" + e.Name(), Detail: fmt.Sprintf("%d days old", age)})
		waiting := false
		if !strings.HasPrefix(e.Name(), ".") {
			if p, err := h.Vault.Load(slug); err == nil && p.FM["research_status"] == vaultfs.StatusAwaiting {
				waiting = true
				r.Actions = append(r.Actions, Action{Kind: "expire-waiting", Slug: slug, Path: vaultfs.ProjectsDir + "/" + slug + ".md",
					Detail: "waited more than the retention limit for answers"})
			}
		}
		if r.DryRun {
			continue
		}
		if err := os.Remove(path); err != nil {
			r.fail("remove state/"+e.Name(), err)
			continue
		}
		if waiting {
			err := h.Vault.SetFields(slug, map[string]string{
				"research_status": vaultfs.StatusFailed,
				"status":          vaultfs.CoarseStatus(vaultfs.StatusFailed),
				"questions_open":  "0",
			}, fmt.Sprintf("**%s** — housekeeper: waited more than %d days for answers, so its saved work was removed. To start over, set `research_status: requested`.",
				r.At.Format(time.RFC3339), h.Scope.State.MaxAgeDays))
			if err != nil {
				r.fail("mark "+slug+" failed", err)
			}
		}
	}
}

type noted struct {
	rel, title, claim, url string
}

func (h *Housekeeper) cleanFindings(r *Report) {
	slugs, err := h.Vault.ListWithStatus(vaultfs.StatusDone)
	if err != nil {
		r.fail("list projects", err)
		return
	}
	cutoff := r.At.Add(-time.Duration(h.Scope.Findings.AfterDays) * 24 * time.Hour)
	for _, slug := range slugs {
		report, mtime, err := h.Vault.ReadResearchFile(slug, "report.md")
		if err != nil || mtime.After(cutoff) {
			continue
		}
		files, err := h.Vault.ResearchFiles(slug, "findings")
		if err != nil {
			r.fail("list findings of "+slug, err)
			continue
		}
		var drop []string
		var fold []noted
		for _, rel := range files {
			text, _, err := h.Vault.ReadResearchFile(slug, rel)
			if err != nil {
				continue
			}
			fm, body, ok := vaultfs.ParseFrontMatter(text)
			if !ok || fm["kind"] != "research-finding" {
				continue
			}
			switch {
			case fm["classification"] == "irrelevant" && h.Scope.Findings.DeleteIrrelevant:
				drop = append(drop, rel)
			case fm["classification"] == "spurious-noted" && h.Scope.Findings.FoldNoted:
				title, claim := titleAndClaim(body)
				fold = append(fold, noted{rel: rel, title: title, claim: claim, url: fm["source_url"]})
			}
		}
		base := vaultfs.ProjectsDir + "/" + slug + "/research/"
		for _, rel := range drop {
			r.Actions = append(r.Actions, Action{Kind: "delete-finding", Slug: slug, Path: base + rel, Detail: "classified irrelevant"})
		}
		for _, n := range fold {
			r.Actions = append(r.Actions, Action{Kind: "fold-finding", Slug: slug, Path: base + n.rel, Detail: "spurious-noted, into the report's appendix"})
		}
		if r.DryRun || len(drop)+len(fold) == 0 {
			continue
		}
		if len(fold) > 0 {
			if _, err := h.Vault.WriteResearchFile(slug, "report.md", withAppendix(report, fold, r.At)); err != nil {
				r.fail("append to report of "+slug, err)
				continue
			}
		}
		removed := 0
		for _, rel := range append(append([]string{}, drop...), relsOf(fold)...) {
			if err := h.Vault.RemoveResearchFile(slug, rel); err != nil {
				r.fail("remove "+base+rel, err)
				continue
			}
			removed++
		}
		line := fmt.Sprintf("**%s** — housekeeper: removed %d irrelevant finding(s); folded %d noted finding(s) into the report's appendix",
			r.At.Format(time.RFC3339), len(drop), len(fold))
		if err := h.Vault.SetFields(slug, map[string]string{"housekept_at": r.At.Format(time.RFC3339)}, line); err != nil {
			r.fail("log on "+slug, err)
		}
	}
}

func relsOf(ns []noted) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.rel
	}
	return out
}

// titleAndClaim reads a finding body: "# Title", then the claim paragraph.
func titleAndClaim(body string) (string, string) {
	var title, claim string
	for _, para := range strings.Split(strings.TrimSpace(body), "\n\n") {
		para = strings.TrimSpace(para)
		switch {
		case title == "" && strings.HasPrefix(para, "# "):
			title = strings.TrimSpace(strings.TrimPrefix(strings.SplitN(para, "\n", 2)[0], "# "))
		case title != "" && para != "" && !strings.HasPrefix(para, "#"):
			claim = strings.Join(strings.Fields(para), " ")
		}
		if claim != "" {
			break
		}
	}
	return title, claim
}

const appendixHeading = "## Appendix: also noted"

// withAppendix adds the noted findings to the end of the report, under
// one appendix heading. A finding already listed (a run cut short
// between the write and the delete) isn't added twice.
func withAppendix(report string, fold []noted, at time.Time) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(report, "\n"))
	if !strings.Contains(report, appendixHeading) {
		fmt.Fprintf(&b, "\n\n%s\n\nWeak or tangential findings the review marked as worth recording. Folded here on %s; their finding files were removed.\n",
			appendixHeading, at.Format("2006-01-02"))
	}
	b.WriteString("\n")
	for _, n := range fold {
		line := "- **" + n.title + ".**"
		if n.claim != "" {
			line += " " + n.claim
		}
		if n.url != "" {
			line += " ([source](" + n.url + "))"
		}
		if strings.Contains(report, line) {
			continue
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// Start runs the housekeeper after first, then every Scope.EveryHours,
// until ctx ends.
func (h *Housekeeper) Start(ctx context.Context, first time.Duration) {
	go func() {
		t := time.NewTimer(first)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				h.Run()
				t.Reset(time.Duration(h.Scope.EveryHours) * time.Hour)
			}
		}
	}()
}
