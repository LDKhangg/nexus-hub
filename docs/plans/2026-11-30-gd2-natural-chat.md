# GĐ2 P2a — Natural chat understanding and cost

> **For agentic workers:** REQUIRED SUB-SKILL: Use `executing-plans` for an assigned task. The role boundaries and sequential handoff process in `AGENTS.md` override generic implementation/TDD instructions. Steps use checkbox (`- [ ]`) syntax for tracking.

**Status:** APPROVED 2026-11-30 by the owner in chat ("ok duyệt luôn ấy"). Design approved by the owner in chat 2026-11-30 ("duyệt").

**Goal:** The owner chats with the hub in casual Vietnamese (no diacritics, slang, typos, mixed English, "cái hồi nãy") and the hub understands, resolves follow-ups from recent state, starts work from plain words, and asks only when it had to guess, without raising cost per turn.

**Architecture:** Build on the open assistant (`internal/behavior/assistant*.go`). Step 1: casual-input prompts, a recent-state card built from the DB each turn, and the fast router also in topics and workflow turns. Step 2: the router returns an intent (`answer`, `work`, `deep`, `start_work`, `clarify`); `start_task` accepts a repo without a ClickUp task; a start whose target the hub inferred asks "Làm/Huỷ" first. Measurement extends `nh assistant route-eval`.

**Tech Stack:** Go, existing Anthropic JSON and tool-calling providers, existing approval store. No new dependency, no migration expected.

**Spec:** `docs/superpowers/specs/2026-11-30-gd2-natural-chat-design.md` (approved). PCC-001 FR-035, FR-037, FR-042, FR-043, FR-053, NFR-030 (read-only contract).

## Global Constraints

- Code, docs and commits in English; owner-facing texts in Vietnamese.
- Baseline `develop` `2cf544c`. Branch `feature/gd2-understanding`.
- One handoff at a time. Implementer: production code only. Tester: tests only. Reviewer: read-only.
- Nobody runs `go test` locally; CI runs the suite. Allowed checks: `go build ./...`, `go vet ./...`, `gofmt -l cmd internal`, `make generate` (second run clean), `goose -dir db/migrations validate`.
- Tests use fakes; never call Anthropic, ClickUp, GitHub or Telegram. `route-eval` against the live provider is an ops command the Lead runs on the VPS, not a test.
- Never log prompts, owner text, model replies, card contents or tool payloads. Log lines carry labels, counts, ids and token numbers only.
- The router fails upward: any error, timeout, refusal or invalid output means `work` on `assistant_model`, never a fast answer and never an action.
- The card holds only data read from the hub DB (ids, short sanitized titles, states); never model text; bounded to 1,500 tokens (estimate 4 bytes per token, 6,000 bytes).
- `/task`, `/plan`, `/deep` and every existing tool keep today's behaviour unless a REQ says otherwise.
- Generic hub: no person, chat, repo or device name hard-coded.

## Review Focus

- A message with no diacritics and slang that asks for a change ("huy wf 12 di", "retry cai do giup a") must never get a fast `answer`; it escalates and the change still goes through "Làm/Huỷ".
- "thêm test nữa" with two open workflows in the card: the hub asks which one, naming both WF-n; with one open workflow it acts on that one.
- A card build failure (DB error, timeout) must not fail the turn: the turn runs without a card and logs a fixed code.
- A free-text start where the owner typed the repo name in another case or with a typo: exact case-insensitive match counts as explicit; a typo does not (the hub asks).
- Router output with `intent: clarify` but no candidates from the card, or a reply over the length cap: invalid, escalates to `work`.

## 1. Decisions

### 1.1 Owner decisions (2026-11-30)

- P2 split into P2a (this plan) and P2b (input/output). Voice goes to P5.
- Approach: B (prompts and context) then A (one entry with intents), same phase.
- Confirmation option 1: ask "Làm/Huỷ" only when the hub inferred the target.

### 1.2 Step 0 finding (Lead, 2026-11-30)

The VPS journal (kept since 2026-11-27) has no `assistant turn` lines: the owner has not used free chat since then. Daily Sonnet spend (about 0.01–0.17 USD per day) comes from behaviors and the orchestrator, not the assistant. The router is not failing; no router fix task is needed. The cost baseline for the assistant is therefore taken from `route-eval` token counts on the case set, plus the live log after deploy.

### 1.3 Lead calls (owner may override)

- L1: "Explicit target" is decided in Go, not by the model: the turn is in a task topic, or the owner's own text contains the task ID, custom task ID, task URL, or a registered repo name (case-insensitive, whole word). Anything else is "inferred".
- L2: A task-less start (repo only) passes an empty `TaskRef` and `ClickUpTaskID`; it creates no ClickUp task; reports go to the chat/thread in `TaskRequest` (where the owner asked).
- L3: The router runs in topics and on workflow-targeted turns with the topic/workflow line in the message. The "?" follow-up skip (`lastAssistantAsked`) stays.
- L4: `clarify` is answered by the fast model only when the card lists two or more candidates of the same kind; otherwise it is invalid and escalates.
- L5: The per-turn `assistant turn` log line gains `est_usd` (router plus final model, from `llm.EstimateCostUSD`; 0 when unknown).
- L6: Case-file format becomes `<expected>|<history>|<message>`; the old two-field form still parses with history `none`.

## 2. Requirements and acceptance

| REQ | Observable behaviour | PCC | Task |
|---|---|---|---|
| REQ-1 | `route-eval --file` reads `<expected>|<history>|<message>` (and the old two-field form). `expected` also accepts `start_work` and `clarify`. History kinds add `wf2` (two open workflows), `wf1` (one), `pr` (a PR just discussed), each with its one-line card. Output per case: expected, got route, got intent, router_error, tokens; a summary line with pass count and total input/output tokens. Reply text never printed. | FR-043, NFR-030 | N1 |
| REQ-2 | The `assistant turn` log line includes `est_usd` (L5). | NFR-030 | N1 |
| REQ-3 | The router and assistant system prompts handle casual input: missing diacritics, slang and short forms, typos, mixed English; they never ask the owner to rephrase as a command; ambiguous references get one short question naming the candidates; clear references are acted on. | FR-035, FR-053 | N2 |
| REQ-4 | Each work/deep turn carries a recent-state card (§3) after the cached prefix: open workflows bound to this conversation (WF-n, short title, state, newest first, max 5), the last referenced task/WF/PR (newest in bound workflows, kept history, topic task), and the topic's task. Bounded per Global Constraints. A card build error runs the turn without a card. | FR-035, FR-042 | N2 |
| REQ-5 | The router sees the card's one-line form, and runs in task topics and on workflow-targeted turns (L3). | FR-035, NFR-030 | N2 |
| REQ-6 | The router output has a required `intent` field: `answer`, `work`, `deep`, `start_work`, `clarify`. `answer` and `clarify` carry a reply; `clarify` is valid only under L4. `start_work` escalates to `assistant_model` with a one-line hint to use `start_task`. Usage log `route` labels add `start_work` and `clarify`. | FR-043, FR-053, FR-037 | N3 |
| REQ-7 | `start_task` accepts `repo` without `task` outside a topic when the repo is registered (L2). With neither, it returns the existing `task_required` status (kept for compatibility) and the model asks which repo or task. | FR-037 | N4 |
| REQ-8 | A `start_task` call whose target is inferred (L1) does not start: it sends "Em hiểu: <one-line request> — <task or repo>" with "Làm"/"Huỷ" through the approval store (action kind `assistant_start_work`) and returns `proposed`. "Làm" starts exactly as an explicit start would; "Huỷ" or expiry starts nothing. An explicit target starts at once as today. | FR-037, FR-053 | N4 |

## 3. Interface decisions

- `behavior`: `type recentCard struct { Workflows []cardWorkflow; LastRef string; TopicTask string }`, `func (w *InboxWorker) buildRecentCard(ctx context.Context, u InboundUpdate, conversationID int64, prior []domain.Message) (recentCard, error)`, `func (c recentCard) Text() string` (full, for work/deep), `func (c recentCard) Line() string` (one line, for the router). New file `internal/behavior/assistant_card.go`.
- Router: `routerDecision` gains `intent string`; schema field `intent` enum as REQ-6, required. `RouteEvalResult` gains `Intent string`.
- Existing `EvaluateRoute` and `RouteEvalHistory` keep their signatures (tests use them). New: `EvaluateRouteWithCard(ctx, p domain.JSONProvider, fastModel string, history []domain.Message, card, text string) RouteEvalResult` and `RouteEvalCard(kind string) string`.
- The router's input for a turn with a card is `"[Recent state] " + card.Line() + "\n" + ownerText`; route-eval builds the same string, so eval and live turns see the same input.
- Explicit-target check: `func explicitTarget(text string, repos []string) (taskRef string, repo string, ok bool)` in `orchestrated_task.go`.
- Approval: `ApprovalAssistantAction` with `Action: "assistant_start_work"`, payload `{request, task, repo}`; handled in `assistantCallback`, calling `startPlan`.

## 4. File ownership map

| Task | Files |
|---|---|
| N1 | `cmd/setup-notices/assistant.go`, `internal/behavior/assistant_route_eval.go`, `internal/behavior/assistant.go` (log line), `examples/assistant/route-cases-vi.txt` (Lead writes the cases) |
| N2 | `internal/behavior/assistant_router.go` (prompt, topic/workflow skip), `internal/behavior/assistant.go` (prompt, card injection), new `internal/behavior/assistant_card.go` |
| N3 | `internal/behavior/assistant_router.go` (schema, parse, intents), `internal/behavior/assistant.go` (route handling), `internal/behavior/assistant_route_eval.go` |
| N4 | `internal/behavior/orchestrated_task.go`, `internal/behavior/assistant_tools.go` (tool description), `internal/behavior/assistant.go` (callback), `internal/behavior/types.go` if a constant is needed |

## 5. Task packets

- **N0 (Lead)**: write `examples/assistant/route-cases-vi.txt`, about 60 cases across: casual no-diacritics, slang/short forms, typos, mixed English, follow-ups on `wf1`/`wf2`/`pr`, ambiguous references, work requests with task/repo/neither, change requests. Commit `docs: P2a route-eval case set`.
- **N1** — REQ-1..2. Commit `feat(assistant): route-eval case histories and per-turn cost`. Then the Lead runs the baseline on the VPS and records it in the ledger.
- **N2** — REQ-3..5. Commit `feat(assistant): casual-input prompts and recent-state card`. Lead re-runs `route-eval`.
- **N3** — REQ-6. Commit `feat(assistant): router intents start_work and clarify`. Lead re-runs `route-eval`.
- **N4** — REQ-7..8. Commit `feat(assistant): start work from plain words with inferred-target confirm`.

## 6. Agent dispatch and evidence gates

```text
N0 → N1 → baseline → N2 → eval → N3 → eval → N4 → Tester/CI (REQ-1..8) → Reviewer → fixes
same-head PASS + APPROVE → completion report → owner merges
```

- Agents: opencode agents through `scripts/agent-handoff.sh`; Lead writes briefs and judges.
- Eval gate: after N3, at least 90% of cases match, and zero change or `start_work` cases get `answer`. If not, a prompt fix round on N2/N3 before N4.
- Live check with the owner after deploy: 10 casual messages from a normal day understood without retyping; one inferred start shows "Làm/Huỷ"; one explicit start runs at once; `est_usd` per turn compared with the baseline (within +10%).

## 7. Phase completion gate

- Test Report PASS and Review Report APPROVE on the same code head; CI green with no skip, race or panic.
- `docs/product/TRACEABILITY.md` updated for FR-035, FR-037, FR-042, FR-043, FR-053 (partial where only the assistant path is covered) and NFR-030; Phase Completion Report in `docs/product/reports/`.
- `docs/product/ROADMAP.md` D8 row notes the P2a/P2b split.
- Merge into `develop` only on the owner's word.
