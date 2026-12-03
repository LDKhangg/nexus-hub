package behavior

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

const (
	msgSessionAdded = "Đã thêm vào việc đang chạy."
	msgSessionWait  = "Đợi việc đang chạy xong rồi em đẩy nhé."
)

func (w *InboxWorker) openWorkSession(ctx context.Context, u InboundUpdate) (WorkSession, bool) {
	s := w.d.WorkSessions
	if s == nil || s.Store == nil || u.ThreadID <= 0 {
		return WorkSession{}, false
	}
	session, err := s.Store.ByTopic(ctx, u.WorkspaceID, u.ChatID, u.ThreadID)
	return session, err == nil && session.State == WorkSessionOpen
}

func (w *InboxWorker) sessionExecutionRunning(ctx context.Context, session WorkSession) bool {
	if session.CurrentExecutionID <= 0 {
		return false
	}
	r := w.workflowReader()
	if r == nil {
		return true
	}
	detail, err := r.GetExecutionDetail(ctx, session.WorkspaceID, session.CurrentExecutionID)
	return err != nil || !detail.State.IsTerminal()
}

func isSessionPush(text string) bool {
	words := strings.Fields(foldVietnamese(strings.TrimSpace(text)))
	for len(words) > 0 {
		switch words[len(words)-1] {
		case "e", "em", "nha", "di":
			words = words[:len(words)-1]
			continue
		}
		if len(words) >= 2 && words[len(words)-2] == "giup" && words[len(words)-1] == "a" {
			words = words[:len(words)-2]
			continue
		}
		break
	}
	switch strings.Join(words, " ") {
	case "push", "push di", "tao pr", "mo pr", "day len", "push len", "tao pull request":
		return true
	}
	return false
}

func sessionRouterLine(session WorkSession, state, summary string) string {
	summary = capRunes(oneLine(summary, 120), 120)
	line := fmt.Sprintf("session: repo=%s branch=%s last=%s summary=%s", session.Repo, session.Branch, state, summary)
	for len(line) > 300 && summary != "" {
		_, n := utf8.DecodeLastRuneInString(summary)
		summary = summary[:len(summary)-n]
		line = fmt.Sprintf("session: repo=%s branch=%s last=%s summary=%s", session.Repo, session.Branch, state, summary)
	}
	if len(line) > 300 {
		for len(line) > 300 {
			_, n := utf8.DecodeLastRuneInString(line)
			line = line[:len(line)-n]
		}
	}
	return line
}

func (w *InboxWorker) sessionJobSummary(ctx context.Context, workspaceID string, executionID int64) (string, bool) {
	if w.d.WorkerJobs == nil {
		return "", false
	}
	var latest WorkerJob
	found := false
	read := func(stepID string) {
		if stepID == "" {
			return
		}
		job, ok, err := w.d.WorkerJobs.JobForStep(ctx, workspaceID, executionID, stepID)
		if err == nil && ok && (!found || job.UpdatedAt.After(latest.UpdatedAt)) {
			latest, found = job, true
		}
	}
	read(StepKeyWorkerRun)
	if w.d.OrchestratorPlans != nil {
		if tasks, err := w.d.OrchestratorPlans.ListTasks(ctx, workspaceID, executionID); err == nil {
			for _, task := range tasks {
				read(task.ResultStepID)
			}
		}
	}
	if !found || latest.Result == nil {
		return "", found
	}
	return latest.Result.Summary, true
}

func (w *InboxWorker) workSessionText(ctx context.Context, u InboundUpdate, to ChatRef, actor, corr, text string, session WorkSession) (outcome, bool) {
	if w.sessionExecutionRunning(ctx, session) {
		if isSessionPush(text) {
			return w.reply(ctx, to, msgSessionWait, "session_busy"), true
		}
		if w.d.Conversations == nil {
			return w.reply(ctx, to, msgFailed, "not_available"), true
		}
		_, err := w.d.Conversations.AppendInstruction(ctx, workflow.InstructionRequest{WorkspaceID: u.WorkspaceID,
			ExecutionID: session.CurrentExecutionID, Text: text, ConversationID: conversationFromContext(ctx).id, TelegramUpdateID: u.UpdateID})
		if err != nil {
			return w.reply(ctx, to, msgFailed, "handler_failed"), true
		}
		return w.reply(ctx, to, msgSessionAdded, ""), true
	}
	if isSessionPush(text) {
		return w.startSessionLocalTask(ctx, u, to, text, session, "publish"), true
	}
	state, summary := "none", ""
	if session.CurrentExecutionID > 0 {
		if view, viewErr := w.loadProgressView(ctx, u.WorkspaceID, session.CurrentExecutionID); viewErr == nil {
			state, summary = view.State, view.Title
		}
		if jobSummary, found := w.sessionJobSummary(ctx, u.WorkspaceID, session.CurrentExecutionID); found {
			summary = jobSummary
		}
	}
	line := sessionRouterLine(session, state, summary)
	a := w.d.Assistant
	if a == nil || a.Models == nil || a.FastModel == "" {
		return w.queueAssistantJob(ctx, assistantJob{u: u, to: to, actor: actor, corr: corr, text: text, topicContext: line, tier: assistantTierWork}), true
	}
	p, err := a.Models(ctx, u.WorkspaceID)
	jp, ok := p.(domain.JSONProvider)
	if err != nil || !ok {
		return w.queueAssistantJob(ctx, assistantJob{u: u, to: to, actor: actor, corr: corr, text: text, topicContext: line, tier: assistantTierWork}), true
	}
	hist, _ := a.threadHistoryFor(u.WorkspaceID, u.IntegrationID, u.ChatID, u.ThreadID)
	started := time.Now()
	d, usage, routeErr := a.route(ctx, jp, hist.messagesForTurns(a.historyTurns()), line+"\n"+text, 0)
	if routeErr != nil {
		routing := &assistantRouting{route: routeWorkFallback, size: "none", model: a.FastModel, usage: usage, err: routerErrorCode(routeErr)}
		return w.queueAssistantJob(ctx, assistantJob{u: u, to: to, actor: actor, corr: corr, text: text, topicContext: line, tier: assistantTierWork, routing: routing}), true
	}
	switch d.intent {
	case routeClarify, routeAnswer:
		logSessionRouterTurn(a, d, usage, started, true)
		hist.add(text, d.reply)
		return w.reply(ctx, to, d.reply, ""), true
	case routeProgress:
		reply, code := "Chưa có việc nào đang chạy trong phiên.", ""
		if session.CurrentExecutionID > 0 {
			view, viewErr := w.loadProgressView(ctx, u.WorkspaceID, session.CurrentExecutionID)
			switch {
			case errors.Is(viewErr, ErrNotAvailable):
				reply, code = msgNotAvailable, "not_available"
			case viewErr != nil:
				reply, code = msgNotFound, "not_found"
			default:
				reply = view.Checklist(w.progressLocation(ctx, u.WorkspaceID))
			}
		}
		logSessionRouterTurn(a, d, usage, started, false)
		hist.add(text, reply)
		return w.reply(ctx, to, reply, code), true
	case routeStartWork:
		logSessionRouterTurn(a, d, usage, started, false)
		if d.size == "large" {
			return w.startSessionPlan(ctx, u, to, text, session), true
		}
		return w.startSessionLocalTask(ctx, u, to, text, session, "run"), true
	case routeDeep:
		if d.size != "none" {
			logSessionRouterTurn(a, d, usage, started, false)
			return w.startSessionPlan(ctx, u, to, text, session), true
		}
	case routeWork:
		if d.size == "small" || d.size == "medium" {
			logSessionRouterTurn(a, d, usage, started, false)
			return w.startSessionLocalTask(ctx, u, to, text, session, "run"), true
		}
		if d.size == "large" {
			logSessionRouterTurn(a, d, usage, started, false)
			return w.startSessionPlan(ctx, u, to, text, session), true
		}
	}
	tier := assistantTierWork
	if d.intent == routeDeep {
		tier = assistantTierDeep
	}
	routing := &assistantRouting{route: d.intent, size: d.size, model: a.FastModel, usage: usage}
	return w.queueAssistantJob(ctx, assistantJob{u: u, to: to, actor: actor, corr: corr, text: text, topicContext: line, tier: tier, routing: routing}), true
}

func logSessionRouterTurn(a *Assistant, d routerDecision, usage domain.Usage, started time.Time, answered bool) {
	res := assistantTurnResult{route: d.intent, size: d.size, steps: 1}
	if answered {
		res.model, res.usage = a.FastModel, usage
	} else {
		res.routerModel, res.routerUsage = a.FastModel, usage
	}
	logAssistantTurn(a, res, started, 0)
}

func (w *InboxWorker) startSessionLocalTask(ctx context.Context, u InboundUpdate, to ChatRef, text string, session WorkSession, mode string) outcome {
	if w.d.LocalTasks == nil || w.d.Conversations == nil || w.d.WorkSessions == nil {
		return w.reply(ctx, to, msgNotAvailable, "not_available")
	}
	conversation, err := w.ensureConversation(ctx, to)
	if err != nil || conversation.ID <= 0 {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	id, err := w.d.WorkSessions.Store.LockForStart(ctx, u.WorkspaceID, session.ID, func(locked WorkSession) (int64, error) {
		exec, startErr := w.d.LocalTasks.StartLocalTask(ctx, LocalTaskRequest{WorkspaceID: u.WorkspaceID, IntegrationID: u.IntegrationID,
			ChatID: u.ChatID, UpdateID: u.UpdateID, Repo: locked.Repo, SessionID: locked.ID, Mode: mode})
		if startErr != nil {
			return 0, startErr
		}
		_, startErr = w.d.Conversations.AppendInstruction(ctx, workflow.InstructionRequest{WorkspaceID: u.WorkspaceID,
			ExecutionID: exec.ID, Text: text, ConversationID: conversation.ID, TelegramUpdateID: u.UpdateID})
		return exec.ID, startErr
	})
	if errors.Is(err, ErrSessionBusy) {
		if mode == "publish" {
			return w.reply(ctx, to, msgSessionWait, "session_busy")
		}
		return w.appendBusySessionInstruction(ctx, u, to, text, conversation.ID)
	}
	if err != nil {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	_ = w.d.Conversations.BindWorkflow(ctx, u.WorkspaceID, conversation.ID, id, "session")
	message := fmt.Sprintf("▶ Đang làm (%s)…", workflow.FormatRef(id))
	if view, viewErr := w.loadProgressView(ctx, u.WorkspaceID, id); viewErr == nil {
		message += "\n\n" + view.Checklist(w.progressLocation(ctx, u.WorkspaceID))
	}
	return w.reply(ctx, to, message, "")
}

func (w *InboxWorker) appendBusySessionInstruction(ctx context.Context, u InboundUpdate, to ChatRef, text string, conversationID int64) outcome {
	if w.d.WorkSessions == nil || w.d.WorkSessions.Store == nil || w.d.Conversations == nil {
		return w.reply(ctx, to, msgFailed, "not_available")
	}
	session, err := w.d.WorkSessions.Store.ByTopic(ctx, u.WorkspaceID, u.ChatID, u.ThreadID)
	if err != nil || session.CurrentExecutionID <= 0 {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	_, err = w.d.Conversations.AppendInstruction(ctx, workflow.InstructionRequest{WorkspaceID: u.WorkspaceID,
		ExecutionID: session.CurrentExecutionID, Text: text, ConversationID: conversationID, TelegramUpdateID: u.UpdateID})
	if err != nil {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	return w.reply(ctx, to, msgSessionAdded, "")
}

func (w *InboxWorker) startSessionPlan(ctx context.Context, u InboundUpdate, to ChatRef, text string, session WorkSession) outcome {
	if w.d.WorkSessions == nil {
		return w.reply(ctx, to, msgNotAvailable, "not_available")
	}
	conversation, err := w.ensureConversation(ctx, to)
	if err != nil || conversation.ID <= 0 {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	id, err := w.d.WorkSessions.Store.LockForStart(ctx, u.WorkspaceID, session.ID, func(locked WorkSession) (int64, error) {
		exec, status := w.startPlan(ctx, u, TaskRef{}, locked.Repo, text, conversation.ID)
		if status != "" {
			return 0, errors.New(status)
		}
		return exec.ID, nil
	})
	if errors.Is(err, ErrSessionBusy) {
		return w.appendBusySessionInstruction(ctx, u, to, text, conversation.ID)
	}
	if err != nil {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	return w.reply(ctx, to, fmt.Sprintf("%s: đã nhận, đang lập kế hoạch…", workflow.FormatRef(id)), "")
}
