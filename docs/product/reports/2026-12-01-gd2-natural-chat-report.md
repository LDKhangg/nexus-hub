# Phase Completion Report

Phase: GĐ2 P2a — Natural chat understanding and cost

Status: Implemented, tested and reviewed on `feature/gd2-understanding` at head `3782559` (code head `adac8d6`). Not merged into `develop` yet (owner merges). Base `develop` `2cf544c`. Design `docs/superpowers/specs/2026-11-30-gd2-natural-chat-design.md` and plan `docs/plans/2026-11-30-gd2-natural-chat.md`, both approved by the owner on 2026-11-30 (confirmation option 1: ask only when the hub inferred the target).

Implemented requirements: REQ-1 … REQ-8 of the plan. PCC: FR-035, FR-037, FR-042 (partial), FR-043 (partial), FR-053, NFR-030 (partial).

Delivered components:
- Measurement (N1): `nh assistant route-eval --file` reads `<expected>|<history>|<message>` (old two-field form still parses), history kinds `wf1`, `wf2`, `pr`, `offer`, strict `start_work`/`clarify` matching, per-case route, intent, router error and tokens, and a summary line; reply text is never printed. The `assistant turn` log line carries `est_usd`.
- Prompts and card (N2): router and assistant prompts handle casual Vietnamese (no diacritics, slang, typos, mixed English) and never ask the owner to rephrase as a command. Each work/deep turn carries a recent-state card read from the DB: up to five open workflows bound to the conversation (WF-n, sanitized and redacted short title, state), the last owner-typed reference, and the topic task; bounded to 6,000 bytes. The router sees a one-line form (400 bytes) that keeps every workflow ref, and now also runs in task topics and on workflow-targeted turns.
- Intents (N3): the router returns a required `intent` (`answer`, `work`, `deep`, `start_work`, `clarify`). `clarify` is valid only with two or more candidates; `start_work` escalates to the work model with a one-line hint to use `start_task`. Any router failure goes to `work`, never to an action.
- Start work from plain words (N4): `start_task` accepts a registered repo without a ClickUp task. A start whose target the hub inferred (task or repo the owner did not type, or a different task inside a topic) does not start: it sends "Em hiểu: <request, max 200 runes, secrets redacted> — <target>" with "Làm"/"Huỷ" through the approval store (`assistant_start_work`). "Làm" starts exactly like an explicit start (double tap starts once); "Huỷ" or expiry starts nothing. Owner-typed targets start at once.

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only. TC-1..TC-25 of the approved Test Plan plus regressions for R1, R2, R4.

Test results: CI run 46596026507 on `3782559`: success, no fail, skip, race or panic.

Evidence:
- Route eval on the VPS (Lead ops run, Haiku, case set `examples/assistant/route-cases-vi.txt`): baseline 53/56; after N3 strict 57/57. Router input grew from about 1,300 to about 1,926 tokens per call (card line and intent rules); output stays near 85 tokens per call.
- First CI on the code (46393019657, `7a69e47`): 7 old tests asserted pre-P2a behaviour (est_usd, router schema intent, router skipped in topics/workflow turns, model-passed task started at once). Test dispute decided by the owner: tests updated by the Tester (`3cfe0a5`). One real defect (proposal sent before the target was resolved) fixed in `dae8ce7`; owner task ref kept in `5e487a5`.
- CI 46406525794 on `3cfe0a5`: 2 test defects (request cap counted without the ellipsis; in-topic other task expected to start against TC-21). Owner ruling 2026-12-01: fix the tests; `91d9a9d`, CI 46592665846 green, Test Report #1 PASS.
- Lead corrections during implementation: card titles from instructions and stricter refs (`2c0e852`), every start target must be explicit (`7a69e47`).
- Review #1 on `91d9a9d`: R1 Important (secret-shaped text in the confirm message) fixed for the shown text in `adac8d6`; the approval payload keeps the original request because "Làm" must start exactly like an explicit start, which stores it unredacted as the instruction (reviewer agreed). R2 Important (card titles not redacted) and R4 Important (router line could drop the second workflow) fixed in `adac8d6`, regression tests `3782559`. R3 Important (router accepts `answer` with tier `work`/`deep`) rejected for this phase: the same rule exists at base `2cf544c` since Phase 6a and no P2a REQ changes it (reviewer agreed; possible later item). Review #2 APPROVE and Test Report #2 PASS on `3782559`.
- Agents: opencode implementer, tester and reviewer per role. Ledger `.superpowers/sdd/gd2-natural-chat/progress.md` (local).

Not verified live: casual chat in Telegram on the VPS, the "Làm/Huỷ" flow with a real model.

Test debt: none.

Next: owner merges `feature/gd2-understanding` into `develop` (no migration); deploy; live check in Telegram: "ok e", "thêm test nữa" with two open WFs, a named-repo start, an inferred start with Làm and Huỷ. Remove the temporary VPS eval binary `/opt/nexus-hub/lead-tools/nh-p2a` and `/var/lib/nexus-hub/route-cases-vi.txt`. Then GĐ2 P2b (I/O).
