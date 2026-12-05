# GĐ2 P3a — Sized dispatch and work sessions

**Status:** APPROVED 2026-12-02 by the owner in chat ("duyệt"). The design was approved by the owner in chat on 2026-12-02 ("duyệt").

**Goal:** Every work request gets a size that decides how much process it runs through. The owner can open a Telegram topic bound to a repo with `/session` and keep instructing the worker there like one CLI conversation, in one Claude session and one branch, until `/done`.

**Architecture:**
- The Haiku router gains a `size` field. Small and medium work become one direct `local_task` job; large work keeps the orchestrated path.
- New `work_sessions` rows bind a forum topic to a repo, a fixed `nexus/session-…` branch, a stable worktree key, the worker's Claude session id and a pinned device.
- Session jobs reuse the `local_task` workflow and the lease protocol. Their payload gains a `session` block and a `mode`, and only devices that report capability `session.v1` lease them.
- The worker keeps the session worktree, resumes the Claude session, commits locally, and pushes only in `publish` mode.

**Tech Stack:** Go, PostgreSQL (goose migration 00045, sqlc), existing Telegram, workflow and worker bridge code. No new dependency.

**Spec:** `docs/superpowers/specs/2026-12-02-gd2-work-sessions-design.md` (approved; §1–5 and the P3a scope). §6 shell sandbox and toolkit and §7 the `AGENTS.md` role are P3b, out of scope here. PCC-001 FR-043, FR-046, FR-049, FR-060, FR-061, FR-035 (read-only contract).

## Global Constraints

- Code, docs and commits in English. Owner-facing texts in Vietnamese.
- Baseline `develop` `f4d701b`. Branch `feature/gd2-sessions` (design `c69792b`).
- One handoff at a time. Implementer writes production code only, Tester tests only, Reviewer is read-only.
- Nobody runs `go test` locally; CI runs the suite.
  - Allowed checks: `go build ./...`, `go vet ./...`, `gofmt -l cmd internal`, `make generate` (second run clean), `goose -dir db/migrations validate`.
- Tests use fakes and never call Anthropic, ClickUp, GitHub or Telegram. Worker tests use fake git and executor runners, as Phase 7a does.
- Never log or store prompt text, owner text, code, executor output or the executor session id.
  - Log lines carry ids, sizes, states, modes and counts only.
  - The executor session id is stored only in `work_sessions.executor_session_id` and travels only in the job payload and result.
- Worker executor tools are unchanged: file tools only, no Bash. The repo's `test_command` still runs after a `run` job.
- Push only from `publish` mode, only the session branch, and only through `Repos.Push` rules (`nexus/` prefix, never the default branch, never force). No merge path changes; Phase 9 merge approval stays.
- Outside session topics, every start of work keeps today's Làm/Huỷ confirmation.
- Router: the case set stays all-pass and router input tokens per call ≤ 2,150, measured by the Lead's VPS route-eval run.
- Older workers, without `session.v1`, never lease session jobs. Non-session jobs behave exactly as today.
- Generic hub: no person, chat, repo or device name is hard-coded.

## Review Focus

- The owner writes "ok", "hay đó" or a question in a session topic with no job running: the reply comes from the assistant and no job is created (anti-goal 1). Test in S4.
- Two owner messages arrive within a second in a session topic with no job running: exactly one execution starts, and the second message becomes its follow-up instruction (anti-goal 2). Test in S4.
- The worker reports that `--resume` failed with a missing session: the same job reruns once as a fresh session with the hub history in `.nexus/instructions.md`, and the result carries the new session id. Never two fallback runs, and never a failed job only because the session is gone. Test in S3.
- `/done` is sent while a job is running: the running job is cancelled first (existing cancel path), then the close job runs. No new run starts after `/done`. Test in S2 and S4.
- The pinned device is offline when the owner writes: the job waits, the topic gets "Máy giữ phiên này đang offline, em sẽ chạy khi máy online." once per job, and no other device leases it. Test in S2.

## 1. Decisions

### 1.1 Owner decisions (2026-12-02)

- There is no proactive worker: the worker only acts on the owner's instructions.
- Sizing approach A: process depth follows size. The sizer is the router (2a).
- Approval option 2, in session topics only:
  - small and medium run at once;
  - large shows the plan and runs on Làm;
  - push to develop and merge always need the owner.
- Continuity 1a: `--resume` the topic's Claude session on the same worktree. When that is not possible, fall back to a hub summary.
- Lead proposals accepted:
  - `/session <repo> [tên]` and `/done`;
  - sizing applies everywhere, skipping the approval only in sessions;
  - commit per job, push and PR only on the owner's word;
  - one job per session.
- Shell and toolkit (design §6) and the worker role (§7) are P3b.

### 1.2 Lead calls (owner may override)

- L1: size values are `none | small | medium | large`. A non-`none` size is required with intent `start_work`, and optional with `work` and `deep`. It is `none` for every other intent; a schema-valid but inconsistent value is normalized: `start_work` with `none` becomes `medium`, and any other intent keeps only `none`. Status lookups and actions on workflows (intent `work`, size `none`) never become worker jobs.
- L2: outside sessions, `start_task` gains an optional argument `size` (the router's value is passed into the work turn's card). With `small` or `medium` and a repo plus task or a repo only, the Làm proposal starts a `local_task` execution instead of an orchestrated task. Otherwise it starts today's orchestrated path.
- L3: on the orchestrated path, if classify returns complexity `xs` or `s` and the plan has exactly one task whose only capability is `repo.write`, the hub replaces the plan with one `local_task` job. It never upgrades a size on its own.
- L4: the session branch is `nexus/session-<slug>-<short>`.
  - `slug` is the `tên` folded to `[a-z0-9-]`, at most 24 characters, default `s`.
  - `short` is 6 lowercase hex characters from the session id.
  - The worktree key is the session id (UUID).
- L5: at most 5 open sessions per workspace, and one open session per topic.
- L6: the push request is matched deterministically, after folding, as the whole message. Patterns: `push`, `push di`, `tao pr`, `mo pr`, `day len`, `push len`, `tao pull request`, optionally with `e`, `em`, `nha`, `di` or `giup a`. There is no new router intent.
- L7: on the large path in a session, the plan is shown as the REQ-9 checklist of P2b with Làm/Huỷ. On Làm, each plan task runs as one session `run` job in dependency order, on the same worktree, and its instruction is the task title plus acceptance hint. Evaluate runs after the last job as today.
- L8: the fallback history (`session.history`) holds the last 10 instruction rows of the session's executions plus each job's result summary, oldest first, capped at 4,000 runes. It is sent only when `resume` is empty, or on the fallback rerun.
- L9: device pinning. The first leased session job sets `work_sessions.device_id`. Later session jobs carry `pinned_device_id`, and the lease query skips them for other devices.

## 2. Requirements and acceptance

| REQ | Observable behaviour | PCC | Task |
|---|---|---|---|
| REQ-1 | Every router decision carries `size` per L1. Route-eval case lines may give an expected size as `<expected>:<size>` (for example `start_work:small`); a case with an expected size passes only when route, intent and size all match. The usage log line gains `size=<v>`. | FR-043, FR-046 | S1 |
| REQ-2 | Outside session topics, a confirmed small or medium work request starts one `local_task` execution (L2), still after Làm/Huỷ. Large requests start the orchestrated task as today. | FR-049, FR-060 | S1 |
| REQ-3 | On the orchestrated path, the classify `xs`/`s` single-task case runs as one `local_task` job (L3), and the `/progress` view shows a direct job. | FR-046, FR-049 | S1 |
| REQ-4 | `/session <owner/repo> [tên]` in the owner chat creates a forum topic `⚙ <repo> · <tên>`, stores an open session (L4, L5) and posts the card (§2.1) in the topic. An unregistered repo gets `msgPlanRepoUnknown`. A sixth open session gets "Đang có 5 phiên mở; đóng bớt bằng /done trong topic phiên." Without forum topics enabled, the reply is the existing topic-unavailable text. | FR-035, FR-060 | S2 |
| REQ-5 | `/done` in an open session topic: cancels a running session execution through the existing cancel path, marks the session `closing`, queues a `close` job and replies "Đã đóng phiên. Branch vẫn giữ: <branch>." The session becomes `closed` when the close job ends, or after 24 h. Any later message in that topic gets "Phiên này đã đóng. Mở phiên mới bằng /session." | FR-060, FR-061 | S2 |
| REQ-6 | In an open session topic, an owner non-command message is handled as follows:<br>(a) a session execution is running: the message is stored as its follow-up instruction (existing path), with no router call and the reply "Đã thêm vào việc đang chạy.";<br>(b) otherwise the router runs with the session card line. `answer`, `progress` and `clarify` reply in the topic with no job;<br>(c) `start_work`, or `work` with size `small` or `medium`: one `local_task` execution bound to the session starts at once, the topic gets "▶ Đang làm (WF-n)…" and the existing progress message follows. | FR-035, FR-043, FR-060 | S4 |
| REQ-7 | In a session topic, `start_work` or `work` with size `large` (or `deep` with a size) runs classify and plan, posts the plan checklist with Làm/Huỷ, and on Làm runs the plan tasks as session `run` jobs per L7. Huỷ stores nothing new. | FR-048, FR-049 | S4 |
| REQ-8 | A push request (L6) in a session topic with no job running queues a `publish` job. The topic gets "Đã đẩy <branch> · PR nháp: <url>" or the fixed failure text of the result's reason code. While a job runs, the reply is "Đợi việc đang chạy xong rồi em đẩy nhé." and nothing is queued. | FR-060, FR-067 | S4 |
| REQ-9 | Worker `run` mode for a session payload:<br>(1) prepare or reuse the worktree `<root>/sessions/<key>` on the session branch, and keep it after the job;<br>(2) run the executor with `--resume <id>` when given; if the run fails because the session is missing, rerun once fresh with the history section in `.nexus/instructions.md`;<br>(3) run `test_command`;<br>(4) commit locally with the hub's message, without push or PR;<br>(5) return a result with `executor_session_id`.<br>Follow-ups during the job keep today's behaviour. | FR-061, FR-067 | S3 |
| REQ-10 | Worker `publish` mode pushes the session branch and opens a draft PR, or returns the existing PR's URL, with no executor run. `close` mode removes the session worktree and keeps the branch. The worker reports capability `session.v1`. The hub stores `executor_session_id` and the device per L9, and session jobs lease only to `session.v1` devices and the pinned device. | FR-057, FR-058, FR-060 | S2, S3 |
| REQ-11 | One execution per open session at a time (row lock on the session). Only the owner can use `/session`, `/done` and session topics; other senders get today's unauthorized handling. `/progress` and `/status` in a session topic show the session's executions. | FR-040, FR-060 | S2, S4 |

### 2.1 Session card (REQ-4)

```
⚙ Phiên làm việc · <owner/repo>
Branch: <branch>
Nhắn yêu cầu ở đây, em giao worker làm tiếp trên branch này.
Việc nhỏ/vừa: chạy luôn · việc lớn: em gửi kế hoạch để anh bấm Làm.
"push" hoặc "tạo PR" để đẩy branch · /done để đóng phiên.
```

The router session line (REQ-6b), ≤ 300 bytes: `session: repo=<owner/repo> branch=<branch> last=<state of last execution or none> summary=<first 120 runes of last job summary>`.

## 3. Interface decisions

- Migration `00045_work_sessions.sql`:
  - table `work_sessions (id uuid pk, workspace_id, chat_id bigint, thread_id bigint, repo text, name text, branch text, executor_session_id text null CHECK (executor_session_id ~ '^[A-Za-z0-9_-]{1,128}$'), device_id uuid null, state text CHECK in ('open','closing','closed'), current_execution_id bigint null, created_at, updated_at, closed_at null)`;
  - a unique index on `(workspace_id, chat_id, thread_id) WHERE state <> 'closed'`;
  - `worker_jobs` gains `pinned_device_id uuid null`;
  - `local_task` route rows gain `session_id uuid null`.
- `behavior`:
  - `type WorkSession struct { ID, WorkspaceID string; ChatID, ThreadID int64; Repo, Name, Branch, ExecutorSessionID, DeviceID, State string; CurrentExecutionID int64 }`;
  - `type WorkSessionStore interface { Open(ctx, WorkSession) (WorkSession, error); ByTopic(ctx, ws string, chatID, threadID int64) (WorkSession, error); LockForStart(ctx, ws, id string, start func(WorkSession) (int64, error)) (int64, error); SetResult(ctx, ws, id, executorSessionID, deviceID string) error; Close(ctx, ws, id string, closing bool) error; CountOpen(ctx, ws string) (int, error) }`;
  - `ErrSessionBusy` when `LockForStart` finds a non-terminal current execution;
  - `LocalTaskRequest` gains `SessionID string` and `Mode string` (`run|publish|close`);
  - `localJobPayload` gains `Session *SessionPayload` and `Mode string`;
  - `type SessionPayload struct { Key, Branch, Resume, History string }` (JSON `key`, `branch`, `resume`, `history`);
  - `WorkerResult` gains `ExecutorSessionID string` (`json:"executor_session_id"`);
  - `CapabilitySession = "session.v1"`.
- Router: `assistantDecision` gains `size string`; the schema adds `size` with the enum of L1. `RouteEvalCase` gains `Size string`.
- `start_task` input schema gains `"size":{"type":"string","enum":["small","medium","large"]}`.
- `worker`:
  - `JobPayload` gains `Session *SessionSpec` and `Mode string`;
  - `func (r *Repos) SessionWorktreePath(key string) string`;
  - `func (r *Repos) PrepareSessionWorktree(ctx, clone, key, branch, defaultBranch string) (string, error)`;
  - `func (r *Repos) ExistingPR(ctx, wt, branch string) (string, error)`;
  - `ExecResult` gains `SessionMissing bool`, set when Claude's output says the resumed session was not found.

## 4. File ownership map

| Task | Files |
|---|---|
| S0 (Lead) | `examples/assistant/route-cases-vi.txt` (expected sizes on existing work cases, plus about 12 new sized cases) |
| S1 | `internal/behavior/assistant_router.go`, `assistant_route_eval.go`, `assistant.go` (log, card size), `assistant_tools.go` (`start_task` size), `orchestrated_task.go` (direct path, L3), `cmd/route-eval` if the case parser lives there |
| S2 | `db/migrations/00045_work_sessions.sql`, `db/queries/*.sql`, generated sqlc, new `internal/adapters/storage/work_session_store.go`, `worker_job_store.go` (pinned device, capability filter), new `internal/behavior/work_session.go` (`/session`, `/done`, card, close sweep), `inbox_worker.go` (commands), `validate.go` (reserved `/session`, `/done`), `/help` text, wiring in `cmd/server` |
| S3 | `internal/worker/job.go` (session payload, modes, commit only, history), `repo.go` (session worktree, existing PR), `executor.go` (`SessionMissing`), `worker.go` (keep session worktrees, report `session.v1`), `internal/behavior/worker_jobs.go` (`ExecutorSessionID`), `local_task.go` (session payload, store result) |
| S4 | `internal/behavior/work_session_route.go` (new: REQ-6/7/8 handling), `assistant.go` and `inbox_worker.go` (session topic hook before topic rules), `orchestrated_task.go` (session plan steps per L7) |

## 5. Task packets

- **S0 (Lead)**: sized route cases. Commit `docs: P3a sized route cases`.
- **S1**: REQ-1, REQ-2, REQ-3. Commit `feat(assistant): size work requests and dispatch small work directly`. Then the Lead runs route-eval on the VPS (temporary binary, removed afterwards).
- **S2**: REQ-4, REQ-5, REQ-10 (hub lease side), REQ-11 (lock, owner-only). Commit `feat(sessions): work session topics with /session and /done`.
- **S3**: REQ-9, REQ-10 (worker side, result storage). Commit `feat(worker): session jobs resume one Claude session on one branch`.
- **S4**: REQ-6, REQ-7, REQ-8, REQ-11 (`/progress` in sessions). Commit `feat(sessions): run owner messages in a session topic by size`.

Each task commit ends with `Tests not run.` and the attribution line (AGENTS.md).

## 6. Agent dispatch and evidence gates

```text
S0 → S1 → route-eval → S2 → S3 → S4 → Tester/CI (REQ-1..11) → Reviewer → fixes
same-head PASS + APPROVE → completion report → owner merges → worker update on the PC
```

- Agents: opencode agents through `scripts/agent-handoff.sh`. The Lead writes briefs and judges. Tests and review may split by area: router and dispatch; sessions on the hub; worker.
- Eval gate after S1: all case lines pass, and router input tokens per call ≤ 2,150.
- Live check after deploy, with the worker updated on the PC:
  1. `/session <repo> thử`.
  2. A small doc change: it runs at once and commits on the branch.
  3. "giờ sửa thêm …": the worker remembers the previous change (same session id).
  4. A large request: plan, then Làm.
  5. "push": draft PR link.
  6. `/done`: the worktree is removed and the branch is kept.

## 7. Phase completion gate

- Test Report PASS and Review Report APPROVE on the same code head. CI green with no skip, race or panic.
- `docs/product/TRACEABILITY.md` updated for the cited PCC IDs, plus a Phase Completion Report in `docs/product/reports/`. ROADMAP D8 notes P3 as "sized dispatch and work sessions" (P3a, P3b).
- Merge into `develop` only on the owner's word.
