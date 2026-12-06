package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/scheff-of-staff/scheff-runner/internal/research"
)

type fakeQA struct {
	open     map[string]research.Round
	answered map[string][]string
}

func (f *fakeQA) OpenQuestions(slug string) (research.Round, error) {
	if r, ok := f.open[slug]; ok {
		return r, nil
	}
	return research.Round{}, errors.New("no open questions")
}

func (f *fakeQA) Answer(slug string, answers []string) error {
	r, ok := f.open[slug]
	if !ok || len(answers) != len(r.Questions) {
		return errors.New("refused")
	}
	f.answered[slug] = answers
	delete(f.open, slug)
	return nil
}

func (f *fakeQA) Waiting() []string {
	var out []string
	for s := range f.open {
		out = append(out, s)
	}
	return out
}

func setup() (*fakeQA, *[]string, http.Handler) {
	qa := &fakeQA{open: map[string]research.Round{"metro": {Stage: "clarify", Questions: []string{"Which?", "When?"}}},
		answered: map[string][]string{}}
	var queued []string
	mux := http.NewServeMux()
	Questions{QA: qa, Enqueue: func(s string) bool { queued = append(queued, s); return true },
		Tokens: []string{"main-token", "answer-token"}, Titles: func(s string) string { return "Metro" }}.Register(mux)
	return qa, &queued, mux
}

func call(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-Runner-Token", token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func TestQuestionsNeedAToken(t *testing.T) {
	_, _, h := setup()
	for _, tok := range []string{"", "wrong"} {
		if w := call(h, "GET", "/questions", tok, ""); w.Code != 401 {
			t.Fatalf("token %q: %d", tok, w.Code)
		}
	}
	for _, tok := range []string{"main-token", "answer-token"} {
		if w := call(h, "GET", "/questions", tok, ""); w.Code != 200 {
			t.Fatalf("token %q: %d", tok, w.Code)
		}
	}
}

func TestListAndOne(t *testing.T) {
	_, _, h := setup()
	w := call(h, "GET", "/questions", "answer-token", "")
	var list struct {
		Waiting []struct {
			Slug, Title, Stage string
			Questions          []string
		} `json:"waiting"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Waiting) != 1 || list.Waiting[0].Title != "Metro" || len(list.Waiting[0].Questions) != 2 {
		t.Fatalf("list: %s", w.Body)
	}
	if w := call(h, "GET", "/questions/metro", "answer-token", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "When?") {
		t.Fatalf("one: %d %s", w.Code, w.Body)
	}
	if w := call(h, "GET", "/questions/other", "answer-token", ""); w.Code != 404 {
		t.Fatalf("missing: %d", w.Code)
	}
}

func TestAnswerRequeues(t *testing.T) {
	qa, queued, h := setup()
	if w := call(h, "POST", "/answer", "answer-token", `{"slug":"metro","answers":["only one"]}`); w.Code != 409 {
		t.Fatalf("wrong count: %d %s", w.Code, w.Body)
	}
	if w := call(h, "POST", "/answer", "answer-token", `{"slug":"../x","answers":["a"]}`); w.Code != 400 {
		t.Fatalf("bad slug: %d", w.Code)
	}
	if w := call(h, "POST", "/answer", "answer-token", `{"slug":"metro","answers":["metro","2020"]}`); w.Code != 200 {
		t.Fatalf("answer: %d %s", w.Code, w.Body)
	}
	if strings.Join(qa.answered["metro"], ",") != "metro,2020" || len(*queued) != 1 {
		t.Fatalf("not recorded or queued: %v %v", qa.answered, *queued)
	}
}

func TestAnswerTokenMustDifferFromTheJobToken(t *testing.T) {
	if tok, why := AnswerToken("job-token-123456", "job-token-123456"); tok != "" || why == "" {
		t.Fatalf("same as RUNNER_TOKEN accepted: %q %q", tok, why)
	}
	if tok, why := AnswerToken("job-token-123456", ""); tok != "" || why == "" {
		t.Fatalf("empty: %q %q", tok, why)
	}
	if tok, why := AnswerToken("job-token-123456", "answer-token-789"); tok != "answer-token-789" || why != "" {
		t.Fatalf("good token refused: %q %q", tok, why)
	}
}
