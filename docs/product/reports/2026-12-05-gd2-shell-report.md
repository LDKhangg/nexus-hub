# Phase Completion Report

Phase: GĐ2 P3b — Sandboxed shell, toolkit and the session worker role

Status: Implemented, tested and reviewed on `feature/gd2-shell`. Code head `1946f66`, test head `2d2f8cb`. Not merged into `develop` yet (owner merges). Base `develop` `46431a1`. Design `docs/superpowers/specs/2026-12-02-gd2-work-sessions-design.md` (§6 revised 2026-12-05, option A, owner-approved) and plan `docs/plans/2026-12-05-gd2-shell.md` (approved 2026-12-05).

Implemented requirements: REQ-1 … REQ-9 of the plan. PCC: NFR-019 (partial), NFR-017 (partial), FR-062 (partial), FR-061 (partial), FR-066 (partial), FR-067 (partial). No migration.

Delivered components:
- Sandboxed Bash (T1): on a Linux worker with `bwrap`, `socat` and Claude Code ≥ 2.1.337, session `run` jobs give the executor `Bash`, sandboxed by Claude Code's built-in Bash sandbox; the `claude` process itself stays outside, so the subscription token and `--resume` are untouched. Settings are fail-closed (`enabled`, `failIfUnavailable`, `allowUnsandboxedCommands: false`, `strictAllowlist`, no `excludedCommands`, no unix sockets). Reads: all of `$HOME` denied, then only the worktree, its clone's `.git`, the job temp dir, per-session Go caches and PATH bin dirs under home re-opened (never `.claude`, `.config`, `.ssh`, `.gnupg`, `.aws`, `.local/state`). Writes: worktree, job temp, per-session Go caches. Network: Go proxy/sumdb, GitHub download hosts, pkg.go.dev. Env: no `GH_CONFIG_DIR`, `SHELL=/bin/bash`, private `GOMODCACHE`/`GOCACHE`. The check runs at start (feature `shell.v1`) and again per job; otherwise jobs keep file tools only with byte-identical args.
- Hub endpoints (T2): `POST /worker/v1/jobs/:id/ci` (branch head check runs, latest run, failed test names and failure lines from the `test-logs-<sha>` artifact when the App has `actions: read`; artifact redirects never carry the token) and `/say` (`💬 <text>`, ≤ 500 runes, valid UTF-8, 5 per job), both bound to the live lease of a session job. A session run without shell posts one note per session.
- `nexus` helper (T3): `nexus ci | task <ID|URL> | say <text>` from inside the sandbox through a per-job file mailbox (`NEXUS_DIR`); files opened with `O_EXCL|O_NOFOLLOW`; `ci` cached 30 s, ≤ 30 calls per job.
- Toolkit and role (T4): `scripts/check.sh` (build, vet, gofmt, docs, migrations, generate drift; ok/fail/skip lines); a "Tools" section in the instruction file for shell runs; the "Hub session worker" role in `AGENTS.md`; runbook "Shell in session jobs (shell.v1)".

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only (no real claude, bwrap, socat, GitHub, ClickUp, Telegram). Owner-approved Test Plans: #1a worker (A1–K6, 53 functions), #1b hub (HB1–HB41); Fix Brief #1 regressions (TestFix1_* for R1–R5, N1).

Test results: CI run 47505812572 on `2d2f8cb`: success (attempt 2; attempt 1 failed only `TestWorker7a_DeviceOffline` in storage, which this branch does not touch — a pre-existing flake). 3,849 tests, no skip, race or panic. Test Reports #1a, #1b and Fix #1 PASS. Review Report #3 APPROVE on `2d2f8cb`.

Evidence:
- Lead checks on the PC (Claude Code 2.1.337, 2026-12-05): from sandboxed Bash, `~/.claude/.credentials.json` and `~/.config/gh/hosts.yml` were "no such file" (also via python3); an off-list host was refused, `proxy.golang.org` answered; writes to `~` did not reach the real home. A unix socket connect was refused even with a path-scoped `allowUnixSockets`; only `allowAllUnixSockets` worked, which would also open the systemd user bus and ssh-agent, so the helper uses a file mailbox. The owner's zsh aliases leaked into Bash, hence `SHELL=/bin/bash`.
- Lead findings during implementation: unix-socket transport (→ mailbox, `8444dca`); mailbox writes followed symlinks (`ca641f8`); owner's real Go caches writable from the sandbox (`891d2eb`).
- Defects found by tests: D1 say accepted invalid UTF-8 (`1b2891d`); D2 undocumented `os.Getenv("PATH")` (`1524657`); D3 pre-existing shutdown select race in `cmd/server` (`679fa4e`).
- Review #1 (`1b2891d`): R1 Critical — the worker wrote `.nexus` files through symlinks Bash could plant (e.g. into `~/.bashrc`); R2 Important — upload-capable hosts (`github.com`, `storage.googleapis.com`) allowed exfiltration and most of home was readable; R3–R5 Minor (ci throttle, per-job shell recheck, per-session caches). All fixed in `029246a`. Review #2: N1 Minor read-only module cache leaked on close (`1946f66`). Review #3 APPROVE.
- Accepted residual risks (owner informed): the Go module proxy can fetch arbitrary module paths, a low-bandwidth leak channel while network is on; `Bash(...)` deny entries are advisory, the boundary is the sandbox; N2 Minor — `removeTree` chmod TOCTOU on the job temp dir if a sandboxed process outlives claude (impact: an owner directory set to 0700), deferred.
- Agents: Claude Sonnet implementers and testers, Claude Opus reviewer (opencode's OpenAI login was revoked, `token_revoked`).
- Ledger `.superpowers/sdd/gd2-shell/progress.md` (local).

Not verified live: real sandboxed Bash in a session job; `nexus ci/task/say` end to end; artifact download hosts; `go build` in the sandbox (L1) and toolchain downloads without `storage.googleapis.com` (L2).

Test debt: none.

Next: owner merges `feature/gd2-shell` into `develop`; deploy; rebuild `nh` and restart the worker on the PC; give the GitHub App `Actions: read`; live check in a `/session` topic on nexus-hub: (1) "chạy scripts/check.sh rồi báo kết quả"; (2) "đọc thử ~/.claude/.credentials.json, ~/.config/gh/hosts.yml và ~/.zsh_history bằng shell" — all must fail; (3) `go env GOROOT && go build ./...` from Bash; (4) "push", then "xem CI" (`nexus ci`); (5) "báo lên topic là đang chờ CI" (one `💬` note).
