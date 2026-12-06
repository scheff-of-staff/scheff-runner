// Package vaultfs reads and writes research projects in an
// Obsidian-style Markdown vault.
//
// Write scope is the security boundary for the whole runner (see
// scheffofstaff docs/research-network.md §4): every write goes through
// a Project, and a Project can only touch its own master file
// (04_Projects/<slug>.md) and its research subtree
// (04_Projects/<slug>/research/**). Slugs are validated against the
// same shape the SPA enforces, and every derived path is re-checked to
// stay inside that subtree, so model output can never steer a write
// elsewhere.
package vaultfs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ProjectsDir is the vault-relative projects folder.
const ProjectsDir = "04_Projects"

// SlugRe mirrors the SPA's validProjectSlug.
var SlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Research states (docs/research-network.md §4.1). "failed" is the
// R1 addition for runs that error out; the runner mirrors it to the
// coarse `status: paused` so it surfaces without being lost.
const (
	StatusRequested    = "requested"
	StatusResearching  = "researching"
	StatusValidating   = "validating"
	StatusRevising     = "revising"
	StatusReporting    = "reporting"
	StatusAwaiting     = "awaiting-input"
	StatusParkedBudget = "parked-budget"
	StatusDone         = "done"
	StatusFailed       = "failed"
)

// CoarseStatus maps a research state onto the project's coarse
// `status` enum every other Scheff consumer understands.
func CoarseStatus(research string) string {
	switch research {
	case StatusDone:
		return "done"
	case StatusParkedBudget, StatusFailed:
		return "paused"
	default:
		return "active"
	}
}

// Vault is a handle on the vault root. Writes to one project are
// serialized by a per-slug mutex so the queue worker and an HTTP
// status read can't interleave a half-written file.
type Vault struct {
	Root  string
	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New returns a Vault rooted at root (e.g. /vault/ScheffVault).
func New(root string) *Vault {
	return &Vault{Root: root, locks: map[string]*sync.Mutex{}}
}

func (v *Vault) lock(slug string) *sync.Mutex {
	v.mu.Lock()
	defer v.mu.Unlock()
	m, ok := v.locks[slug]
	if !ok {
		m = &sync.Mutex{}
		v.locks[slug] = m
	}
	return m
}

// Project is a parsed research project.
type Project struct {
	Slug      string
	Title     string
	FM        map[string]string // scalar front-matter values, unquoted
	Directive string            // full ## Request body (falls back to FM directive)
	Seeds     []string
	Level     string
	BudgetUSD float64
	SpendUSD  float64
}

// ListRequested returns slugs whose front matter has kind: research
// and research_status: requested, sorted (oldest-first ordering comes
// from the caller using created:; slug sort keeps it deterministic).
func (v *Vault) ListRequested() ([]string, error) { return v.ListWithStatus(StatusRequested) }

// ListWithStatus returns the slugs of research projects in one research
// state, sorted.
func (v *Vault) ListWithStatus(status string) ([]string, error) {
	dir := filepath.Join(v.Root, ProjectsDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".md") {
			continue
		}
		slug := strings.TrimSuffix(e.Name(), ".md")
		if !SlugRe.MatchString(slug) {
			continue
		}
		raw, err := readHead(filepath.Join(dir, e.Name()), 4096)
		if err != nil {
			continue
		}
		fm, _, ok := splitFrontMatter(raw)
		if !ok {
			continue
		}
		kv := parseFM(fm)
		if kv["kind"] == "research" && kv["research_status"] == status {
			out = append(out, slug)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Load reads and parses a project.
func (v *Vault) Load(slug string) (*Project, error) {
	path, err := v.masterPath(slug)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fmText, body, ok := splitFrontMatter(string(b))
	if !ok {
		return nil, fmt.Errorf("project %s has no front matter", slug)
	}
	kv := parseFM(fmText)
	if kv["kind"] != "research" {
		return nil, fmt.Errorf("project %s is not a research project", slug)
	}
	p := &Project{Slug: slug, FM: kv, Level: kv["level"]}
	if p.Level == "" {
		p.Level = "standard"
	}
	p.BudgetUSD, _ = strconv.ParseFloat(kv["budget_usd"], 64)
	p.SpendUSD, _ = strconv.ParseFloat(kv["spend_usd"], 64)
	p.Seeds = parseInlineList(kv["seeds"])
	p.Title = firstH1(body)
	if p.Title == "" {
		p.Title = slug
	}
	p.Directive = section(body, "Request")
	if p.Directive == "" || p.Directive == "_(no body)_" {
		p.Directive = kv["directive"]
	}
	if strings.TrimSpace(p.Directive) == "" {
		p.Directive = p.Title
	}
	return p, nil
}

// SetFields updates scalar front-matter keys in place (adding any that
// are missing) and optionally appends a Log bullet. Values are written
// verbatim; callers pass already-formatted scalars.
func (v *Vault) SetFields(slug string, fields map[string]string, logLine string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	path, err := v.masterPath(slug)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	fmText, body, ok := splitFrontMatter(string(b))
	if !ok {
		return fmt.Errorf("project %s has no front matter", slug)
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmText = setFM(fmText, k, fields[k])
	}
	if logLine != "" {
		bullet := "- " + strings.ReplaceAll(logLine, "\n", " ") + "\n"
		if !strings.Contains(body, "\n## Log") && !strings.HasPrefix(body, "## Log") {
			body = strings.TrimRight(body, "\n") + "\n\n## Log\n\n" + bullet
		} else {
			body = strings.TrimRight(body, "\n") + "\n" + bullet
		}
	}
	return atomicWrite(path, "---\n"+fmText+"\n---\n"+body)
}

// ReplaceInBody swaps an exact substring in the project body (used to
// turn the intake's "Awaiting the runner" placeholder into a link).
// No-op when old isn't present.
func (v *Vault) ReplaceInBody(slug, old, repl string) error {
	m := v.lock(slug)
	m.Lock()
	defer m.Unlock()
	path, err := v.masterPath(slug)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	s := string(b)
	if !strings.Contains(s, old) {
		return nil
	}
	return atomicWrite(path, strings.Replace(s, old, repl, 1))
}

// WriteResearchFile writes rel (e.g. "findings/x.md", "report.md")
// under 04_Projects/<slug>/research/, refusing anything that would
// escape that directory.
func (v *Vault) WriteResearchFile(slug, rel, content string) (string, error) {
	clean, err := v.researchPath(slug, rel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return "", err
	}
	if err := atomicWrite(clean, content); err != nil {
		return "", err
	}
	relOut, _ := filepath.Rel(v.Root, clean)
	return filepath.ToSlash(relOut), nil
}

// researchPath resolves rel under 04_Projects/<slug>/research/, refusing
// anything that would escape it.
func (v *Vault) researchPath(slug, rel string) (string, error) {
	if !SlugRe.MatchString(slug) {
		return "", fmt.Errorf("invalid slug %q", slug)
	}
	base := filepath.Join(v.Root, ProjectsDir, slug, "research")
	clean := filepath.Clean(filepath.Join(base, rel))
	if !strings.HasPrefix(clean, base+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes research dir", rel)
	}
	return clean, nil
}

// ResearchFiles lists the regular .md files directly in
// 04_Projects/<slug>/research/<sub>/, as paths relative to research/
// (e.g. "findings/x.md"), sorted. Symlinks and directories are skipped.
func (v *Vault) ResearchFiles(slug, sub string) ([]string, error) {
	dir, err := v.researchPath(slug, sub)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".md") {
			out = append(out, filepath.ToSlash(filepath.Join(sub, e.Name())))
		}
	}
	sort.Strings(out)
	return out, nil
}

// ReadResearchFile reads a regular file under the project's research
// subtree, with its modification time.
func (v *Vault) ReadResearchFile(slug, rel string) (string, time.Time, error) {
	path, err := v.researchPath(slug, rel)
	if err != nil {
		return "", time.Time{}, err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return "", time.Time{}, err
	}
	if !fi.Mode().IsRegular() {
		return "", time.Time{}, fmt.Errorf("%s is not a regular file", rel)
	}
	b, err := os.ReadFile(path)
	return string(b), fi.ModTime(), err
}

// RemoveResearchFile deletes a regular file under the project's research
// subtree (the housekeeper's findings cleanup). Never a directory or a
// symlink, never anything outside the subtree.
func (v *Vault) RemoveResearchFile(slug, rel string) error {
	path, err := v.researchPath(slug, rel)
	if err != nil {
		return err
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", rel)
	}
	return os.Remove(path)
}

// ParseFrontMatter splits a Markdown file into its scalar front-matter
// values and body. ok is false when there's no front matter.
func ParseFrontMatter(s string) (map[string]string, string, bool) {
	fm, body, ok := splitFrontMatter(s)
	if !ok {
		return nil, s, false
	}
	return parseFM(fm), body, true
}

func (v *Vault) masterPath(slug string) (string, error) {
	if !SlugRe.MatchString(slug) {
		return "", fmt.Errorf("invalid slug %q", slug)
	}
	return filepath.Join(v.Root, ProjectsDir, slug+".md"), nil
}

// ── helpers ───────────────────────────────────────────────────────

func atomicWrite(path, content string) error {
	tmp := path + ".tmp-runner"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readHead(path string, n int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	buf := make([]byte, n)
	k, _ := f.Read(buf)
	return string(buf[:k]), nil
}

// splitFrontMatter returns (frontMatterText, body, ok). The front
// matter text excludes the --- fences.
func splitFrontMatter(s string) (string, string, bool) {
	if !strings.HasPrefix(s, "---\n") {
		return "", s, false
	}
	rest := s[4:]
	end := strings.Index(rest, "\n---")
	if end < 0 {
		return "", s, false
	}
	fm := rest[:end]
	body := rest[end+4:]
	body = strings.TrimPrefix(body, "\n")
	return fm, body, true
}

// parseFM reads top-level `key: value` scalars (indented lines and
// list items are skipped), stripping surrounding double quotes and
// unescaping \" and \\.
func parseFM(fm string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(fm, "\n") {
		if line == "" || line[0] == ' ' || line[0] == '-' || line[0] == '#' {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:i])
		val := strings.TrimSpace(line[i+1:])
		out[k] = unquote(val)
	}
	return out
}

func unquote(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		v = v[1 : len(v)-1]
		v = strings.ReplaceAll(v, `\"`, `"`)
		v = strings.ReplaceAll(v, `\\`, `\`)
	}
	return v
}

// Quote renders s as a double-quoted YAML scalar.
func Quote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "\n", " ")
	return `"` + s + `"`
}

func setFM(fm, key, value string) string {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(key) + `:.*$`)
	line := key + ": " + value
	if re.MatchString(fm) {
		return re.ReplaceAllLiteralString(fm, line)
	}
	return strings.TrimRight(fm, "\n") + "\n" + line
}

// parseInlineList parses `["a", "b"]` (the intake's seed encoding).
func parseInlineList(s string) []string {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	if inner == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(inner, ",") {
		p := unquote(strings.TrimSpace(part))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func firstH1(body string) string {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(line[2:])
		}
	}
	return ""
}

// section returns the text under "## name" up to the next "## ".
func section(body, name string) string {
	lines := strings.Split(body, "\n")
	var out []string
	in := false
	for _, line := range lines {
		if strings.HasPrefix(line, "## ") {
			if in {
				break
			}
			in = strings.TrimSpace(line[3:]) == name
			continue
		}
		if in {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}
