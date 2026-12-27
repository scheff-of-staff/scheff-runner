// scheff-runner — research orchestration for Scheff of Staff.
//
//	POST /jobs            {"slug": "..."} — nudge: run this project now
//	GET  /status/{slug}   research state + spend from the vault
//	GET  /questions, GET /questions/{slug}, POST /answer   (R4)
//	POST /retry           {"slug": "...", "budget_usd": n} — run a stopped project again (budget optional)
//	GET  /housekeeper     housekeeper summary (H0)
//	GET  /healthz         liveness, queue state, models
//
// Env-only configuration (config.example.env). Logs are JSON and carry
// metadata only — slugs, stages, counts, spend — never prompts,
// sources, or model output.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/scheff-of-staff/scheff-runner/internal/api"
	"github.com/scheff-of-staff/scheff-runner/internal/forager"
	"github.com/scheff-of-staff/scheff-runner/internal/housekeeper"
	"github.com/scheff-of-staff/scheff-runner/internal/llm"
	"github.com/scheff-of-staff/scheff-runner/internal/queue"
	"github.com/scheff-of-staff/scheff-runner/internal/research"
	"github.com/scheff-of-staff/scheff-runner/internal/vaultfs"
)

// version is set at build time: -ldflags "-X main.version=…" (Makefile
// VERSION, passed through the Dockerfile). A plain go build says "dev".
var version = "dev"

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(env(k, "")); err == nil {
		return d
	}
	return def
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	token := os.Getenv("RUNNER_TOKEN")
	if token == "" && env("RUNNER_ALLOW_NO_TOKEN", "") != "1" {
		logger.Error("RUNNER_TOKEN is required (RUNNER_ALLOW_NO_TOKEN=1 for local dev only)")
		os.Exit(2)
	}
	vaultPath := env("RUNNER_VAULT_PATH", "/vault/ScheffVault")
	if st, err := os.Stat(vaultPath); err != nil || !st.IsDir() {
		logger.Error("vault path not found", "path", vaultPath)
		os.Exit(2)
	}
	litellmURL := env("RUNNER_LITELLM_URL", "http://litellm:4000")
	foragerURL := env("RUNNER_FORAGER_URL", "http://forager:8090")
	var providers []string
	for _, p := range strings.Split(env("RUNNER_PROVIDERS", ""), ",") {
		if p = strings.TrimSpace(p); p != "" {
			providers = append(providers, p)
		}
	}

	v := vaultfs.New(vaultPath)
	res := &research.Researcher{
		Vault:         v,
		LLM:           llm.New(litellmURL, os.Getenv("RUNNER_LITELLM_KEY")),
		Forager:       forager.New(foragerURL, os.Getenv("RUNNER_FORAGER_TOKEN")),
		PlanModel:     env("RUNNER_PLAN_MODEL", "research-utility"),
		ResearchModel: env("RUNNER_RESEARCH_MODEL", "claude-best"),
		ValidateModel: env("RUNNER_VALIDATE_MODEL", ""),
		ValidationOff: strings.EqualFold(env("RUNNER_VALIDATION", "on"), "off"),
		ReportModel:   env("RUNNER_REPORT_MODEL", ""),
		ReporterOff:   strings.EqualFold(env("RUNNER_REPORTER", "on"), "off"),
		Providers:     providers,
		Logger:        logger,
	}
	// R4: questions to the operator. Paused runs are saved under
	// RUNNER_STATE_DIR (the runner's data volume, never the vault).
	stateDir := env("RUNNER_STATE_DIR", "/data/state")
	if !strings.EqualFold(env("RUNNER_QUESTIONS", "on"), "off") {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			logger.Warn("runner.questions_off", "reason", "state dir not writable", "dir", stateDir, "err", err.Error())
		} else {
			res.Questions, res.StateDir = true, stateDir
		}
	}
	q := queue.New(v, res, envDur("RUNNER_SCAN_INTERVAL", 2*time.Minute), envDur("RUNNER_RUN_TIMEOUT", 20*time.Minute), logger)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	worker := runQueue(ctx, q)

	// H0: the housekeeper, if a scope file is mounted. A dry run unless
	// the scope says dry_run: false. A bad scope file turns it off rather
	// than stopping the runner.
	var hk *housekeeper.Housekeeper
	scopePath := env("RUNNER_HOUSEKEEPER_SCOPE", "/config/housekeeper.json")
	if scope, err := housekeeper.LoadScope(scopePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logger.Info("runner.housekeeper_off", "reason", "no scope file", "path", scopePath)
		} else {
			logger.Warn("runner.housekeeper_off", "reason", "scope file rejected", "err", err.Error())
		}
	} else {
		hk = &housekeeper.Housekeeper{Vault: v, StateDir: stateDir, Scope: scope, Logger: logger}
		hk.Start(ctx, envDur("RUNNER_HOUSEKEEPER_FIRST", 10*time.Minute))
		logger.Info("runner.housekeeper_on", "dry_run", scope.DryRun, "every_hours", scope.EveryHours, "allow", strings.Join(scope.Allow, ","))
	}

	answerTok, why := api.AnswerToken(token, os.Getenv("RUNNER_ANSWER_TOKEN"))
	if why != "" {
		slog.Warn(why)
	}
	mux := routes(token, answerTok, v, res, q, hk, foragerURL, logger)

	srv := &http.Server{Addr: env("RUNNER_LISTEN", ":8080"), Handler: mux, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second}
	go func() {
		logger.Info("runner.listen", "addr", srv.Addr, "version", version, "vault", vaultPath,
			"plan_model", res.PlanModel, "research_model", res.ResearchModel, "validation", !res.ValidationOff, "forager", foragerURL)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("runner.serve", "err", err.Error())
			os.Exit(1)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	shutdown(cancel, srv, worker, 10*time.Second)
}

// runQueue starts the queue's worker. The channel it returns closes when
// the worker has stopped: ctx has ended and the run in flight, if any,
// has returned.
func runQueue(ctx context.Context, q *queue.Queue) <-chan struct{} {
	worker := make(chan struct{})
	go func() {
		defer close(worker)
		q.Run(ctx)
	}()
	return worker
}

// shutdown stops the queue and the API. The run in flight then gets what
// is left of grace to record in its project that it was interrupted;
// what it cannot record in that time, the next start closes
// (queue.Recover).
func shutdown(cancel context.CancelFunc, srv *http.Server, worker <-chan struct{}, grace time.Duration) {
	cancel()
	sctx, scancel := context.WithTimeout(context.Background(), grace)
	defer scancel()
	_ = srv.Shutdown(sctx)
	select {
	case <-worker:
	case <-sctx.Done():
	}
}

// routes builds the HTTP API. token is the job token (RUNNER_TOKEN): it
// opens every route. answerTok is the dashboard's (RUNNER_ANSWER_TOKEN;
// "" when unset or refused): questions and answers, the housekeeper's
// summary and Run again, never /jobs or /status.
func routes(token, answerTok string, v *vaultfs.Vault, res *research.Researcher, q *queue.Queue, hk *housekeeper.Housekeeper, foragerURL string, logger *slog.Logger) *http.ServeMux {
	auth := func(r *http.Request) bool {
		if token == "" {
			return true
		}
		return subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Runner-Token")), []byte(token)) == 1
	}
	writeJSON := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		cur, pending := q.State()
		writeJSON(w, 200, map[string]any{"ok": true, "version": version, "running": cur, "pending": pending,
			"plan_model": res.PlanModel, "research_model": res.ResearchModel, "validate_model": res.ValidateModel, "validation": !res.ValidationOff, "reporter": !res.ReporterOff, "questions": res.Questions, "waiting": len(res.Waiting()), "forager": foragerURL})
	})
	mux.HandleFunc("POST /jobs", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			writeJSON(w, 401, map[string]string{"error": "missing or invalid X-Runner-Token"})
			return
		}
		var body struct {
			Slug string `json:"slug"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil || !vaultfs.SlugRe.MatchString(body.Slug) {
			writeJSON(w, 400, map[string]string{"error": "body must be {\"slug\": \"<project-slug>\"}"})
			return
		}
		queued := q.Enqueue(body.Slug)
		logger.Info("runner.nudge", "slug", body.Slug, "queued", queued)
		writeJSON(w, 202, map[string]any{"slug": body.Slug, "queued": queued})
	})
	mux.HandleFunc("GET /status/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if !auth(r) {
			writeJSON(w, 401, map[string]string{"error": "missing or invalid X-Runner-Token"})
			return
		}
		p, err := v.Load(r.PathValue("slug"))
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "research project not found"})
			return
		}
		writeJSON(w, 200, map[string]any{"slug": p.Slug, "research_status": p.FM["research_status"], "level": p.Level,
			"budget_usd": p.BudgetUSD, "spend_usd": p.SpendUSD, "report": p.FM["report"], "findings": p.FM["findings_count"]})
	})

	api.Questions{
		QA:      res,
		Enqueue: q.Enqueue,
		// The dashboard holds RUNNER_ANSWER_TOKEN: questions and answers
		// only, never /jobs.
		Tokens: []string{token, answerTok},
		Titles: func(slug string) string {
			if p, err := v.Load(slug); err == nil {
				return p.Title
			}
			return ""
		},
	}.Register(mux)
	api.Housekeeping{H: hk, Tokens: []string{token, answerTok}}.Register(mux)
	// Run again: the dashboard's token may put a stopped project back in
	// the queue, and raise its budget to no more than a new project's.
	api.Retries{R: res, Enqueue: q.Enqueue, Tokens: []string{token, answerTok}}.Register(mux)
	return mux
}
