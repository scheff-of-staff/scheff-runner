// Package api holds the runner's HTTP handlers beside /jobs and /status:
// the questions the researcher is waiting on and the operator's answers
// (R4), the housekeeper's summary, and Run again (retry.go).
package api

import (
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"sort"

	"github.com/scheff-of-staff/scheff-runner/internal/research"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// QA is what the handlers need from the researcher.
type QA interface {
	OpenQuestions(slug string) (research.Round, error)
	Answer(slug string, answers []string) error
	Waiting() []string
}

// Questions serves GET /questions, GET /questions/{slug} and POST /answer.
// Tokens: any of them is accepted. The dashboard holds an answer-only
// token (RUNNER_ANSWER_TOKEN), which these routes accept and /jobs doesn't.
type Questions struct {
	QA      QA
	Enqueue func(slug string) bool
	Tokens  []string
	Titles  func(slug string) string
}

// AnswerToken returns the dashboard's token to accept, or "" and the
// reason to log. It must differ from RUNNER_TOKEN: the same value would
// let the dashboard's token start jobs.
func AnswerToken(jobToken, answer string) (string, string) {
	switch {
	case answer == "":
		return "", "RUNNER_ANSWER_TOKEN not set; only RUNNER_TOKEN can read questions and answer"
	case subtle.ConstantTimeCompare([]byte(answer), []byte(jobToken)) == 1:
		return "", "RUNNER_ANSWER_TOKEN equals RUNNER_TOKEN; ignoring it (set a different value)"
	}
	return answer, ""
}

func (q Questions) authed(r *http.Request) bool { return authed(q.Tokens, r) }

// authed accepts any of tokens in X-Runner-Token, in constant time.
func authed(tokens []string, r *http.Request) bool {
	got := []byte(r.Header.Get("X-Runner-Token"))
	ok := false
	for _, t := range tokens {
		if t != "" && subtle.ConstantTimeCompare(got, []byte(t)) == 1 {
			ok = true
		}
	}
	return ok
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type waiting struct {
	Slug      string   `json:"slug"`
	Title     string   `json:"title"`
	Stage     string   `json:"stage"`
	Questions []string `json:"questions"`
	AskedAt   string   `json:"asked_at"`
}

func (q Questions) one(slug string) (waiting, bool) {
	rd, err := q.QA.OpenQuestions(slug)
	if err != nil {
		return waiting{}, false
	}
	title := slug
	if q.Titles != nil {
		if t := q.Titles(slug); t != "" {
			title = t
		}
	}
	return waiting{Slug: slug, Title: title, Stage: rd.Stage, Questions: rd.Questions, AskedAt: rd.AskedAt.Format("2006-01-02T15:04:05Z07:00")}, true
}

// Register adds the routes to mux.
func (q Questions) Register(mux *http.ServeMux) {
	unauthorized := map[string]string{"error": "missing or invalid X-Runner-Token"}
	mux.HandleFunc("GET /questions", func(w http.ResponseWriter, r *http.Request) {
		if !q.authed(r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		slugs := q.QA.Waiting()
		sort.Strings(slugs)
		out := []waiting{}
		for _, s := range slugs {
			if one, ok := q.one(s); ok {
				out = append(out, one)
			}
		}
		writeJSON(w, 200, map[string]any{"waiting": out})
	})
	mux.HandleFunc("GET /questions/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !q.authed(r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		slug := r.PathValue("slug")
		if !vaultfs.SlugRe.MatchString(slug) {
			writeJSON(w, 400, map[string]string{"error": "invalid slug"})
			return
		}
		one, ok := q.one(slug)
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no open questions for " + slug})
			return
		}
		writeJSON(w, 200, one)
	})
	mux.HandleFunc("POST /answer", func(w http.ResponseWriter, r *http.Request) {
		if !q.authed(r) {
			writeJSON(w, 401, unauthorized)
			return
		}
		var body struct {
			Slug    string   `json:"slug"`
			Answers []string `json:"answers"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&body); err != nil || !vaultfs.SlugRe.MatchString(body.Slug) {
			writeJSON(w, 400, map[string]string{"error": `body must be {"slug": "<project-slug>", "answers": [string]}`})
			return
		}
		if err := q.QA.Answer(body.Slug, body.Answers); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		queued := q.Enqueue(body.Slug)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "resuming": true, "queued": queued})
	})
}
