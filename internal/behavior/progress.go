package behavior

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

const progressListLimit = 10

type progressView struct {
	Ref     string
	Title   string
	State   string
	Steps   []progressStep
	Waits   []string
	Updated time.Time
}

type progressStep struct {
	Mark   string
	Label  string
	Detail string
}

type progressFacts struct {
	detail   workflow.ExecutionDetail
	steps    []workflow.Step
	stepsErr error
}

func (w *InboxWorker) loadProgressFacts(ctx context.Context, workspaceID string, executionID int64) (progressFacts, error) {
	r := w.workflowReader()
	if r == nil {
		return progressFacts{}, ErrNotAvailable
	}
	detail, err := r.GetExecutionDetail(ctx, workspaceID, executionID)
	if err != nil {
		return progressFacts{}, err
	}
	steps, stepsErr := r.ListSteps(ctx, workspaceID, executionID)
	return progressFacts{detail: detail, steps: steps, stepsErr: stepsErr}, nil
}

func (w *InboxWorker) loadProgressView(ctx context.Context, workspaceID string, executionID int64) (progressView, error) {
	facts, err := w.loadProgressFacts(ctx, workspaceID, executionID)
	if err != nil {
		return progressView{}, err
	}
	d := facts.detail
	view := progressView{
		Ref:     workflow.FormatRef(d.ID),
		Title:   recentWorkflowTitle(d, nil),
		State:   string(d.State),
		Updated: d.UpdatedAt,
	}
	if w.d.Conversations != nil {
		if instructions, readErr := w.d.Conversations.ListInstructions(ctx, workspaceID, executionID); readErr == nil {
			view.Title = recentWorkflowTitle(d, instructions)
		}
	}
	if view.Title == "" {
		view.Title = recentCardTitle(d.BehaviorName)
	}
	for _, wait := range d.Waits {
		if wait.ClosedAt == nil {
			view.Waits = append(view.Waits, fmt.Sprintf("%s (%s)", oneLine(wait.StepKey, 60), oneLine(wait.Kind, 60)))
			view.Updated = laterTime(view.Updated, wait.CreatedAt)
		}
	}
	if w.d.OrchestratorPlans != nil && d.References.SourceKind == orchestrator.WorkflowSourceOrchestratedTask {
		view.Steps, view.Updated = w.orchestratedProgressSteps(ctx, workspaceID, d.ID, view.Updated)
	}
	if len(view.Steps) == 0 {
		step := progressStep{Mark: "▶", Label: view.State}
		if d.LiveJob != nil {
			step.Detail = oneLine(d.LiveJob.StepKey, 80)
			view.Updated = laterTime(view.Updated, d.LiveJob.UpdatedAt)
		} else if facts.stepsErr == nil {
			for _, item := range facts.steps {
				view.Updated = laterTime(view.Updated, item.UpdatedAt)
				if item.State == workflow.StepRunning || item.State == workflow.StepWaiting {
					step.Detail = oneLine(item.Key, 80)
					break
				}
			}
		}
		view.Steps = []progressStep{step}
	}
	return view, nil
}

func (w *InboxWorker) orchestratedProgressSteps(ctx context.Context, workspaceID string, executionID int64, updated time.Time) ([]progressStep, time.Time) {
	plans, err := w.d.OrchestratorPlans.ListPlans(ctx, workspaceID, executionID)
	if err != nil || len(plans) == 0 {
		return nil, updated
	}
	latest := plans[0]
	for _, plan := range plans[1:] {
		if plan.Version > latest.Version {
			latest = plan
		}
	}
	tasks, err := w.d.OrchestratorPlans.ListTasks(ctx, workspaceID, executionID)
	if err != nil {
		return nil, updated
	}
	steps := make([]progressStep, 0, len(tasks))
	for _, task := range tasks {
		if task.PlanID != latest.ID {
			continue
		}
		label := oneLine(task.Title, 100)
		if label == "" {
			label = oneLine(task.Key, 100)
		}
		step := progressStep{Mark: progressTaskMark(task.State), Label: label}
		updated = laterTime(updated, task.UpdatedAt)
		if step.Mark == "▶" && w.d.WorkerJobs != nil && task.ResultStepID != "" {
			if job, ok, readErr := w.d.WorkerJobs.JobForStep(ctx, workspaceID, executionID, task.ResultStepID); readErr == nil && ok {
				step.Detail = workerProgressDetail(job.Progress)
				updated = laterTime(updated, job.UpdatedAt)
				if job.Progress != nil {
					updated = laterTime(updated, job.Progress.At)
				}
			}
		}
		steps = append(steps, step)
	}
	return steps, updated
}

func progressTaskMark(state string) string {
	switch state {
	case orchestrator.TaskSucceeded, orchestrator.TaskSkipped:
		return "✓"
	case orchestrator.TaskRunning, orchestrator.TaskWaiting:
		return "▶"
	case orchestrator.TaskFailed, orchestrator.TaskBlocked:
		return "✗"
	default:
		return "·"
	}
}

func workerProgressDetail(progress *WorkerProgress) string {
	if progress == nil {
		return ""
	}
	c := progress.Counts
	parts := make([]string, 0, 4)
	if c.FilesChanged > 0 {
		parts = append(parts, fmt.Sprintf("%d tệp", c.FilesChanged))
	}
	if c.TestsPassed > 0 {
		parts = append(parts, fmt.Sprintf("test %d đạt", c.TestsPassed))
	}
	if c.TestsFailed > 0 {
		parts = append(parts, fmt.Sprintf("test %d lỗi", c.TestsFailed))
	}
	if c.Turns > 0 {
		parts = append(parts, fmt.Sprintf("%d lượt", c.Turns))
	}
	return strings.Join(parts, " · ")
}

func laterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (v progressView) Checklist(tz *time.Location) string {
	if tz == nil {
		tz = time.UTC
	}
	footer := "(cập nhật " + v.Updated.In(tz).Format("15:04") + ")"
	lines := []string{v.Ref + " · " + v.Title}
	for _, step := range v.Steps {
		line := strings.TrimSpace(step.Mark + " " + step.Label)
		if step.Detail != "" {
			line += " · " + step.Detail
		}
		lines = append(lines, line)
	}
	for _, wait := range v.Waits {
		lines = append(lines, "⏸ Đang chờ: "+wait)
	}
	lines = append(lines, footer)
	text := strings.Join(lines, "\n")
	if len([]rune(text)) <= maxTelegramRunes {
		return text
	}
	reserve := len([]rune("\n" + footer))
	return capRunes(strings.Join(lines[:len(lines)-1], "\n"), maxTelegramRunes-reserve) + "\n" + footer
}

func (w *InboxWorker) progressLocation(ctx context.Context, workspaceID string) *time.Location {
	if w.d.Profiles != nil {
		if profile, err := w.d.Profiles.GetProfile(ctx, workspaceID); err == nil {
			if loc, loadErr := time.LoadLocation(strings.TrimSpace(profile.Timezone)); loadErr == nil {
				return loc
			}
		}
	}
	return time.UTC
}

func (w *InboxWorker) progressCommand(ctx context.Context, u InboundUpdate, to ChatRef) outcome {
	args := strings.TrimSpace(u.Args)
	if args != "" {
		id, ok := workflow.ParseRef(args)
		if !ok {
			return w.reply(ctx, to, "Cú pháp: /progress [WF-id]", "usage")
		}
		return w.replyProgressView(ctx, u.WorkspaceID, to, id)
	}
	return w.replyProgressSelection(ctx, u, to, conversationFromContext(ctx).id)
}

func (w *InboxWorker) replyProgressView(ctx context.Context, workspaceID string, to ChatRef, executionID int64) outcome {
	view, err := w.loadProgressView(ctx, workspaceID, executionID)
	if err != nil {
		if errors.Is(err, ErrNotAvailable) {
			return w.reply(ctx, to, msgNotAvailable, "not_available")
		}
		return w.reply(ctx, to, msgNotFound, "not_found")
	}
	return w.reply(ctx, to, view.Checklist(w.progressLocation(ctx, workspaceID)), "")
}

func (w *InboxWorker) replyProgressSelection(ctx context.Context, u InboundUpdate, to ChatRef, conversationID int64) outcome {
	items, single := w.progressCandidates(ctx, u, conversationID)
	if single && len(items) == 1 {
		return w.replyProgressView(ctx, u.WorkspaceID, to, items[0].ID)
	}
	text, err := w.progressListText(ctx, u.WorkspaceID, items)
	if err != nil {
		return w.reply(ctx, to, msgFailed, "handler_failed")
	}
	return w.reply(ctx, to, text, "")
}

func (w *InboxWorker) progressCandidates(ctx context.Context, u InboundUpdate, conversationID int64) ([]workflow.ExecutionDetail, bool) {
	if target := w.topicTarget(ctx, u); target.kind == TopicSubjectClickUpTask {
		items := target.active
		if len(items) > progressListLimit {
			items = items[:progressListLimit]
		}
		return items, !target.uncertain && len(items) == 1
	}
	if w.d.Conversations == nil || conversationID <= 0 || w.workflowReader() == nil {
		return nil, false
	}
	ids, err := w.d.Conversations.ListBoundWorkflows(ctx, u.WorkspaceID, conversationID)
	if err != nil {
		return nil, false
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	items := make([]workflow.ExecutionDetail, 0, progressListLimit)
	for _, id := range ids {
		d, readErr := w.workflowReader().GetExecutionDetail(ctx, u.WorkspaceID, id)
		if readErr == nil && !d.State.IsTerminal() {
			items = append(items, d)
			if len(items) == progressListLimit {
				break
			}
		}
	}
	return items, false
}

func (w *InboxWorker) progressListText(ctx context.Context, workspaceID string, items []workflow.ExecutionDetail) (string, error) {
	if len(items) == 0 {
		return "Không có việc nào đang chạy.", nil
	}
	tz := w.progressLocation(ctx, workspaceID)
	lines := make([]string, 0, len(items))
	for _, item := range items {
		view, err := w.loadProgressView(ctx, workspaceID, item.ID)
		if err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s · %s · %s · cập nhật %s", view.Ref, view.Title, view.currentStep(), view.Updated.In(tz).Format("15:04")))
	}
	if len(lines) == 0 {
		return "Không có việc nào đang chạy.", nil
	}
	return capRunes(strings.Join(lines, "\n"), maxTelegramRunes), nil
}

func (v progressView) currentStep() string {
	for _, step := range v.Steps {
		if step.Mark == "▶" {
			if step.Detail != "" && len(v.Steps) == 1 {
				return step.Detail
			}
			return step.Label
		}
	}
	return v.State
}

func progressClarification(card recentCard) string {
	refs := make([]string, 0, len(card.Workflows))
	for _, item := range card.Workflows {
		ref := item.Ref
		if item.Title != "" {
			ref += " · " + item.Title
		}
		refs = append(refs, ref)
	}
	return "Anh muốn xem tiến độ workflow nào: " + strings.Join(refs, ", ") + "?"
}

func (w *InboxWorker) assistantProgressText(ctx context.Context, job assistantJob, card recentCard, conversationID int64) (string, bool, bool) {
	refs := workflow.FindRefs(job.text)
	if len(refs) > 1 {
		return "", false, false
	}
	if len(refs) == 1 {
		view, err := w.loadProgressView(ctx, job.u.WorkspaceID, refs[0])
		if err != nil {
			return msgNotFound, false, true
		}
		return view.Checklist(w.progressLocation(ctx, job.u.WorkspaceID)), false, true
	}
	if len(card.Workflows) == 1 {
		id, ok := workflow.ParseRef(card.Workflows[0].Ref)
		if !ok {
			return "", false, false
		}
		view, err := w.loadProgressView(ctx, job.u.WorkspaceID, id)
		if err != nil {
			return msgNotFound, false, true
		}
		return view.Checklist(w.progressLocation(ctx, job.u.WorkspaceID)), false, true
	}
	if len(card.Workflows) > 1 {
		return progressClarification(card), true, true
	}
	items, _ := w.progressCandidates(ctx, job.u, conversationID)
	text, err := w.progressListText(ctx, job.u.WorkspaceID, items)
	if err != nil {
		return "", false, false
	}
	return text, false, true
}
