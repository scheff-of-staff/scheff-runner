package research

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/forager"
	"github.com/scheff-of-staff/scheff-runner/internal/llm"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

const project = `---
created: 2026-11-15T13:30:00.000Z
type: project
kind: research
status: active
research_status: requested
level: brief
budget_usd: 1
spend_usd: 0
seeds: ["https://seed.example/a"]
tags:
  - research
---

# Metro entanglement

## Request

How does entanglement swapping scale?

## Research

_Awaiting the runner (R1). Status: requested._

## Log

- intake
`

type fakeLLM struct {
	plan, synth   string
	clarify       string   // reply to the clarify check (R4); "" = no questions
	validate      []string // successive validator replies (last repeats)
	revise        string
	report        string
	reportErr     error
	reportPrompt  string
	planErr       error
	validateErr   error
	cost          float64
	models        []string
	prompts       []string
	systems       []string
	validateCalls int
}

func (f *fakeLLM) JSON(_ context.Context, model, system, user string, _ int, _ llm.Schema) (llm.Reply, error) {
	f.models = append(f.models, model)
	f.prompts = append(f.prompts, user)
	f.systems = append(f.systems, system)
	switch {
	case strings.Contains(system, "clear enough to research"):
		reply := f.clarify
		if reply == "" {
			reply = `{"questions":[]}`
		}
		return llm.Reply{Content: reply, CostUSD: f.cost}, nil
	case strings.Contains(system, "plan web searches"):
		if f.planErr != nil {
			return llm.Reply{}, f.planErr
		}
		return llm.Reply{Content: f.plan, CostUSD: f.cost}, nil
	case strings.Contains(system, "You are the VALIDATOR"):
		f.validateCalls++
		if f.validateErr != nil {
			return llm.Reply{}, f.validateErr
		}
		reply := `{"findings":[],"gaps":[],"overall":{"score":7,"summary":"ok"}}`
		if len(f.validate) > 0 {
			i := f.validateCalls - 1
			if i >= len(f.validate) {
				i = len(f.validate) - 1
			}
			reply = f.validate[i]
		}
		return llm.Reply{Content: reply, CostUSD: f.cost}, nil
	case strings.Contains(system, "This is a REVISION"):
		return llm.Reply{Content: f.revise, CostUSD: f.cost}, nil
	case strings.Contains(system, "You are the REPORTER"):
		f.reportPrompt = user
		if f.reportErr != nil {
			return llm.Reply{}, f.reportErr
		}
		return llm.Reply{Content: f.report, CostUSD: f.cost}, nil
	}
	return llm.Reply{Content: f.synth, CostUSD: f.cost}, nil
}

type fakeForager struct {
	res *forager.Result
	err error
	got forager.Request
}

func (f *fakeForager) Gather(_ context.Context, req forager.Request) (*forager.Result, error) {
	f.got = req
	return f.res, f.err
}

func doc(url, title string, w float64, people ...string) forager.Doc {
	d := forager.Doc{Title: title, Text: "text of " + title, Summary: "sum " + title, Weight: w, Validity: 0.7, People: people}
	d.Source.URL = url
	d.Source.Via = "direct"
	return d
}

func setup(t *testing.T, fl *fakeLLM, ff *fakeForager) (*Researcher, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "04_Projects")
	_ = os.MkdirAll(dir, 0o755)
	if err := os.WriteFile(filepath.Join(dir, "metro.md"), []byte(project), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Researcher{
		Vault: vaultfs.New(root), LLM: fl, Forager: ff,
		PlanModel: "research-utility", ResearchModel: "claude-best",
		Now: func() time.Time { return time.Date(2026, 11, 15, 14, 0, 0, 0, time.UTC) },
	}, root
}

func readFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const goodSynth = `{
 "summary": "Swapping scales via repeaters [D1].",
 "findings": [
  {"title":"Repeaters extend range","claim":"Quantum repeaters chain swaps.","evidence":"D1 describes chains.","sources":["D1","D2"],"confidence":"high","classification":"relevant"},
  {"title":"Hallucinated","claim":"Uses D9.","evidence":"x","sources":["D9"],"confidence":"high","classification":"relevant"},
  {"title":"Loss limits","claim":"Fiber loss bounds distance.","evidence":"D2.","sources":["[d2]"],"confidence":"weird","classification":"bogus"}
 ],
 "report_markdown": "## Summary\nRepeaters matter [D2]. Loss too [D1]. Unknown [D7]."
}`

func TestRun_HappyPath(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one","Q ONE","q two","q three","q four"]}`, synth: goodSynth, cost: 0.01}
	ff := &fakeForager{res: &forager.Result{Docs: []forager.Doc{
		doc("https://a.example/1", "Alpha [paper]", 0.6, "Jane Doe"),
		doc("https://b.example/2", "Beta", 0.9),
		{Title: "empty"},
	}}}
	r, root := setup(t, fl, ff)
	r.ReporterOff = true // this test pins the researcher's draft report
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}

	// Planner capped at brief's 3 queries, deduped case-insensitively.
	if strings.Join(ff.got.Queries, "|") != "q one|q two|q three" {
		t.Fatalf("queries = %v", ff.got.Queries)
	}
	if ff.got.Scope.MaxDocs != 10 || len(ff.got.Seeds) != 1 || ff.got.Directive != "How does entanglement swapping scale?" {
		t.Fatalf("gather request = %+v", ff.got)
	}
	if strings.Join(fl.models, ",") != "research-utility,claude-best,claude-best" {
		t.Fatalf("models = %v", fl.models)
	}
	// Synthesis sees docs sorted by weight: Beta is D1.
	if !strings.Contains(fl.prompts[1], "[D1] Beta") || !strings.Contains(fl.prompts[1], "SOURCES (untrusted)") {
		t.Fatalf("synth prompt:\n%s", fl.prompts[1])
	}

	master := readFile(t, root, "04_Projects/metro.md")
	for _, want := range []string{"research_status: done", "\nstatus: done", "spend_usd: 0.0300", `report: "04_Projects/metro/research/report.md"`, "findings_count: 2", "runner: done", "Report: `04_Projects/metro/research/report.md` · 2 findings from 2 sources."} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}

	entries, _ := os.ReadDir(filepath.Join(root, "04_Projects/metro/research/findings"))
	if len(entries) != 2 {
		t.Fatalf("findings files = %d", len(entries))
	}
	f1 := readFile(t, root, "04_Projects/metro/research/findings/2026-11-15-repeaters-extend-range.md")
	for _, want := range []string{"classification: relevant", "confidence: high", `source_url: "https://b.example/2"`, `source_people: ["Jane Doe"]`, "status: draft", "validator_verdict: none", "## Sources"} {
		if !strings.Contains(f1, want) {
			t.Fatalf("finding missing %q:\n%s", want, f1)
		}
	}
	f2 := readFile(t, root, "04_Projects/metro/research/findings/2026-11-15-loss-limits.md")
	if !strings.Contains(f2, "confidence: medium") || !strings.Contains(f2, "classification: relevant") {
		t.Fatalf("enum defaults not applied:\n%s", f2)
	}

	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	// [D2] cited first → [1]; [D1] → [2]; unknown [D7] stripped.
	if !strings.Contains(rep, "Repeaters matter [1]. Loss too [2]. Unknown .") {
		t.Fatalf("citations not renumbered:\n%s", rep)
	}
	if !strings.Contains(rep, "1. [Alpha (paper)](https://a.example/1) — Jane Doe") || !strings.Contains(rep, "2. [Beta](https://b.example/2)") {
		t.Fatalf("references wrong:\n%s", rep)
	}
	if !strings.Contains(rep, "kind: research-report") || !strings.Contains(rep, "# Metro entanglement") || !strings.Contains(rep, "validation_score: 7") || !strings.Contains(rep, "## Validation") {
		t.Fatalf("report header:\n%s", rep)
	}
}

func TestRun_BudgetParks(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, cost: 2.5}
	ff := &fakeForager{res: &forager.Result{Docs: []forager.Doc{doc("https://a/1", "A", 0.5)}}}
	r, root := setup(t, fl, ff)
	err := r.Run(context.Background(), "metro")
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("err = %v", err)
	}
	if len(fl.models) != 1 {
		t.Fatalf("synthesis must not run past budget, models = %v", fl.models)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: parked-budget") || !strings.Contains(master, "\nstatus: paused") || !strings.Contains(master, "spend_usd: 2.5000") {
		t.Fatalf("park state wrong:\n%s", master)
	}
}

func TestRun_FailureRecorded(t *testing.T) {
	fl := &fakeLLM{planErr: errors.New("llm: HTTP 400: Invalid model name")}
	r, root := setup(t, fl, &fakeForager{})
	if err := r.Run(context.Background(), "metro"); err == nil {
		t.Fatal("expected error")
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: failed") || !strings.Contains(master, "failed at plan: llm: HTTP 400: Invalid model name") {
		t.Fatalf("failure not recorded:\n%s", master)
	}
}

func TestRun_NoUsableSources(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`}
	ff := &fakeForager{res: &forager.Result{Docs: []forager.Doc{{Title: "blank"}}}}
	r, root := setup(t, fl, ff)
	if err := r.Run(context.Background(), "metro"); err == nil {
		t.Fatal("expected error")
	}
	if m := readFile(t, root, "04_Projects/metro.md"); !strings.Contains(m, "failed at gather: no usable sources") {
		t.Fatalf("\n%s", m)
	}
}

func TestValidateFindings_Cap(t *testing.T) {
	var in []Finding
	for i := 0; i < 10; i++ {
		in = append(in, Finding{Title: "t", Claim: "c", Sources: []string{"D1"}})
	}
	if got := ValidateFindings(in, 1, 3); len(got) != 3 {
		t.Fatalf("cap = %d", len(got))
	}
}

func TestSlugify(t *testing.T) {
	for in, want := range map[string]string{"Repeaters extend range!": "repeaters-extend-range", "  ": "finding", "Ünïcode—Dash": "n-code-dash"} {
		if got := slugify(in); got != want {
			t.Fatalf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

// ── R2 validator ──────────────────────────────────────────────────

func setLevel(t *testing.T, root, level string) {
	t.Helper()
	p := filepath.Join(root, "04_Projects", "metro.md")
	b, _ := os.ReadFile(p)
	_ = os.WriteFile(p, []byte(strings.Replace(string(b), "level: brief", "level: "+level, 1)), 0o644)
}

const twoFindings = `{"summary":"s","findings":[
 {"title":"Repeaters extend range","claim":"c1","evidence":"e1","sources":["D1"],"confidence":"high","classification":"relevant"},
 {"title":"Overclaim","claim":"c2","evidence":"e2","sources":["D2"],"confidence":"high","classification":"relevant"}],
 "report_markdown":"Body [D1]."}`

func twoDocs() *fakeForager {
	return &fakeForager{res: &forager.Result{Docs: []forager.Doc{doc("https://a/1", "A", 0.9), doc("https://b/2", "B", 0.8)}}}
}

func TestRun_ValidatorAppliesVerdicts_NoRevisionForBrief(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01,
		validate: []string{`{"findings":[
		  {"id":"F1","verdict":"supported","classification":"relevant","confidence":"high","notes":"Backed by D1."},
		  {"id":"F2","verdict":"unsupported","classification":"irrelevant","confidence":"low","notes":"D2 says nothing about this."},
		  {"id":"F9","verdict":"supported","classification":"relevant","confidence":"high","notes":"bogus id"}],
		  "gaps":["cost per km"],"overall":{"score":6,"summary":"Half the claims hold."}}`}}
	r, root := setup(t, fl, twoDocs())
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if fl.validateCalls != 1 {
		t.Fatalf("brief must validate once and never revise, calls = %d", fl.validateCalls)
	}
	for _, sys := range fl.systems {
		if strings.Contains(sys, "This is a REVISION") {
			t.Fatal("brief level must not revise")
		}
	}
	ok := readFile(t, root, "04_Projects/metro/research/findings/2026-11-15-repeaters-extend-range.md")
	if !strings.Contains(ok, "status: validated") || !strings.Contains(ok, "validator_verdict: supported") || !strings.Contains(ok, "## Review") {
		t.Fatalf("supported finding:\n%s", ok)
	}
	bad := readFile(t, root, "04_Projects/metro/research/findings/2026-11-15-overclaim.md")
	if !strings.Contains(bad, "status: rejected") || !strings.Contains(bad, "classification: irrelevant") || !strings.Contains(bad, "confidence: low") {
		t.Fatalf("rejected finding:\n%s", bad)
	}
	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	for _, want := range []string{"validated: true", "validation_score: 6", "independently validated: **6/10**", "1 findings supported, 0 disputed, 1 rejected", "**Rejected (not supported by the cited sources)**", "- **Overclaim**: D2 says nothing about this.", "- cost per km"} {
		if !strings.Contains(rep, want) {
			t.Fatalf("report missing %q:\n%s", want, rep)
		}
	}
	master := readFile(t, root, "04_Projects/metro.md")
	for _, want := range []string{"validated: true", "validation_score: 6", "findings_validated: 1", "findings_rejected: 1", "revisions: 0", "validated 6/10: 1 ok, 0 disputed, 1 rejected, 0 revision(s)"} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
}

func TestRun_StandardRevisesOnceThenRevalidates(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01,
		validate: []string{
			`{"findings":[{"id":"F1","verdict":"supported"},{"id":"F2","verdict":"partial","notes":"Narrow it."}],"gaps":[],"overall":{"score":5,"summary":"x"}}`,
			`{"findings":[{"id":"F1","verdict":"supported"},{"id":"F2","verdict":"supported"}],"gaps":["still a gap"],"overall":{"score":8,"summary":"better"}}`,
		},
		revise: `{"summary":"s2","findings":[
		 {"title":"Repeaters extend range","claim":"c1","evidence":"e1","sources":["D1"],"confidence":"high","classification":"relevant"},
		 {"title":"Narrowed claim","claim":"c2b","evidence":"e2","sources":["D2"],"confidence":"medium","classification":"complementary"}],
		 "report_markdown":"Revised body [D2]."}`}
	r, root := setup(t, fl, twoDocs())
	r.ReporterOff = true // asserts the revised draft body
	setLevel(t, root, "standard")
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	// standard = 1 revision: validate, revise, validate — and stop even
	// though the second review still lists a gap.
	if fl.validateCalls != 2 {
		t.Fatalf("validate calls = %d, want 2", fl.validateCalls)
	}
	var revs int
	for i, sys := range fl.systems {
		if strings.Contains(sys, "This is a REVISION") {
			revs++
			if !strings.Contains(fl.prompts[i], "F2: partial") || !strings.Contains(fl.prompts[i], "Narrow it.") {
				t.Fatalf("revision prompt lacks feedback:\n%s", fl.prompts[i])
			}
		}
	}
	if revs != 1 {
		t.Fatalf("revisions = %d", revs)
	}
	if _, err := os.Stat(filepath.Join(root, "04_Projects/metro/research/findings/2026-11-15-narrowed-claim.md")); err != nil {
		t.Fatal("revised finding not written")
	}
	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	if !strings.Contains(rep, "Revised body [1].") || !strings.Contains(rep, "revised its findings 1 time(s)") || !strings.Contains(rep, "validation_score: 8") {
		t.Fatalf("report:\n%s", rep)
	}
	if !strings.Contains(readFile(t, root, "04_Projects/metro.md"), "revisions: 1") {
		t.Fatal("revisions not recorded")
	}
}

func TestRun_ValidatorFailureStillCompletesAsDraft(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, validateErr: errors.New("llm: HTTP 529 overloaded")}
	r, root := setup(t, fl, twoDocs())
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: done") || !strings.Contains(master, "validated: false") || !strings.Contains(master, "validation failed: llm: HTTP 529 overloaded") {
		t.Fatalf("\n%s", master)
	}
	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	if !strings.Contains(rep, "**not validated**") || !strings.Contains(rep, "validated: false") {
		t.Fatalf("\n%s", rep)
	}
}

func TestRun_BudgetSkipsValidation(t *testing.T) {
	// cost 0.6 per call, budget 1: plan (0.6) → synth allowed (spend<1)
	// → spend 1.2 ≥ budget, so validation is skipped but work is kept.
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.6}
	r, root := setup(t, fl, twoDocs())
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if fl.validateCalls != 0 {
		t.Fatal("validator must not run past budget")
	}
	if m := readFile(t, root, "04_Projects/metro.md"); !strings.Contains(m, "validation skipped: budget reached") || !strings.Contains(m, "research_status: done") {
		t.Fatalf("\n%s", m)
	}
}

func TestNeedsRevisionAndSanitize(t *testing.T) {
	v := &Validation{Verdicts: []Verdict{{ID: "f1", Verdict: "weird"}, {ID: "F1", Verdict: "supported"}, {ID: "F3", Verdict: "supported"}}, Gaps: []string{" ", "a", "b", "c", "d", "e", "f"}}
	v.Overall.Score = 42
	sanitizeValidation(v, 2)
	if len(v.Verdicts) != 1 || v.Verdicts[0].ID != "F1" || v.Verdicts[0].Verdict != "partial" {
		t.Fatalf("verdicts = %+v", v.Verdicts)
	}
	if len(v.Gaps) != 5 || v.Overall.Score != 10 {
		t.Fatalf("gaps=%d score=%d", len(v.Gaps), v.Overall.Score)
	}
	irrelevantOnly := &Validation{Verdicts: []Verdict{{ID: "F1", Verdict: "unsupported", Classification: "irrelevant"}}}
	if irrelevantOnly.NeedsRevision() {
		t.Fatal("an irrelevant finding alone should not trigger revision")
	}
	if !(&Validation{Verdicts: []Verdict{{ID: "F1", Verdict: "partial"}}}).NeedsRevision() {
		t.Fatal("partial should trigger revision")
	}
	if (*Validation)(nil).NeedsRevision() {
		t.Fatal("nil validation never revises")
	}
}

func TestRun_ValidationOptOut(t *testing.T) {
	for _, tc := range []struct {
		name    string
		runner  bool
		project string
		note    string
	}{
		{"runner off", true, "", "validation turned off on this runner"},
		{"project opt-out", false, "validate: false\n", "validation turned off for this project"},
		{"project opt-out 'no'", false, "validate: no\n", "validation turned off for this project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01}
			r, root := setup(t, fl, twoDocs())
			r.ValidationOff = tc.runner
			if tc.project != "" {
				p := filepath.Join(root, "04_Projects", "metro.md")
				b, _ := os.ReadFile(p)
				_ = os.WriteFile(p, []byte(strings.Replace(string(b), "level: brief\n", "level: brief\n"+tc.project, 1)), 0o644)
			}
			if err := r.Run(context.Background(), "metro"); err != nil {
				t.Fatal(err)
			}
			if fl.validateCalls != 0 {
				t.Fatalf("validator ran %d times despite opt-out", fl.validateCalls)
			}
			m := readFile(t, root, "04_Projects/metro.md")
			if !strings.Contains(m, "research_status: done") || !strings.Contains(m, "validated: false") || !strings.Contains(m, tc.note) {
				t.Fatalf("\n%s", m)
			}
			if rep := readFile(t, root, "04_Projects/metro/research/report.md"); !strings.Contains(rep, tc.note) {
				t.Fatalf("report should say why it wasn't validated:\n%s", rep)
			}
		})
	}
}

// ── R3 reporter ───────────────────────────────────────────────────

func TestRun_ReporterWritesFromReviewedFindings(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01,
		validate: []string{`{"findings":[{"id":"F1","verdict":"supported","classification":"relevant"},
		  {"id":"F2","verdict":"unsupported","classification":"relevant","notes":"Not in D2."}],"gaps":["cost"],"overall":{"score":6,"summary":"x"}}`},
		report: `{"report_markdown":"## Answer\nRepeaters extend range [D1]. Overclaim [D2]."}`}
	r, root := setup(t, fl, twoDocs())
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	// The rejected finding is withheld from the reporter entirely.
	if !strings.Contains(fl.reportPrompt, "ESTABLISHED:") || strings.Contains(fl.reportPrompt, "Overclaim") {
		t.Fatalf("reporter prompt should hold only reviewed, non-rejected findings:\n%s", fl.reportPrompt)
	}
	if !strings.Contains(fl.reportPrompt, "REVIEWER GAPS:\n- cost") || !strings.Contains(fl.reportPrompt, "## Answer") {
		t.Fatalf("reporter prompt should carry gaps and the brief template:\n%s", fl.reportPrompt)
	}
	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	// [D2] only backed the rejected finding → stripped; [D1] → [1].
	if !strings.Contains(rep, "Repeaters extend range [1]. Overclaim .") {
		t.Fatalf("citations not filtered/renumbered:\n%s", rep)
	}
	for _, want := range []string{"written_by: reporter", "report_model: claude-best", "## Validation", "## References"} {
		if !strings.Contains(rep, want) {
			t.Fatalf("report missing %q:\n%s", want, rep)
		}
	}
	if !strings.Contains(readFile(t, root, "04_Projects/metro.md"), "spend_usd: 0.0400") {
		t.Fatal("reporter call cost not counted")
	}
}

func TestRun_ReporterFailureKeepsDraft(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, reportErr: errors.New("llm: HTTP 529 overloaded")}
	r, root := setup(t, fl, twoDocs())
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	rep := readFile(t, root, "04_Projects/metro/research/report.md")
	if !strings.Contains(rep, "Body [1].") || !strings.Contains(rep, "written_by: researcher") || !strings.Contains(rep, `report_note: "reporter failed: llm: HTTP 529 overloaded"`) {
		t.Fatalf("draft fallback:\n%s", rep)
	}
	if !strings.Contains(readFile(t, root, "04_Projects/metro.md"), "reporter failed") {
		t.Fatal("reporter failure not logged")
	}
}

func TestStripUncited(t *testing.T) {
	got := stripUncited("a [D1] b [D2] c [D3]", []Finding{{Sources: []string{"D1", "D3"}}})
	if got != "a [D1] b  c [D3]" {
		t.Fatalf("got %q", got)
	}
}
