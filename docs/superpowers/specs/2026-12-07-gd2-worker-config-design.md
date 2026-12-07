# GĐ2 P4a: worker settings from the hub (design)

Date: 2026-12-07. Branch: `feature/gd2-worker-config`. Roadmap: D8, GĐ2 P4
(split by the owner on 2026-12-07 into P4a settings from the hub, P4b
behaviour rules, P4c skills; this document covers P4a only).

## 1. Intent

The owner runs the worker on their own PC. Today every worker setting lives
in `worker.yaml` on that PC and is read once at start: changing the model
or a limit means editing the file and restarting `nexus-worker`. The owner
wants to tune the worker from Telegram, the same place they already give
it work.

P4a is also the delivery path for P4b (behaviour rules) and, where small
enough, P4c (skills): both will ride on the same per-job settings.

## 2. Goals, non-goals, anti-goals

Goals:
- G1. The owner sees the effective settings of each worker device in
  Telegram, and which value comes from the hub and which from `worker.yaml`.
- G2. The owner changes or clears a hub-allowed setting per device from
  Telegram; the next job that device leases uses it. No restart, no file
  edit.
- G3. Every change is audited (who, which device, which key; old and new
  value for these non-secret keys).

Non-goals:
- Behaviour rules and skills (P4b, P4c).
- A web UI.
- Changing settings of a job that is already running.

Anti-goals (a failure even if it works):
- The hub can loosen the worker sandbox. Tools, shell domains, repos, paths,
  executor binaries, token files and the state dir stay local-only
  (owner decision A, 2026-12-07). Someone holding the hub or the owner's
  Telegram account must not be able to widen what the worker may touch.
- A bad hub value crashes the worker or blocks it from running jobs.

## 3. Constraints

- AGENTS.md repo constraints (no secrets in logs, new migration only,
  sqlc generated, no real external calls in tests).
- The worker keeps its own validation: it never trusts a hub value just
  because the hub sent it.
- Older worker binaries must keep working against the new hub, and the new
  worker against a hub without settings.

## 4. Approaches considered

1. **Per-job settings in the lease (chosen by the owner).** The hub stores
   settings per device; every lease carries the hub-allowed values; the
   worker applies them to that job only. No worker-side state, takes effect
   on the next job, P4b can reuse it. Values the hub leaves unset fall back
   to `worker.yaml`.
2. Versioned sync: the poll reply carries a settings version, the worker
   fetches and caches the settings in its state dir. More moving parts
   (cache, versioning, apply timing); kept in reserve for large P4c skill
   bundles.
3. The hub edits `worker.yaml` on the PC. Rejected: breaks decision A and
   needs a write path from the hub into the PC's config.

## 5. Design

### 5.1 Hub-allowed keys (the whole list for P4a)

| Key | Type | Applies to | Bound |
|---|---|---|---|
| `claude.model` | string, `modelRE` | claude runs (job, session) | regex only |
| `opencode.model` | string, `modelRE` | opencode runs | regex only |
| `limits.wall_minutes` | int | every job | same as `worker.yaml` today (1..1440) |
| `limits.max_turns` | int | every job | same as `worker.yaml` today (1..1000) |
| `limits.max_changed_lines` | int | every job | same as `worker.yaml` today (1..1000000) |

Everything else in `WorkerConfig` (including `claude.probe_model`) is
local-only. Lead's call: hub values use exactly the bounds `worker.yaml`
already enforces (`internal/worker/config.go`), shared as one set of named
constants by the hub check and the worker check, so a value valid in one
place is valid in the other. Ints are plain decimal; there is no empty
value (clearing is `unset`).

A model key for the executor the device does not run (for example
`claude.model` on an opencode device) is stored but has no effect;
`/worker config` marks it "không dùng" when the device's reported executor
is known (Lead's call).

### 5.2 Storage (hub)

New migration (Lead's calls):
- a `worker_device_settings` table (or a `settings jsonb` column on
  `worker_devices`; builder's call) holding, per active device, a map of
  key to value plus `updated_at`/`updated_by`;
- a `worker_settings_audit` table: device, key, old value, new value (null
  on unset), actor, time. `worker_events` stays fixed-codes-only;
- a `features` column on `worker_devices` (jsonb array, bounded) with the
  features the device sent on its last poll, updated by the poll handler.

Devices are addressed by their active name (unique per workspace among
non-revoked devices). Only keys from §5.1 are
accepted; the hub validates with the same rules as the worker, so a wrong
value is refused in chat, not at lease time. Revoking a device drops its
settings with it; re-enrolling the same name starts empty.

### 5.3 Lease (hub → worker)

The lease JSON gets a new top-level field `settings` (object, omitted when
empty), next to `payload`; `payload` stays job-specific and keeps its size
cap. The value is read in the same transaction that leases the job (Lead's
call), so a job that is retried
gets the settings current at its new lease, and a running job never
changes.

Old workers ignore the unknown field (they do not use strict JSON
decoding; the builder confirms this and adds a test). The new worker
advertises the poll feature `settings.v1` through the existing
`LeasePollFeatures` path; the poll handler passes it through and stores
the last features on the device (§5.2), so the hub knows whether a device
applies settings. `WorkerLease` gains the settings map and the worker's
`Lease` struct gains the `settings` field.

### 5.4 Worker apply

For each lease the worker builds the effective settings for that job:
`worker.yaml` value, replaced by the hub value when the hub sent one and it
passes the worker's own check. A hub value that fails the check is ignored
for that key (the `worker.yaml` value is used), the job still runs, and the
worker lists the rejected keys in its job result (new optional field
`settings_rejected`, key codes such as `claude_model`, `limits_max_turns`).
The hub writes one `worker_events` row per key with reason code
`settings_rejected_<key code>` and appends a short line to the job's
topic message. Since the hub validates with the same rules, this only
fires on version skew. The model reaches the executor
per run (`ExecRequest` gains a model field, used instead of the
constructor's `Model` when set). Per-job limits live on the job runner
struct; `w.Cfg` is shared across jobs and is never mutated (the three
`w.Cfg.Limits` reads in `job.go` move to the runner). Session follow-ups (`--resume`) also take the current lease's
model.

### 5.5 Telegram (owner)

Extends `/worker` (same authorization as `/worker enroll`):

- `/worker config [<máy>]`: per device, every §5.1 key with its effective
  value and source (`hub` or `máy`), plus a line when the device's last
  poll did not advertise `settings.v1` or it never polled ("máy chưa cập nhật, cài đặt từ hub chưa có tác
  dụng"). Without a device name and with one active device, shows that one;
  with several, shows all. The `máy` value is the device's `worker.yaml`
  value, reported by the worker in telemetry (new optional
  `local_settings` object with the five §5.1 keys, validated and inside
  the existing 4096-byte cap; Lead's call). Without a report it shows
  "theo worker.yaml".
- `/worker set <máy> <key> <giá trị>`: validates, stores, replies with old
  and new value and "áp dụng từ job tiếp theo".
- `/worker unset <máy> <key>`: removes the hub value; the device falls back
  to `worker.yaml`.

Errors are short Vietnamese replies naming the allowed keys and bounds;
the usage line `usageWorker` gets the new subcommands. Every `set`/`unset`
writes a `worker_settings_audit` row (§5.2; these keys are not secrets).

### 5.6 Rollout

Hub first (deploy), then the PC worker binary. Until the worker is updated,
`/worker config` shows the "chưa cập nhật" line and nothing changes on the
PC.

## 6. Left to the builder

- Table versus column for storage (§5.2).
- Confirming the hub's poll/result decoding tolerates the new fields from
  a new worker and their absence from an old one (§3), with tests.
- Exact event code names and reply wording within §5.5.
