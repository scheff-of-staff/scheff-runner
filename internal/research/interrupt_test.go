package research

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/llm"
)

// A run in flight when the runner is told to stop. A validator or a
// reporter that fails normally leaves the researcher's draft standing,
// so a stop in those stages used to finish the project as done with a
// draft nobody had reviewed, and done can't be run again. A stopped run
// now ends failed, with a Log line that says so.

// The phrase in each stage's system prompt that tells the calls apart.
const (
	atPlan     = "plan web searches"
	atValidate = "You are the VALIDATOR"
	atRevise   = "This is a REVISION"
	atReport   = "You are the REPORTER"
)

// stoppingLLM is the model client of a runner that is told to stop
// mid-run: when the first call for one stage arrives, stop() ends the
// run's context, and from then on every call answers the way an HTTP
// client does on an ended context, with the context's error.
type stoppingLLM struct {
	*fakeLLM
	at      string
	stop    func()
	stopped bool
}

func (s *stoppingLLM) JSON(ctx context.Context, model, system, user string, maxTokens int, schema llm.Schema) (llm.Reply, error) {
	if !s.stopped && strings.Contains(system, s.at) {
		s.stopped = true
		s.stop()
	}
	if s.stopped {
		if err := ctx.Err(); err != nil {
			return llm.Reply{}, fmt.Errorf("llm: %w", err)
		}
	}
	return s.fakeLLM.JSON(ctx, model, system, user, maxTokens, schema)
}

// stopAt runs metro on a runner that is told to stop when the stage's
// first call arrives.
func stopAt(r *Researcher, fl *fakeLLM, stage string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.LLM = &stoppingLLM{fakeLLM: fl, at: stage, stop: cancel}
	return r.Run(ctx, "metro")
}

// assertInterrupted checks what a stopped run leaves behind: a failed
// project (which Run again takes), the Log saying where it stopped, and
// nothing passed off as a result.
func assertInterrupted(t *testing.T, root, stage string, err error) {
	t.Helper()
	if err == nil {
		t.Error("Run returned no error")
	}
	master := readFile(t, root, "04_Projects/metro.md")
	for _, want := range []string{
		"\nresearch_status: failed\n", "\nstatus: paused\n",
		"- **2026-11-15T14:00:00Z** — runner: interrupted at " + stage + ": the runner was stopping. Run it again.\n",
	} {
		if !strings.Contains(master, want) {
			t.Errorf("master missing %q", want)
		}
	}
	for _, not := range []string{"runner: done", "runner: failed at", "context canceled", "\nreport:", "\nvalidated:"} {
		if strings.Contains(master, not) {
			t.Errorf("master has %q", not)
		}
	}
	if t.Failed() {
		t.Logf("master:\n%s", master)
	}
	for _, rel := range []string{"04_Projects/metro/research/report.md", "04_Projects/metro/research/findings"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err == nil {
			t.Errorf("%s was written", rel)
		}
	}
}

const needsRevision = `{"findings":[{"id":"F1","verdict":"supported"},{"id":"F2","verdict":"partial","notes":"Narrow it."}],"gaps":[],"overall":{"score":5,"summary":"x"}}`

func TestRun_StoppedWhileValidating_FailsInsteadOfPassingOffTheDraft(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, report: "## Summary\nx [D1]", cost: 0.01}
	r, root := setup(t, fl, twoDocs())

	err := stopAt(r, fl, atValidate)

	assertInterrupted(t, root, "validate", err)
	if fl.reportPrompt != "" {
		t.Error("the reporter was asked after the stop")
	}
	// The plan and the synthesis were paid for; the count is kept.
	if master := readFile(t, root, "04_Projects/metro.md"); !strings.Contains(master, "\nspend_usd: 0.0200\n") {
		t.Errorf("spend not kept:\n%s", master)
	}
}

func TestRun_StoppedWhileRevising_Fails(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, revise: twoFindings, validate: []string{needsRevision}, cost: 0.01}
	r, root := setup(t, fl, twoDocs())
	setLevel(t, root, "standard") // one revision round

	err := stopAt(r, fl, atRevise)

	assertInterrupted(t, root, "revise", err)
	if fl.validateCalls != 1 {
		t.Errorf("validator calls = %d, want the one before the stop", fl.validateCalls)
	}
}

func TestRun_StoppedWhileReporting_Fails(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, report: "## Summary\nx [D1]", cost: 0.01}
	r, root := setup(t, fl, twoDocs())

	err := stopAt(r, fl, atReport)

	assertInterrupted(t, root, "report", err)
}

// A stop in a stage whose failure already fails the run: the Log says
// the run was interrupted, not that the model call failed.
func TestRun_StoppedWhilePlanning_SaysInterrupted(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings}
	r, root := setup(t, fl, twoDocs())

	err := stopAt(r, fl, atPlan)

	assertInterrupted(t, root, "plan", err)
}

// answeredDisagreements takes metro to the point where the operator has
// answered the validator's disagreements: the next run revises once,
// validates once more and reports.
func answeredDisagreements(t *testing.T) (*Researcher, *fakeLLM, string) {
	t.Helper()
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, revise: goodSynth,
		validate: []string{disputedValidation}, report: "## Summary\nx [D1]", cost: 0.01}
	r, root := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if err := r.Answer("metro", []string{"keep it, lab results count", "skip it", "skip it"}); err != nil {
		t.Fatal(err)
	}
	return r, fl, root
}

func TestResume_StoppedWhileRevising_FailsAndKeepsTheAnswers(t *testing.T) {
	r, fl, root := answeredDisagreements(t)

	err := stopAt(r, fl, atRevise)

	assertInterrupted(t, root, "revise", err)

	// Run again: the next run still has the operator's answers.
	r.LLM = fl
	if err := r.Retry("metro", nil); err != nil {
		t.Fatal(err)
	}
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "\nresearch_status: done\n") || !strings.Contains(master, "runner: resuming with the operator's answers") {
		t.Fatalf("not finished from the answers:\n%s", master)
	}
	last := ""
	for i, sys := range fl.systems {
		if strings.Contains(sys, atRevise) {
			last = fl.prompts[i]
		}
	}
	if !strings.Contains(last, "lab results count") {
		t.Errorf("the answers are not in the revision prompt:\n%s", last)
	}
}

func TestResume_StoppedWhileValidating_Fails(t *testing.T) {
	r, fl, root := answeredDisagreements(t)

	err := stopAt(r, fl, atValidate)

	assertInterrupted(t, root, "validate", err)
}

// A run that outlives its time limit while its findings are reviewed
// keeps its outcome: the draft is written, marked as not validated.
// Only a runner that is stopping interrupts a run.
func TestRun_ATimeLimitDuringValidationStillKeepsTheDraft(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01}
	r, root := setup(t, fl, twoDocs())
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Minute))
	defer cancel()
	r.LLM = &stoppingLLM{fakeLLM: fl, at: atValidate, stop: func() {}}

	if err := r.Run(ctx, "metro"); err != nil {
		t.Fatal(err)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	for _, want := range []string{"\nresearch_status: done\n", "\nvalidated: false\n", "validation failed: llm: context deadline exceeded", "reporter failed: llm: context deadline exceeded"} {
		if !strings.Contains(master, want) {
			t.Errorf("master missing %q:\n%s", want, master)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "04_Projects/metro/research/report.md")); err != nil {
		t.Error("the draft report was not written")
	}
}

// Out of budget is still out of budget on a runner that is stopping:
// the project parks, so Run again asks for a higher budget.
func TestRun_OverBudgetParksEvenWhenStopping(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings}
	r, root := setup(t, fl, twoDocs())
	if err := r.Vault.SetFields("metro", map[string]string{"spend_usd": "1"}, ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := r.Run(ctx, "metro"); err == nil {
		t.Fatal("no error")
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "\nresearch_status: parked-budget\n") || !strings.Contains(master, "runner: parked at plan") || strings.Contains(master, "interrupted") {
		t.Errorf("not parked:\n%s", master)
	}
}
