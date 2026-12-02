package clickuptools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/LDKhangg/nexus-hub/internal/adapters/sources/clickupchat"
	"github.com/LDKhangg/nexus-hub/internal/agent/tools"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

type gd2Comments struct {
	task, replies         []clickupchat.Comment
	taskCalls, replyCalls int
}

func (f *gd2Comments) TaskComments(context.Context, string, string, int64, string) ([]clickupchat.Comment, error) {
	f.taskCalls++
	return f.task, nil
}
func (f *gd2Comments) CommentReplies(context.Context, string, string) ([]clickupchat.Comment, error) {
	f.replyCalls++
	return f.replies, nil
}

// TC-25/TC-26/TC-28 (REQ-8): read_task stays read-only, validates IDs,
// bounds untrusted fields and replies, and labels all returned data untrusted.
func TestGD2AssistantReadTaskBoundaries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/task/86abc" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]any{"ID": "86abc", "Name": "Task\nName", "URL": "https://app.clickup.com/t/86abc", "Description": strings.Repeat("ệ", assistantDescriptionRunes+20), "Status": map[string]string{"Status": "open"}})
	}))
	defer srv.Close()
	comments := &gd2Comments{task: []clickupchat.Comment{{ID: "a1", Text: strings.Repeat("x", assistantCommentRunes+20), Username: "User\nName", DateMS: 1}}, replies: make([]clickupchat.Comment, assistantReplies+2)}
	for i := range comments.replies {
		comments.replies[i] = clickupchat.Comment{ID: "b", Text: "reply", DateMS: int64(100 - i)}
	}
	tl := NewAssistantReadTaskTool(srv.Client(), &res{val: "pk_test"}, comments).(*assistantReadTaskTool)
	tl.client.baseURL = srv.URL
	out, err := tl.Run(context.Background(), tools.Call{WorkspaceID: "ws", ClickUpTokenRef: "clickup", Input: json.RawMessage(`{"task_id":"86abc","comment_id":"a1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if tl.Spec().Tier != tenant.TierRead || !strings.HasPrefix(out.Text, "[Untrusted ClickUp data;") || !strings.Contains(out.Text, "Task Name") || strings.Count(out.Text, "\n- id=b ") != assistantReplies {
		t.Fatalf("output=%q", out.Text)
	}
	if comments.taskCalls != 1 || comments.replyCalls != 1 || len([]rune(out.Text)) > 200000 {
		t.Fatalf("calls=%d/%d runes=%d", comments.taskCalls, comments.replyCalls, len([]rune(out.Text)))
	}

	before := comments.taskCalls
	for _, input := range []string{`{"task_id":"../x"}`, `{"task_id":"86abc","comment_id":"../1"}`, `{"task_id":"86abc","write":true}`} {
		_, err := tl.Run(context.Background(), tools.Call{Input: json.RawMessage(input)})
		te, ok := err.(*tools.ToolError)
		if !ok || te.Code != "invalid_input" {
			t.Fatalf("input=%s err=%v", input, err)
		}
	}
	if comments.taskCalls != before {
		t.Fatal("invalid input reached ClickUp")
	}
}
