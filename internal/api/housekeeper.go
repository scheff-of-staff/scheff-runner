package api

import (
	"net/http"

	"github.com/scheff-of-staff/scheff-runner/internal/housekeeper"
)

// Housekeeping serves GET /housekeeper: whether the housekeeper is on,
// whether it's a dry run, and its last run's report (H0). Read-only;
// either token may read it, so the dashboard can show the last run.
type Housekeeping struct {
	H      *housekeeper.Housekeeper // nil: off
	Tokens []string
}

// Register adds the route to mux.
func (hk Housekeeping) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /housekeeper", func(w http.ResponseWriter, r *http.Request) {
		if !authed(hk.Tokens, r) {
			writeJSON(w, 401, map[string]string{"error": "missing or invalid X-Runner-Token"})
			return
		}
		if hk.H == nil {
			writeJSON(w, 200, map[string]any{"enabled": false})
			return
		}
		writeJSON(w, 200, map[string]any{
			"enabled":     true,
			"dry_run":     hk.H.Scope.DryRun,
			"every_hours": hk.H.Scope.EveryHours,
			"allow":       hk.H.Scope.Allow,
			"last":        hk.H.Last(),
		})
	})
}
