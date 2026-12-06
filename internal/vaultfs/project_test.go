package vaultfs

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const intakeFixture = `---
created: 2026-11-15T13:30:00.000Z
type: project
kind: research
status: active
research_status: requested
level: standard
budget_usd: 3
spend_usd: 0
source_email_id: "abc123"
directive: "Short directive line"
seeds: ["https://a.example/one", "https://b.example/two"]
tags:
  - project
  - research
---

# Entanglement swapping at metro scale

## Request

How does entanglement swapping scale beyond 50 km?
Focus on repeater designs.

## Seeds

- https://a.example/one

## Research

_Awaiting the runner (R1). Status: requested._

## Log

- **2026-11-15T13:30:00.000Z** — intake
`

func setup(t *testing.T, files map[string]string) *Vault {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, ProjectsDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return New(root)
}

func read(t *testing.T, v *Vault, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(v.Root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestListRequested(t *testing.T) {
	v := setup(t, map[string]string{
		"metro.md":    intakeFixture,
		"done.md":     strings.Replace(intakeFixture, "research_status: requested", "research_status: done", 1),
		"plain.md":    "---\ntype: project\nstatus: active\n---\n# Plain\n",
		"Bad Slug.md": intakeFixture,
		"notes.txt":   intakeFixture,
	})
	got, err := v.ListRequested()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"metro"}) {
		t.Fatalf("ListRequested() = %v", got)
	}
}

func TestLoad(t *testing.T) {
	v := setup(t, map[string]string{"metro.md": intakeFixture})
	p, err := v.Load("metro")
	if err != nil {
		t.Fatal(err)
	}
	if p.Title != "Entanglement swapping at metro scale" {
		t.Fatalf("Title = %q", p.Title)
	}
	if p.Directive != "How does entanglement swapping scale beyond 50 km?\nFocus on repeater designs." {
		t.Fatalf("Directive = %q", p.Directive)
	}
	if !reflect.DeepEqual(p.Seeds, []string{"https://a.example/one", "https://b.example/two"}) {
		t.Fatalf("Seeds = %v", p.Seeds)
	}
	if p.Level != "standard" || p.BudgetUSD != 3 || p.SpendUSD != 0 {
		t.Fatalf("level/budget/spend = %q %v %v", p.Level, p.BudgetUSD, p.SpendUSD)
	}
	if p.FM["source_email_id"] != "abc123" {
		t.Fatalf("quoted FM not unquoted: %q", p.FM["source_email_id"])
	}
}

func TestLoad_EmptyBodyFallsBackToDirectiveThenTitle(t *testing.T) {
	noBody := strings.Replace(intakeFixture, "How does entanglement swapping scale beyond 50 km?\nFocus on repeater designs.", "_(no body)_", 1)
	v := setup(t, map[string]string{"a.md": noBody})
	p, _ := v.Load("a")
	if p.Directive != "Short directive line" {
		t.Fatalf("Directive = %q", p.Directive)
	}
	bare := strings.Replace(noBody, `directive: "Short directive line"`, `directive: ""`, 1)
	v = setup(t, map[string]string{"b.md": bare})
	p, _ = v.Load("b")
	if p.Directive != "Entanglement swapping at metro scale" {
		t.Fatalf("Directive = %q", p.Directive)
	}
}

func TestLoad_RejectsNonResearchAndBadSlug(t *testing.T) {
	v := setup(t, map[string]string{"plain.md": "---\ntype: project\n---\n# P\n"})
	if _, err := v.Load("plain"); err == nil {
		t.Fatal("non-research project must be rejected")
	}
	if _, err := v.Load("../etc/passwd"); err == nil {
		t.Fatal("traversal slug must be rejected")
	}
}

func TestSetFields_UpdatesAddsAndLogs(t *testing.T) {
	v := setup(t, map[string]string{"metro.md": intakeFixture})
	err := v.SetFields("metro", map[string]string{
		"research_status": StatusDone,
		"status":          "done",
		"spend_usd":       "0.42",
		"report":          Quote("04_Projects/metro/research/report.md"),
	}, "**t** — runner: done")
	if err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/metro.md")
	for _, want := range []string{"research_status: done\n", "\nstatus: done\n", "spend_usd: 0.42\n", `report: "04_Projects/metro/research/report.md"`, "- **t** — runner: done\n"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Count(s, "research_status:") != 1 || strings.Count(s, "\nstatus:") != 1 {
		t.Fatalf("fields duplicated:\n%s", s)
	}
	if !strings.Contains(s, "tags:\n  - project\n  - research\n") {
		t.Fatalf("list front matter damaged:\n%s", s)
	}
	p, err := v.Load("metro")
	if err != nil || p.SpendUSD != 0.42 {
		t.Fatalf("reload: %v %v", p, err)
	}
}

func TestSetFields_CreatesLogWhenMissing(t *testing.T) {
	v := setup(t, map[string]string{"x.md": "---\nkind: research\nresearch_status: requested\n---\n# X\n"})
	if err := v.SetFields("x", map[string]string{"spend_usd": "1"}, "entry"); err != nil {
		t.Fatal(err)
	}
	s := read(t, v, "04_Projects/x.md")
	if strings.Count(s, "- entry") != 1 || !strings.Contains(s, "## Log\n\n- entry\n") {
		t.Fatalf("log not created once:\n%s", s)
	}
}

func TestReplaceInBody(t *testing.T) {
	v := setup(t, map[string]string{"metro.md": intakeFixture})
	if err := v.ReplaceInBody("metro", "_Awaiting the runner (R1). Status: requested._", "Report ready."); err != nil {
		t.Fatal(err)
	}
	if s := read(t, v, "04_Projects/metro.md"); !strings.Contains(s, "Report ready.") || strings.Contains(s, "Awaiting the runner") {
		t.Fatalf("replace failed:\n%s", s)
	}
	if err := v.ReplaceInBody("metro", "not present", "x"); err != nil {
		t.Fatal(err)
	}
}

func TestWriteResearchFile_ScopedToSubtree(t *testing.T) {
	v := setup(t, map[string]string{"metro.md": intakeFixture})
	rel, err := v.WriteResearchFile("metro", "findings/a.md", "hello")
	if err != nil {
		t.Fatal(err)
	}
	if rel != "04_Projects/metro/research/findings/a.md" || read(t, v, rel) != "hello" {
		t.Fatalf("rel = %q", rel)
	}
	// An absolute path is joined UNDER the research dir, never honoured.
	if rel, err := v.WriteResearchFile("metro", "/etc/passwd", "x"); err != nil || rel != "04_Projects/metro/research/etc/passwd" {
		t.Fatalf("absolute path should be contained, got %q %v", rel, err)
	}
	for _, bad := range []string{"../metro.md", "../../x.md", "findings/../../../escape.md", ".."} {
		if _, err := v.WriteResearchFile("metro", bad, "x"); err == nil {
			t.Fatalf("write to %q should be refused", bad)
		}
	}
	if _, err := v.WriteResearchFile("../x", "a.md", "x"); err == nil {
		t.Fatal("bad slug must be refused")
	}
}

func TestCoarseStatusAndQuote(t *testing.T) {
	for in, want := range map[string]string{StatusDone: "done", StatusParkedBudget: "paused", StatusFailed: "paused", StatusResearching: "active", StatusRequested: "active"} {
		if got := CoarseStatus(in); got != want {
			t.Fatalf("CoarseStatus(%q) = %q", in, got)
		}
	}
	if got := Quote("a \"b\" \\ c\nd"); got != `"a \"b\" \\ c d"` {
		t.Fatalf("Quote = %s", got)
	}
}

func TestResearchFileHelpersStayInTheSubtree(t *testing.T) {
	root := t.TempDir()
	v := New(root)
	if _, err := v.WriteResearchFile("p", "findings/a.md", "x"); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, ProjectsDir, "p.md")
	_ = os.WriteFile(outside, []byte("---\nkind: research\n---\n"), 0o644)
	for _, rel := range []string{"../p.md", "../../p.md", "findings/../../p.md", "/etc/hosts"} {
		if err := v.RemoveResearchFile("p", rel); err == nil {
			t.Errorf("removed %s", rel)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("master file removed")
	}
	if err := v.RemoveResearchFile("p", "findings"); err == nil {
		t.Error("removed a directory")
	}
	if err := v.RemoveResearchFile("../x", "findings/a.md"); err == nil {
		t.Error("bad slug accepted")
	}
	files, err := v.ResearchFiles("p", "findings")
	if err != nil || len(files) != 1 || files[0] != "findings/a.md" {
		t.Fatalf("files %v %v", files, err)
	}
	if err := v.RemoveResearchFile("p", "findings/a.md"); err != nil {
		t.Fatal(err)
	}
}
