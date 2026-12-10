# GĐ2 — CI result notifications from GitHub webhooks

**Status:** APPROVED 2026-12-10 by the owner in chat ("duyệt").

**Goal:** When a GitHub Actions run finishes on a `/session` branch or on
the default branches (`develop`, `main`), the owner gets one Telegram
message without asking: green is one short line; red names the workflow,
the failed tests and the first failure lines. Session branches report into
their session topic, default branches into a fixed "CI" topic.

**Architecture:**
- A new webhook source `github`: `POST /webhook/github/:integrationID`,
  verified with `X-Hub-Signature-256` (HMAC-SHA256, constant-time) against a
  secret stored with the secret command. Only `workflow_run` with action
  `completed` is accepted; everything else is answered `ignored`.
- The event goes through the existing acceptor (durable inbound store,
  deduplicated by `X-GitHub-Delivery`), then a consumer routes and renders
  it and sends one Telegram message per (repo, run id, attempt).
- Failure details reuse the CI reader behind `nexus ci`
  (`githubtools.BranchCI`, test-logs artifact) through the workspace's
  GitHub App account.

**Tech Stack:** Go, existing webhook handler, relay acceptor, Telegram
delivery, GitHub client. A migration only if the integration or the sent
marker cannot use existing tables (T1/T2 report it as a Ruling).

**PCC IDs:** FR-012 (inbound event normalization), FR-018 / FR-025 /
NFR-004 (idempotent, deduplicated inbound events), FR-027 (unknown event
types handled safely), NFR-001 (no lost acknowledged events), NFR-013 /
NFR-018 (public endpoint authenticated by signature), FR-133 / FR-135 /
FR-137 (completion and failure notifications on Telegram).

## Global Constraints

- Code, docs and commits in English; Telegram texts in Vietnamese. No Claude
  attribution in commits.
- Baseline `develop` `c54c641`. Branch `feature/gd2-ci-notify`.
- One handoff at a time. Implementer writes production code only, Tester
  tests only, Reviewer is read-only. Nobody runs `go test` locally; CI runs
  the suite. Allowed checks: `go build ./...`, `go vet ./...`,
  `gofmt -l cmd internal`, `make generate` (second run clean),
  `goose -dir db/migrations validate`.
- The webhook secret never appears in argv, logs, errors or replies; it is
  read from stdin by the setup command and stored encrypted like other
  secrets.
- A bad or missing signature is `401` before the body is parsed; the body
  is capped like the ClickUp webhook. Logs carry delivery id, repo, run id
  and codes only, never payload text.
- Telegram text takes only: workflow name, repo, branch, short SHA,
  conclusion, run URL, failed test names and failure lines (already capped
  by the CI reader). Branch and workflow names are cleaned for Telegram.
- Generic hub: no repo, branch or workflow name hard-coded except the
  default-branch rule (`develop`, `main`, or the repo's default branch from
  the payload).
- Tests use fakes only; never the real GitHub or Telegram.

## 1. Owner decisions (2026-12-10, in chat)

1. Approach: the hub ingests GitHub App `workflow_run` webhooks (option 2,
   chosen 2026-12-07).
2. Scope: only `/session` branches and default branches ("Branch session +
   develop").
3. Outcomes: both green and red; cancelled and skipped are not reported
   ("Cả xanh và đỏ").

## 2. Requirements

- **REQ-1** `nh github-webhook init --workspace-id <ws>` creates (or reuses)
  the workspace's `github` webhook integration, reads the secret from stdin,
  stores it, and prints the callback path `/webhook/github/<id>` and the
  GitHub App settings to set (URL, secret, event "Workflow runs",
  permission `actions: read`). Running it again rotates the secret and
  keeps the id.
- **REQ-2** `POST /webhook/github/<id>`: unknown or disabled integration
  `404`; body over the cap `413`; missing or wrong `X-Hub-Signature-256`
  `401`; valid signature but event other than `workflow_run`, or action
  other than `completed`: `200 {"status":"ignored"}`; a `ping` event:
  `200 ignored`. A valid `workflow_run completed` is stored once per
  `X-GitHub-Delivery`; a redelivery answers `duplicate`.
- **REQ-3** Routing: conclusion `success` → green; `failure` or
  `timed_out` → red; anything else (cancelled, skipped, neutral,
  action_required, stale) → no message. Branch = `head_branch`. If an open
  work session of that workspace has the same repo and branch → its topic.
  Else if the branch is `develop`, `main` or the payload's
  `repository.default_branch` → the fixed "CI" topic of the owner chat
  (created on first use like a behavior's `report.topic`). Else → no
  message. Runs from forks (`head_repository` ≠ `repository`) → no message.
- **REQ-4** Green text: `✅ <workflow> · <repo>@<branch> <sha7> — xanh` +
  run link. Red text: `❌ <workflow> · <repo>@<branch> <sha7> — đỏ` + run
  link + failed test names and the first failure lines when the test-logs
  artifact of that same head SHA can be read; otherwise "Không đọc được log
  test" (missing `actions: read` or no artifact). Total ≤ 4000 bytes.
- **REQ-5** At most one message per (repo, run id, run attempt), across
  redeliveries, restarts and both workflows of one push (each workflow run
  is its own message). A re-run (new attempt) is reported again.
- **REQ-6** A GitHub or Telegram failure while sending is retried by the
  consumer like other notices; a run whose details cannot be read is still
  reported (without details), never dropped.
- **REQ-7** Runbook: a "CI notifications" section — setup command, GitHub
  App webhook URL and secret, event "Workflow runs", `actions: read`,
  Cloudflare Access bypass for `/webhook/*` (already in place), what is
  reported where, how to turn it off (disable the integration).

## 3. Tasks

### T1 — Integration, setup command, webhook endpoint
- Integration kind/source `github` (follow how the ClickUp source
  integration, its secret and `ValidateClickUpSource` work); setup command
  in `cmd/setup-notices` (REQ-1).
- Route `/webhook/github/:integrationID` in `cmd/server/main.go` (before the
  generic `:source` route, or by extending `HandleWebhook`); verified parser
  for `workflow_run` producing one normalized event with only the fields
  REQ-3/REQ-4 need (REQ-2). Store through the acceptor with dedupe key the
  delivery id.

### T2 — Consumer: route, render, send
- Consumer of the stored `github.workflow_run` events: REQ-3 routing
  (work session lookup by workspace, repo, branch, state open — add a store
  query if missing), REQ-4 render with the CI reader for red runs, REQ-5
  sent marker, REQ-6 retries. Telegram send through the existing delivery
  with the session topic or the "CI" fixed topic.

### T3 — Runbook
- REQ-7; `make docs-check` clean; configuration reference updated if a new
  setting is added.

## 4. Review Focus

- A forged request with a wrong signature, or a valid signature but a
  replayed delivery id: `401` / `duplicate`, no message.
- One push to `develop` runs `ci` and then `deploy`: two messages in "CI",
  each once, even when GitHub redelivers both.
- A red run on a session branch where the artifact belongs to a newer push:
  the message does not show the newer run's failures.
- A branch that is neither a session branch nor a default branch, and a
  fork PR run: no message.
- The secret never appears in logs, process list or replies.

## 5. Out of scope

- Check runs, statuses and PR review events; deploy health beyond the
  workflow's own conclusion.
- Auto-fixing red CI or reopening a session.
- Notifications to channels other than Telegram.
