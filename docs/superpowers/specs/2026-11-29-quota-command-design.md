# GĐ2 P1: quota view and quota-stop alerts — design

Date: 2026-11-29. Status: draft for owner approval.
PCC links: NFR-030 (LLM usage/cost tracking), NFR-012 (resource quotas), from PCC-001.

## Intent

The owner runs two model sources: the Anthropic API key (orchestrator and
assistant on the VPS) and a Claude subscription account (the local worker on
the owner's PC). Today the owner cannot see how much of either is left. The
owner wants to see both on demand from Telegram, and to be told when work stops
because a quota ran out. Nothing else: the owner chose the cheapest option
("chỉ gọi mới thấy, hoặc khi worker bị dừng vì hết đô thì mới báo").

## Goals

1. `/quota` (alias `/usage`) in the owner's Telegram chat shows:
   - Subscription: 5-hour and 7-day window utilisation (%), reset time of each,
     which worker it came from, and how old the number is.
   - API key: estimated spend today vs `llm_daily_budget_usd`, spend this
     calendar month, split by model. Labelled "ước tính".
2. When a worker job stops because the subscription limit is hit, the owner
   gets one Telegram notice with the window and its reset time.
3. When an API call is refused because the daily budget is spent
   (`llm_budget_exceeded`), the owner gets one notice per UTC day.

## Non-goals

- No periodic or proactive quota messages, no thresholds ("80% warning").
- No auto-switch between subscription and API, no auto-resume at reset.
- No real billed amount: the Anthropic Admin API key (`sk-ant-admin…`) is a
  later phase. No credit-balance view (Anthropic has no API for it).
- No reading of the Claude sign-in token or Anthropic's internal usage
  endpoint (rejected: undocumented, touches credentials).

## Anti-goals

- A quota check that spends noticeable quota itself or runs when nobody asked.
- Any token, credential or prompt in logs, replies or the DB.

## Facts found (2026-11-29)

- `claude -p --output-format stream-json --verbose` (CLI 2.1.332) emits a line
  `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed",
  "rateLimitType":"five_hour","resetsAt":<unix>,"unifiedWindows":{"five_hour":
  {"utilization":0.02,"resetsAt":<unix>,"status":"allowed"},"seven_day":{...}}}}`.
  The worker currently runs `--output-format json`
  (`internal/worker/executor.go:80`) and never sees it.
- The worker long-polls the hub for jobs (`pollWait` 55 s,
  `internal/worker/worker.go:19`); the hub cannot call the worker directly.
- API spend is already metered: `internal/adapters/llm/meter.go` writes every
  call to the spend ledger (`AddLLMUsage`, cost from `pricing.go`) and refuses
  calls over the daily budget with `llm_budget_exceeded`.
- Telegram commands are dispatched in `internal/behavior/inbox_worker.go`
  (switch near line 410).

## Approaches considered

1. Passive only: record `rate_limit_event` from every real job. Free, but the
   number goes stale when the worker is idle.
2. **Passive + refresh on `/quota` (chosen by owner).** As 1, and when the
   stored snapshot is older than 10 minutes, `/quota` queues a tiny probe job
   that the worker runs with the cheapest model; its `rate_limit_event`
   refreshes the snapshot. Costs about one one-line call per stale `/quota`.
3. Read the sign-in token and call Anthropic's internal usage endpoint.
   Rejected (see Non-goals).

## Design

- **Worker, Claude executor:** switch to `stream-json --verbose`, keep reading
  the final `result` object exactly as today, and also keep the last
  `rate_limit_event`. Report it with the job result to the hub (windows,
  utilisation, reset times, status; nothing else).
- **Quota probe job:** a new job kind with no repository, no tools, max one
  turn, the cheapest Claude model, a fixed prompt. The worker returns only the
  rate-limit snapshot. Probe jobs never post to ClickUp or task topics.
- **Hub store:** keep the latest snapshot per worker (new migration), with the
  time it was observed.
- **`/quota` / `/usage`:** reply at once with what is stored (subscription
  snapshot with "cập nhật X phút trước", API ledger sums). If the snapshot is
  missing or older than 10 minutes and a worker is online, queue one probe
  (at most one pending probe per worker) and say "đang lấy số mới"; when the
  probe result arrives, send a second message with the fresh subscription
  numbers. Worker offline: show the stored numbers and say so.
- **Quota-stop notice:** a job whose stream shows `status: "rejected"` (or the
  CLI's usage-limit error) ends with a distinct reason (`subscription_limit`),
  is not retried, and triggers one notice: which window, reset time, which
  job. The existing job/task failure flow stays otherwise as it is.
- **API budget notice:** the first `llm_budget_exceeded` refusal of a UTC day
  sends one notice; later refusals that day do not.
- Owner-only: the command answers only in the owner's chat, like the other
  control commands; `/help` lists it.

Example reply:

```
📊 Quota — 29/11 14:05
Subscription (PC-Kane, cập nhật 2 phút trước)
  5 giờ:  2%   reset 18:00
  7 ngày: 55%  reset 02/12 03:00
API key (ước tính theo bảng giá)
  Hôm nay: $0.42 / $5.00 budget
  Tháng 11: $6.10 (Sonnet $5.20 · Haiku $0.90)
```

## Left to the builder (Lead's calls, owner may override)

- Times shown in the owner's configured timezone; month = calendar month in
  that timezone.
- 10-minute staleness and the probe model are settings with these defaults.
- Probe result wait: if no result in 2 minutes, send nothing more (the next
  `/quota` shows the age).
- Opencode executor reports no snapshot; `/quota` shows only Claude workers.
