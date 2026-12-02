package behavior

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
	"unicode"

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
	refs := findLooseRefs(job.text)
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

var progressPhrases = [][]string{
	{"toi", "dau"}, {"den", "dau"}, {"xong", "chua"}, {"sao", "roi"},
	{"the", "nao", "roi"}, {"dang", "chay"}, {"how", "far"}, {"status"},
}

var progressLeadWords = map[string]bool{
	"check": true, "giup": true, "xem": true, "coi": true, "a": true,
	"anh": true, "e": true, "em": true, "oi": true, "cho": true,
	"hoi": true, "co": true,
}

var progressSepWords = map[string]bool{"va": true, "voi": true, "con": true}

var progressSubjectWords = map[string]bool{
	"worker": true, "task": true, "viec": true, "cong": true, "cai": true,
	"do": true, "nay": true, "ay": true, "dang": true, "chay": true,
	"lam": true, "job": true, "workflow": true, "nao": true, "luc": true,
	"the": true, "co": true,
}

var progressSuffixWords = map[string]bool{
	"roi": true, "r": true, "chua": true, "vay": true, "nhi": true,
	"nha": true, "ha": true, "e": true, "em": true, "a": true,
	"anh": true, "khong": true, "ko": true, "k": true, "oi": true,
	"is": true, "it": true,
}

var actionRequestWords = map[string]bool{
	"thi": true, "luon": true, "tiep": true, "di": true, "merge": true,
	"sua": true, "huy": true, "dung": true, "start": true, "fix": true,
	"retry": true, "cancel": true, "stop": true, "them": true, "deploy": true,
	"push": true, "review": true,
}

// foldVietnamese lowercases text and removes Vietnamese diacritics.
func foldVietnamese(text string) string {
	const from = "àáảãạăằắẳẵặâầấẩẫậèéẻẽẹêềếểễệìíỉĩịòóỏõọôồốổỗộơờớởỡợùúủũụưừứửữựỳýỷỹỵđ"
	const to = "aaaaaaaaaaaaaaaaaeeeeeeeeeeeiiiiiooooooooooooooooouuuuuuuuuuuyyyyyd"
	fromRunes, toRunes := []rune(from), []rune(to)
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		replaced := false
		for i, f := range fromRunes {
			if f == r {
				b.WriteRune(toRunes[i])
				replaced = true
				break
			}
		}
		if !replaced {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// isProgressQuestion is the deterministic test for a short status question.
func isProgressQuestion(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" || len([]rune(text)) > 80 {
		return false
	}
	if hasActionRequest(text) {
		return false
	}
	words := progressQuestionTokens(foldVietnamese(text))
	if len(words) == 0 {
		return false
	}
	phraseStart, phraseLen, matches := -1, 0, 0
	for i := range words {
		for _, phrase := range progressPhrases {
			if i+len(phrase) > len(words) {
				continue
			}
			equal := true
			for j := range phrase {
				if words[i+j] != phrase[j] {
					equal = false
					break
				}
			}
			if equal {
				phraseStart, phraseLen = i, len(phrase)
				matches++
			}
		}
	}
	if matches != 1 {
		return false
	}
	suffix := words[phraseStart+phraseLen:]
	if words[phraseStart] == "how" && len(suffix) >= 2 && suffix[0] == "is" && suffix[1] == progressRefToken {
		suffix = suffix[2:]
	}
	for _, word := range suffix {
		if !progressSuffixWords[word] {
			return false
		}
	}
	before := words[:phraseStart]
	firstRef := -1
	for i, word := range before {
		if word == progressRefToken {
			firstRef = i
			break
		}
	}
	var subjectStart int
	if firstRef < 0 {
		for subjectStart < len(before) && progressLeadWords[before[subjectStart]] {
			subjectStart++
		}
	} else {
		for _, word := range before[:firstRef] {
			if !progressLeadWords[word] {
				return false
			}
		}
		subjectStart = firstRef + 1
		for subjectStart < len(before) && progressSepWords[before[subjectStart]] {
			if subjectStart+1 >= len(before) || before[subjectStart+1] != progressRefToken {
				return false
			}
			subjectStart += 2
		}
	}
	for i, word := range before[subjectStart:] {
		if !progressSubjectWords[word] {
			return false
		}
		if word == "lam" && subjectStart+i != len(before)-1 {
			return false
		}
	}
	return true
}

const progressRefToken = "\x00"

func progressQuestionTokens(text string) []string {
	runes := []rune(text)
	refs := looseRefMatches(text)
	words := make([]string, 0, len(refs)+4)
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			words = append(words, word.String())
			word.Reset()
		}
	}
	refIndex := 0
	for i := 0; i < len(runes); {
		if refIndex < len(refs) && i == refs[refIndex].start {
			flush()
			words = append(words, progressRefToken)
			i = refs[refIndex].end
			refIndex++
			continue
		}
		if unicode.IsLetter(runes[i]) || unicode.IsDigit(runes[i]) {
			word.WriteRune(runes[i])
		} else {
			flush()
		}
		i++
	}
	flush()
	return words
}

// hasActionRequest protects router-selected progress views from swallowing a
// request to change or continue work.
func hasActionRequest(text string) bool {
	words := strings.FieldsFunc(foldVietnamese(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "lam" && (words[i+1] == "luon" || words[i+1] == "tiep" || words[i+1] == "di") {
			return true
		}
	}
	for _, word := range words {
		if actionRequestWords[word] {
			return true
		}
	}
	return false
}

type looseRefMatch struct {
	id         int64
	start, end int
}

func looseRefMatches(text string) []looseRefMatch {
	runes := []rune(text)
	var out []looseRefMatch
	isWord := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	for i := 0; i+2 < len(runes); i++ {
		if i > 0 && isWord(runes[i-1]) {
			continue
		}
		if unicode.ToLower(runes[i]) != 'w' || unicode.ToLower(runes[i+1]) != 'f' {
			continue
		}
		j := i + 2
		if j < len(runes) && (runes[j] == '-' || runes[j] == ' ') {
			j++
		}
		start := j
		for j < len(runes) && runes[j] >= '0' && runes[j] <= '9' {
			j++
		}
		if j == start || j-start > 12 || (j < len(runes) && isWord(runes[j])) {
			continue
		}
		var id int64
		for _, d := range runes[start:j] {
			id = id*10 + int64(d-'0')
		}
		if id > 0 {
			out = append(out, looseRefMatch{id: id, start: i, end: j})
		}
		i = j - 1
	}
	return out
}

// findLooseRefs finds WF-12, wf-12, "wf 12" and wf12: word-bounded, case
// insensitive, at most ten distinct positive IDs of at most 12 digits.
func findLooseRefs(text string) []int64 {
	var out []int64
	seen := make(map[int64]bool)
	for _, match := range looseRefMatches(text) {
		if !seen[match.id] {
			seen[match.id] = true
			out = append(out, match.id)
			if len(out) == 10 {
				break
			}
		}
	}
	return out
}

// explicitProgressQuestion answers a short progress question that names
// workflows with the /progress view: no model call, no store. ok is false
// when the text is not such a question or names no workflow.
func (w *InboxWorker) explicitProgressQuestion(ctx context.Context, u InboundUpdate, to ChatRef, text string) (outcome, bool) {
	if text == "" || strings.HasPrefix(text, "/") || !isProgressQuestion(text) {
		return outcome{}, false
	}
	refs := findLooseRefs(text)
	if len(refs) == 0 {
		return outcome{}, false
	}
	var out outcome
	if len(refs) == 1 {
		out = w.replyProgressView(ctx, u.WorkspaceID, to, refs[0])
	} else {
		items := make([]workflow.ExecutionDetail, 0, len(refs))
		if r := w.workflowReader(); r != nil {
			for _, id := range refs {
				if d, err := r.GetExecutionDetail(ctx, u.WorkspaceID, id); err == nil {
					items = append(items, d)
				}
			}
		}
		reply := msgNotFound
		if len(items) > 0 {
			if listed, err := w.progressListText(ctx, u.WorkspaceID, items); err == nil {
				reply = listed
			}
		}
		out = w.reply(ctx, to, reply, "")
	}
	slog.Info("assistant turn",
		"route", routeProgress,
		"model", "",
		"input_tokens", 0,
		"output_tokens", 0,
		"images", 0,
	)
	if out.code == "" {
		out.code = "assistant_answer"
	}
	return out, true
}
