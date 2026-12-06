package research

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-runner/internal/forager"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

func withQuestions(t *testing.T, r *Researcher) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	r.Questions = true
	r.StateDir = dir
	return dir
}

func pairOfDocs() *fakeForager {
	return &fakeForager{res: &forager.Result{Docs: []forager.Doc{
		doc("https://a.example/1", "Alpha", 0.6), doc("https://b.example/2", "Beta", 0.9)}}}
}

func TestClarify_PausesBeforeGathering(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one"]}`, synth: goodSynth,
		clarify: `{"questions":["Which network, metro or long-haul?","Since what year?","x","too many"]}`, cost: 0.01}
	ff := pairOfDocs()
	r, root := setup(t, fl, ff)
	dir := withQuestions(t, r)
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if ff.got.ID != "" {
		t.Fatal("gathered before the questions were answered")
	}
	master := readFile(t, root, "04_Projects/metro.md")
	for _, want := range []string{"research_status: awaiting-input", "\nstatus: active", "questions_open: 3", "runner: waiting for answers to 3 question(s)"} {
		if !strings.Contains(master, want) {
			t.Fatalf("master missing %q:\n%s", want, master)
		}
	}
	qs := readFile(t, root, "04_Projects/metro/research/questions.md")
	if !strings.Contains(qs, "Which network, metro or long-haul?") || strings.Contains(qs, "too many") {
		t.Fatalf("questions.md:\n%s", qs)
	}
	st, err := os.Stat(filepath.Join(dir, "metro.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("saved state: %v %v", err, st)
	}
	got, err := r.OpenQuestions("metro")
	if err != nil || len(got.Questions) != 3 || got.Stage != "clarify" {
		t.Fatalf("OpenQuestions = %+v, %v", got, err)
	}
}

func TestAnswer_ResumesWithTheAnswersInThePrompts(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one"]}`, synth: goodSynth,
		clarify: `{"questions":["Which network?","Since when?"]}`, cost: 0.01}
	ff := pairOfDocs()
	r, root := setup(t, fl, ff)
	dir := withQuestions(t, r)
	r.ReporterOff = true
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if err := r.Answer("metro", []string{"metro fibre", "2020"}); err != nil {
		t.Fatal(err)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: requested") || !strings.Contains(master, "answered 2 question(s)") {
		t.Fatalf("after answer:\n%s", master)
	}
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ff.got.Directive, "metro fibre") {
		t.Fatalf("answers not in the gather request: %q", ff.got.Directive)
	}
	synthPrompt := fl.prompts[len(fl.prompts)-1]
	if !strings.Contains(synthPrompt, "Since when?") || !strings.Contains(synthPrompt, "2020") {
		t.Fatalf("answers not in the synthesis prompt:\n%s", synthPrompt)
	}
	master = readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: done") || !strings.Contains(master, "questions_open: 0") {
		t.Fatalf("not done:\n%s", master)
	}
	qs := readFile(t, root, "04_Projects/metro/research/questions.md")
	if !strings.Contains(qs, "**Answer:** metro fibre") {
		t.Fatalf("answers not recorded:\n%s", qs)
	}
	if _, err := os.Stat(filepath.Join(dir, "metro.json")); !os.IsNotExist(err) {
		t.Fatal("saved state kept after done")
	}
}

func TestAnswer_Refusals(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, clarify: `{"questions":["One?","Two?"]}`}
	r, _ := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	if err := r.Answer("metro", []string{"a", "b"}); err == nil {
		t.Fatal("answered a project that isn't waiting")
	}
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]string{{"only one"}, {"a", "b", "c"}, {"a", strings.Repeat("x", 4001)}} {
		if err := r.Answer("metro", bad); err == nil {
			t.Fatalf("accepted %d answers", len(bad))
		}
	}
	if err := r.Answer("../x", []string{"a", "b"}); err == nil {
		t.Fatal("accepted a bad slug")
	}
}

const disputedValidation = `{"findings":[{"id":"F1","verdict":"partial","classification":"relevant","confidence":"low","notes":"D1 only covers lab links"}],
 "gaps":["cost per kilometre","a second gap","a third gap"],"overall":{"score":5,"summary":"thin"}}`

func TestDisagreements_PauseWhenRevisionsRunOut(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, validate: []string{disputedValidation}, report: "## Summary\nx [D1]", cost: 0.01}
	r, root := setup(t, fl, pairOfDocs()) // brief: no revision rounds
	withQuestions(t, r)
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if fl.reportPrompt != "" {
		t.Fatal("reported before the disagreements were answered")
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: awaiting-input") {
		t.Fatalf("not waiting:\n%s", master)
	}
	got, err := r.OpenQuestions("metro")
	if err != nil || got.Stage != "disagreements" || len(got.Questions) != 3 {
		t.Fatalf("OpenQuestions = %+v, %v", got, err)
	}
	if !strings.Contains(got.Questions[0], "Repeaters extend range") || !strings.Contains(got.Questions[0], "lab links") {
		t.Fatalf("question from the verdict: %q", got.Questions[0])
	}
	if !strings.Contains(got.Questions[1], "cost per kilometre") {
		t.Fatalf("question from a gap: %q", got.Questions[1])
	}
}

func TestDisagreements_ResumeRevisesOnceThenReports(t *testing.T) {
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
	before := fl.validateCalls
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if fl.validateCalls != before+1 {
		t.Fatalf("validator calls after resume = %d, want 1", fl.validateCalls-before)
	}
	revisePrompt := ""
	for i, s := range fl.systems {
		if strings.Contains(s, "This is a REVISION") {
			revisePrompt = fl.prompts[i]
		}
	}
	if !strings.Contains(revisePrompt, "lab results count") {
		t.Fatalf("answers not in the revision prompt:\n%s", revisePrompt)
	}
	master := readFile(t, root, "04_Projects/metro.md")
	if !strings.Contains(master, "research_status: done") || fl.reportPrompt == "" {
		t.Fatalf("not reported:\n%s", master)
	}
}

func TestClarify_FailsOpen(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, clarify: `not json`}
	ff := pairOfDocs()
	r, root := setup(t, fl, ff)
	withQuestions(t, r)
	r.ReporterOff = true
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if ff.got.ID == "" || !strings.Contains(readFile(t, root, "04_Projects/metro.md"), "research_status: done") {
		t.Fatal("a broken clarify check stopped the run")
	}
}

func TestAtMostTwoPauses(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, revise: goodSynth,
		clarify: `{"questions":["Which?"]}`, validate: []string{disputedValidation}, report: "## Summary\nx [D1]"}
	r, root := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	steps := []func() error{
		func() error { return r.Run(context.Background(), "metro") }, // pause 1: clarify
		func() error { return r.Answer("metro", []string{"metro"}) },
		func() error { return r.Run(context.Background(), "metro") }, // pause 2: disagreements
		func() error { return r.Answer("metro", []string{"a", "b", "c"}) },
		func() error { return r.Run(context.Background(), "metro") }, // no third pause
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	if !strings.Contains(readFile(t, root, "04_Projects/metro.md"), "research_status: done") {
		t.Fatal("asked a third time")
	}
	qs := readFile(t, root, "04_Projects/metro/research/questions.md")
	if strings.Count(qs, "## Round") != 2 {
		t.Fatalf("questions.md rounds:\n%s", qs)
	}
}

func TestQuestionsOffChangesNothing(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, clarify: `{"questions":["Never asked?"]}`}
	r, root := setup(t, fl, pairOfDocs())
	r.ReporterOff = true
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	for _, s := range fl.systems {
		if strings.Contains(s, "clear enough to research") {
			t.Fatal("clarify check ran with questions off")
		}
	}
	if _, err := os.Stat(filepath.Join(root, vaultfs.ProjectsDir, "metro", "research", "questions.md")); !os.IsNotExist(err) {
		t.Fatal("questions.md written with questions off")
	}
}

func TestWaitingListsOnlyOpenRounds(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, clarify: `{"questions":["Which?"]}`}
	r, _ := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	if got := r.Waiting(); len(got) != 0 {
		t.Fatalf("before: %v", got)
	}
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if got := r.Waiting(); len(got) != 1 || got[0] != "metro" {
		t.Fatalf("waiting: %v", got)
	}
	if err := r.Answer("metro", []string{"metro"}); err != nil {
		t.Fatal(err)
	}
	if got := r.Waiting(); len(got) != 0 {
		t.Fatalf("after answering: %v", got)
	}
}

func TestAnswerLimitCountsCharactersNotBytes(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: goodSynth, clarify: `{"questions":["One?"]}`}
	r, _ := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	if err := r.Answer("metro", []string{strings.Repeat("é", 900)}); err != nil {
		t.Fatalf("900 accented characters refused: %v", err)
	}
}
