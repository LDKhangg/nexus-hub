# Phase Completion Report

Phase: GĐ2 P3a — Sized dispatch and work sessions

Status: Implemented, tested and reviewed on `feature/gd2-sessions`. Code head `04ce4f0`, test head `29ea44c`. Not merged into `develop` yet (owner merges). Base `develop` `f4d701b`. Design `docs/superpowers/specs/2026-12-02-gd2-work-sessions-design.md` and plan `docs/plans/2026-12-02-gd2-sessions.md`, both approved by the owner (2026-12-02).

Implemented requirements: REQ-1 … REQ-11 of the plan. PCC: FR-035, FR-040, FR-043 (partial), FR-046, FR-048, FR-049, FR-057 (partial), FR-058 (partial), FR-060 (partial), FR-061 (partial), FR-067 (partial).

Delivered components:
- Sizing (S1): every router decision carries `size` (`none | small | medium | large`, normalized per L1); the usage line logs `size=`; route-eval accepts `<expected>:<size>`. Outside sessions, a confirmed small or medium request starts one `local_task` job instead of a plan (still after Làm/Huỷ, P2a confirm rule kept). On the orchestrated path, a classify `xs`/`s` plan with one `repo.write` task runs as one direct job. The "size: <v>" line goes into the work turn only for sized work.
- Sessions (S2): `/session <owner/repo> [tên]` opens a forum topic `⚙ <repo> · <tên>`, stores a `work_sessions` row (migration `00045_work_sessions.sql`), fixes the branch `nexus/session-<slug>-<6 hex>` (Vietnamese folded), and posts the card. At most 5 open sessions per workspace, one per topic. `/done` moves the session to `closing` under the session row lock, cancels its running execution, then queues one close job. Repeated `/done` never queues a duplicate. The session becomes `closed` only when the close job succeeds, or after 24 h. Session jobs lease only to devices whose poll advertises `session.v1`; the first lease pins the device, and an offline pinned device gets one waiting notice per job.
- Worker (S3): `run` mode keeps `<root>/sessions/<key>` on the session branch, resumes the Claude session with `--resume`, falls back exactly once to a fresh session with the hub history when the session is missing, runs `test_command`, and commits locally without push. `publish` pushes the session branch and opens a draft PR, or returns the existing PR. `close` removes the worktree and keeps the branch. Executor arguments are unchanged apart from `--resume`. Executor session ids are validated (`^[A-Za-z0-9_-]{1,128}$`) and never logged.
- Session routing (S4): in an open session topic, an owner message is a follow-up while a job runs. Otherwise the router runs with a session line (repo, branch, last state, last job summary; ≤ 300 bytes). Small or medium work starts at once ("▶ Đang làm (WF-n)…"). Large work, or deep work with a size, shows the plan with Làm/Huỷ; on Làm the plan tasks run one after another as session `run` jobs on the pinned device. A push phrase (L6) queues `publish` and reports "Đã đẩy <branch> · PR nháp: <url>". Router turns in sessions are logged and kept in the thread history. `/progress` and `/status` in the topic show the session's last execution.

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only. Owner-approved Test Plans: #1a hub (TC-1..TC-34), #1b worker (TC-B1..TC-B23), fix round (TC-F1..TC-F12 incl. TC-F9a..d), plus regressions for every fixed defect.

Test results: CI run 47100050419 on `29ea44c`: success, 3,715 tests passed, no fail, skip, race or panic. Final Test Report PASS. Review Report #4 APPROVE on `29ea44c`.

Evidence:
- Route eval on the VPS (Lead ops run, Haiku, `examples/assistant/route-cases-vi.txt` with 17 sized cases): 77/78 in each run after the size prompt fix, all sized cases passing; average 2,152 router input tokens per call against a 2,150 gate. Lead ruling: accepted (one rotating miss on old borderline cases, harmless).
- Defects found by tests and fixed: D1 slug dropped Vietnamese letters (`0e248dc`); D3 session router usage not logged, queued turn logged `skip`, router replies missing from history (`68e2246`); worker D1 a missing session on the final run counted as success, D2 hostile executor session id returned (`b7d46b0`); "size: none" on every work turn (`a9de55c`).
- Review #1 (`f92f192`): R1 Critical (the second task of a session plan could run outside the session and push), R2–R4 Important (progress after the first job, `/done` not locked against starts, failed close still closed the session). Fixed in `f522f81`. Review #2: interrupted close told the owner to retry (`48e7f19`, `f3bdba3`). Review #3: retry hint after the 24 h sweep had closed the session (`04ce4f0`). Review #4 APPROVE.
- Owner rulings: D2 keeps the P2a clarify rule (≥ 2 candidates); a session clarify falls back to the assistant turn. Lead rulings: S4-Q1 plan rows stored before the Làm/Huỷ card as today; B22 session executor args equal the non-session args plus `--resume`; "once" for close notices relies on the store emitting one Finished notice per transition; a worktree left after a self-closed session is not cleaned automatically in P3a (the owner is told).
- Agents: opencode implementer, tester and reviewer; Claude Sonnet subagents for fix S4b and one test round while the OpenAI quota was out (owner's choice, 2026-12-03).
- Lead miss: CI was red from `ce30d86` until `a9de55c` and the first Phase Brief went out without checking it; fixed before any test report.
- Ledger `.superpowers/sdd/gd2-sessions/progress.md` (local).

Not verified live: `/session` and `/done` in Telegram; a real worker resuming a Claude session on the PC; publish to GitHub; a large plan in a session; the offline pinned device notice.

Test debt: none.

Next: owner merges `feature/gd2-sessions` into `develop` (migration `00045`); deploy; update the worker on the PC (it must advertise `session.v1`); live check: `/session <repo> test`, a small request, a follow-up while it runs, "ok" (no job), "push", `/progress`, `/done`. Remove the VPS `lead-tools/nh-p3` binary and the route-cases copy. Then P3b (sandboxed shell, toolkit, worker role).
