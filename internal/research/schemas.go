package research

import (
	"encoding/json"

	"github.com/scheff-of-staff/scheff-runner/internal/llm"
)

// What each model call must return. The gateway holds every reply to
// its schema, so a long report can't come back as broken JSON (a stray
// quote in report_markdown used to fail a whole run at synthesis).
//
// The structs the replies decode into are the source of truth: a test
// checks that each schema names exactly their fields. Every object is
// closed and requires all its properties (OpenAI's strict mode; Claude
// accepts the same), and properties are listed in the order the prompts
// describe them, which is the order the model writes them in.

// planReply is the planner's reply.
type planReply struct {
	Queries []string `json:"queries"`
}

// questionsReply is the clarity check's reply.
type questionsReply struct {
	Questions []string `json:"questions"`
}

// reportReply is the reporter's reply.
type reportReply struct {
	Report string `json:"report_markdown"`
}

var planSchema = llm.Schema{Name: "research_plan", Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "queries": {"type": "array", "items": {"type": "string"}}
  },
  "required": ["queries"],
  "additionalProperties": false
}`)}

var questionsSchema = llm.Schema{Name: "research_questions", Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "questions": {"type": "array", "items": {"type": "string"}}
  },
  "required": ["questions"],
  "additionalProperties": false
}`)}

// synthesisSchema is the researcher's reply, first draft or revision.
var synthesisSchema = llm.Schema{Name: "research_synthesis", Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "summary": {"type": "string"},
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "title": {"type": "string"},
          "claim": {"type": "string"},
          "evidence": {"type": "string"},
          "sources": {"type": "array", "items": {"type": "string"}},
          "confidence": {"type": "string", "enum": ["high", "medium", "low"]},
          "classification": {"type": "string", "enum": ["relevant", "complementary", "spurious-noted"]}
        },
        "required": ["title", "claim", "evidence", "sources", "confidence", "classification"],
        "additionalProperties": false
      }
    },
    "report_markdown": {"type": "string"}
  },
  "required": ["summary", "findings", "report_markdown"],
  "additionalProperties": false
}`)}

var validationSchema = llm.Schema{Name: "research_validation", Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "findings": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "id": {"type": "string"},
          "verdict": {"type": "string", "enum": ["supported", "partial", "unsupported"]},
          "classification": {"type": "string", "enum": ["relevant", "complementary", "spurious-noted", "irrelevant"]},
          "confidence": {"type": "string", "enum": ["high", "medium", "low"]},
          "notes": {"type": "string"}
        },
        "required": ["id", "verdict", "classification", "confidence", "notes"],
        "additionalProperties": false
      }
    },
    "gaps": {"type": "array", "items": {"type": "string"}},
    "overall": {
      "type": "object",
      "properties": {
        "score": {"type": "integer"},
        "summary": {"type": "string"}
      },
      "required": ["score", "summary"],
      "additionalProperties": false
    }
  },
  "required": ["findings", "gaps", "overall"],
  "additionalProperties": false
}`)}

var reportSchema = llm.Schema{Name: "research_report", Schema: json.RawMessage(`{
  "type": "object",
  "properties": {
    "report_markdown": {"type": "string"}
  },
  "required": ["report_markdown"],
  "additionalProperties": false
}`)}
