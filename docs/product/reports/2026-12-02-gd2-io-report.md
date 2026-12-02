# Phase Completion Report

Phase: GĐ2 P2b — Images, links, ClickUp threads and /progress

Status: Implemented, tested and reviewed on `feature/gd2-io`, code head `ec364a0`, test head `3ea535e`. Not merged into `develop` yet (owner merges). Base `develop` `c2b7291`. Design `docs/superpowers/specs/2026-12-01-gd2-io-design.md` and plan `docs/plans/2026-12-01-gd2-io.md`, both approved by the owner (2026-12-01).

Implemented requirements: REQ-1 … REQ-10 of the plan. PCC: FR-035, FR-040, FR-043 (partial), FR-066 (partial).

Delivered components:
- Images (I1, I2): owner photos in the chat or a task topic become image turns. The hub stages the caption and Telegram `file_id`s in memory, never bytes (photo rows are kind `text` with `AssistantPhotoPrefix`; no migration). It picks the largest size ≤ 5 MB. Album photos within 2 s form one turn of up to 4 images; extra photos get "Em chỉ đọc 4 ảnh đầu.". Each image is downloaded per turn (getFile, LimitReader, 20 s timeout, jpeg/png/webp/gif). It is sent as a base64 block to `assistant_model`, skipping the router, and the bytes are released after the turn. Unreadable photos keep a marker plus a note. Document, voice, video, video note, audio and sticker get one fixed reply. History keeps the caption, markers and `file_id`s; `view_recent_images` reloads the last photo exchange. `start_task` asks for a text description of the image. Photos get the same reply-to-comment, notice and topic context as text. CLI and plain providers reject images with a fixed error.
- Links (L): work and deep tool loops declare `web_fetch_20260209`: max_uses 3, max_content_tokens 8,000, blocked github.com and app.clickup.com, never on the router or the forced last step. Server-tool blocks are replayed unchanged within the turn; `pause_turn` continues the same request; `fetches=` is logged. The prompt marks fetched, image and tool content as data.
- GitHub and ClickUp (C): `github_pr_view`, `github_pr_checks`, `github_pr_files` and `github_issue_view` run through a per-turn read-only executor with workspace repo grants. `clickup_read_task` returns the task, attachments, the latest 10 comments, and for a comment its last 50 replies (new `CommentReplies`). Text is capped and neutralized. A pasted comment URL or a reply to a comment message adds an ids-only context line.
- Progress (P and fixes): `/progress` lists active workflows bound to the chat or topic; `/progress WF-n` shows a ✓▶·✗⏸ checklist in the owner's timezone. It uses the same facts as `/status`, whose output is unchanged, and makes zero model calls. The router gains intent `progress`. A router `progress` decision is shown only when the text carries no action request; otherwise it escalates to work. Short explicit progress questions ("WF-12 tới đâu rồi", "wf 12 chay toi dau r", "WF-1 và WF-2 xong chưa") are answered before the P10 note rules by a positional shape match: WF refs only before one progress phrase, plus fixed filler words. Anything else keeps today's P10 and assistant behaviour.

Tests executed: full suite with `-race` against a throwaway PostgreSQL in CI only, fakes only. TC-1..TC-37 of the owner-approved Test Plan plus fix-round regressions.

Test results: CI run 46804707406 on `3ea535e`: success; 37/37 cases, 3,581 tests passed, no fail, skip, race or panic. Test Report #1 PASS.

Evidence:
- Route eval on the VPS (Lead ops run, Haiku 5.5, `examples/assistant/route-cases-vi.txt`, temporary binary removed afterwards): first run 62/68. The router prompt was fixed (`ba678ce`), and 4 status questions the P2a case set expected as `work` were relabelled `progress` (P2b intent). Second run 66/68, then the 2 status checks were relabelled. Final: 68/68 strict, about 2,010 router input tokens per call (gate 2,022).
- Agents: opencode implementer for I1, I2, L, C, P and fix rounds F2–F2g; opencode tester for the Test Plan and fix rounds T2–T7; opencode reviewer. When the OpenAI quota ran out on 2026-12-01, the owner switched to Claude Sonnet subagents for the first test write-up (`6ea97ca`), fix F1 (`295f4bc`) and test round 1 (`8eb926c`), then back to opencode.
- CI 46636117775 on `6ea97ca`: suspected defects confirmed and fixed in `295f4bc`: photo topic context, photo comment context, explicit WF progress questions caught by the P10 note rule, and spaced "wf 12" refs. Owner rulings 2026-12-02 on test disputes D1–D6: the tester updated outdated or over-strict tests. A second ruling put Phase 6 TC-RT09 on the progress view.
- Review #1 (`9bc4753`): R1 Important, a mixed request was swallowed by the progress view; R2 Important, photo notes were lost on empty model text. Fixed in `bd825f3` and `e9f6873`; R1 was tightened over reviews #2–#5 (`4b5f467`, `7ec221a`, `23c2b31`, `ec364a0`) to the positional shape match. Review #6 APPROVE on `ec364a0`.
- Lead rulings: photo rows use kind `text` (the `telegram_updates.kind` CHECK); per-turn in-memory read audit for assistant read tools (no durable FK target); "đang chạy" added as a progress phrase.
- Ledger `.superpowers/sdd/gd2-io/progress.md` (local).

Not verified live: real photos, albums and voice notes in Telegram; web_fetch on a real page; a ClickUp comment link with replies; `/progress` on real workflows.

Test debt: none.

Next: owner merges `feature/gd2-io` into `develop` (no migration); deploy; live check in Telegram: screenshot of an error with "sửa giúp a", an album of 2 photos, a voice note, a public article link, a ClickUp comment link with replies, `/progress` and "wf N tới đâu rồi"; confirm no image files on the VPS and no content in the log lines.
