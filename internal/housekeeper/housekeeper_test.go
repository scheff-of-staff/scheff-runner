package housekeeper

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func days(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }

type fixture struct {
	t     *testing.T
	root  string
	state string
	v     *vaultfs.Vault
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, root: root, state: state, v: vaultfs.New(root)}
}

func (f *fixture) write(rel, content string, mtime time.Time) string {
	f.t.Helper()
	p := filepath.Join(f.root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) stateFile(name string, mtime time.Time) string {
	f.t.Helper()
	p := filepath.Join(f.state, name)
	if err := os.WriteFile(p, []byte(`{"version":1}`), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f *fixture) project(slug, status string) {
	f.write("04_Projects/"+slug+".md", "---\ntype: project\nkind: research\nstatus: active\nresearch_status: "+status+
		"\nreport: \"04_Projects/"+slug+"/research/report.md\"\n---\n\n# "+slug+"\n\n## Log\n\n- created\n", days(30))
}

func finding(class, title, url string) string {
	return "---\nkind: research-finding\nclassification: " + class + "\nsource_url: \"" + url + "\"\nstatus: validated\n---\n\n# " +
		title + "\n\nThe claim of " + title + ".\n\n## Evidence\n\nquote\n"
}

// doneProject: a finished project whose report is reportAge days old,
// with one relevant, one irrelevant and one spurious-noted finding.
func (f *fixture) doneProject(slug string, reportAge int) {
	f.project(slug, "done")
	f.write("04_Projects/"+slug+"/research/report.md", "---\nkind: research-report\n---\n\n# Report\n\nBody.\n\n## References\n\n1. x\n", days(reportAge))
	f.write("04_Projects/"+slug+"/research/findings/2026-12-01-keep.md", finding("relevant", "Keep", "https://a.example/1"), days(reportAge))
	f.write("04_Projects/"+slug+"/research/findings/2026-12-01-drop.md", finding("irrelevant", "Drop", "https://b.example/2"), days(reportAge))
	f.write("04_Projects/"+slug+"/research/findings/2026-12-01-noted.md", finding("spurious-noted", "Noted thing", "https://c.example/3"), days(reportAge))
}

func (f *fixture) hk(scope Scope) *Housekeeper {
	return &Housekeeper{Vault: f.v, StateDir: f.state, Scope: scope, Now: func() time.Time { return now }}
}

func (f *fixture) exists(rel string) bool {
	_, err := os.Stat(filepath.Join(f.root, rel))
	return err == nil
}

func (f *fixture) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(f.root, rel))
	if err != nil {
		f.t.Fatal(err)
	}
	return string(b)
}

func live(s Scope) Scope { s.DryRun = false; return s }

func kinds(r Report) map[string]int {
	out := map[string]int{}
	for _, a := range r.Actions {
		out[a.Kind]++
	}
	return out
}

func TestScopeDefaultsAndStrictness(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "h.json")
	_ = os.WriteFile(p, []byte(`{"allow": ["state", "04_Projects/*/research"]}`), 0o644)
	s, err := LoadScope(p)
	if err != nil {
		t.Fatal(err)
	}
	if !s.DryRun || s.EveryHours != 24 || s.State.MaxAgeDays != 14 || s.Findings.AfterDays != 3 {
		t.Fatalf("defaults: %+v", s)
	}
	for _, bad := range []string{
		`{"allow": ["state"], "surprise": 1}`,
		`{"allow": ["/etc"]}`,
		`{"allow": ["04_Projects"]}`,
		`{"allow": ["state"], "state": {"max_age_days": 0}}`,
		`{"allow": ["state"], "every_hours": 0}`,
		`not json`,
	} {
		_ = os.WriteFile(p, []byte(bad), 0o644)
		if _, err := LoadScope(p); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	_ = os.WriteFile(p, []byte(`{"dry_run": false, "allow": []}`), 0o644)
	if s, err := LoadScope(p); err != nil || s.DryRun {
		t.Fatalf("dry_run false: %+v %v", s, err)
	}
}

func TestPrunesOldStateOnly(t *testing.T) {
	f := newFixture(t)
	f.project("old-one", "done")
	old := f.stateFile("old-one.json", days(15))
	fresh := f.stateFile("fresh-one.json", days(2))
	tmp := f.stateFile(".old-one.123", days(20)) // a crashed save
	other := f.stateFile("README", days(40))     // not ours

	scope := DefaultScope()
	r := f.hk(scope).Run()
	if kinds(r)["prune-state"] != 2 || !r.DryRun {
		t.Fatalf("dry run report: %+v", r)
	}
	for _, p := range []string{old, fresh, tmp, other} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("dry run removed %s", p)
		}
	}

	r = f.hk(live(scope)).Run()
	if kinds(r)["prune-state"] != 2 {
		t.Fatalf("live report: %+v", r)
	}
	for p, want := range map[string]bool{old: false, tmp: false, fresh: true, other: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists=%v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}

func TestAProjectThatWaitedTooLongStopsVisibly(t *testing.T) {
	f := newFixture(t)
	f.project("stale-ask", "awaiting-input")
	f.stateFile("stale-ask.json", days(15))

	r := f.hk(DefaultScope()).Run()
	if kinds(r)["expire-waiting"] != 1 || !strings.Contains(f.read("04_Projects/stale-ask.md"), "research_status: awaiting-input") {
		t.Fatalf("dry run: %+v", r)
	}

	f.hk(live(DefaultScope())).Run()
	md := f.read("04_Projects/stale-ask.md")
	for _, want := range []string{"research_status: failed", "status: paused", "questions_open: 0", "housekeeper:", "research_status: requested"} {
		if !strings.Contains(md, want) {
			t.Errorf("missing %q:\n%s", want, md)
		}
	}
}

func TestFindingsCleanupAfterTheReport(t *testing.T) {
	f := newFixture(t)
	f.doneProject("finished", 5)
	base := "04_Projects/finished/research/"

	r := f.hk(DefaultScope()).Run()
	if k := kinds(r); k["delete-finding"] != 1 || k["fold-finding"] != 1 {
		t.Fatalf("dry run: %+v", r)
	}
	if !f.exists(base+"findings/2026-12-01-drop.md") || strings.Contains(f.read(base+"report.md"), "Appendix") {
		t.Fatal("dry run changed files")
	}

	f.hk(live(DefaultScope())).Run()
	if f.exists(base+"findings/2026-12-01-drop.md") || f.exists(base+"findings/2026-12-01-noted.md") {
		t.Fatal("irrelevant or noted finding still there")
	}
	if !f.exists(base + "findings/2026-12-01-keep.md") {
		t.Fatal("relevant finding removed")
	}
	rep := f.read(base + "report.md")
	for _, want := range []string{"## Appendix: also noted", "Noted thing", "The claim of Noted thing.", "https://c.example/3", "## References"} {
		if !strings.Contains(rep, want) {
			t.Errorf("report missing %q:\n%s", want, rep)
		}
	}
	if strings.Contains(rep, "Drop") {
		t.Error("irrelevant finding folded into the report")
	}
	md := f.read("04_Projects/finished.md")
	if !strings.Contains(md, "housekept_at: ") || !strings.Contains(md, "housekeeper: removed 1 irrelevant finding") {
		t.Fatalf("project log:\n%s", md)
	}

	if r := f.hk(live(DefaultScope())).Run(); len(r.Actions) != 0 {
		t.Fatalf("second run acted again: %+v", r)
	}
	if strings.Count(f.read(base+"report.md"), "## Appendix") != 1 {
		t.Fatal("appendix written twice")
	}
}

func TestARegeneratedReportIsCleanedAgain(t *testing.T) {
	f := newFixture(t)
	f.doneProject("rerun", 5)
	f.hk(live(DefaultScope())).Run()
	// A re-run writes a new report and new findings later on.
	f.write("04_Projects/rerun/research/report.md", "# New report\n", now.Add(-4*24*time.Hour+time.Hour))
	f.write("04_Projects/rerun/research/findings/2026-12-16-drop2.md", finding("irrelevant", "Drop2", "https://d.example"), days(4))
	r := f.hk(live(DefaultScope())).Run()
	if kinds(r)["delete-finding"] != 1 || f.exists("04_Projects/rerun/research/findings/2026-12-16-drop2.md") {
		t.Fatalf("re-run not cleaned: %+v", r)
	}
}

func TestLeavesRecentAndUnfinishedProjectsAlone(t *testing.T) {
	f := newFixture(t)
	f.doneProject("too-new", 1)
	f.doneProject("still-going", 10)
	f.project("still-going", "researching")
	r := f.hk(live(DefaultScope())).Run()
	if len(r.Actions) != 0 {
		t.Fatalf("acted on %+v", r.Actions)
	}
}

func TestTheAllowlistGatesEachJob(t *testing.T) {
	f := newFixture(t)
	f.doneProject("finished", 5)
	old := f.stateFile("finished.json", days(30))

	s := live(DefaultScope())
	s.Allow = []string{"04_Projects/*/research"}
	if r := f.hk(s).Run(); kinds(r)["prune-state"] != 0 {
		t.Fatalf("pruned state without allow: %+v", r)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("state removed")
	}

	f2 := newFixture(t)
	f2.doneProject("finished", 5)
	s.Allow = []string{"state"}
	if r := f2.hk(s).Run(); len(r.Actions) != 0 || !f2.exists("04_Projects/finished/research/findings/2026-12-01-drop.md") {
		t.Fatalf("touched findings without allow: %+v", r)
	}

	s.Allow = nil
	f3 := newFixture(t)
	f3.doneProject("finished", 5)
	f3.stateFile("finished.json", days(30))
	if r := f3.hk(s).Run(); len(r.Actions) != 0 {
		t.Fatalf("empty allow still acted: %+v", r)
	}
}

func TestOddFilesAreNeverTouched(t *testing.T) {
	f := newFixture(t)
	f.doneProject("finished", 5)
	// A finding whose front matter is missing, and a non-markdown file.
	f.write("04_Projects/finished/research/findings/2026-12-01-broken.md", "no front matter, irrelevant\n", days(5))
	f.write("04_Projects/finished/research/findings/notes.txt", "classification: irrelevant\n", days(5))
	// A directory in the state dir, and a symlink pointing outside it.
	_ = os.MkdirAll(filepath.Join(f.state, "sub.json"), 0o700)
	outside := f.write("outside.json", "{}", days(30))
	link := filepath.Join(f.state, "linked.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(link, days(30), days(30))

	f.hk(live(DefaultScope())).Run()
	for _, rel := range []string{"04_Projects/finished/research/findings/2026-12-01-broken.md", "04_Projects/finished/research/findings/notes.txt", "outside.json"} {
		if !f.exists(rel) {
			t.Errorf("%s removed", rel)
		}
	}
	if _, err := os.Stat(filepath.Join(f.state, "sub.json")); err != nil {
		t.Error("directory removed")
	}
}

func TestLastRunIsKept(t *testing.T) {
	f := newFixture(t)
	h := f.hk(DefaultScope())
	if h.Last() != nil {
		t.Fatal("last before any run")
	}
	f.stateFile("gone.json", days(20))
	h.Run()
	last := h.Last()
	if last == nil || !last.DryRun || last.Counts["prune-state"] != 1 || !last.At.Equal(now) {
		t.Fatalf("last: %+v", last)
	}
}
