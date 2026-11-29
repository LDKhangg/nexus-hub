# Phase Completion Report

Phase: GĐ2 P1 — Quota view and quota-stop alerts

Status: Implemented, tested and reviewed on `feature/gd2-quota` at head `65ea3cf` (code head `d725024`). Not merged into `develop` yet (owner merges). Base `develop` `f8e45a0`. Design `docs/superpowers/specs/2026-11-29-quota-command-design.md` and plan `docs/plans/2026-11-29-gd2-quota.md`, both approved by the owner on 2026-11-29 (approach 2: passive snapshot plus refresh on `/quota`; alerts only when work stops; no Admin API key yet).

Implemented requirements: REQ-1 … REQ-10 of the plan. PCC: NFR-030 (partial), NFR-012 (partial).

Delivered components:
- Worker (Q1): the Claude executor runs `--output-format stream-json --verbose` through a line scanner (1 MiB per line, no head cap, so the final result is never cut), keeps the latest `rate_limit_event` (5-hour and 7-day windows merged per window, left % clamped 0–100, rejected = 0) and fills the existing telemetry fields plus `claude_observed_at`. A quota probe (`claude.probe_model`, default haiku; one turn, no tools, no MCP, no session persistence, temp dir, 60 s) runs only when the poll reply carries `X-Nexus-Quota-Refresh: 1`, the worker is idle, and 30 s passed since the last probe. A run that hits the subscription limit fails with `subscription_limit` and the window and reset time; never retried automatically.
- Hub (Q2): migration `00044` (`worker_quota_requests`, `llm_budget_notices`). A snapshot without Claude values keeps the device's previous Claude values. `claude_seen_at` is stamped by the hub when the worker's observation changes, so a PC clock offset cannot cause repeated probes or a missing follow-up. The poll handler sends the refresh header only on 204, only for an open request younger than 120 s that is newer than the stored snapshot. Setting `quota_refresh_after_seconds` (default 600). Range query over the spend ledger.
- Telegram (Q3): `/quota` and `/usage` (listed in `/help`): per Claude device the 5-hour and 7-day use with reset times in the workspace timezone and the snapshot age; API spend today (UTC) against `llm_daily_budget_usd` and month to date (UTC) by model, labelled as estimates. A stale snapshot opens one refresh request on an idle online device; a 5 s loop sends "Số mới:" once per request (closed before sending) and drops requests after 120 s. Task topic text for `subscription_limit`. One owner message on the first API budget refusal of a UTC day (atomic claim, survives restarts).
- Existing lease rule `worker_min_claude_left` (10 %) now receives real numbers: no new job is leased while a window is under 10 % until its reset.

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only (fake Runner stream output, fake messenger, fake clock). TC-1..TC-24 of the approved Test Plan plus the R1 regression.

Test results: CI run 46245229979 on `65ea3cf`: success, no fail, skip, race or panic.

Evidence:
- First CI on the code (46240674702, `76d167a`): one existing test failed, `TestWorkerR5_HTTPWaitingPollDoesNotRotateDeliveredToken`, because it relied on the old replace-whole-snapshot rule. Test dispute decided by the owner on 2026-11-29: poll B unblocks with `claude_session_left_pct: 100` (TC-24).
- First CI on the new tests (46243089738, `07eae9a`): one test defect (fake clock ahead of the wall clock used by telemetry validation), fixed by the Tester in `c71b3b1`. CI 46243968004 green; Test Report #1 PASS on `c71b3b1`.
- Lead corrections during implementation: window merge and 30 s probe spacing (`eb6a9f1`), hub-stamped `claude_seen_at` against PC clock skew (`77f9196`), texts for no budget and unknown reset (`76d167a`).
- Review #1 on `c71b3b1`: R1 Important (a later one-window event in the same run dropped the other window) fixed in `d725024`, regression test `65ea3cf`. R2 Important (probe keeps an event when Claude exits non-zero) rejected by the Lead: when the subscription is exhausted the CLI exits with an error while its `rejected` event is the reading the owner needs; the reviewer agreed. Review #2 APPROVE on `65ea3cf`; Test Report #2 PASS on `65ea3cf`.
- Agents: opencode implementer, tester and reviewer per role. Ledger `.superpowers/sdd/gd2-quota/progress.md` (local).

Not verified live: the real Claude CLI on the owner's PC (needs the worker update), `/quota` in Telegram, the budget notice on the VPS.

Test debt: none.

Next: owner merges `feature/gd2-quota` into `develop`; deploy runs migration 00044; update the worker on the PC (runbook "Update the worker for quota"); live check: `/quota` twice (second within 10 min sends no probe), `/worker` card shows Claude limits. Then GĐ2 P2.
