package behavior

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

const (
	recentCardTextBytes  = 6000
	recentCardLineBytes  = 400
	recentCardTitleRunes = 60
)

var (
	recentWorkflowRefRe = regexp.MustCompile(`(?i)^WF-?([0-9]+)$`)
	recentPRRefRe       = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]{0,38}/)?([A-Za-z0-9][A-Za-z0-9._-]{0,99})#([1-9][0-9]{0,9})$`)
	recentCustomTaskRe  = regexp.MustCompile(`^[A-Za-z]+-[0-9]+$`)
)

type cardWorkflow struct {
	Ref   string
	Title string
	State string
}

type recentCard struct {
	Workflows []cardWorkflow
	LastRef   string
	TopicTask string
}

func (w *InboxWorker) buildRecentCard(ctx context.Context, u InboundUpdate, conversationID int64, prior []domain.Message) (recentCard, error) {
	items, err := w.activeBoundWorkflowsChecked(ctx, u.WorkspaceID, conversationID)
	if err != nil {
		return recentCard{}, err
	}
	c := recentCard{Workflows: make([]cardWorkflow, 0, len(items))}
	for _, item := range items {
		title := ""
		instructions, readErr := w.d.Conversations.ListInstructions(ctx, u.WorkspaceID, item.ID)
		if readErr == nil {
			title = recentWorkflowTitle(item, instructions)
		}
		c.Workflows = append(c.Workflows, cardWorkflow{
			Ref:   workflow.FormatRef(item.ID),
			Title: title,
			State: string(item.State),
		})
	}
	if ref, ok := newestRecentRef(prior); ok {
		c.LastRef = ref
	} else if len(c.Workflows) > 0 {
		c.LastRef = c.Workflows[0].Ref
	}
	if ref, ok, err := w.topicTaskRefChecked(ctx, u); err != nil {
		return recentCard{}, err
	} else if ok {
		c.TopicTask = ref.ID
	}
	return c, nil
}

func (c recentCard) Text() string {
	if c.empty() {
		return ""
	}
	lines := []string{"[Recent state]"}
	if len(c.Workflows) > 0 {
		lines = append(lines, "Open workflows:")
		for _, item := range c.Workflows {
			lines = append(lines, "- "+item.text())
		}
	}
	if c.LastRef != "" {
		lines = append(lines, "Last reference: "+c.LastRef)
	}
	if c.TopicTask != "" {
		lines = append(lines, "Topic task: "+c.TopicTask)
	}
	return joinRecentCardLines(lines, recentCardTextBytes)
}

func (c recentCard) Line() string {
	line, _ := c.routerLine()
	return line
}

func (c recentCard) routerLine() (string, int) {
	if c.empty() {
		return "", 0
	}
	tail := make([]string, 0, 2)
	if c.LastRef != "" {
		tail = append(tail, "last: "+c.LastRef)
	}
	if c.TopicTask != "" {
		tail = append(tail, "topic task: "+c.TopicTask)
	}
	if len(c.Workflows) == 0 {
		return truncateAssistantBytes(strings.Join(tail, "; "), recentCardLineBytes), 0
	}
	if line := c.lineWithTitleLimit(tail, -1); len(line) <= recentCardLineBytes {
		return line, len(c.Workflows)
	}
	maxTitleRunes := 0
	for _, item := range c.Workflows {
		maxTitleRunes = max(maxTitleRunes, utf8.RuneCountInString(item.Title))
	}
	for limit := maxTitleRunes - 1; limit > 0; limit-- {
		if line := c.lineWithTitleLimit(tail, limit); len(line) <= recentCardLineBytes {
			return line, len(c.Workflows)
		}
	}
	if line := c.lineWithTitleLimit(tail, 0); len(line) <= recentCardLineBytes {
		return line, len(c.Workflows)
	}

	// buildRecentCard supplies at most five workflows, whose title-free form
	// fits. Keep this defensive path bounded for manually constructed cards.
	open := make([]string, 0, len(c.Workflows))
	for _, item := range c.Workflows {
		candidate := append(append([]string(nil), open...), item.textWithTitleLimit(0))
		line := recentCardLine(candidate, tail)
		if len(line) > recentCardLineBytes {
			break
		}
		open = candidate
	}
	return truncateAssistantBytes(recentCardLine(open, tail), recentCardLineBytes), len(open)
}

func (c recentCard) lineWithTitleLimit(tail []string, limit int) string {
	open := make([]string, 0, len(c.Workflows))
	for _, item := range c.Workflows {
		open = append(open, item.textWithTitleLimit(limit))
	}
	return recentCardLine(open, tail)
}

func recentCardLine(open, tail []string) string {
	parts := append([]string(nil), tail...)
	if len(open) > 0 {
		parts = append([]string{"open: " + strings.Join(open, ", ")}, tail...)
	}
	return strings.Join(parts, "; ")
}

func (c recentCard) empty() bool {
	return len(c.Workflows) == 0 && c.LastRef == "" && c.TopicTask == ""
}

func (w cardWorkflow) text() string {
	return w.textWithTitleLimit(-1)
}

func (w cardWorkflow) textWithTitleLimit(limit int) string {
	s := w.Ref
	title := w.Title
	if limit >= 0 {
		title = capRunes(title, limit)
	}
	if title != "" {
		s += " " + title
	}
	if w.State != "" {
		s += " (" + w.State + ")"
	}
	return s
}

func recentCardTitle(s string) string {
	s = redactText(s)
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return capRunes(strings.Join(strings.Fields(s), " "), recentCardTitleRunes)
}

func recentWorkflowTitle(item workflow.ExecutionDetail, instructions []workflow.Instruction) string {
	parts := make([]string, 0, 2)
	if subject := recentCardSubject(item.References.Subject); subject != "" {
		parts = append(parts, subject)
	}
	if len(instructions) > 0 {
		first := instructions[0]
		for _, instruction := range instructions[1:] {
			if instruction.Version < first.Version {
				first = instruction
			}
		}
		parts = append(parts, first.Text)
	}
	if len(parts) == 0 {
		parts = append(parts, item.BehaviorName)
	}
	return recentCardTitle(strings.Join(parts, " · "))
}

func recentCardSubject(subject string) string {
	subject = strings.TrimSpace(subject)
	if id, ok := strings.CutPrefix(subject, SubjectTaskPrefix); ok && taskIDRe.MatchString(id) {
		return id
	}
	if ref, ok := recentPRRef(strings.TrimPrefix(subject, "github:pr:")); ok {
		return ref
	}
	return ""
}

func joinRecentCardLines(lines []string, limit int) string {
	var b strings.Builder
	for _, line := range lines {
		extra := len(line)
		if b.Len() > 0 {
			extra++
		}
		if b.Len()+extra > limit {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(line)
	}
	return b.String()
}

func newestRecentRef(prior []domain.Message) (string, bool) {
	for i := len(prior) - 1; i >= 0; i-- {
		if prior[i].Role != domain.UserRole || strings.HasPrefix(prior[i].Text, "[Hub note:") {
			continue
		}
		fields := strings.Fields(prior[i].Text)
		for j := len(fields) - 1; j >= 0; j-- {
			if j > 0 && strings.EqualFold(trimRecentToken(fields[j-1]), "wf") {
				if id, err := strconv.ParseInt(trimRecentToken(fields[j]), 10, 64); err == nil && id > 0 {
					return workflow.FormatRef(id), true
				}
			}
			if ref, ok := recentRefToken(fields[j]); ok {
				return ref, true
			}
		}
	}
	return "", false
}

func recentRefToken(token string) (string, bool) {
	token = trimRecentToken(token)
	if m := recentWorkflowRefRe.FindStringSubmatch(token); m != nil {
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil && id > 0 {
			return workflow.FormatRef(id), true
		}
	}
	if ref, ok := recentPRRef(token); ok {
		return ref, true
	}
	if ref, ok := ParseTaskRefTeam(token); ok && strings.Contains(token, "://") {
		return ref.ID, true
	}
	if !recentCustomTaskRe.MatchString(token) && !recentClickUpID(token) {
		return "", false
	}
	if ref, ok := ParseTaskRefTeam(token); ok {
		return ref.ID, true
	}
	return "", false
}

func trimRecentToken(token string) string {
	return strings.Trim(token, "\"'`()[]{}<>,.!?:;")
}

func recentPRRef(token string) (string, bool) {
	if refs := ExtractPRRefs(token); len(refs) > 0 {
		return refs[len(refs)-1].String(), true
	}
	if m := recentPRRefRe.FindStringSubmatch(token); m != nil {
		return m[1] + m[2] + "#" + m[3], true
	}
	return "", false
}

func recentClickUpID(token string) bool {
	if len(token) < 6 || !taskIDRe.MatchString(token) {
		return false
	}
	var hasLetter, hasDigit bool
	for _, r := range token {
		hasLetter = hasLetter || unicode.IsLetter(r)
		hasDigit = hasDigit || unicode.IsDigit(r)
	}
	return hasLetter && hasDigit
}
