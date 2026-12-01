# GĐ2 P2a: natural chat understanding and cost — design

Date: 2026-11-30. Status: draft for owner approval (approach B then A approved; confirmation option 1 chosen).
PCC links (PCC-001): FR-035 (follow-up context), FR-037 (ask when the target
is unclear), FR-042 (limit and summarise context), FR-043 (intent
classification), FR-053 (clarification requests), NFR-030 (usage/cost
tracking).

## Intent

The owner wants to talk to the hub in Telegram the way they talk to a person:
short, casual Vietnamese, often without diacritics, with slang ("ko", "dc",
"ntn"), typos, mixed English, and references like "cái hồi nãy" or "task
đó". The hub must understand that without the owner remembering command
syntax, and it must stay cheap as the owner chats more. GĐ2 P2 was split by the
owner's approval: P2a (this document) is understanding and cost; P2b is input
and output (images, files, links, report format, progress updates).

## Today (facts from the code and production)

- Free text goes to the open assistant (`internal/behavior/assistant.go`).
  A fast-model router (`assistant_router.go`, Haiku) answers simple messages
  or escalates to the tool loop on `assistant_model` (Sonnet) or
  `assistant_deep_model` (Opus). The router is skipped (turn goes straight
  to Sonnet) in three cases: inside a task topic (`topicContext`), on a
  workflow-targeted turn (`workflowID > 0`), and after any assistant reply
  whose last line ends in "?" (`lastAssistantAsked`, `work_followup`).
  Casual Vietnamese replies often end in "...không ạ?", so this last skip
  may fire often.
- The tool loop has read tools (contacts, runs, traces, workflows, jobs),
  change tools behind "Làm"/"Huỷ" buttons, `open_task_topic`, and
  `start_task` (the same path as `/plan`; it starts at once, no button).
- `start_task` needs a ClickUp task outside a task topic; otherwise it returns
  `task_required`. So "fix giúp bug login bên repo X" with no ClickUp task
  cannot start work from chat.
- The assistant keeps `assistant_history_turns` (default 6) exchanges plus a
  sanitized summary after restart. Prompt caching is on (static and history).
- `nh assistant route-eval` (`cmd/setup-notices/assistant.go`) runs the
  router prompt on a case list and prints expected vs got route, no text.
- Production, last 14 days (`llm_usage_daily`): Sonnet 246k input / 13k
  output tokens, 0.55 USD; Haiku used on 1 day only. Either the owner's
  messages almost always escalate, or the router fails and falls back
  (`work_fallback`). This must be checked first (step 0).

## Goals

1. The owner can write casually (no diacritics, slang, typos, short forms,
   mixed English) and gets the same understanding as a well-formed message.
2. Follow-ups resolve to the right thing ("cái đó", "task hồi nãy", "PR kia",
   "làm tiếp đi") from recent conversation state, without the owner naming an
   ID. When two candidates fit, the hub asks one short question naming them
   (FR-037, PCC EPIC 04 acceptance: "thêm test nữa" with two workflows asks
   which one).
3. The owner can ask for work in plain words ("fix bug login bên repo nexus",
   "xem giúp FC-6583 sao fail") and the hub starts it. `/task`, `/plan` and
   `/deep` keep working as today but are no longer needed.
4. Cost per turn does not grow: simple turns stay on the fast model, context
   is bounded, caching keeps hitting.
5. Understanding is measured: a fixed set of natural messages with expected
   outcomes, run before and after each step.

## Non-goals

- Input/output work (images, files, links, report format, progress updates):
  P2b. Voice: P5 (needs a speech-to-text provider).
- No new model provider, no change to the worker, the orchestrator planner or
  `/task` `/plan` command behaviour.
- No long-term memory of the owner's preferences beyond today's summary.

## Anti-goals (failure even if it "works")

- The hub runs a change or starts work on a guess. Any misread that would
  act must surface as a question or a confirmation first.
- Simple chat gets slower or more expensive than today.
- The hub asks clarifying questions for things it could resolve from recent
  state (asking too much is as bad as guessing).
- Replies stop being Vietnamese plain text, or leak IDs it did not read from
  the hub.

## Approaches

- **A. One entry for every message:** the router learns intents (answer,
  work, deep, start work, clarify), recent state is injected, commands become
  optional. Best fit; touches the router and the tool loop.
- **B. Improve the assistant only:** better prompts and context, commands
  stay required for work. Cheap and quick, but the owner still has to remember
  commands.
- **C. One big agent on Opus with every tool:** best understanding, but every
  message pays Opus prices; fails goal 4.

Owner's choice: **B then A in the same phase.** B ships first and is measured;
A builds on it. C is rejected on cost.

## Design

### Step 0: baseline

- The Lead reads the per-turn usage log lines on the VPS (route labels,
  router_error) for the last 14 days and explains the Haiku gap: router
  failures, topic turns, or the "?" follow-up skip. A failing router is a
  cost bug and its fix goes first; it does not block writing step 1.
- The Lead runs `route-eval` against the live provider on the VPS (an ops
  command, not a test; tests keep using fakes) before and after each step.
- Write the understanding case set (about 60 cases, a text file in the repo):
  casual Vietnamese without diacritics, slang and typos, mixed English,
  follow-ups with a synthetic history, ambiguous references, work requests
  with and without a ClickUp task or repo, and change requests. Each case has
  the expected outcome. Extend `route-eval` to read it and to report the
  intent field once step 2 adds it. Record the baseline in the plan's ledger.
  The case set measures the router only (route and intent). Cost is measured
  from the live per-turn usage log (route mix and estimated USD per turn)
  over a week before and after; no full-turn harness is built.
- Histories for follow-up cases: extend `RouteEvalHistory` with a few more
  synthetic histories (one or two workflows open, a PR just discussed), and
  pass the one-line card text with them.

### Step 1 (B): prompts and recent state

- Rewrite the router and assistant system prompts for casual input: read
  missing diacritics, slang and short forms; never ask the owner to rephrase
  as a command; when a reference is ambiguous, ask one short question naming
  the candidates; when it is clear from recent state, act on it.
- Add a **recent-state card** to each work/deep turn: open workflows of this
  chat (WF-n, short title, state), the task/PR/workflow last referenced in
  this conversation, and the topic's task. Built from the DB, sanitized, no
  model text, bounded (target under 1,500 tokens). It goes after the cached
  prefix so caching still hits. It lets follow-ups resolve without extra
  tool calls (fewer steps, lower cost).
- "Last referenced" needs no new storage: it is the newest of (a) workflows
  bound to this conversation (FR-032 binding already exists), (b) task IDs,
  WF-n and PR refs in the kept history, (c) the topic's task. Scope is the
  conversation (a topic is its own conversation). It is rebuilt each turn, so
  it survives a restart as far as the bindings and the summary do.
- The router sees a one-line version of the card, so "làm tiếp đi" escalates
  for the right reason.
- The router also runs inside task topics and on workflow-targeted turns,
  with the topic or workflow line as context (today these always go to
  Sonnet). The "?" follow-up skip stays: an answer to the hub's question
  usually needs tools anyway.

### Step 2 (A): intents and plain-words work

- The router's output gains an `intent`: `answer`, `work`, `deep`,
  `start_work`, `clarify`. It still fails upward (any error means `work`).
  `clarify` carries one short question, answered by the fast model only when
  the candidates come from the card; otherwise it escalates.
- `start_work` escalates to the work model with `start_task` as the expected
  tool.
- `start_task` accepts a request without a ClickUp task when a registered
  repo is named or can be resolved from the card; with neither, the hub asks
  which repo or task. A task-less start has no ClickUp task and no topic:
  the hub creates no ClickUp task, and its progress, buttons and final report
  go to the chat (or topic) where the owner asked. The orchestrator already
  accepts an empty ClickUp task (`steps_flow.go` drops `clickup.write`); only
  the report routing changes, the planner does not.
- Confirmation (owner's decision 2026-11-30, option 1): a start from free
  text asks first only when the hub inferred the target, that is, the owner
  named no ClickUp task and no repo and the hub resolved them from the card
  or history. It then sends one message with its one-line reading ("Em hiểu:
  … Làm/Huỷ") through the existing approval store (new action kind); the tap
  starts the work. When the target is explicit (a task ID, a task link, a
  named repo, or a task topic, e.g. "làm tiếp đi" inside the topic), it
  starts at once, as `start_task` does today. The `/plan` command is
  unchanged.

### Cost

- Keep the fast/work/deep split; the router answers greetings, thanks,
  acknowledgements and general questions.
- Bound the card and history; keep both cache breakpoints.
- The per-turn usage log line gains the estimated USD of the turn (price
  table already exists). `/quota` already shows spend by model.

## Success criteria

- Case set: at least 90% of cases get the expected intent; zero change or
  start-work cases routed to a fast `answer`.
- Average estimated cost per turn on the case set is not above the step 0
  baseline by more than 10%.
- Live check with the owner: 10 casual messages from a normal day are
  understood without retyping.

## Left to the builder

Exact prompt wording, the card's format and query, the case-file format, how
the intent maps onto today's route labels, and file layout.
