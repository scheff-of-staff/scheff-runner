package research

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-runner/internal/llm"
)

// schemaLog wraps the shared fake: it notes the schema each step asked
// for, and can cut one step's reply off at max_tokens.
type schemaLog struct {
	*fakeLLM
	asked  map[string][]string
	cutOff string
}

func stepOf(system string) string {
	switch {
	case strings.Contains(system, "clear enough to research"):
		return "clarify"
	case strings.Contains(system, "plan web searches"):
		return "plan"
	case strings.Contains(system, "You are the VALIDATOR"):
		return "validate"
	case strings.Contains(system, "This is a REVISION"):
		return "revise"
	case strings.Contains(system, "You are the REPORTER"):
		return "report"
	}
	return "synthesize"
}

func (s *schemaLog) JSON(ctx context.Context, model, system, user string, max int, schema llm.Schema) (llm.Reply, error) {
	step := stepOf(system)
	s.asked[step] = append(s.asked[step], schema.Name)
	if step == s.cutOff {
		return llm.Reply{CostUSD: 0.5, OutputTokens: max}, fmt.Errorf("llm: reply cut off at max_tokens (%d)", max)
	}
	return s.fakeLLM.JSON(ctx, model, system, user, max, schema)
}

const partialReview = `{"findings":[{"id":"F1","verdict":"supported"},{"id":"F2","verdict":"partial","notes":"Narrow it."}],"gaps":[],"overall":{"score":5,"summary":"x"}}`

// Every model call holds its reply to the schema of what it parses.
func TestEveryStepHoldsItsReplyToItsSchema(t *testing.T) {
	fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, cost: 0.01,
		validate: []string{partialReview,
			`{"findings":[{"id":"F1","verdict":"supported"},{"id":"F2","verdict":"supported"}],"gaps":[],"overall":{"score":8,"summary":"better"}}`},
		revise: twoFindings, report: `{"report_markdown":"Final [D1]."}`}
	log := &schemaLog{fakeLLM: fl, asked: map[string][]string{}}
	r, root := setup(t, fl, twoDocs())
	r.LLM = log
	withQuestions(t, r)
	setLevel(t, root, "standard")
	if err := r.Run(context.Background(), "metro"); err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"plan":       {"research_plan"},
		"clarify":    {"research_questions"},
		"synthesize": {"research_synthesis"},
		"validate":   {"research_validation", "research_validation"},
		"revise":     {"research_synthesis"},
		"report":     {"research_report"},
	}
	if !reflect.DeepEqual(log.asked, want) {
		t.Fatalf("schemas asked = %v\nwant %v", log.asked, want)
	}
}

// A reply cut off at its token limit costs money all the same: every
// step counts it toward the budget, and the run goes where it would for
// any other failure of that step.
func TestACutOffReplyCountsItsCostAtEveryStep(t *testing.T) {
	for _, tc := range []struct {
		step, level        string
		questions, reports bool
		validate           []string
		state, spend, log  string
	}{
		{step: "plan", level: "brief", state: "failed", spend: "0.5000", log: "failed at plan: llm: reply cut off at max_tokens (600)"},
		{step: "clarify", level: "brief", questions: true, state: "done", spend: "0.5300"},
		{step: "synthesize", level: "brief", state: "failed", spend: "0.5100", log: "failed at synthesize: llm: reply cut off at max_tokens (8000)"},
		{step: "validate", level: "brief", state: "done", spend: "0.5200", log: "validation failed: llm: reply cut off"},
		{step: "revise", level: "standard", validate: []string{partialReview}, state: "done", spend: "0.5300", log: "revision failed: llm: reply cut off"},
		{step: "report", level: "brief", reports: true, state: "done", spend: "0.5300", log: "reporter failed: llm: reply cut off"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			fl := &fakeLLM{plan: `{"queries":["q"]}`, synth: twoFindings, validate: tc.validate, report: `{"report_markdown":"Final [D1]."}`, cost: 0.01}
			r, root := setup(t, fl, twoDocs())
			r.LLM = &schemaLog{fakeLLM: fl, asked: map[string][]string{}, cutOff: tc.step}
			r.ReporterOff = !tc.reports
			if tc.questions {
				withQuestions(t, r)
			}
			setLevel(t, root, tc.level)
			_ = r.Run(context.Background(), "metro")
			master := readFile(t, root, "04_Projects/metro.md")
			for _, want := range []string{"research_status: " + tc.state, "spend_usd: " + tc.spend, tc.log} {
				if !strings.Contains(master, want) {
					t.Fatalf("project missing %q:\n%s", want, master)
				}
			}
		})
	}
}

var allSchemas = []llm.Schema{planSchema, questionsSchema, synthesisSchema, validationSchema, reportSchema}

// Each schema names exactly the fields its reply decodes into, with
// matching types, so a field added to a struct can't be left out of
// what the model is held to (or the other way round).
func TestSchemasMatchTheStructsTheyDecodeInto(t *testing.T) {
	for _, tc := range []struct {
		schema llm.Schema
		into   any
	}{
		{planSchema, planReply{}},
		{questionsSchema, questionsReply{}},
		{synthesisSchema, Synthesis{}},
		{validationSchema, Validation{}},
		{reportSchema, reportReply{}},
	} {
		matchStruct(t, tc.schema.Name, reflect.TypeOf(tc.into), parseSchema(t, tc.schema))
	}
}

// OpenAI's strict mode needs every object closed and every property
// required, and Anthropic's structured output accepts the same. Only
// plain keywords are used, so the gateway passes each schema on whole.
func TestSchemasAreClosedAndRequireEveryField(t *testing.T) {
	allowed := map[string]bool{"type": true, "properties": true, "required": true, "additionalProperties": true, "items": true, "enum": true, "description": true}
	var walk func(path string, node map[string]any)
	walk = func(path string, node map[string]any) {
		for k := range node {
			if !allowed[k] {
				t.Errorf("%s: keyword %q", path, k)
			}
		}
		switch node["type"] {
		case "object":
			props, _ := node["properties"].(map[string]any)
			var req []string
			for _, x := range asSlice(node["required"]) {
				s, _ := x.(string)
				req = append(req, s)
			}
			sort.Strings(req)
			if node["additionalProperties"] != false || len(props) == 0 || !reflect.DeepEqual(req, sortedKeys(props)) {
				t.Errorf("%s: closed=%v required=%v properties=%v", path, node["additionalProperties"], req, sortedKeys(props))
			}
			for name, sub := range props {
				m, _ := sub.(map[string]any)
				walk(path+"."+name, m)
			}
		case "array":
			items, _ := node["items"].(map[string]any)
			if items == nil {
				t.Errorf("%s: an array without items", path)
				return
			}
			walk(path+"[]", items)
		case "string":
			for _, v := range asSlice(node["enum"]) {
				if _, ok := v.(string); !ok {
					t.Errorf("%s: enum value %v", path, v)
				}
			}
		case "integer":
		default:
			t.Errorf("%s: type %v", path, node["type"])
		}
	}
	for _, s := range allSchemas {
		walk(s.Name, parseSchema(t, s))
	}
}

func parseSchema(t *testing.T, s llm.Schema) map[string]any {
	t.Helper()
	var node map[string]any
	if err := json.Unmarshal(s.Schema, &node); err != nil {
		t.Fatalf("%s: %v", s.Name, err)
	}
	return node
}

// matchStruct checks that node describes typ: an object with exactly
// the fields the JSON decoder fills, each of the matching type.
func matchStruct(t *testing.T, path string, typ reflect.Type, node map[string]any) {
	t.Helper()
	switch typ.Kind() {
	case reflect.Struct:
		props, _ := node["properties"].(map[string]any)
		if node["type"] != "object" || props == nil {
			t.Errorf("%s: want an object with properties, got %v", path, node)
			return
		}
		fields := map[string]reflect.Type{}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if !f.IsExported() || name == "-" {
				continue
			}
			if name == "" {
				name = f.Name
			}
			fields[name] = f.Type
		}
		if got, want := sortedKeys(props), sortedKeys(fields); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the schema has %v, the struct decodes %v", path, got, want)
		}
		for name, ft := range fields {
			if sub, ok := props[name].(map[string]any); ok {
				matchStruct(t, path+"."+name, ft, sub)
			}
		}
	case reflect.Slice:
		items, _ := node["items"].(map[string]any)
		if node["type"] != "array" || items == nil {
			t.Errorf("%s: want an array with items, got %v", path, node)
			return
		}
		matchStruct(t, path+"[]", typ.Elem(), items)
	case reflect.String:
		if node["type"] != "string" {
			t.Errorf("%s: want a string, got %v", path, node)
		}
	case reflect.Int:
		if node["type"] != "integer" {
			t.Errorf("%s: want an integer, got %v", path, node)
		}
	default:
		t.Errorf("%s: no schema rule for a %s", path, typ.Kind())
	}
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
