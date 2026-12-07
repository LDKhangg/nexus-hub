# GĐ2 P4a — Worker settings from the hub

**Status:** APPROVED 2026-12-07 by the owner in chat ("duyệt ấy"). The design (`docs/superpowers/specs/2026-12-07-gd2-worker-config-design.md`, `7eea8a4`) was approved in chat on 2026-12-07 ("ok duyệt design").

**Goal:** The owner sees and changes a worker device's model and job limits from Telegram (`/worker config|set|unset`), and the device's next job uses them, without editing `worker.yaml` or restarting the worker. The hub can never change tools, shell domains, repos or paths.

**Architecture:**
- The hub stores per-device settings (five keys only) and an audit row per change.
- Each lease carries the settings read in the same transaction as the lease.
- The worker merges them over `worker.yaml` per job, after its own check. The worker advertises `settings_v1` and reports its local values in telemetry.

**Tech Stack:** Go, PostgreSQL migration `00046` + sqlc, the existing worker bridge (`/worker/v1`). No new dependency.

**Spec:** the design above. PCC-001 NFR-012 (configurable resource quotas), FR-063 (execution timeout), FR-069 (iteration limit), FR-058 (capability profiles: `settings_v1`), NFR-021 (audit privileged actions), NFR-019 / NFR-017 (sandbox not widened: owner decision A).

## Global Constraints

- Code, docs and commits in English. Owner-facing texts in Vietnamese.
- Baseline `develop` `f610905`. Branch `feature/gd2-worker-config` (design `7eea8a4`).
- One handoff at a time. Implementer writes production code only, Tester tests only, Reviewer is read-only.
- Nobody runs `go test` locally; CI runs the suite. Allowed checks: `go build ./...`, `go vet ./...`, `gofmt -l cmd internal`, `make generate` (second run clean), `goose -dir db/migrations validate`.
- Hub-allowed keys are exactly: `claude.model`, `opencode.model`, `limits.wall_minutes`, `limits.max_turns`, `limits.max_changed_lines`. Nothing else in `WorkerConfig` can be set from the hub.
- Bounds are one shared set of constants used by the hub check, the worker settings check and `worker.yaml` validation: wall 1..1440, turns 1..1000, changed lines 1..1000000; models match today's `modelRE`.
- Compatibility: an old worker ignores `settings` in the lease. A new worker on a hub without settings behaves exactly as today. The hub's worker JSON decoding is already lenient (`decodeWorkerJSON` has no `DisallowUnknownFields`); keep it that way.
- `w.Cfg` is shared across jobs and is never mutated per job.
- Never log setting values together with prompts or payloads; log lines carry ids, key codes and counts only. Setting values are not secrets and may appear in audit rows and owner replies.
- Generic hub: no device, person or repo name hard-coded.

## Review Focus

- The owner sets `limits.max_turns 5` while a job runs: the running job keeps its limits, the next lease gets 5. Test in T1 (lease reads current settings) and T3 (runner limits fixed at job start).
- `/worker set pc limits.wall_minutes 99999` or `abc` or `-1`: refused in chat with the allowed range, nothing stored, no audit row. Test in T2.
- `/worker set pc tools Bash` or `claude.shell.allowed_domains x`: refused, the reply lists the five allowed keys. Test in T2.
- A lease carries a value the worker rejects (version skew, e.g. `limits_max_turns: 5000`): the job runs with the `worker.yaml` value, the result lists `limits_max_turns` in `settings_rejected`, the hub writes `settings_rejected_limits_max_turns` and the topic shows one line. Test in T3 (worker) and T2 (hub).
- A revoked and re-enrolled device with the same name: starts with no hub settings; `/worker set <name>` addresses the active device only. Test in T1.

## 1. Decisions

### 1.1 Owner decisions (2026-12-07)

- P4 split into P4a settings from the hub, P4b behaviour rules, P4c skills (Claude Code `SKILL.md` format), in that order.
- Decision A: the hub changes only model and limits; tools, shell domains, repos and paths stay local-only.
- Approach 1: per-job settings in the lease.

### 1.2 Lead calls (owner may override)

- L1: storage is a table `worker_device_settings (device_id uuid PK FK worker_devices, settings jsonb NOT NULL bounded ≤ 2048 bytes, updated_at, updated_by)`; audit table `worker_settings_audit (id, workspace_id, device_id, key_code, old_value text NULL, new_value text NULL, actor, created_at)`; `worker_devices.features jsonb NOT NULL DEFAULT '[]'` (array, ≤ 1024 bytes), written on every poll.
- L2: key codes (JSON names): `claude_model`, `opencode_model`, `limits_wall_minutes`, `limits_max_turns`, `limits_max_changed_lines`. Chat names are the dotted forms.
- L3: model set for an executor the device does not run: stored, shown as "không dùng" when the device's telemetry `executor` is known.
- L4: `/worker config` shows "Máy chưa cập nhật, cài đặt từ hub chưa có tác dụng." when the device's last features lack `settings_v1` or it never polled.
- L5: rejected keys: per key one `worker_events` row, kind `settings`, reason `settings_rejected_<code>`; the job topic message gets one line "⚠️ Worker bỏ qua cài đặt từ hub: <dotted keys> (dùng worker.yaml)."

## 2. Requirements and acceptance

| REQ | Observable behaviour | PCC | Task |
|---|---|---|---|
| REQ-1 | Migration `00046` creates L1; `goose validate` passes; down migration drops them. Revoking a device deletes its settings row; re-enrolling the same name has none. | NFR-012, NFR-021 | T1 |
| REQ-2 | The poll handler stores the request's `features` on the device. A lease response carries `settings` (object of L2 codes, omitted when empty) read in the leasing transaction. | FR-058, NFR-012 | T1 |
| REQ-3 | `/worker config [<máy>]` lists, per active device, the five dotted keys with effective value and source `hub` / `máy` (value from telemetry `local_settings`, else "theo worker.yaml"), plus L3 and L4 lines. One device and no name: that device; several: all. Unknown name: "Không có máy <tên>." | NFR-012 | T2 |
| REQ-4 | `/worker set <máy> <key> <giá trị>` validates key and value (decimal ints only), stores, writes an audit row with old and new value and the actor, and replies "<key>: <cũ> → <mới>. Áp dụng từ job tiếp theo." Bad key: reply lists the five keys. Bad value: reply names the range or "tên model không hợp lệ". Nothing stored on error. | NFR-012, NFR-021, NFR-019 | T2 |
| REQ-5 | `/worker unset <máy> <key>` removes the hub value, audits it (new value null), replies "<key>: bỏ cài đặt hub, dùng worker.yaml." Unset of a key not set: same reply, no audit row. `usageWorker` lists `config`, `set`, `unset`. Same authorization as `/worker enroll`. | NFR-021 | T2 |
| REQ-6 | The hub accepts `settings_rejected` in a job result and applies L5; `local_settings` in telemetry is validated (same bounds) and stored within the 4096-byte cap. | FR-067 | T2 |
| REQ-7 | The worker advertises `settings_v1`, reports `local_settings` (its `worker.yaml` values for the five keys) in telemetry, and for each lease uses the hub value per key when it passes the shared check, else the `worker.yaml` value, listing rejected codes in the result's `settings_rejected`. Model goes to the executor per run (claude job, session follow-up, opencode); limits (wall, turns, changed lines) come from the job runner, fixed at job start. No `settings` in the lease: exactly today's behaviour. | FR-063, FR-069, NFR-012 | T3 |
| REQ-8 | The runbook "Local worker" section documents hub settings, the five keys, the local-only rule, and the rollout order (hub first, then the PC worker). | NFR-012 | T3 |

## 3. Interface decisions

- `behavior` (new `internal/behavior/worker_settings.go`):
  - `const FeatureSettings = "settings_v1"`; `const WorkerMaxWallMinutes = 1440`, `WorkerMaxTurns = 1000`, `WorkerMaxChangedLines = 1_000_000`; `var WorkerModelRE` (today's `modelRE`).
  - `type WorkerSettings struct { ClaudeModel, OpencodeModel *string; WallMinutes, MaxTurns, MaxChangedLines *int }` with JSON tags = L2 codes, `omitempty`.
  - `var WorkerSettingKeys = []string{"claude.model", "opencode.model", "limits.wall_minutes", "limits.max_turns", "limits.max_changed_lines"}`; `func WorkerSettingCode(dotted string) (string, bool)`.
  - `func (s *WorkerSettings) Set(code, raw string) error`, `Unset(code string)`, `Get(code string) (string, bool)`, `CheckKey(code string) error` (one key), `Invalid() []string` (codes failing the check). Errors carry the Vietnamese reason for chat.
  - `WorkerLease` gains `Settings WorkerSettings`; `WorkerTelemetry` gains `LocalSettings *WorkerSettings` (`json:"local_settings,omitempty"`); `WorkerResult` gains `SettingsRejected []string` (`json:"settings_rejected,omitempty"`, each a known code, at most 5).
  - Store interface `WorkerSettingsStore { DeviceSettings(ctx, ws, deviceName string) (WorkerDevice, WorkerSettings, error); SetDeviceSetting(ctx, ws, deviceName, code string, value *string, actor string) (old *string, err error) }` (nil value = unset; writes the audit row in the same transaction when the value changes).
  - `WorkerDevice` gains `Features []string`.
- `worker`: `Lease.Settings behavior.WorkerSettings`; `ExecRequest.Model string` (non-empty overrides the executor's configured model); `type jobLimits struct { WallMinutes, MaxTurns, MaxChangedLines int }` on the job runner, built by `func effectiveSettings(cfg *Config, hub behavior.WorkerSettings) (model string, lim jobLimits, rejected []string)`; `worker.yaml` validation uses the `behavior` bound constants.
- HTTP: `pollResponse.Settings *behavior.WorkerSettings` (`json:"settings,omitempty"`, nil when empty).

## 4. File ownership map

| Task | Files |
|---|---|
| T1 | `db/migrations/00046_worker_settings.sql`, `db/query/worker.sql` + `make generate`, `internal/adapters/storage/worker_job_store.go` (lease read, features write, revoke delete, settings store), `internal/behavior/worker_settings.go` (new), `internal/behavior/worker_jobs.go` (lease/device fields), `internal/delivery/http/worker_lease_handler.go` (features, `settings` in response) |
| T2 | `internal/behavior/inbox_worker.go` (`config`/`set`/`unset`, usage), new `internal/behavior/worker_settings_command.go` (rendering), result and telemetry handling in `internal/adapters/storage/worker_job_store.go` and the job topic observer (L5 line), wiring in `cmd/server` |
| T3 | `internal/worker/config.go` (shared bounds), `job.go` (runner limits, model per run, `settings_rejected`), `executor.go` (`ExecRequest.Model`), `hub.go` (`Lease.Settings`, feature list), `worker.go` (telemetry `local_settings`), `docs/runbooks/self-host-home.md` |

## 5. Task packets

- **T1**: REQ-1, REQ-2. Commit `feat(worker-bridge): per-device settings storage and settings in the lease`.
- **T2**: REQ-3..REQ-6. Commit `feat(worker): /worker config, set and unset from Telegram`.
- **T3**: REQ-7, REQ-8. Commit `feat(worker): apply hub settings per job`.

Each commit ends with `Tests not run.` and the attribution line. T2 and T3 depend on T1's `behavior` types; T2 and T3 are independent of each other.

## 6. Agent dispatch and evidence gates

```text
T1 → T2 → T3 → Tester/CI (hub REQ-1..6, worker REQ-7) → Reviewer → fixes
same-head PASS + APPROVE → completion report → owner merges → deploy → PC worker update
```

- Agents: opencode agents through `scripts/agent-handoff.sh` when the OpenAI quota is open, otherwise Claude subagents per role (owner rule 2026-12-03). Tests split into hub (T1, T2) and worker (T3).
- Live check after deploy and worker update: (1) `/worker config` shows `máy` values and no "chưa cập nhật" line; (2) `/worker set <máy> limits.max_turns 7`, then a small `/task` stops at the 7-turn limit; (3) `/worker unset` restores `worker.yaml`; (4) `/worker set <máy> claude.model sonnet`, while the next job runs, `ps -o args= -C claude` on the PC shows `--model sonnet`.

## 7. Phase completion gate

- Test Report PASS and Review Report APPROVE on the same code head. CI green with no skip, race or panic.
- `docs/product/TRACEABILITY.md` updated for the cited PCC IDs, plus a Phase Completion Report in `docs/product/reports/`. ROADMAP D8 notes the P4 split and P4a done.
- Merge into `develop` only on the owner's word.
