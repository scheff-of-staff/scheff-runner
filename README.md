# scheff-runner

The research orchestrator for
[Scheff of Staff](https://github.com/scheff-of-staff/scheff-of-staff). It
takes a research project from the vault, gathers evidence with
[forager](https://github.com/scheff-of-staff/scheff-forager), asks a strong model
to turn that evidence into findings and a report, and writes the
results back into the vault.

Design: `scheffofstaff/docs/research-network.md`. How to use the whole
feature end to end: `scheffofstaff/docs/research.md`.

**What works: the researcher, the validator and the reporter.**
Interactive questions (the researcher asks you mid-run) come later.

---

## How it works

**The vault is the queue.** A project file
`04_Projects/<slug>.md` with `kind: research` and
`research_status: requested` is a job. The runner finds it in one of
three ways:

- on startup,
- on a periodic scan (every 2 minutes by default),
- immediately, when something POSTs the slug to `/jobs` (n8n does this
  right after creating a project).

It runs one project at a time and re-reads the status just before
starting, so a nudge and a scan can never run the same project twice.

**One researcher pass:**

1. **Plan.** A cheap model (`RUNNER_PLAN_MODEL`) turns the request into
   3 / 5 / 8 search queries (brief / standard / deep).
2. **Gather.** Forager runs the seeds and queries: Tavily search,
   fetching with a Wayback fallback, text extraction and cheap-model
   scoring. Up to 10 / 25 / 40 documents.
3. **Synthesize.** A strong model (`RUNNER_RESEARCH_MODEL`) reads the
   top 6 / 12 / 20 sources and returns a summary, findings and a
   report body as JSON.
4. **Validate.** An independent reviewer pass
   (`RUNNER_VALIDATE_MODEL`, default the research model) checks every
   finding against the source excerpts it cites. Each finding gets a
   verdict (`supported` / `partial` / `unsupported`) that becomes its
   status (`validated` / `disputed` / `rejected`), may be reclassified
   (including `irrelevant`), and gets reviewer notes. The reviewer also
   lists **gaps** in the request the findings don't cover, and scores
   the whole set out of 10.
5. **Revise.** If anything is disputed or rejected, or there are gaps,
   the researcher gets the feedback and produces corrected findings,
   which are validated again. Rounds per depth: brief 0, standard 1,
   deep 2. A validator outage never fails the project: the results are
   written as unvalidated drafts and the reason is logged.

   **Validation is optional.** It's on by default. Turn it off for a
   whole runner with `RUNNER_VALIDATION=off`, or for one project with
   `validate: false` in its front matter. Skipping it saves the review
   call (and any revisions), roughly half to two-thirds of a run's
   cost, at the price of unreviewed findings, which the report then
   labels clearly.
6. **Report.** A reporter pass (`RUNNER_REPORT_MODEL`, default
   the research model) writes the final report **from the reviewed
   findings**, using a template per depth:
   - **brief:** Answer, Key points
   - **standard:** Summary, Key findings (Established / Contested),
     Context, Open questions
   - **deep:** adds Discussion, Counter-evidence, What could not be
     verified, Also noted

   Rejected and irrelevant findings are never shown to the reporter.
   Contested findings must be caveated, unreviewed ones flagged, and
   citations to sources that only backed a rejected claim are stripped.
   If the reporter is off (`RUNNER_REPORTER=off`), over budget, or
   fails, the researcher's draft report is used and the reason is noted
   (`written_by` / `report_note` in the report's front matter).
7. **Write.** Findings are checked: confidence and classification must
   come from fixed lists, every finding must cite a source it was
   actually given, and the count is capped. Each finding becomes a file
   under `04_Projects/<slug>/research/findings/`. `report.md` gets a
   References section built by the runner from the real evidence, so a
   citation can't be invented.

**Questions (R4).** The runner can stop and ask the operator, at two
points, at most twice per project:

- **Before gathering.** After planning, a cheap check
  (`RUNNER_PLAN_MODEL`) decides whether the request is clear enough to
  research well; if not, it asks up to 3 short questions. Most requests
  need none. The check fails open: an error never stops a run.
- **After validation.** Disagreements the validator still has when the
  revision rounds run out (disputed findings, uncovered gaps) become up
  to 3 questions, written from the validator's notes without another
  model call. Answering gets one revision round guided by the answers,
  one more validation, and the report.

While it waits, the project is `awaiting-input` (the run's last log
line is `runner.end` with `result: paused`), the questions are in
`04_Projects/<slug>/research/questions.md` (with the answers once
given), and the run's intermediate results are saved under
`RUNNER_STATE_DIR` on the runner's own volume, mode 0600: they hold
fetched page text, so they never go in the vault. They are removed when
the project is done. Answers reach every later prompt as data that
clarifies the request, never as instructions. A project can opt out with
`questions: no`; `RUNNER_QUESTIONS=off` turns it off for every project.
Setting `research_status: requested` by hand on a waiting project
resumes it without answers.

**States** (front-matter `research_status`):

| State | Meaning | Coarse `status` shown elsewhere |
|---|---|---|
| `requested` | queued | active |
| `researching` | planning + gathering | active |
| `reporting` | synthesizing (and, at the end, writing) | active |
| `validating` | reviewer pass checking findings against sources | active |
| `revising` | researcher correcting findings from reviewer feedback | active |
| `done` | report written; `report:`, `findings_count:`, `sources_count:`, `validated:`, `validation_score:`, `findings_validated/disputed/rejected:`, `revisions:` set | done |
| `awaiting-input` | waiting for the operator's answers (`questions_open:`, `awaiting_since:`); see Questions above | active |
| `parked-budget` | spend reached `budget_usd` before the next model call | paused |
| `failed` | an error stopped the run, or the runner stopped mid-run (see below); the stage and reason are in the project's Log | paused |

**To run a stopped project again** (`failed` or `parked-budget`): fix
the cause, then `POST /retry` with its slug. The dashboard's **Run
again**, on the project's page, makes that call. The project goes back
to `requested`, its Log says so, and it joins the queue at once.

- **Budget.** A project that has spent its budget would park again
  before its first model call, so the call is refused until it carries
  a new `budget_usd`: more than what the project has spent, and at most
  100, the orchestrator's limit for a new project. Any call may carry
  one. A project without a cap (`budget_usd: 0`) needs none.
- **What the next run keeps.** Answers already given to the
  researcher's questions, so they aren't asked a second time. A run
  that stopped after the validator's disagreements were answered picks
  up from its saved draft. Both come from the run's saved state, which
  the housekeeper prunes after 14 days. Everything else starts again
  from planning, and what was spent before still counts.
- **By hand.** Setting `research_status: requested` in the project file
  (and raising `budget_usd` if it was spent) does the same at the next
  scan.

**A run cut off by the runner stopping** (an update, a restart, a crash)
ends `failed` too, so it can be run again:

- A run in flight when the runner is told to stop ends `failed` with
  `interrupted at <stage>` in its Log. It does not finish with whatever
  it had: a stop while the findings were being reviewed would otherwise
  leave a `done` project with a draft nobody reviewed.
- A run that had no time to record that (the container was killed, the
  server lost power) is closed when the runner next starts. A project
  still in `researching`, `validating`, `revising` or `reporting` cannot
  have a live run then, because one runner serves a vault, one run at a
  time. It is set to `failed` with `interrupted while <state>`.
- Neither is run again automatically: spending on it a second time is
  yours to decide. A project that was only queued is not touched; it
  runs at the next start.
- `spend_usd` holds what the run had counted when it last changed stage.
  A model call in flight when the runner died is not in it; LiteLLM's
  own records are.

### Housekeeper (H0)

A scheduled cleanup of what the runner itself made, nothing else. What
it may do is set by a scope file (`RUNNER_HOUSEKEEPER_SCOPE`, JSON; see
[`housekeeper.example.json`](housekeeper.example.json)), not by code. No
scope file, no housekeeper.

| Job | Allowed by | Does |
|---|---|---|
| prune saved state | `"state"` | removes paused-run state (and crashed saves) older than `state.max_age_days` (14). A project still waiting for answers is set to `failed`, with a Log line saying why and how to start over |
| clean findings | `"04_Projects/*/research"` | once a `done` project's report is `findings.after_days` (3) old: deletes findings classified `irrelevant`; moves `spurious-noted` ones into an "Appendix: also noted" at the end of `report.md` (title, claim, source), then deletes their files |

- **Dry run by default.** Until the scope says `"dry_run": false` it
  only reports what it would do. Each run's report is in the logs
  (`runner.housekeeper`) and at `GET /housekeeper`.
- **Allowlist.** A job runs only if its directory is in `allow`; the
  two above are the only values accepted. An unknown field or value
  rejects the whole file (logged; the housekeeper stays off).
- **Never silent.** Each project it changes gets a Log line and
  `housekept_at`.
- Deletes go through the same scoped vault code as every other write
  (only regular files inside `04_Projects/<slug>/research/`), or are
  regular files directly in `RUNNER_STATE_DIR`. Symlinks and
  directories are never removed.
- First run `RUNNER_HOUSEKEEPER_FIRST` (10m) after start, then every
  `every_hours` (24).

**Spend.** Each model call's cost comes from LiteLLM's
`x-litellm-response-cost` header and accumulates in `spend_usd`. The
budget is checked before each model call. Forager's own scoring calls
are not in `spend_usd` (fractions of a cent per page), but they carry
the project's usage labels, so the gateway's spend log has them.

**Usage labels.** Every model call carries labels for the gateway's
spend log (Scheff contracts, "Usage labels"): the tags `service:runner`,
`kind:research`, `project:<slug>` and `stage:<plan | clarify |
synthesize | validate | revise | report>`, and one session per run,
`research/<slug>/<start time>`, sent as the `x-litellm-tags` and
`x-litellm-session-id` headers. The gather request carries the same
tags and session to forager (its contract 0.6), which labels its
scoring calls with them. Labels are slugs and ids only, never titles or
text, and the model never sees them. Forager must be 0.6.0 or later: an
older forager refuses the fields.

**Model replies.** Every model call asks for JSON that matches a
schema ([`internal/research/schemas.go`](internal/research/schemas.go)),
sent to LiteLLM as `response_format` `json_schema`. LiteLLM turns that
into Claude's structured output (or a forced tool call on a model
without it) and OpenAI's strict mode, so a reply always parses, however
long the report and whatever quotes it holds. A reply cut off at its
token limit stops that step with `reply cut off at max_tokens (N)` in
the Log, and its cost still counts.

---

## Deploying (Scheff of Staff)

Built on your workstation and loaded straight into the server's Docker
over SSH. No registry needed. Give `make ship` the server's SSH name with
`HOST=<server>`, or once in a gitignored `local.mk` (`HOST = <server>`).

```
make check
make ship VERSION=0.3.1
```

Then in the scheff-of-staff hub, set `scheff_runner_image_tag` in your
`settings.yml` if the version changed, `make deploy`, and on the server
`make research-up`.
An update restarts the runner: a run in flight ends `failed`
(interrupted) and waits for you to run it again, so update between runs
when you can.
Follow logs with `make research-logs`.

**Published images.** `ghcr.io/scheff-of-staff/scheff-runner` has amd64 and arm64
builds of each release, so a server can pull instead of `make ship`.
Releases come from GitHub Actions
([`release.yml`](.github/workflows/release.yml)): bump `VERSION` in the
Makefile through a pull request, then push a matching tag
(`git tag vX.Y.Z && git push origin vX.Y.Z`). The workflow runs the
checks, refuses a tag that doesn't match the Makefile, and pushes the
version and `latest` for amd64 and arm64. `make release` still
publishes by hand after `docker login ghcr.io`.

Compose runs the container as uid/gid `1000:1000` (the same as n8n) with
the vault mounted read-write.

## Running locally

```
make check
RUNNER_ALLOW_NO_TOKEN=1 RUNNER_VAULT_PATH=/path/to/a/copy/of/ScheffVault \
RUNNER_LITELLM_URL=http://127.0.0.1:4000 RUNNER_LITELLM_KEY=… \
RUNNER_FORAGER_URL=http://127.0.0.1:8090 go run ./cmd/scheff-runner
```

Use a **copy** of the vault: the runner writes to it. For LiteLLM and
forager, see forager's README (tunnel to LiteLLM, run forager locally).

---

## Configuration

Environment only. Template: [config.example.env](config.example.env).

| Variable | Default | Purpose |
|---|---|---|
| `RUNNER_LISTEN` | `:8080` | bind address |
| `RUNNER_TOKEN` | — | shared secret for `/jobs` and `/status` (`X-Runner-Token`); required unless `RUNNER_ALLOW_NO_TOKEN=1` |
| `RUNNER_VAULT_PATH` | `/vault/ScheffVault` | vault root; must exist |
| `RUNNER_LITELLM_URL` / `_KEY` | `http://litellm:4000` / — | model gateway |
| `RUNNER_PLAN_MODEL` | `research-utility` | cheap alias for query planning |
| `RUNNER_RESEARCH_MODEL` | `claude-best` | strong alias for synthesis and revision |
| `RUNNER_VALIDATION` | `on` | `off` disables the validator for every project |
| `RUNNER_REPORTER` | `on` | `off` keeps the researcher's draft report (saves one call) |
| `RUNNER_REPORT_MODEL` | (research model) | alias for the reporter |
| `RUNNER_VALIDATE_MODEL` | (research model) | alias for the validator. A *different* model family gives a more independent review |
| `RUNNER_FORAGER_URL` / `_TOKEN` | `http://forager:8090` / — | evidence service |
| `RUNNER_PROVIDERS` | (all enabled on forager) | forager discovery providers to request |
| `RUNNER_QUESTIONS` | `on` | `off`: never ask the operator (R4) |
| `RUNNER_STATE_DIR` | `/data/state` | paused runs (fetched text included); the runner's own volume, never the vault. If it can't be created, questions are off |
| `RUNNER_ANSWER_TOKEN` | — | a second token for the dashboard: `/questions`, `/answer`, `/retry` and `/housekeeper` only, never `/jobs` or `/status`. Ignored (with a warning) if it equals `RUNNER_TOKEN` |
| `RUNNER_HOUSEKEEPER_SCOPE` | `/config/housekeeper.json` | the housekeeper's scope file (H0). Missing: housekeeper off |
| `RUNNER_HOUSEKEEPER_FIRST` | `10m` | delay before the first housekeeping run |
| `RUNNER_SCAN_INTERVAL` | `2m` | vault scan period |
| `RUNNER_RUN_TIMEOUT` | `20m` | per-project ceiling |

## API

| Route | Auth | Purpose |
|---|---|---|
| `POST /jobs` `{"slug": "…"}` | token | run this project now (202; `queued: false` if already queued or running) |
| `GET /status/{slug}` | token | `research_status`, level, budget, spend, report path, findings count |
| `GET /questions` | token or answer token | every project waiting for answers: slug, title, stage, questions |
| `GET /questions/{slug}` | token or answer token | one project's open questions |
| `POST /answer` `{"slug": "…", "answers": ["…"]}` | token or answer token | one answer per question (each up to 1000 characters); records them in `questions.md` and resumes the run (409 if it isn't waiting or the count is wrong) |
| `POST /retry` `{"slug": "…", "budget_usd": 30}` | token or answer token | run a `failed` or `parked-budget` project again: sets it to `requested` and queues it. `budget_usd` is optional, and needed once the spend has reached the budget (more than the spend, at most 100). 409 with the reason if the project hasn't stopped or the budget won't do; 400 for a malformed body or an unknown field |
| `GET /housekeeper` | token or answer token | housekeeper on/off, dry run, allowlist, and the last run's report (H0) |
| `GET /healthz` | none | version, running slug, queue depth, models |

## Troubleshooting

Every failure is written to the project's Log with the stage that
failed. Also check `make research-logs` on the server.

| Log says | Cause / fix |
|---|---|
| `failed at plan: llm: HTTP 400 … Invalid model name` | `research-utility` (or `RUNNER_RESEARCH_MODEL`) not defined in LiteLLM. Fix the LiteLLM config, `make restart-litellm` |
| `failed at plan: no queries and no seed URLs` | the planner returned nothing and the request had no URLs. Add detail to the request |
| `failed at gather: forager: …` | forager unreachable or erroring. `make research-logs`, check its token matches |
| `failed at gather: no usable sources (N discovered, M errors)` | every source was blocked or empty. Add seed URLs, or check the Tavily key |
| `failed at synthesize: researcher returned non-JSON` | the model ignored the JSON format. Retry; persistent failures mean a model swap |
| `parked … spend reached budget` | run it again with a higher budget: **Run again** on the project's page in the dashboard, or `POST /retry` with `budget_usd` |
| `interrupted at <stage>: the runner was stopping` or `interrupted while <state>: the runner restarted …` | the runner was updated, restarted or killed mid-run. Run it again: **Run again** on the project's page, or `POST /retry`. Answers already given are kept |
| `done · not validated (validation failed: …)` | the validator call failed; the research is kept as drafts. Re-run by setting `research_status: requested` |
| `done · … (validation skipped: budget reached)` | synthesis used the budget. Raise `budget_usd` and re-run if you want it reviewed |
| project stays `requested` | runner not running (`make research-up`), or the file is missing `kind: research` |
| `failed` · `housekeeper: waited more than 14 days for answers` | its saved work was pruned. Run it again (or set `research_status: requested` by hand) to start over |
| logs `runner.housekeeper_off` · `scope file rejected` | the scope file has an unknown field or `allow` value; the error names it |

## Security

- **Write scope is the boundary.** The runner can only write
  `04_Projects/<slug>.md` and `04_Projects/<slug>/research/**`. Slugs
  are validated and every path is re-checked after cleaning to stay
  inside that subtree, so model output can't steer a write elsewhere.
- Request text and every source are marked as untrusted in prompts.
  Model output is parsed as JSON and validated before any write.
- No shell, no email, no outbound calls except LiteLLM and forager.
  The runner holds no OpenWebUI credentials. Publishing to OpenWebUI is
  done by an n8n workflow.
- Logs are metadata only: slugs, stages, counts, spend.
- Paused runs (R4) hold fetched text and the model's drafts, so they
  live on the runner's own volume (`RUNNER_STATE_DIR`, 0600), not in
  the vault or the logs, and are removed when the project is done; the
  housekeeper (H0) prunes any left after 14 days.
- **The dashboard's token is the narrow one.** It can read questions,
  post answers, read the housekeeper's summary, and put a `failed` or
  `parked-budget` project back in the queue with a budget of at most
  $100, the orchestrator's limit for a new project. It can't create a
  project, and `/jobs` and `/status` refuse it. Each run it asks for
  is a line in that project's Log.
- The housekeeper deletes only runner-made files, only in the
  directories its scope file allows, and only once its dry run has been
  switched off in that file.

## Layout

```
cmd/scheff-runner/  HTTP server, env config, wiring
internal/vaultfs/   scoped vault reads/writes (the security boundary)
internal/queue/     vault-as-queue worker; closes runs a restart cut off
internal/research/  researcher role: plan, gather, synthesize, write; questions (R4)
internal/api/       HTTP handlers for questions, answers, run again and the housekeeper summary
internal/housekeeper/ scheduled cleanup of runner-made files (H0)
internal/forager/   forager client (mirrors forager's contract)
internal/llm/       LiteLLM client with per-call cost
```

## Checks and CI

`make check` runs `go vet` and `go test`. `make pii-scan` checks every
tracked file for personal data: copy `.pii-patterns.example` to the
gitignored `.pii-patterns` and fill in your own names, domains and
addresses (it prints file and line numbers, never the match).

CI (`.github/workflows/ci.yml`) runs on every push to `main` and every
pull request: `go vet`, `go test`, `govulncheck`, gitleaks over the
whole history, and the personal-data scan, whose patterns come from the
`PII_PATTERNS` repository secret (a fork's pull request skips that one
scan with a warning). Actions are pinned to commits and tools to exact
versions.

## License

Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
