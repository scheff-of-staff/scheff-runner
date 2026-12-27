package research

// Run again: Retry puts a stopped project (failed, or parked on its
// budget) back in the queue. The next run keeps what the operator already
// answered, and a project that has spent its budget needs a higher one.

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const metroFile = "04_Projects/metro.md"

func usd(v float64) *float64 { return &v }

// setProject rewrites the fixture before a test: old, new pairs.
func setProject(t *testing.T, root string, pairs ...string) {
	t.Helper()
	path := filepath.Join(root, metroFile)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(pairs); i += 2 {
		if !strings.Contains(string(b), pairs[i]) {
			t.Fatalf("fixture has no %q", pairs[i])
		}
	}
	if err := os.WriteFile(path, []byte(strings.NewReplacer(pairs...).Replace(string(b))), 0o644); err != nil {
		t.Fatal(err)
	}
}

// lastLine is the Log's newest entry: the file's last line.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	return lines[len(lines)-1]
}

func asked(fl *fakeLLM, system string) int {
	n := 0
	for _, s := range fl.systems {
		if strings.Contains(s, system) {
			n++
		}
	}
	return n
}

func TestRetry_AFailedProjectRunsAgain(t *testing.T) {
	fl := &fakeLLM{planErr: errors.New("llm: HTTP 400: Invalid model name"), plan: `{"queries":["q one"]}`, synth: goodSynth, cost: 0.01}
	r, root := setup(t, fl, pairOfDocs())
	r.ReporterOff = true
	if err := r.Run(context.Background(), "metro"); err == nil {
		t.Fatal("the first run should fail")
	}
	if err := r.Retry("metro", nil); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, root, metroFile)
	for _, want := range []string{"research_status: requested\n", "\nstatus: active\n", "budget_usd: 1\n", "spend_usd: 0.0000\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("after Retry, missing %q:\n%s", want, got)
		}
	}
	if want := "- **2026-11-15T14:00:00Z** — runner: asked to run again (was failed)"; lastLine(got) != want {
		t.Fatalf("Log line = %q, want %q", lastLine(got), want)
	}

	fl.planErr = nil // the cause is fixed
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "research_status: done") {
		t.Fatalf("the second run didn't finish:\n%s", got)
	}
}

// The case that started this: the operator answered the researcher's
// questions, the run then failed, and running it again must not ask again.
func TestRetry_KeepsTheAnswersAlreadyGiven(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one"]}`, synth: "not JSON at all",
		clarify: `{"questions":["Which network?","Since when?"]}`, cost: 0.01}
	ff := pairOfDocs()
	r, root := setup(t, fl, ff)
	withQuestions(t, r)
	r.ReporterOff = true
	if err := r.Run(context.Background(), "metro"); err != nil { // stops to ask
		t.Fatal(err)
	}
	if err := r.Answer("metro", []string{"metro fibre", "2020"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(context.Background(), "metro"); err == nil {
		t.Fatal("the synthesis should fail")
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "research_status: failed") {
		t.Fatalf("not failed:\n%s", got)
	}

	if err := r.Retry("metro", nil); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "research_status: requested\n") || !strings.Contains(got, "questions_open: 0\n") {
		t.Fatalf("after Retry:\n%s", got)
	}
	fl.synth = goodSynth
	before := asked(fl, "clear enough to research")
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if asked(fl, "clear enough to research") != before {
		t.Fatal("the run asked the operator's questions a second time")
	}
	if !strings.Contains(ff.got.Directive, "metro fibre") || !strings.Contains(ff.got.Directive, "2020") {
		t.Fatalf("the answers didn't reach the run: %q", ff.got.Directive)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "research_status: done") {
		t.Fatalf("not done:\n%s", got)
	}
}

func TestRetry_AParkedProjectNeedsABudgetAboveItsSpend(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, cost: 2.5}
	r, root := setup(t, fl, pairOfDocs())
	r.ValidationOff, r.ReporterOff = true, true
	if err := r.Run(context.Background(), "metro"); !errors.Is(err, ErrBudget) {
		t.Fatalf("the first run should park on its budget: %v", err)
	}
	parked := readFile(t, root, metroFile) // spent 2.50 of a budget of 1
	if !strings.Contains(parked, "research_status: parked-budget") || !strings.Contains(lastLine(parked), "Run it again with a higher budget") {
		t.Fatalf("parked project:\n%s", parked)
	}
	for name, budget := range map[string]*float64{"no budget": nil, "less than the spend": usd(2), "the spend itself": usd(2.5)} {
		err := r.Retry("metro", budget)
		if err == nil {
			t.Fatalf("%s: queued a project that would park again at once", name)
		}
		if !strings.Contains(err.Error(), "$2.50") {
			t.Fatalf("%s: the refusal doesn't say what was spent: %v", name, err)
		}
		if got := readFile(t, root, metroFile); got != parked {
			t.Fatalf("%s: a refused retry changed the project:\n%s", name, got)
		}
	}

	if err := r.Retry("metro", usd(10)); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, root, metroFile)
	for _, want := range []string{"research_status: requested\n", "\nstatus: active\n", "budget_usd: 10\n", "spend_usd: 2.5000\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("after Retry, missing %q:\n%s", want, got)
		}
	}
	if want := "- **2026-11-15T14:00:00Z** — runner: asked to run again (was parked-budget); budget now $10.00 (was $1.00)"; lastLine(got) != want {
		t.Fatalf("Log line = %q, want %q", lastLine(got), want)
	}
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	// 2.50 carried over, then the plan and the synthesis at 2.50 each.
	if got := readFile(t, root, metroFile); !strings.Contains(got, "research_status: done") || !strings.Contains(got, "spend_usd: 7.5000") {
		t.Fatalf("the second run didn't finish on the new budget:\n%s", got)
	}
}

func TestRetry_RefusesAProjectThatHasNotStopped(t *testing.T) {
	for _, state := range []string{"requested", "researching", "reporting", "validating", "revising", "awaiting-input", "done", "", "FAILED", "failed-ish"} {
		r, root := setup(t, &fakeLLM{}, &fakeForager{})
		setProject(t, root, "research_status: requested", "research_status: "+state)
		before := readFile(t, root, metroFile)
		err := r.Retry("metro", usd(50))
		if err == nil {
			t.Fatalf("%q: queued a project that hasn't stopped", state)
		}
		if state != "" && !strings.Contains(err.Error(), "it is "+state) {
			t.Fatalf("%q: the refusal doesn't name the state: %v", state, err)
		}
		if got := readFile(t, root, metroFile); got != before {
			t.Fatalf("%q: a refused retry changed the project:\n%s", state, got)
		}
	}
}

func TestRetry_BudgetLimits(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed")
	before := readFile(t, root, metroFile)
	for _, bad := range []float64{0, -5, MaxBudgetUSD + 0.01, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := r.Retry("metro", usd(bad)); err == nil {
			t.Fatalf("accepted a budget of %v", bad)
		}
		if got := readFile(t, root, metroFile); got != before {
			t.Fatalf("budget %v: a refused retry changed the project:\n%s", bad, got)
		}
	}
	if err := r.Retry("metro", usd(MaxBudgetUSD)); err != nil {
		t.Fatalf("the most a budget can be was refused: %v", err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "budget_usd: 100\n") || !strings.Contains(lastLine(got), "budget now $100.00 (was $1.00)") {
		t.Fatalf("budget not written:\n%s", got)
	}
}

func TestRetry_ABudgetInCentsIsWrittenAsGiven(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed")
	if err := r.Retry("metro", usd(12.5)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "budget_usd: 12.5\n") || !strings.Contains(lastLine(got), "budget now $12.50 (was $1.00)") {
		t.Fatalf("budget not written as given:\n%s", got)
	}
}

func TestRetry_TheSameBudgetIsNotAChange(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed")
	if err := r.Retry("metro", usd(1)); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, root, metroFile)
	if strings.Contains(lastLine(got), "budget") || !strings.HasSuffix(lastLine(got), "asked to run again (was failed)") {
		t.Fatalf("Log line = %q", lastLine(got))
	}
	if strings.Count(got, "budget_usd:") != 1 || !strings.Contains(got, "budget_usd: 1\n") {
		t.Fatalf("budget rewritten:\n%s", got)
	}
}

// A failed project can have spent its budget too (a write that failed at
// the end, say): the next run would park before its first call.
func TestRetry_AFailedProjectAtItsBudgetNeedsMore(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed", "spend_usd: 0", "spend_usd: 1.0000")
	before := readFile(t, root, metroFile)
	if err := r.Retry("metro", nil); err == nil || !strings.Contains(err.Error(), "$1.00") {
		t.Fatalf("queued a project that would park at once: %v", err)
	}
	if got := readFile(t, root, metroFile); got != before {
		t.Fatalf("a refused retry changed the project:\n%s", got)
	}
	if err := r.Retry("metro", usd(1.01)); err != nil {
		t.Fatal(err)
	}
}

func TestRetry_AProjectWithoutACapNeedsNoBudget(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed", "budget_usd: 1", "budget_usd: 0", "spend_usd: 0", "spend_usd: 3.0000")
	if err := r.Retry("metro", nil); err != nil {
		t.Fatalf("a project with no cap was refused: %v", err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "budget_usd: 0\n") || !strings.Contains(got, "research_status: requested\n") {
		t.Fatalf("after Retry:\n%s", got)
	}
}

func TestRetry_AFirstCapSaysThereWasNone(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed", "budget_usd: 1", "budget_usd: 0", "spend_usd: 0", "spend_usd: 3.0000")
	if err := r.Retry("metro", usd(3)); err == nil {
		t.Fatal("accepted a first cap at what was already spent")
	}
	if err := r.Retry("metro", usd(5)); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, metroFile); !strings.Contains(got, "budget_usd: 5\n") || !strings.HasSuffix(lastLine(got), "budget now $5.00 (was none)") {
		t.Fatalf("after Retry:\n%s", got)
	}
}

// Past the most a budget can be there is no budget to ask for, so the
// refusal says that instead of asking for one.
func TestRetry_SpendAtTheMostABudgetCanBe(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: parked-budget", "budget_usd: 1", "budget_usd: 100", "spend_usd: 0", "spend_usd: 100.2000")
	for _, budget := range []*float64{nil, usd(100)} {
		err := r.Retry("metro", budget)
		if err == nil || !strings.Contains(err.Error(), "$100.20") || !strings.Contains(err.Error(), "at most $100") {
			t.Fatalf("refusal = %v", err)
		}
	}
}

func TestRetry_UnknownProjects(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	notes := filepath.Join(root, "04_Projects", "notes.md")
	plain := "---\ntype: project\nstatus: paused\nresearch_status: failed\n---\n\n# Notes\n"
	if err := os.WriteFile(notes, []byte(plain), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"nope", "notes", "../04_Projects/metro", "", "Metro"} {
		err := r.Retry(slug, nil)
		if err == nil {
			t.Fatalf("%q: queued", slug)
		}
		if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "04_Projects") {
			t.Fatalf("%q: the refusal names a path on the server: %v", slug, err)
		}
	}
	if b, _ := os.ReadFile(notes); string(b) != plain {
		t.Fatalf("a project that isn't research was changed:\n%s", b)
	}
}

// A vault that can't be written: the refusal says so and names no path.
func TestRetry_AFailedWriteNamesNoPath(t *testing.T) {
	r, root := setup(t, &fakeLLM{}, &fakeForager{})
	setProject(t, root, "research_status: requested", "research_status: failed")
	// The vault writes through a temporary file beside the project; a
	// directory in its place fails the write for any user, root included.
	if err := os.Mkdir(filepath.Join(root, metroFile+".tmp-runner"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, root, metroFile)
	err := r.Retry("metro", nil)
	if err == nil {
		t.Fatal("a write that failed was reported as done")
	}
	if strings.Contains(err.Error(), root) || strings.Contains(err.Error(), "04_Projects") {
		t.Fatalf("the refusal names a path on the server: %v", err)
	}
	if got := readFile(t, root, metroFile); got != before {
		t.Fatalf("the project changed:\n%s", got)
	}
}
