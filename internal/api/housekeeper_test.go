package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/scheff-of-staff/scheff-runner/internal/housekeeper"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

func TestHousekeeperSummary(t *testing.T) {
	mux := http.NewServeMux()
	h := &housekeeper.Housekeeper{Vault: vaultfs.New(t.TempDir()), StateDir: t.TempDir(), Scope: housekeeper.DefaultScope()}
	Housekeeping{H: h, Tokens: []string{"job", "answer"}}.Register(mux)
	get := func(tok string) (int, map[string]any) {
		req := httptest.NewRequest("GET", "/housekeeper", nil)
		req.Header.Set("X-Runner-Token", tok)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	if code, _ := get("nope"); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	code, out := get("answer")
	if code != 200 || out["enabled"] != true || out["dry_run"] != true || out["last"] != nil {
		t.Fatalf("before a run: %d %v", code, out)
	}
	h.Run()
	_, out = get("job")
	last, _ := out["last"].(map[string]any)
	if last == nil || last["dry_run"] != true {
		t.Fatalf("after a run: %v", out)
	}

	off := http.NewServeMux()
	Housekeeping{Tokens: []string{"job"}}.Register(off)
	req := httptest.NewRequest("GET", "/housekeeper", nil)
	req.Header.Set("X-Runner-Token", "job")
	w := httptest.NewRecorder()
	off.ServeHTTP(w, req)
	if w.Code != 200 || !json.Valid(w.Body.Bytes()) || w.Body.String() == "" {
		t.Fatalf("off: %d %s", w.Code, w.Body.String())
	}
	var o map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &o)
	if o["enabled"] != false {
		t.Fatalf("off: %v", o)
	}
}
