# Phase Completion Report

Phase: GĐ2 P4a — Worker settings from the hub

Status: Implemented, tested and reviewed on `feature/gd2-worker-config`. Code and test head `7553545`, runbook fix `41c768e` (docs only). Not merged into `develop` yet (owner merges). Base `develop` `f610905`; the branch merges into today's `develop` (`57d5117`) without conflict. Design `docs/superpowers/specs/2026-12-07-gd2-worker-config-design.md` (`7eea8a4`) and plan `docs/plans/2026-12-07-gd2-worker-config.md` (approved 2026-12-07, `066fd62`).

Implemented requirements: REQ-1 … REQ-8 of the plan. PCC: NFR-012 (partial), FR-063 (partial), FR-069 (partial), FR-058 (partial), NFR-021 (partial), FR-067 (partial). Migration `00046`.

Delivered components:
- Storage and lease (T1): per-device hub settings (five keys only: `claude.model`, `opencode.model`, `limits.wall_minutes`, `limits.max_turns`, `limits.max_changed_lines`) and one audit row per real change, in the same transaction with the device row locked. Settings are read inside the leasing transaction (new lease and reissue). The poll stores the worker's `features`. Revoking a device deletes its settings. Damaged settings rows never reach a lease (`04580b9`).
- Telegram commands (T2): `/worker config [<device>]` shows each key's effective value and source (hub, device, or `worker.yaml`); `/worker set <device> <key> <value>` and `/worker unset <device> <key>` with shared bounds (wall 1..1440, turns 1..1000, changed lines 1..1000000, model pattern). Bad key, bad value, unknown device: refused with a reason, nothing stored, no audit row. `settings_rejected` in a job result writes one worker event per code and one topic line, not repeated on a duplicate upload.
- Worker (T3): advertises `settings.v1`, reports its local values in telemetry, and merges hub values per job over `worker.yaml` after its own check; the shared `w.Cfg` is never mutated; model reaches every executor run; limits are fixed at job start. A lease without `settings` behaves exactly as before.
- Runbook "Local worker": hub settings, the five keys, the local-only rule (tools, domains, repos and paths stay in `worker.yaml`), rollout order.

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only. Owner-approved Test Plans #1a (hub, 34 cases with Lead edits) and #1b (worker).

Test results: CI run 47770547095 on `7553545`: success. 3,905 tests passed, 0 failed, 0 skipped, no race or panic (Lead read `test.json` and `test.log` from the run artifact).

Evidence:
- Defects found by tests: D1 Critical — the poll feature pattern rejected `settings_v1`, so every new worker poll would get 400 (renamed to `settings.v1`, `5dfc180`); D2 Minor — a corrupt settings row was partly decoded (`04580b9`). Lead finding: nil `Cfg` panic in `localSettings` (`60e42de`). Test-side fix: TC-14 reissue setup (`4b86fc1`).
- Review (Claude Opus, 2026-12-10) on `7553545`: APPROVE. R1 Minor — runbook `/worker set|unset` syntax lacked the device name; R2 Minor — runbook said no settings are sent to an old worker (they are sent and ignored). Both fixed in `41c768e`. No ledger ruling disputed.
- Agents: Claude Sonnet implementers and testers, Claude Opus reviewer (opencode's OpenAI login invalid).
- Ledger `.superpowers/sdd/gd2-worker-config/progress.md` (local).

Not verified live: `/worker config|set|unset` in Telegram; a real lease carrying settings to the PC worker; a rejected value reported from a real job.

Test debt: none.

Next: owner merges `feature/gd2-worker-config` into `develop`; deploy (migration `00046`); rebuild `nh` and restart the worker on the PC; live check: (1) `/worker config`; (2) `/worker set pc limits.max_turns 30`, then a small job, and the job uses 30; (3) `/worker unset pc limits.max_turns`; (4) `/worker set pc tools Bash` is refused.
