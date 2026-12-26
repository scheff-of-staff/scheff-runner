package api

import (
	"encoding/json"
	"net/http"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// Retrier is what the handler needs from the researcher.
type Retrier interface {
	Retry(slug string, budgetUSD *float64) error
}

// Retries serves POST /retry: put a stopped project (failed, or parked
// on its budget) back in the queue, with a new budget if one is given.
// Either token is accepted, so the dashboard can offer it as Run again.
// The researcher decides whether the project may run and what budget it
// may have; the project is queued only after its file says requested,
// because the worker runs nothing else.
type Retries struct {
	R       Retrier
	Enqueue func(slug string) bool
	Tokens  []string
}

// Register adds the route to mux.
func (rt Retries) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /retry", func(w http.ResponseWriter, r *http.Request) {
		if !authed(rt.Tokens, r) {
			writeJSON(w, 401, map[string]string{"error": "missing or invalid X-Runner-Token"})
			return
		}
		var body struct {
			Slug      string   `json:"slug"`
			BudgetUSD *float64 `json:"budget_usd"`
		}
		// Unknown fields are refused: a misspelt budget must not pass as
		// "keep the budget".
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil || !vaultfs.SlugRe.MatchString(body.Slug) {
			writeJSON(w, 400, map[string]string{"error": `body must be {"slug": "<project-slug>"}, with an optional "budget_usd": <number>`})
			return
		}
		if err := rt.R.Retry(body.Slug, body.BudgetUSD); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		queued := rt.Enqueue(body.Slug)
		writeJSON(w, 200, map[string]any{"slug": body.Slug, "requested": true, "queued": queued})
	})
}
