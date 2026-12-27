package research

import (
	"context"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-runner/internal/llm"
)

// Every model call of a run carries the run's usage labels: the service,
// the kind, the project and the stage as tags, and one session per run,
// so the gateway's spend log reads per project, per run and per stage.
// The gather request carries the same labels to forager.

// labelLLM records the labels each model call was made with, then answers
// like the scripted fake.
type labelLLM struct {
	inner *fakeLLM
	seen  []llm.Labels
}

func (l *labelLLM) JSON(ctx context.Context, model, system, user string, max int, schema llm.Schema) (llm.Reply, error) {
	l.seen = append(l.seen, llm.LabelsFrom(ctx))
	return l.inner.JSON(ctx, model, system, user, max, schema)
}

func stages(seen []llm.Labels) []string {
	var out []string
	for _, l := range seen {
		stage := "-"
		for _, tag := range l.Tags {
			if s, ok := strings.CutPrefix(tag, "stage:"); ok {
				stage = s
			}
		}
		out = append(out, stage)
	}
	return out
}

const metroSession = "research/metro/20261115T140000Z"

func assertLabelled(t *testing.T, seen []llm.Labels, wantStages string) {
	t.Helper()
	if got := strings.Join(stages(seen), ","); got != wantStages {
		t.Errorf("stages = %q, want %q", got, wantStages)
	}
	for i, l := range seen {
		if got := strings.Join(l.Tags, ","); !strings.HasPrefix(got, "service:runner,kind:research,project:metro,stage:") || strings.Count(got, "stage:") != 1 {
			t.Errorf("call %d tags = %q", i, got)
		}
		if l.Session != metroSession {
			t.Errorf("call %d session = %q, want %q", i, l.Session, metroSession)
		}
	}
}

func TestRun_LabelsEveryModelCallAndTheGatherRequest(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one"]}`, synth: goodSynth, cost: 0.01}
	ff := twoDocs()
	r, _ := setup(t, fl, ff)
	r.ReporterOff = true
	rec := &labelLLM{inner: fl}
	r.LLM = rec
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	assertLabelled(t, rec.seen, "plan,synthesize,validate")
	if got := strings.Join(ff.got.Tags, ","); got != "service:runner,kind:research,project:metro" {
		t.Errorf("gather tags = %q", got)
	}
	if ff.got.Session != metroSession {
		t.Errorf("gather session = %q", ff.got.Session)
	}
}

func TestRun_LabelsTheReportStage(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01,
		validate: []string{`{"findings":[{"id":"F1","verdict":"supported","classification":"relevant"},
		  {"id":"F2","verdict":"unsupported","classification":"relevant","notes":"Not in D2."}],"gaps":["cost"],"overall":{"score":6,"summary":"x"}}`},
		report: `{"report_markdown":"## Answer\nRepeaters extend range [D1]."}`}
	r, _ := setup(t, fl, twoDocs())
	rec := &labelLLM{inner: fl}
	r.LLM = rec
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	assertLabelled(t, rec.seen, "plan,synthesize,validate,report")
}

func TestRun_LabelsTheReviseStage(t *testing.T) {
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
	r.ReporterOff = true
	setLevel(t, root, "standard")
	rec := &labelLLM{inner: fl}
	r.LLM = rec
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	assertLabelled(t, rec.seen, "plan,synthesize,validate,revise,validate")
}

func TestRun_LabelsTheClarifyStage(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q one"]}`, synth: goodSynth,
		clarify: `{"questions":["Which network, metro or long-haul?"]}`, cost: 0.01}
	r, _ := setup(t, fl, pairOfDocs())
	withQuestions(t, r)
	rec := &labelLLM{inner: fl}
	r.LLM = rec
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	// Plan, then the clarify check, then the pause: nothing gathered yet.
	assertLabelled(t, rec.seen, "plan,clarify")
}
