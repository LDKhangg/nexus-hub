package behavior

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/obs"
	"github.com/LDKhangg/nexus-hub/internal/people"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
	"github.com/google/uuid"
)

// Short Vietnamese texts the inbound worker sends. They never carry a
// secret or a provider error.
const (
	msgStale        = "Đã xử lý hoặc đã hết hạn."
	msgNotAvailable = "Lệnh này chưa khả dụng."
	msgUnknown      = "Lệnh không rõ. Gửi /help để xem các lệnh."
	msgFailed       = "Không xử lý được, thử lại sau."
	msgNotFound     = "Không tìm thấy."
	msgReceived     = "Đã nhận."
	msgBadButton    = "Nút không hợp lệ."
	msgHint         = "Gửi /help để xem các lệnh."
	msgArgsTooLong  = "Tham số quá dài (tối đa 512 ký tự)."
	msgTextTooLong  = "Câu trả lời quá dài (tối đa 4000 ký tự). Hãy gửi ngắn hơn."
	msgNoOpenReply  = "Tin nhắn đó không chờ câu trả lời, hoặc đã hết hạn."
	msgNoAnswer     = "Không thấy câu trả lời, hãy gửi lại."
	usageTrace      = "Cú pháp: /trace <run id hoặc task> [item]"
	usageUndo       = "Cú pháp: /undo <run id>"
	usageAlias      = "Cú pháp: /alias <platform:id> <tên>"
)

const msgUnsupportedMedia = "Em đọc được chữ, ảnh và link; file/voice chưa hỗ trợ."

// InboxSettings tunes the inbound worker.
type InboxSettings struct {
	PollInterval   time.Duration // idle wait between claims
	Lease          time.Duration // claim lease; longer than one update's work
	MaxAttempts    int           // claims before an update is given up
	RequestTimeout time.Duration // one Telegram call
	HandlerTimeout time.Duration // one engine handler call
	// CommandTopic is the fixed topic name (telegram_command_topic) whose
	// messages are handled exactly like General; empty: none.
	CommandTopic string

	QuotaRefreshAfter time.Duration
	LLMDailyBudgetUSD float64
}

// InboxDeps are the worker's collaborators. Nil handlers default to
// Unavailable.
type InboxDeps struct {
	Inbox     InboxStore
	Approvals ApprovalStore
	Defs      DefinitionStore
	Messenger Messenger
	Commands  CommandTriggers
	Tracer    Tracer
	Undoer    Undoer
	Callbacks CallbackHandler
	People    people.Directory
	Reports   ReportSettings
	// Conversations records routing metadata only. Nil preserves the legacy path.
	Conversations workflow.ConversationStore
	// Assistant, when set, answers the owner's plain free text.
	Assistant *Assistant
	// Workflows and WorkflowCommands provide deterministic workflow control
	// even when the conversational assistant is disabled.
	Workflows        workflow.Reader
	WorkflowCommands workflow.Engine
	// Topics finds the subject of a forum topic for follow-up resolution.
	// Nil keeps the Phase 6 rules in every thread.
	Topics TopicLookup
	// Links makes "Mở topic" jump links (a pasted task link, /topic, /list).
	// Nil turns them off.
	Links TopicLinks
	// Workers backs /worker (enroll, list, revoke). Nil answers "not available".
	Workers WorkerAdmin
	// WorkerSettings backs /worker config|set|unset. Nil answers "not available".
	WorkerSettings WorkerSettingsStore
	// WorkerTelemetry adds telemetry to the /worker cards; nil shows "không rõ".
	WorkerTelemetry WorkerTelemetryReader

	Profiles      ProfileStore
	QuotaUsage    QuotaUsageReader
	QuotaRequests QuotaRequests
	// LocalTasks backs /task (start a local task, registered repos). Nil
	// answers "not available".
	LocalTasks LocalTaskStarter
	// WorkerJobs backs the Retry and Cancel buttons, /retry and the job line
	// of /status. Nil turns them off.
	WorkerJobs WorkerJobControl
	// WorkerNotifier is told when a retried job waits again. Optional.
	WorkerNotifier WorkerJobQueued
	// InstructionWaker is told after an owner instruction was added to an
	// execution, so a step waiting for a clarification answer re-checks.
	// Optional.
	InstructionWaker InstructionWaker
	// OrchestratedTasks backs /plan and the start_task tool. Nil answers
	// "not enabled" and hides the tool.
	OrchestratedTasks OrchestratedTaskStarter
	// OrchestratorPlans adds the plan, task, decision and budget lines to
	// /status of an orchestrated execution. Optional.
	OrchestratorPlans OrchestratorPlanReader
	// ClickUpDrafts backs the "Đăng" / "Sửa" / "Huỷ" / "Thử lại" buttons
	// and the edit replies of ClickUp drafts. Nil answers "not available".
	ClickUpDrafts ClickUpDraftHandler
	// PolicyGates backs "Duyệt" / "Từ chối" of a policy gate (Phase 9
	// REQ-10). Nil answers "not available".
	PolicyGates *PolicyGates
	// ExecutionReports and ReportDrafts back "📤 Đăng lên ClickUp" of a final
	// report (Phase 10 REQ-9). Nil answers "not available".
	ExecutionReports ExecutionReportSource
	// ReportDrafts also backs the draft_clickup_comment tool (nil hides it).
	ReportDrafts ReportDrafts
	// CommentLinks finds the ClickUp comment a replied-to Telegram message
	// shows, so a draft is a threaded reply. Optional.
	CommentLinks CommentLinkReader
	// WorkSessions backs /session, /done and closed session topics.
	WorkSessions *WorkSessions
}

// InboxWorker processes stored Telegram updates: built-in commands,
// behavior commands, button presses and free-text answers. Every update is
// finished once; an update is claimed again only when it failed before any
// handler ran, and at most MaxAttempts times.
type InboxWorker struct {
	d        InboxDeps
	settings InboxSettings
	now      func() time.Time
	wait     func(context.Context, time.Duration) error

	// assistantJobs is the bounded assistant queue; Run starts its single
	// consumer. assistantNoticeAfter is when a "working" message is sent.
	assistantJobs        chan assistantJob
	assistantNoticeAfter time.Duration
	workflowTargetInbox  *AssistantInbox
}

func NewInboxWorker(d InboxDeps, s InboxSettings) *InboxWorker {
	if s.PollInterval <= 0 {
		s.PollInterval = time.Second
	}
	if s.Lease <= 0 {
		s.Lease = 2 * time.Minute
	}
	if s.MaxAttempts <= 0 {
		s.MaxAttempts = 3
	}
	if s.RequestTimeout <= 0 {
		s.RequestTimeout = 10 * time.Second
	}
	if s.HandlerTimeout <= 0 {
		s.HandlerTimeout = 30 * time.Second
	}
	if d.Commands == nil {
		d.Commands = Unavailable{}
	}
	if d.Tracer == nil {
		d.Tracer = Unavailable{}
	}
	if d.Undoer == nil {
		d.Undoer = Unavailable{}
	}
	if d.Callbacks == nil {
		d.Callbacks = Unavailable{}
	}
	return &InboxWorker{d: d, settings: s, now: time.Now, wait: waitFor,
		assistantJobs: make(chan assistantJob, assistantQueueSize), assistantNoticeAfter: assistantNoticeAfter,
		workflowTargetInbox: NewAssistantInbox()}
}

func waitFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Run processes updates until ctx ends. It also runs the assistant queue
// and returns only after the assistant job in progress has stopped.
func (w *InboxWorker) Run(ctx context.Context) error { return w.RunDrain(ctx, ctx) }

// RunDrain claims updates until stop ends; an update already claimed is
// handled and finished with hard, so a button press or command in flight at
// shutdown completes instead of being cut off mid-handler. The assistant
// loop stops with stop.
func (w *InboxWorker) RunDrain(stop, hard context.Context) error {
	var wg sync.WaitGroup
	if w.d.Assistant != nil {
		defer w.d.Assistant.waitSummaries()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		w.runAssistant(stop)
	}()
	defer wg.Wait()
	for stop.Err() == nil && hard.Err() == nil {
		worked, err := w.processNext(hard)
		if worked && err == nil {
			continue
		}
		if err := w.wait(stop, w.settings.PollInterval); err != nil {
			return nil
		}
	}
	return nil
}

// outcome is the result of one update: an error code ("" when fine) and
// whether it may be claimed again (only before any handler ran).
type outcome struct {
	code  string
	retry bool
}

func (w *InboxWorker) processNext(ctx context.Context) (bool, error) {
	u, err := w.d.Inbox.ClaimUpdate(ctx, w.now(), w.settings.Lease)
	if err != nil {
		if ctx.Err() == nil {
			obs.Logger(ctx).Error("telegram inbound claim failed", "component", "telegram", "error_code", "claim_failed")
		}
		return false, err
	}
	if u == nil {
		return false, err
	}
	corr := u.CorrelationID
	if corr == "" {
		corr = correlationID()
	}
	var out outcome
	if u.Attempts > w.settings.MaxAttempts {
		out = outcome{code: "attempts_exhausted"}
	} else {
		workCtx, cancel := context.WithTimeout(obs.WithCorrelation(ctx, corr), w.settings.Lease-time.Second)
		out = w.dispatch(workCtx, *u, corr)
		cancel()
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	if out.retry && u.Attempts < w.settings.MaxAttempts {
		obs.Logger(obs.WithCorrelation(ctx, corr)).Info("telegram inbound update retry",
			"component", "telegram", "update_id", u.ID, "kind", u.Kind,
			"code", out.code, "attempt", u.Attempts)
		return true, nil // the lease ends and the update is claimed again
	}
	if err := w.d.Inbox.FinishUpdate(ctx, u.ID, u.ClaimToken, out.code); err != nil {
		obs.Logger(obs.WithCorrelation(ctx, corr)).Error("telegram inbound update finish failed",
			"component", "telegram", "update_id", u.ID, "kind", u.Kind,
			"code", out.code, "attempt", u.Attempts, "error_code", "finish_update_failed")
		return true, err
	}
	obs.Logger(obs.WithCorrelation(ctx, corr)).Info("telegram inbound update finished",
		"component", "telegram", "update_id", u.ID, "kind", u.Kind,
		"code", out.code, "attempt", u.Attempts)
	return true, nil
}

func correlationID() string {
	if id, err := uuid.NewV7(); err == nil {
		return id.String()
	}
	return uuid.NewString()
}

func (w *InboxWorker) dispatch(ctx context.Context, u InboundUpdate, corr string) outcome {
	if u.Kind == UpdateOther && u.Note == "" {
		return outcome{}
	}
	if u.IntegrationID == "" || u.ChatID == 0 {
		return outcome{code: "no_integration"}
	}
	to := ChatRef{WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, ThreadID: u.ThreadID}
	ctx = w.recordInboundConversation(ctx, u, to)
	if w.d.WorkSessions != nil {
		if out := w.d.WorkSessions.ClosedTopic(ctx, u, to); out != nil {
			return *out
		}
	}
	actor := "telegram:" + strconv.FormatInt(u.ChatID, 10)
	switch u.Kind {
	case UpdateCallback:
		if strings.HasPrefix(u.Command, "rp:") {
			return w.reportCallback(ctx, u, to)
		}
		if strings.HasPrefix(u.Command, taskTopicCallbackPrefix) {
			return w.taskTopicCallback(ctx, u, to)
		}
		if strings.HasPrefix(u.Command, executionReportCallbackPrefix) {
			return w.executionReportCallback(ctx, u, to)
		}
		return w.callback(ctx, u, to, actor, corr)
	case UpdateCommand, UpdateText, UpdateOther:
		if text, code := noteText(u.Note); code != "" {
			if text == "" {
				return outcome{code: code}
			}
			return w.reply(ctx, to, text, code)
		}
		if u.Kind == UpdateCommand {
			return w.command(ctx, u, to, actor, corr)
		}
		if u.Kind == UpdateText {
			return w.freeText(ctx, u, to, actor, corr)
		}
	}
	return outcome{}
}

func noteText(note string) (string, string) {
	switch note {
	case "":
		return "", ""
	case NoteArgsTooLong:
		return msgArgsTooLong, note
	case NoteTextTooLong:
		return msgTextTooLong, note
	case NoteBadCommand:
		return msgUnknown, note
	case NoteNoOpenReply:
		return msgNoOpenReply, note
	case NoteUnsupportedMedia:
		return msgUnsupportedMedia, note
	case NoteAlbumJoined:
		return "", note
	}
	return msgHint, note
}

// reply sends text; a failed send keeps the earlier code or reports
// reply_failed.
func (w *InboxWorker) reply(ctx context.Context, to ChatRef, text, code string) outcome {
	if w.d.Messenger == nil {
		return outcome{code: firstCode(code, "reply_failed")}
	}
	sendCtx, cancel := context.WithTimeout(ctx, w.settings.RequestTimeout)
	defer cancel()
	id, err := w.d.Messenger.SendMessage(sendCtx, to, OutMessage{Text: text})
	if err != nil {
		return outcome{code: firstCode(code, "reply_failed")}
	}
	w.recordOutboundConversation(ctx, to, id, 0)
	return outcome{code: code}
}

func firstCode(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// handlerText maps a handler result to the reply and an update code.
func handlerText(reply string, err error) (string, string) {
	var ue *UsageError
	switch {
	case err == nil:
		if strings.TrimSpace(reply) == "" {
			return msgReceived, ""
		}
		return reply, ""
	case errors.As(err, &ue) && strings.TrimSpace(ue.Usage) != "":
		return ue.Usage, "usage"
	case errors.Is(err, ErrNotAvailable):
		return msgNotAvailable, "not_available"
	case errors.Is(err, ErrUnknownCommand):
		return msgUnknown, "unknown_command"
	case errors.Is(err, ErrNotFound):
		return msgNotFound, "not_found"
	case errors.Is(err, ErrDecided), errors.Is(err, ErrExpired):
		return msgStale, "stale"
	}
	return msgFailed, "handler_failed"
}

func (w *InboxWorker) command(ctx context.Context, u InboundUpdate, to ChatRef, actor, corr string) outcome {
	args := strings.TrimSpace(u.Args)
	var (
		reply string
		err   error
	)
	hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
	defer cancel()
	switch u.Command {
	case "/help", "/start":
		return w.reply(ctx, to, w.helpText(hctx, u.WorkspaceID), "")
	case "/trace":
		// The first word names the run; the rest is an item key, which may
		// contain spaces.
		f := strings.Fields(args)
		if len(f) < 1 {
			return w.reply(ctx, to, usageTrace, "usage")
		}
		r := TraceRequest{WorkspaceID: u.WorkspaceID, Ref: f[0], CorrelationID: corr}
		if len(f) > 1 {
			r.Item = strings.Join(f[1:], " ")
		}
		reply, err = w.d.Tracer.Trace(hctx, r)
	case "/undo":
		f := strings.Fields(args)
		if len(f) != 1 {
			return w.reply(ctx, to, usageUndo, "usage")
		}
		id, perr := strconv.ParseInt(f[0], 10, 64)
		if perr != nil || id <= 0 {
			return w.reply(ctx, to, usageUndo, "usage")
		}
		reply, err = w.d.Undoer.Undo(hctx, UndoRequest{WorkspaceID: u.WorkspaceID, RunID: id, Actor: actor, CorrelationID: corr})
	case "/contacts":
		if w.d.People == nil {
			err = ErrNotAvailable
			break
		}
		contacts, listErr := w.d.People.List(hctx, u.WorkspaceID, "", args, 10)
		if listErr != nil {
			err = listErr
			break
		}
		if len(contacts) == 0 {
			reply = msgNotFound
			break
		}
		var lines []string
		for _, contact := range contacts {
			lines = append(lines, contact.Name+" · "+contact.ID)
		}
		reply = strings.Join(lines, "\n")
	case "/alias":
		if w.d.People == nil {
			err = ErrNotAvailable
			break
		}
		ref, name, ok := strings.Cut(args, " ")
		if !ok || strings.TrimSpace(ref) == "" || strings.TrimSpace(name) == "" {
			return w.reply(ctx, to, usageAlias, "usage")
		}
		contact, aliasErr := w.d.People.SetAlias(hctx, u.WorkspaceID, ref, name)
		if aliasErr != nil {
			err = aliasErr
		} else {
			reply = "Đã đặt tên: " + contact.Name
		}
	case "/prefs", "/template":
		return w.reportCommand(hctx, u, to)
	case "/deep":
		return w.deepCommand(ctx, u, to, actor, corr)
	case "/topic":
		return w.topicCommand(ctx, u, to)
	case "/worker":
		reply, err = w.workerCommand(hctx, u.WorkspaceID, args, actor)
	case "/quota", "/usage":
		reply, err = w.quotaCommand(hctx, u.WorkspaceID, to)
	case "/task":
		return w.taskCommand(ctx, u, to, args)
	case "/session":
		return w.d.WorkSessions.SessionCommand(ctx, u, to, args)
	case "/done":
		return w.d.WorkSessions.DoneCommand(ctx, u, to)
	case "/plan":
		return w.planCommand(ctx, u, to, args)
	case "/comment":
		return w.commentCommand(ctx, u, to, actor, corr)
	case "/retry":
		reply, err = w.retryCommand(hctx, u, args)
	case "/status", "/list", "/progress", "/cancel", "/resume", "/note":
		return w.workflowControlCommand(hctx, u, to, actor, corr)
	default:
		reply, err = w.d.Commands.TriggerCommand(hctx, CommandRequest{
			WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, ThreadID: u.ThreadID, UpdateID: u.UpdateID,
			Command: u.Command, Args: args, Actor: actor, CorrelationID: corr,
		})
	}
	text, code := handlerText(reply, err)
	return w.reply(ctx, to, text, code)
}

// helpText lists the built-in commands and the enabled behaviors' commands.
func (w *InboxWorker) helpText(ctx context.Context, workspaceID string) string {
	var b strings.Builder
	b.WriteString("Lệnh có sẵn:\n")
	b.WriteString("/help: danh sách lệnh\n")
	b.WriteString("/deep <câu hỏi>: hỏi trợ lý bằng mô hình mạnh nhất\n")
	b.WriteString("/topic <task id hoặc link ClickUp>: nút mở topic của task\n")
	b.WriteString("/trace <run id hoặc task> [item]: xem một lần chạy\n")
	b.WriteString("/prefs [short|normal|detailed]: tùy chọn báo cáo\n")
	b.WriteString("/template <kind> [reset]: mẫu báo cáo\n")
	b.WriteString("/undo <run id>: hoàn tác một lần chạy")
	b.WriteString("\n/contacts [tìm kiếm]: danh bạ\n/alias <platform:id> <tên>: đặt tên")
	b.WriteString("\n/status [WF-id]: trạng thái workflow\n/list: workflow đang hoạt động\n/progress [WF-id]: tiến độ")
	b.WriteString("\n/worker [enroll|list|revoke <tên>]: máy local làm việc")
	b.WriteString("\n/quota: hạn mức Claude và chi phí API")
	b.WriteString("\n/task [TASK-ID] <yêu cầu>: giao việc cho máy local\n/retry [WF-id]: thử lại việc của máy local")
	b.WriteString("\n/session <owner/repo> [tên]: mở phiên làm việc\n/done: đóng phiên trong topic")
	b.WriteString("\n/plan [TASK-ID] <yêu cầu>: AI lập kế hoạch rồi làm từng bước")
	b.WriteString("\n/comment <nội dung>: soạn bình luận ClickUp cho task của topic (xem trước rồi mới đăng)")
	b.WriteString("\n/note [WF-id] <nội dung>: bổ sung yêu cầu\n/cancel [WF-id]: đề nghị huỷ\n/resume [WF-id]: đề nghị tiếp tục")
	if w.d.Defs == nil {
		return b.String()
	}
	versions, err := w.d.Defs.EnabledVersions(ctx, workspaceID)
	if err != nil {
		return b.String()
	}
	var lines []string
	for _, v := range versions {
		doc, err := ResolveVersion(v)
		if err != nil {
			continue
		}
		for _, t := range doc.Triggers {
			if t.Type != TriggerTelegramCommand || t.Command == "" {
				continue
			}
			line := t.Command
			for _, a := range t.Args {
				line += " <" + a + ">"
			}
			lines = append(lines, fmt.Sprintf("%s: %s", line, doc.Name))
		}
	}
	if len(lines) > 0 {
		sort.Strings(lines)
		b.WriteString("\n\nLệnh của behavior:\n")
		b.WriteString(strings.Join(lines, "\n"))
	}
	return b.String()
}

// callbackArgs splits "<query id> <message id>".
func callbackArgs(args string) (string, int64) {
	qid, msg, _ := strings.Cut(args, " ")
	id, _ := strconv.ParseInt(msg, 10, 64)
	return qid, id
}

// draftLiveButtons is implemented by a draft handler that can tell whether a
// message still shows a live approval of the draft.
type draftLiveButtons interface {
	HasLiveButtons(ctx context.Context, p DraftPress) bool
}

func (w *InboxWorker) callback(ctx context.Context, u InboundUpdate, to ChatRef, actor, corr string) outcome {
	qid, msgID := callbackArgs(u.Args)
	if qid == "" {
		return outcome{code: "bad_callback"}
	}
	toast, code, remove := w.decideCallback(ctx, u, to, msgID, actor, corr)
	if code == "retry" {
		return outcome{code: "storage", retry: true}
	}
	if remove && msgID > 0 && w.d.Messenger != nil {
		rctx, cancel := context.WithTimeout(ctx, w.settings.RequestTimeout)
		if err := w.d.Messenger.RemoveButtons(rctx, to, msgID); err != nil {
			code = firstCode(code, "remove_buttons_failed")
		}
		cancel()
	}
	if w.d.Messenger == nil {
		return outcome{code: firstCode(code, "answer_failed")}
	}
	actx, cancel := context.WithTimeout(ctx, w.settings.RequestTimeout)
	defer cancel()
	if err := w.d.Messenger.AnswerCallback(actx, to, qid, toast); err != nil {
		code = firstCode(code, "answer_failed")
	}
	return outcome{code: code}
}

// decideCallback returns the toast, the update code ("retry" before any
// handler ran on a storage failure) and whether to remove the buttons.
func (w *InboxWorker) decideCallback(ctx context.Context, u InboundUpdate, to ChatRef, msgID int64, actor, corr string) (string, string, bool) {
	if u.Note != "" {
		return msgBadButton, u.Note, false
	}
	data, err := ParseCallbackData(u.Command)
	if err != nil {
		return msgBadButton, NoteBadCallback, false
	}
	a, err := w.d.Approvals.GetApprovalByNonce(ctx, u.WorkspaceID, data.Nonce)
	if errors.Is(err, ErrNotFound) {
		return msgStale, "stale", true
	}
	if err != nil {
		return "", "retry", false
	}
	if a.TelegramMessageID != 0 && a.TelegramMessageID != msgID {
		return msgStale, "stale", false
	}
	if a.Kind == ApprovalAssistantAction {
		if !w.now().Before(a.ExpiresAt) {
			return msgStale, "stale", true
		}
		if a.Decision == "" {
			return w.assistantCallback(ctx, u, to, data, a, actor, corr)
		}
		if a.Decision == DecisionApproved && data.Kind == CallbackApprove && a.DecidedBy == actor && isAssistantWorkflowAction(a.Action) {
			return w.assistantCallback(ctx, u, to, data, a, actor, corr)
		}
		return msgStale, "stale", true
	}
	if a.Kind == ApprovalWorkflowTarget {
		if a.Decision != "" || !w.now().Before(a.ExpiresAt) {
			return msgStale, "stale", true
		}
		return w.workflowTargetCallback(ctx, u, to, data, a, actor, corr)
	}
	if a.Kind == ApprovalWorkerJob {
		toast, code, remove := msgStale, "stale", true
		if a.Decision == "" && w.now().Before(a.ExpiresAt) {
			toast, code, remove = w.workerJobCallback(ctx, u, data, a, actor)
		}
		// Cancel, even pressed twice, keeps "📤 Đăng lên ClickUp".
		if remove && data.Kind == CallbackReject && w.keepWorkerReportButton(ctx, u, to, msgID, a) {
			remove = false
		}
		return toast, code, remove
	}
	if a.Kind == ApprovalOrchestratorGate {
		if a.Decision != "" || !w.now().Before(a.ExpiresAt) {
			return msgStale, "stale", true
		}
		return w.orchestratorGateCallback(ctx, u, data, a, actor)
	}
	if a.Kind == ApprovalPolicyGate {
		if w.d.PolicyGates == nil {
			return msgNotAvailable, "not_available", false
		}
		hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
		defer cancel()
		return w.d.PolicyGates.HandlePress(hctx, u, msgID, data, a)
	}
	if a.Kind == ApprovalClickUpDraft {
		// A press whose decision was saved but whose claim or cancel was not
		// (a storage error or a crash) is replayed by the same owner; the
		// handler checks the draft is still open with the same binding.
		replay := a.DecidedBy == actor && (a.Decision == DecisionApproved && data.Kind == CallbackApprove ||
			a.Decision == DecisionRejected && data.Kind == CallbackReject)
		if a.Decision != "" && !replay || !w.now().Before(a.ExpiresAt) {
			// A stale press never wipes buttons that are live on the message.
			remove := true
			if lc, ok := w.d.ClickUpDrafts.(draftLiveButtons); ok && lc != nil {
				hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
				remove = !lc.HasLiveButtons(hctx, DraftPress{
					WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, MessageID: msgID,
					Kind: data.Kind, Approval: a, Actor: actor,
				})
				cancel()
			}
			return msgStale, "stale", remove
		}
		if w.d.ClickUpDrafts == nil {
			return msgNotAvailable, "not_available", false
		}
		hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
		defer cancel()
		return w.d.ClickUpDrafts.HandleDraftPress(hctx, DraftPress{
			WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, MessageID: msgID,
			Kind: data.Kind, Approval: a, Actor: actor,
		})
	}
	if data.Kind.Decides() && (a.Decision != "" || !w.now().Before(a.ExpiresAt)) {
		return msgStale, "stale", true
	}
	hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
	defer cancel()
	res, err := w.d.Callbacks.HandleCallback(hctx, CallbackAction{
		WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, ThreadID: u.ThreadID, MessageID: msgID,
		Data: data, Approval: a, Actor: actor, CorrelationID: corr,
	})
	if err != nil {
		text, code := handlerText("", err)
		if code == "not_available" {
			text = "Chưa khả dụng."
		}
		return text, code, code == "stale"
	}
	if res.Reply != "" {
		_ = w.reply(ctx, to, res.Reply, "")
	}
	return firstCode(res.Toast, msgReceived), "", res.RemoveButtons
}

func (w *InboxWorker) freeText(ctx context.Context, u InboundUpdate, to ChatRef, actor, corr string) outcome {
	nonce := strings.TrimSpace(u.Args)
	if strings.HasPrefix(nonce, templateReplyPrefix) {
		return w.reportTemplateReply(ctx, u, to)
	}
	if strings.HasPrefix(nonce, AssistantPhotoPrefix) {
		return w.assistantPhoto(ctx, u, to, actor, corr)
	}
	if strings.HasPrefix(nonce, AssistantTextPrefix) {
		return w.workflowOrAssistant(ctx, u, to, actor, corr)
	}
	if nonce == "" {
		return w.reply(ctx, to, msgHint, "")
	}
	a, err := w.d.Approvals.GetApprovalByNonce(ctx, u.WorkspaceID, nonce)
	if errors.Is(err, ErrNotFound) {
		return w.reply(ctx, to, msgNoOpenReply, NoteNoOpenReply)
	}
	if err != nil {
		return outcome{code: "storage", retry: true}
	}
	if a.Decision != "" || !w.now().Before(a.ExpiresAt) {
		return w.reply(ctx, to, msgStale, "stale")
	}
	if strings.TrimSpace(a.PendingAnswer) == "" {
		return w.reply(ctx, to, msgNoAnswer, "no_pending_answer")
	}
	hctx, cancel := context.WithTimeout(ctx, w.settings.HandlerTimeout)
	var reply string
	switch {
	case a.Kind == ApprovalClickUpDraft && w.d.ClickUpDrafts == nil:
		err = ErrNotAvailable
	case a.Kind == ApprovalClickUpDraft:
		reply, err = w.d.ClickUpDrafts.HandleDraftReply(hctx, DraftReply{
			WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID,
			Approval: a, Text: a.PendingAnswer, Actor: actor,
		})
	default:
		reply, err = w.d.Callbacks.HandleFreeText(hctx, FreeTextAnswer{
			WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID, ChatID: u.ChatID, ThreadID: u.ThreadID,
			Approval: a, Answer: a.PendingAnswer, Actor: actor, CorrelationID: corr,
		})
	}
	cancel()
	if errors.Is(err, ErrDraftRetry) && u.Attempts < w.settings.MaxAttempts {
		// Replay-safe draft step failed: keep the staged reply, run it again.
		return outcome{code: "storage", retry: true}
	}
	text, code := handlerText(reply, err)
	// Handed on or refused: the staged text is never kept for a retry.
	if cerr := w.d.Approvals.ClearPendingAnswer(ctx, u.WorkspaceID, a.ID); cerr != nil {
		code = firstCode(code, "clear_failed")
	}
	return w.reply(ctx, to, text, code)
}

const usageWorker = "Cách dùng: /worker | /worker enroll | /worker list | /worker revoke <tên máy> | /worker config [máy] | /worker set <máy> <khóa> <giá trị> | /worker unset <máy> <khóa>"

// workerCommand handles /worker enroll|list|revoke. Replies carry the one-time
// code only on enroll; no token ever passes through chat.
func (w *InboxWorker) workerCommand(ctx context.Context, workspaceID, args, actor string) (string, error) {
	if w.d.Workers == nil {
		return "", ErrNotAvailable
	}
	f := strings.Fields(args)
	sub := "card"
	if len(f) > 0 {
		sub = strings.ToLower(f[0])
	}
	switch {
	case sub == "card" && len(f) == 0:
		return w.workerCards(ctx, workspaceID)
	case sub == "enroll" && len(f) <= 1:
		code, expires, err := w.d.Workers.CreateEnrollCode(ctx, workspaceID, actor)
		if err != nil {
			return "", err
		}
		mins := int(expires.Sub(w.now()).Round(time.Minute) / time.Minute)
		if mins < 1 {
			mins = 1
		}
		return fmt.Sprintf("Mã ghép nối máy local: %s\nDùng một lần, hết hạn sau %d phút.\nTrên máy local chạy: nh worker enroll --hub <url>", code, mins), nil
	case sub == "list" && len(f) <= 1:
		devices, err := w.d.Workers.ListDevices(ctx, workspaceID)
		if err != nil {
			return "", err
		}
		if len(devices) == 0 {
			return "Chưa có máy local nào. Dùng /worker enroll để ghép nối.", nil
		}
		now := w.now()
		lines := make([]string, 0, len(devices))
		for _, d := range devices {
			seen := "chưa từng kết nối"
			if d.LastSeenAt != nil {
				seen = "lần cuối " + d.LastSeenAt.UTC().Format("2006-01-02 15:04") + " UTC"
			}
			lines = append(lines, fmt.Sprintf("%s · %s · %s", d.Name, d.DisplayState(now), seen))
		}
		return strings.Join(lines, "\n"), nil
	case sub == "revoke" && len(f) == 2:
		if err := w.d.Workers.RevokeDevice(ctx, workspaceID, f[1]); err != nil {
			return "", err
		}
		return "Đã thu hồi máy " + f[1] + ". Token cũ không còn dùng được.", nil
	case sub == "config" && len(f) <= 2:
		if w.d.WorkerSettings == nil {
			return "", ErrNotAvailable
		}
		device := ""
		if len(f) == 2 {
			device = f[1]
		}
		return w.workerConfigCommand(ctx, workspaceID, device)
	case sub == "set" && len(f) == 4:
		if w.d.WorkerSettings == nil {
			return "", ErrNotAvailable
		}
		return w.workerSetCommand(ctx, workspaceID, f[1], f[2], &f[3], actor)
	case sub == "unset" && len(f) == 3:
		if w.d.WorkerSettings == nil {
			return "", ErrNotAvailable
		}
		return w.workerSetCommand(ctx, workspaceID, f[1], f[2], nil, actor)
	}
	return "", &UsageError{Usage: usageWorker}
}
