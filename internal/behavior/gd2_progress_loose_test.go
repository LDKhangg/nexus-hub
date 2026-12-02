package behavior

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// gd2LinkedContext is the owner-turn context for a reply to a linked
// ClickUp comment (REQ-8): the read line, then the reply context.
func gd2LinkedContext(task, comment string) string {
	return "[Context] ClickUp comment " + comment + " on task " + task + "; use clickup_read_task.\n" + replyCommentContext(task)
}

// Regressions for 295f4bc and review R1: the deterministic progress-question
// test accepts only the positional question shape and never swallows an action request.
func TestGD2IsProgressQuestion(t *testing.T) {
	pad := func(n int) string { return "xong chua" + strings.Repeat(".", n-9) }
	for _, tc := range []struct {
		in   string
		want bool
	}{
		{"WF-12 tới đâu rồi", true},
		{"wf 12 chay toi dau r", true},
		{"WF-101 và WF-102 xong chưa", true},
		{"WF-102 chạy tới đâu rồi?", true},
		{"task đó xong chưa", true},
		{"worker làm tới đâu rồi e", true},
		{"check giup a wf 12 toi dau r", true},
		{"có việc nào đang chạy không", true},
		{"wf 12 toi dau roi", true},
		{"WF-12 XONG CHƯA?", true},
		{"sao rồi", true},
		{"how far is WF-3", true},
		{"how far is it", true},
		{"đến đâu rồi", true},
		{"", false},
		{"   ", false},
		{"hôm nay trời đẹp", false},
		{"thêm test rồi xong chưa", false},
		{"huỷ WF-1 xong chưa", false},
		{"sửa xong chưa", false},
		{"fix xong chua", false},
		{"retry WF-1 sao rồi", false},
		{"merge xong chưa", false},
		{"WF-12 xong chưa, chạy WF-13 nha", false},
		{"chạy WF-13, WF-12 tới đâu rồi", false},
		{"WF-12 xong chưa, làm xong WF-13 giúp anh", false},
		{"WF-12 xong chưa thì làm luôn", false},
		{"WF-12 xong chưa, làm WF-13 giúp anh", false},
		{"WF-12 xong chưa, làm cho anh luôn", false},
		{"WF-12 xong chưa, merge đi", false},
		{"WF-12 sửa tới đâu rồi thì báo", false},
		{"WF-102 sao lại dùng thư viện này?", false},
		{"WF-12 xong chưa WF-13 tới đâu rồi", false},
		{pad(80), true},
		{pad(81), false},
		{strings.Repeat("tới đâu rồi ", 10), false},
	} {
		if got := isProgressQuestion(tc.in); got != tc.want {
			t.Errorf("isProgressQuestion(%q)=%v want %v", tc.in, got, tc.want)
		}
	}
}

// Regression for 295f4bc: loose workflow reference extraction.
func TestGD2FindLooseRefs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []int64
	}{
		{"WF-12 sao rồi", []int64{12}},
		{"wf-12", []int64{12}},
		{"wf 12 tới đâu", []int64{12}},
		{"wf12", []int64{12}},
		{"WF 12", []int64{12}},
		{"(WF-12)", []int64{12}},
		{"awf12", nil},
		{"wf12a", nil},
		{"wf-12a", nil},
		{"wf", nil},
		{"wf-", nil},
		{"wf-0", nil},
		{"WF-1 wf 1 wf1", []int64{1}},
		{"WF-2 và wf 1", []int64{2, 1}},
		{"wf-123456789012", []int64{123456789012}},
		{"wf-1234567890123", nil},
		{"wf_12", nil},
	} {
		if got := findLooseRefs(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("findLooseRefs(%q)=%v want %v", tc.in, got, tc.want)
		}
	}
	text := ""
	for i := 1; i <= 15; i++ {
		text += "wf " + strings.Repeat("9", i) + " "
	}
	if got := findLooseRefs(text); len(got) != 10 {
		t.Errorf("distinct refs capped at 10, got %d", len(got))
	}
}

// Regression for 295f4bc: a photo in a task topic follows the text rules.
func TestGD2PhotoTopicWorkflowOrContext(t *testing.T) {
	run := func(t *testing.T, e *b1Env) assistantJob {
		t.Helper()
		key, _, err := e.inbox.StageAssistantPhoto(p4WS, b1Chat, b1Thread, "", "xem", PhotoRef{FileID: "f"}, e.w.now())
		if err != nil {
			t.Fatal(err)
		}
		u := InboundUpdate{WorkspaceID: p4WS, IntegrationID: b1Bot, UpdateID: 902, ChatID: b1Chat, ThreadID: b1Thread, MessageID: 702, Kind: UpdateText, Args: AssistantPhotoPrefix + key}
		out := e.w.assistantPhoto(context.Background(), u, e.to(b1Thread), "owner", "corr")
		job, ok := e.job()
		if out.code != "assistant_queued" || !ok {
			t.Fatalf("out=%+v", out)
		}
		if e.stored() != 0 {
			t.Fatal("a photo was stored as a workflow instruction")
		}
		return job
	}
	t.Run("one active execution is the workflow context", func(t *testing.T) {
		job := run(t, newB1Env(b1States(1)))
		if job.workflowID != 101 || job.topicContext != "" {
			t.Fatalf("workflow=%d topic=%q", job.workflowID, job.topicContext)
		}
	})
	t.Run("several active executions give the topic context", func(t *testing.T) {
		job := run(t, newB1Env(b1States(2)))
		if job.workflowID != 0 || job.topicContext != b1TaskLine {
			t.Fatalf("workflow=%d topic=%q", job.workflowID, job.topicContext)
		}
	})
	t.Run("no active execution gives the topic context", func(t *testing.T) {
		job := run(t, newB1Env(b1States(0, 44)))
		if job.workflowID != 0 || job.topicContext != b1TaskLine {
			t.Fatalf("workflow=%d topic=%q", job.workflowID, job.topicContext)
		}
	})
	t.Run("reply context suppresses topic context", func(t *testing.T) {
		e := newB1Env(b1States(1))
		e.w.d.CommentLinks = &gd2Links{byMsg: map[int64]CommentLink{9: {WorkspaceID: p4WS, IntegrationID: b1Bot, ChatID: b1Chat, MessageID: 9, TaskID: "86abc", CommentID: "90210"}}}
		key, _, _ := e.inbox.StageAssistantPhoto(p4WS, b1Chat, b1Thread, "", "", PhotoRef{FileID: "f"}, e.w.now())
		u := InboundUpdate{WorkspaceID: p4WS, IntegrationID: b1Bot, UpdateID: 903, ChatID: b1Chat, ThreadID: b1Thread, MessageID: 703, ReplyToMessageID: 9, Kind: UpdateText, Args: AssistantPhotoPrefix + key}
		e.w.assistantPhoto(context.Background(), u, e.to(b1Thread), "owner", "corr")
		job, ok := e.job()
		if !ok || job.replyContext != gd2LinkedContext("86abc", "90210") || job.topicContext != "" || job.workflowID != 0 {
			t.Fatalf("job=%+v", job)
		}
	})
}
