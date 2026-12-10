# Test debt — GĐ2 PR auto-approve review comment

- Plan: `docs/plans/2026-12-10-gd2-review-approve.md`
- Merged: `develop` `4463ef6` (branch head `da93ad0`), 2026-12-10.
- Owner decision (chat, 2026-12-10): "không cần test push lên luôn đi ưu
  tiên đẩy lên nhanh" — merged with no Tester round and no Reviewer round.
- Proven: CI `48510483055` on `da93ad0` green (gofmt, vet, build, existing
  suite with `-race`). That run proves no existing test broke; it has no
  test for the new behaviour.

## Unproven items (all open)

| Item | REQ | PCC |
|---|---|---|
| New approval posts `APPROVE` with the body; already approved posts nothing; no `review` block sends no `body` key | REQ-1, REQ-10 | FR-013 |
| AI comment written from the diff (title, files, patches) in the doc language | REQ-2 | FR-013 |
| Pool fallback on: AI off, no provider, diff error, policy deny, model error/timeout, invalid JSON after retry, empty or instruction-like output; approval still runs | REQ-3 | FR-029 |
| Diff cut at `max_diff_bytes` on a file boundary, `[diff truncated]`, denied paths withheld, no-patch files by name | REQ-4 | FR-013 |
| Cleaner: no `@`, no URL, no fenced code or image markdown, one paragraph, ≤ 400 runes | REQ-5 | FR-013 |
| One comment per PR per run: retry makes no model call and posts the stored text; pool pick stable per (run, PR) | REQ-6 | NFR-004 |
| Report shows comment and source only for passed PRs; dry run "would approve with" | REQ-7 | FR-135, FR-137 |
| Review model usage added to run usage | REQ-8 | — |
| `review` block validation (needs `github.pr_approve`, pool size/length/@/links, `max_diff_bytes` bounds, `ai: false` needs pool) | REQ-9 | FR-082 |
| A DM whose gate fails makes no diff read and no model call | Review Focus | FR-082 |
| Diff text never logged, stored or sent to Telegram | Global Constraints | — |

Indebted commits for review: `895d4f0`, `66fa3f8`, `da93ad0`.
