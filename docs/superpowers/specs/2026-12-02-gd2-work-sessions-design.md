# GĐ2 P3 — Sized dispatch and work sessions (design)

Date: 2026-12-02. Status: approved 2026-12-02; §6 shell revised 2026-12-05 (option A: sandbox Bash commands only, not the claude process). Stage plan: ROADMAP D8 (GĐ2 P3, renamed from "proactive worker").

## Intent

The owner wants to stop typing prompts into a local CLI. After this phase they open a Telegram topic for a repo (first use: nexus-hub itself), write "fix X", then "now add Y", and the worker on their PC keeps implementing in the same repo and branch, remembering what it just did, like one Claude Code conversation. The hub improves itself through the hub.

The worker stays passive: it only does what it is told and never picks up work on its own. The orchestrator is the part that must get smarter. It must judge how big a request is and drive the worker at the matching level.

## Owner decisions (2026-12-02)

- "Proactive worker" is dropped. The worker never starts work by itself.
- Sizing (A): the orchestrator chooses how much process a request gets from its size.
- Approval (option 2): in a work-session topic, small and medium work runs at once; large work shows a plan and waits for Làm. A push to `develop` or a merge always needs the owner.
- Continuity (1a): the hub keeps the same Claude session per topic (`--resume` on the same worktree). When that session is gone, it falls back to a fresh session plus a hub summary.
- Sizer (2a): the Haiku router that already runs on every message also returns the size. Classify and plan run only for large work.
- The Lead's proposals were accepted as well:
  - `/session <repo>` opens the topic, and `/done` closes it.
  - Sizing applies everywhere. Skipping the approval applies only in session topics.
  - Work is committed on the session branch only. Push and draft PR happen only when the owner says so.
  - One job per session at a time. Messages sent while a job runs become follow-ups.
- Q1, the worker's role in the nexus-hub repo, was settled as proposed (§7).
- Q2, shell, was settled by the owner: "có chứ đó là quyền cơ bản của nó luôn". The executor gets Bash as a basic right, together with pre-built useful scripts and CLIs (§6).

## Goals

1. G1, sized dispatch. Every work request gets a size:
   - `small` and `medium` become one direct worker job, the existing `local_task` workflow with one `worker.run` step and no plan.
   - `large` goes through the existing orchestrated path (classify, plan, steps).
   - Questions and status stay with the assistant, as today.
2. G2, work sessions. A forum topic is bound to one repo, one branch and one worker session. Each owner message in it continues the same Claude session on the same worktree.
3. G3, CLI-like flow in a session:
   - Small and medium work runs without Làm/Huỷ.
   - Large work shows the plan first, then waits for Làm.
   - "push" or "tạo PR" pushes the branch and opens a draft PR.
   - `/done` ends the session.

## Non-goals

- No worker initiative: no polling ClickUp, no auto-fix of red CI, no reaction to review comments.
- No shell outside the OS sandbox of §6, and no shell on workers that cannot run that sandbox (non-Linux): they keep file tools only.
- No new provider and no change of the worker machine. Workers stay on the owner's PC.
- No change to merge rules. The Phase 9 merge approval stays the only way into `develop`.
- Today's flows outside session topics keep their approval: ClickUp task topics, the main chat and `/plan`. Only the size-based choice of process applies there.

## Anti-goals

These count as failures even if everything else works:
- The worker acts on chat that was not a request, for example "ok", "hay đó" or a question, inside a session topic.
- Two jobs edit the same session worktree at once.
- The session branch is pushed, merged or force-updated without the owner asking.
- The hub stores prompt text, code or worker output beyond what it stores today: instructions as rows, a summary of at most 2,000 runes per job.

## How it works today (facts the design builds on)

- Router: `internal/behavior/assistant_router.go`.
  - The Haiku JSON schema has route, reply, tier and intent; `start_work` escalates to the work tier.
  - Route-eval case file `examples/assistant/route-cases-vi.txt`, 68 cases, about 2,010 input tokens per call, gate 2,022.
- Work start: `start_task` (`internal/behavior/orchestrated_task.go`) always starts an orchestrated task.
  - Classify estimates `complexity` `xs`…`xl` (`internal/orchestrator/schema.go:21`). The value is stored and drives nothing.
- Direct path: `local_task` (`internal/behavior/local_task.go`).
  - It is a one-step workflow (`worker.run`) used by `/task`.
  - It waits in WAITING_FOR_USER until the job succeeds or is cancelled.
  - Follow-up instructions reach a running job with the heartbeat.
- Worker job (`internal/worker/job.go`):
  - The payload has `repo`, `task_id`, `clickup_task_id`, `title` and `instruction`; unknown keys are allowed.
  - Each job gets a worktree per job id and a branch `nexus/<task>-<short>` (`repo.go:223`).
  - Each run ends with commit, push and draft PR (`publish`, `job.go:728`), then the worktree is removed (`worker.go:288`).
  - `PrepareWorktree` reuses an existing local branch (`repo.go:278`).
- Executor (`internal/worker/executor.go`):
  - It runs `claude -p` with `--resume` support. The resume is used only inside one job for follow-ups.
  - It uses file tools only: no Bash, git or gh (`config.go:57-73`).
  - The repo's `test_command` (argv, no shell) runs after the executor.
  - Claude stores sessions per working directory, so a resumed session must run in the same path.
- Device capabilities: jobs carry `required_capabilities`, and leases match them against what the device reports (`worker_job_store.go`).
- Topics: `CreateForumTopic` exists (`telegram/bot.go:450`). Topics are bound to ClickUp tasks (`topic_links.go`).

## Approaches considered

Continuity:
- (a) Picked: keep the topic's Claude session. Store `session_id` and use a stable worktree path and a fixed branch, then `--resume` each job. It behaves most like the CLI. The session lives only on the PC, so (b) is the fallback.
- (b) A fresh session per message plus a hub summary and the branch's `git log`. Robust, but the worker loses detail.
- (c) One Claude process kept alive per topic. Most CLI-like, but it breaks when the PC sleeps and is hard to bound.

Sizer:
- (a) Picked: the router returns `size`. It adds no extra model call.
- (b) Use classify's `complexity`. That costs one more model call per message, which is slower and more expensive.

## Design

### 1. Size from the router

- The router schema gains `size`: `none | small | medium | large`.
  - `none` is required unless the intent is `work`, `deep` or `start_work`.
- Guidance in the prompt:
  - small: one file or a few lines, a rename, a text or config change.
  - medium: a feature or fix touching a few files with a clear outcome.
  - large: several parts, unclear scope, a new subsystem, or the owner asks for a plan.
- The route-eval case format gains an expected size on work cases. Strict size match counts in the score.
- The token gate is re-baselined in the plan. Target ≤ 2,150 input tokens per call; the plan fixes the number after a VPS eval run.
- Dispatch by size:
  - Outside session topics, small and medium use `local_task`, still behind today's Làm/Huỷ (`start_task` proposes a direct job instead of a plan). Large keeps today's orchestrated path.
  - Inside a session topic, see §3.
- The orchestrator may still override the size. If classify on the large path returns `xs` or `s`, the hub runs a direct job instead of a plan. The reverse never happens automatically.

### 2. Work session (storage and lifecycle)

New table `work_sessions` (new goose migration). Columns:
- workspace id
- chat id and thread id (unique while open)
- repo (registered)
- branch, always `nexus/session-<slug>-<short>`, so it stays inside `validJobBranch`
- worktree key, a stable id used as the worktree path on the worker
- executor session id, opaque and nullable, set from job results
- device id: the device that holds the worktree; later jobs require it
- state: `open | closing | closed`
- current execution id (nullable)
- created and updated times

Commands:
- `/session <owner/repo> [tên]` works in the owner chat. It creates a forum topic named `⚙ <repo> · <tên>`, stores the session and posts a short card (repo, branch, how to use).
  - The repo must be registered (`nh github-repo`), or a fixed error is sent.
  - At most 5 open sessions per workspace.
- `/done` in a session topic marks the session `closing`. It queues a `session_close` job, so the worker removes the worktree and keeps the local branch. The session is `closed` when that job finishes or after 24 h.
  - The topic stays, and later messages get a fixed "phiên đã đóng" reply.
- `/progress` and `/status` in a session topic show the session's current execution, as for any bound topic.

### 3. Message handling in a session topic

Order of checks for an owner message in an open session topic:

1. Commands (`/done`, `/progress`, …) run as usual.
2. A job is running for the session: the message becomes a follow-up instruction of that execution (existing mechanism). No router call is made.
3. The router runs with a session card (repo, branch, last job state, last summary in one line).
   - answer or progress: the reply goes to the topic, and no worker runs.
   - `work` with `small` or `medium`: start a `local_task` execution bound to the session, without Làm/Huỷ. The hub posts "▶ Đang làm (WF-n)…" and the existing progress message follows.
   - `work` with `large`: run classify and plan. Post the plan as a checklist with Làm/Huỷ. On Làm, run the plan's steps as session jobs, one after another, on the same worktree.
   - A push request ("push", "tạo PR", "đẩy lên"): queue a `session_publish` job with no executor run. The worker pushes the branch and opens or updates a draft PR, then the hub posts the PR link. This is deterministic phrase matching, plus router intent `publish` as a fallback.
4. Anything ambiguous goes to the assistant as an answer. The hub never starts work on low confidence: the router `clarify` intent asks back.

### 4. Worker changes

New payload fields, ignored by older workers. The hub only leases session jobs to devices that report capability `session.v1`.

```json
{"session": {"key": "<worktree key>", "branch": "nexus/session-…", "resume": "<executor session id or empty>",
             "history": "<hub summary, ≤ 4,000 runes, only when resume is empty or fails>"},
 "mode": "run | publish | close"}
```

- `run`:
  1. Prepare or reuse the worktree at `<root>/sessions/<key>` on the branch. It is not removed after the job.
  2. Run the executor with `--resume` when given. If Claude reports the session missing, run once more as a fresh session with the history section added to `.nexus/instructions.md`.
  3. Run `test_command`.
  4. Commit locally with the hub's commit message. There is no push and no PR.
  5. Return the result with the new `executor_session_id`.
- `publish`: push the branch (existing `Repos.Push` rules) and open a draft PR, or return the existing PR URL.
- `close`: remove the worktree and keep the branch.
- The instruction file of a session run tells the executor it is in an ongoing session, plus the repo's working rules (§7).
- `WorkerResult` gains `executor_session_id` (validated with `sessionIDRE`). The hub stores it on the session and never logs it.

### 5. Limits and safety

- One active execution per session; the hub enforces it with a row lock on the session.
- Session jobs use the existing worker limits (W8 wall time, max turns) and the quota stop and report from GĐ2 P1.
- Hub summary for the fallback: the last 10 owner instructions and job summaries of the session, capped. It is built from existing rows; nothing new is stored.
- Only the owner can use `/session` and session topics; other senders get the existing unauthorized reply.
- Logs carry ids, sizes, states and counts only.

## 6. Shell sandbox and toolkit (owner: shell is a basic right)

Shell: on Linux workers with `bwrap` and `socat`, executor runs get `Bash`, and every Bash command runs inside a bubblewrap sandbox.

Revised 2026-12-05 (owner chose option A): the first draft wrapped the whole `claude` process in bwrap and mounted `~/.claude` so `--resume` works. That mount exposes `~/.claude/.credentials.json`, the owner's Claude subscription token, to every Bash command. Now the `claude` process runs outside the sandbox as it does today (it keeps its credentials and its session store, so `--resume` is unchanged), and only its Bash commands are sandboxed. The mechanism is Claude Code's built-in Bash sandbox (bubblewrap on Linux), turned on through the `--settings` JSON the worker already passes:
- `sandbox.enabled: true`, `sandbox.failIfUnavailable: true` (no silent unsandboxed fallback), `sandbox.allowUnsandboxedCommands: false` (Claude cannot retry a command outside the sandbox), no `excludedCommands`.
- Writable: the session worktree (working directory), a per-session temp directory, and the Go build and module caches (`sandbox.filesystem.allowWrite`; Linux needs the paths to exist, so the worker creates them first). Everything else is read-only.
- Unreadable from Bash (`sandbox.credentials.files` mode `deny` or `sandbox.filesystem.denyRead`): `~/.claude/.credentials.json`, `~/.claude.json`, `~/.ssh`, `~/.config` (including gh), `~/.gnupg`, `~/.aws`, `~/.local/state`, the worker's own config and state, and the other worktrees.
- Environment: the worker's credential env (`ExecutorEnv` gh dir) is removed for runs with shell.
- Network: allowed domains only, with `strictAllowlist: true`. Builder's default list (Lead's call): the Go module proxy and checksum DB, `github.com` and its download hosts (read-only use), and `pkg.go.dev`. The list is a worker config value. No credentials are inside, so a push from the sandbox fails. `git push`, `gh` and `git` remote-changing commands also stay in `--disallowedTools`.
- No unix socket is allowed from Bash (no `allowUnixSockets`, no `allowAllUnixSockets`). Lead check 2026-12-05: a path-scoped `allowUnixSockets` entry still gave `Operation not permitted` on Linux, and `allowAllUnixSockets` would also reach the systemd user bus and ssh-agent. The `nexus` helper therefore uses a file mailbox in the job temp dir.
- The worker checks at start that it runs on Linux, that `bwrap` and `socat` are on PATH, and that `claude` is at least the shell minimum version; if any check fails, it does not report `shell.v1`. That `~/.claude/.credentials.json` is unreadable from Bash is proven in the live check, not at every start (a probe would spend quota).
- Lead check on the PC, 2026-12-05, Claude Code 2.1.337 with these keys: `~/.claude/.credentials.json` and `~/.config/gh/hosts.yml` were "no such file" from Bash and from `python3`; a host off the allow list was refused (`deny network-outbound example.com:443`) and `proxy.golang.org` answered 200; a write to `~` succeeded inside but did not reach the real home; a temp dir outside the worktree needs `--add-dir` because `blockReadsOutsideWorkingDirectories` also applies to Bash. The owner's zsh aliases leaked into Bash (`ls` ran `eza`), so the executor runs with `SHELL=/bin/bash`.
- Commit and push stay with the worker process outside the sandbox: the `run` mode commits, and `publish` pushes.
- Limits: the existing job wall time and turns. A process-group kill on cancel.
- On a device without `bwrap` (macOS, Windows, or Linux without it), the worker does not report capability `shell.v1`. Session jobs still run with file tools only, and the topic card says so once.

Toolkit, available to the executor inside the sandbox:
- System tools on PATH: `go`, `gofmt`, `make`, `git` (local commands only), `rg`, `jq`, `sqlc`, `goose` when installed. The worker probes them at start and reports the list.
- Repo scripts (nexus-hub, built in this phase):
  - `scripts/check.sh`: `go build ./...`, `go vet ./...`, `gofmt -l cmd internal`, `make docs-check`, `goose -dir db/migrations validate`, `make generate` drift.
  - Each line reports ok or fail, and the script exits non-zero on failure.
- `nexus` helper CLI, put on PATH by the worker. It talks to the worker process through a file mailbox in the session temp dir; the worker asks the hub with its lease, so no tokens are inside the sandbox.
  - `nexus ci`: the latest CI run of the session branch, with conclusion and failed test names (from `test.json`) and up to 40 lines of the first failure. The hub reads it with its GitHub read token.
  - `nexus task <ID or URL>`: a ClickUp task summary through the existing read tool rules.
  - `nexus say "<text>"`: posts a short message (≤ 500 runes) to the session topic, for example "đang chờ CI".
- Rules for the executor (instruction file):
  - Use `scripts/check.sh` before finishing.
  - Never run the full test suite locally. CI runs it after "push". This follows the owner's no-local-tests rule.
  - Targeted `go test -run` is also not run; read `nexus ci` instead.

## 7. Worker role in the nexus-hub repo (Q1, accepted)

`AGENTS.md` gains a role "Hub session worker": the Claude executor inside a hub work session.
- It writes production code and tests on its session branch.
- It runs `scripts/check.sh` and the tools of §6, and never the full suite.
- It never pushes, merges or edits `PCC-001`.
- The loop is: the owner talks in the topic, the worker edits and checks, "push" runs CI, and the owner merges through the Phase 9 approval.
- The opencode Implementer, Tester and Reviewer loop stays for phases the Lead plans in the CLI.

## Scope and order

This phase is large, so it is planned in two parts on the same design:
- P3a: router size and dispatch, work sessions, worker session modes, `executor_session_id`, `/session`, `/done`, publish, and file tools plus `test_command`.
- P3b: the Bash sandbox (§6, revised 2026-12-05), the toolkit (`scripts/check.sh`, the `nexus` CLI and its hub endpoints), and the `AGENTS.md` role.
P3a ships first, so sessions are usable as soon as possible; P3b follows right after.

## Left to the builder (plan)

- Exact table columns, indexes and sqlc queries.
- Router prompt wording, the route-eval case additions and the final token gate.
- Session card and fixed reply texts (Vietnamese).
- How plan steps on the large path attach to a session (execution field or step payload).
- Device pinning when the stored device is offline: the job waits and the topic is told so; no move to another device in P3.
