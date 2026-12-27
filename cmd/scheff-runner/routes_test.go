package main

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/queue"
	"github.com/scheff-of-staff/scheff-runner/internal/research"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// testRoutes is the API as main builds it, over a vault with one failed
// research project. The queue never runs, so nothing is executed.
func testRoutes(t *testing.T, token, answerTok string) (http.Handler, string) {
	t.Helper()
	root := t.TempDir()
	file := filepath.Join(root, "04_Projects", "metro.md")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("---\ntype: project\nkind: research\nstatus: paused\nresearch_status: failed\nbudget_usd: 5\nspend_usd: 0.1000\n---\n\n# Metro\n\n## Log\n\n- intake\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	v := vaultfs.New(root)
	res := &research.Researcher{Vault: v, Logger: quiet}
	q := queue.New(v, res, time.Hour, time.Minute, quiet)
	return routes(token, answerTok, v, res, q, nil, "http://forager.invalid", quiet), file
}

func status(h http.Handler, method, path, token, body string) int {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-Runner-Token", token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

// The dashboard's token is the narrower one: what it opens is listed
// here, route by route, so a new route has to say which tokens it takes.
func TestWhichTokenOpensWhat(t *testing.T) {
	h, _ := testRoutes(t, "job-token", "dashboard-token")
	for _, c := range []struct {
		method, path, body string
		job, dashboard     bool
		anyone             bool
	}{
		{"GET", "/healthz", "", true, true, true},
		{"POST", "/jobs", `{"slug":"metro"}`, true, false, false},
		{"GET", "/status/metro", "", true, false, false},
		{"GET", "/questions", "", true, true, false},
		{"GET", "/questions/metro", "", true, true, false},
		{"POST", "/answer", `{"slug":"metro","answers":["a"]}`, true, true, false},
		{"GET", "/housekeeper", "", true, true, false},
		{"POST", "/retry", `{"slug":"no-such-project"}`, true, true, false},
	} {
		for token, want := range map[string]bool{"job-token": c.job, "dashboard-token": c.dashboard, "": c.anyone, "another-token": c.anyone} {
			if opened := status(h, c.method, c.path, token, c.body) != http.StatusUnauthorized; opened != want {
				t.Errorf("%s %s with token %q: opened = %v, want %v", c.method, c.path, token, opened, want)
			}
		}
	}
}

// With no dashboard token set (or one refused for equalling the job
// token) main passes "": an empty header must not then open its routes.
func TestNoDashboardTokenOpensNothing(t *testing.T) {
	h, _ := testRoutes(t, "job-token", "")
	for _, c := range [][2]string{{"GET", "/questions"}, {"POST", "/answer"}, {"GET", "/housekeeper"}, {"POST", "/retry"}} {
		if code := status(h, c[0], c[1], "", `{"slug":"metro","answers":["a"]}`); code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d", c[0], c[1], code)
		}
	}
}

// Run again from the dashboard: its token is enough, and the project's
// file says requested, which is what the worker runs.
func TestTheDashboardTokenRunsAStoppedProjectAgain(t *testing.T) {
	h, file := testRoutes(t, "job-token", "dashboard-token")
	if code := status(h, "POST", "/retry", "another-token", `{"slug":"metro"}`); code != http.StatusUnauthorized {
		t.Fatalf("another token: %d", code)
	}
	if b, _ := os.ReadFile(file); !strings.Contains(string(b), "research_status: failed\n") {
		t.Fatalf("a refused request changed the project:\n%s", b)
	}
	if code := status(h, "POST", "/retry", "dashboard-token", `{"slug":"metro"}`); code != http.StatusOK {
		t.Fatalf("the dashboard's token: %d", code)
	}
	b, _ := os.ReadFile(file)
	for _, want := range []string{"research_status: requested\n", "\nstatus: active\n", "runner: asked to run again (was failed)"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %q:\n%s", want, b)
		}
	}
}
