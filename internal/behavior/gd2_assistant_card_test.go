package behavior

import (
	"context"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

type gd2CardConversations struct {
	*phase6BConversations
	listErr error
}

func (f *gd2CardConversations) ListBoundWorkflows(ctx context.Context, ws string, conversationID int64) ([]int64, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.phase6BConversations.ListBoundWorkflows(ctx, ws, conversationID)
}

func TestGD2RecentCardNewestFiveTitlesAndState(t *testing.T) {
	r := &phase6BReader{details: map[int64]workflow.ExecutionDetail{}}
	c := &gd2CardConversations{phase6BConversations: &phase6BConversations{
		conversation: workflow.Conversation{ID: 77, WorkspaceID: p4WS},
		bound:        []int64{1, 2, 3, 4, 5, 6, 7},
		instructions: map[int64][]workflow.Instruction{
			7: {{WorkspaceID: p4WS, ExecutionID: 7, Version: 2, Text: "second"}, {WorkspaceID: p4WS, ExecutionID: 7, Version: 1, Text: "first\x00  title"}},
		},
	}}
	for id := int64(1); id <= 7; id++ {
		d := phase6BDetail(id, p4WS, workflow.StateRunning)
		d.References.Subject = SubjectTaskPrefix + "86task" + string(rune('0'+id))
		r.details[id] = d
	}
	w := NewInboxWorker(InboxDeps{Workflows: r, Conversations: c}, InboxSettings{})
	card, err := w.buildRecentCard(context.Background(), InboundUpdate{WorkspaceID: p4WS}, 77, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(card.Workflows) != 5 || card.Workflows[0].Ref != "WF-7" || card.Workflows[4].Ref != "WF-3" {
		t.Fatalf("workflows=%+v", card.Workflows)
	}
	if card.Workflows[0].Title != "86task7 · first title" || card.Workflows[0].State != string(workflow.StateRunning) || card.LastRef != "WF-7" {
		t.Fatalf("first=%+v last=%q", card.Workflows[0], card.LastRef)
	}
}

func TestGD2RecentCardLastReferenceMatrix(t *testing.T) {
	cases := []struct {
		name string
		msgs []domain.Message
		want string
	}{
		{"workflow", []domain.Message{{Role: domain.UserRole, Text: "xem wf 42 nhé"}}, "WF-42"},
		{"workflow compact", []domain.Message{{Role: domain.UserRole, Text: "(WF-9)"}}, "WF-9"},
		{"custom task", []domain.Message{{Role: domain.UserRole, Text: "FC-6583"}}, "FC-6583"},
		{"clickup id", []domain.Message{{Role: domain.UserRole, Text: "86abc1"}}, "86abc1"},
		{"task url", []domain.Message{{Role: domain.UserRole, Text: "https://app.clickup.com/t/900/86link"}}, "86link"},
		{"pull request", []domain.Message{{Role: domain.UserRole, Text: "acme/api#17"}}, "acme/api#17"},
		{"newest owner wins", []domain.Message{{Role: domain.UserRole, Text: "WF-1"}, {Role: domain.UserRole, Text: "FC-2"}}, "FC-2"},
		{"assistant ignored", []domain.Message{{Role: domain.UserRole, Text: "WF-1"}, {Role: domain.AIRole, Text: "WF-99"}}, "WF-1"},
		{"hub note ignored", []domain.Message{{Role: domain.UserRole, Text: "WF-1"}, {Role: domain.UserRole, Text: "[Hub note: WF-99]"}}, "WF-1"},
		{"bare number ignored", []domain.Message{{Role: domain.UserRole, Text: "ticket 123456"}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := newestRecentRef(tc.msgs)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("got %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

func TestGD2RecentCardSanitizesAndBoundsWholeLines(t *testing.T) {
	title := recentCardTitle("  a\x00\n" + strings.Repeat("ế", 80) + string([]byte{0xff}))
	if !utf8.ValidString(title) || strings.ContainsAny(title, "\x00\n") || utf8.RuneCountInString(title) != recentCardTitleRunes {
		t.Fatalf("title=%q runes=%d", title, utf8.RuneCountInString(title))
	}
	card := recentCard{LastRef: "WF-999", TopicTask: "86topic"}
	for i := 0; i < 200; i++ {
		card.Workflows = append(card.Workflows, cardWorkflow{Ref: "WF-123456789", Title: strings.Repeat("ữ", 60), State: string(workflow.StateRunning)})
	}
	text, line := card.Text(), card.Line()
	if len(text) > recentCardTextBytes || len(line) > recentCardLineBytes || !utf8.ValidString(text) || !utf8.ValidString(line) {
		t.Fatalf("text bytes=%d line bytes=%d", len(text), len(line))
	}
	for _, got := range strings.Split(text, "\n") {
		if got == "" {
			t.Fatal("card contains partial empty line")
		}
	}
	if !strings.Contains(line, "last: WF-999") || !strings.Contains(line, "topic task: 86topic") {
		t.Fatalf("line lost fixed fields: %q", line)
	}
}

func TestGD2RecentCardReadFailureContinuesWithoutContextOrLeak(t *testing.T) {
	logs := p6aCaptureLog(t)
	m := &p6aModel{json: []p6aJSONStep{{resp: p6aRouter(`{"route":"answer","reply":"ổn","tier":"none","intent":"answer"}`)}}}
	e := p6aEnv(m)
	c := &gd2CardConversations{phase6BConversations: &phase6BConversations{}, listErr: errors.New("zebra-card-secret")}
	r := &phase6BReader{details: map[int64]workflow.ExecutionDetail{}}
	e.w.d.Conversations, e.w.d.Workflows = c, r
	e.assistant.Conversations, e.assistant.Workflows = c, r
	if out := e.say(t, "chào"); out.code != "assistant_answer" {
		t.Fatalf("outcome=%+v", out)
	}
	if len(m.jsonReqs) != 1 || len(m.jsonReqs[0].Messages) != 1 || m.jsonReqs[0].Messages[0].Text != "chào" {
		t.Fatalf("router messages=%+v", m.jsonReqs)
	}
	got := logs.String()
	if !strings.Contains(got, "assistant card failed") || strings.Contains(got, "zebra-card-secret") {
		t.Fatalf("log=%q", got)
	}
}
