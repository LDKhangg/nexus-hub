# GĐ2 P3 — Sized dispatch and work sessions (design)

Date: 2026-12-02. Status: draft for owner approval. Stage plan: ROADMAP D8 (GĐ2 P3, renamed from "proactive worker").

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
- No shell for the worker executor beyond what the owner rules in Open question Q2. File tools stay the default.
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
- The instruction file of a session run tells the executor it is in an ongoing session, plus the repo's working rules (see Q1).
- `WorkerResult` gains `executor_session_id` (validated with `sessionIDRE`). The hub stores it on the session and never logs it.

### 5. Limits and safety

- One active execution per session; the hub enforces it with a row lock on the session.
- Session jobs use the existing worker limits (W8 wall time, max turns) and the quota stop and report from GĐ2 P1.
- Hub summary for the fallback: the last 10 owner instructions and job summaries of the session, capped. It is built from existing rows; nothing new is stored.
- Only the owner can use `/session` and session topics; other senders get the existing unauthorized reply.
- Logs carry ids, sizes, states and counts only.

## Open questions for the owner

- Q1, the role of the worker inside the nexus-hub repo. `AGENTS.md` says the Claude session is the Lead and never writes production code; opencode writes code and tests. The worker's Claude reads `CLAUDE.md`, so it would see itself as the Lead and could refuse to code. Proposal: add a role "Hub session worker" to `AGENTS.md`. It writes code and tests on its session branch with file tools only, runs no test suite (CI runs it after "push"), and owner approval is still needed for merge.
- Q2, shell for the worker. Today the executor has no Bash, so it cannot run `go build` or `go vet` while working. The repo's `test_command` runs after each job (for nexus-hub: `go vet ./...`). Proposal: keep file tools only, and set nexus-hub's `test_command` to `go vet ./...` so each job still gets a compile check.

## Left to the builder (plan)

- Exact table columns, indexes and sqlc queries.
- Router prompt wording, the route-eval case additions and the final token gate.
- Session card and fixed reply texts (Vietnamese).
- How plan steps on the large path attach to a session (execution field or step payload).
- Device pinning when the stored device is offline: the job waits and the topic is told so; no move to another device in P3.
