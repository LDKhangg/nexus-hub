package behavior

import (
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
)

// TC-30..TC-33 (REQ-9): progress checklists use stable state marks, local
// time, bounded Unicode output, wait details, and deterministic selection text.
func TestGD2ProgressRenderingBoundaries(t *testing.T) {
	loc := time.FixedZone("ICT", 7*60*60)
	v := progressView{
		Ref: "WF-42", Title: "Sửa đăng nhập", State: "running",
		Updated: time.Date(2026, 12, 1, 3, 4, 0, 0, time.UTC),
		Steps: []progressStep{
			{Mark: progressTaskMark(orchestrator.TaskSucceeded), Label: "Đọc mã"},
			{Mark: progressTaskMark(orchestrator.TaskRunning), Label: "Sửa", Detail: "2 tệp · test 3 đạt"},
			{Mark: progressTaskMark(orchestrator.TaskFailed), Label: "Kiểm tra"},
			{Mark: progressTaskMark(orchestrator.TaskPending), Label: "Gửi"},
		},
		Waits: []string{"owner (approval)"},
	}
	got := v.Checklist(loc)
	for _, want := range []string{"WF-42 · Sửa đăng nhập", "✓ Đọc mã", "▶ Sửa · 2 tệp · test 3 đạt", "✗ Kiểm tra", "· Gửi", "⏸ Đang chờ: owner (approval)", "(cập nhật 10:04)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	if v.currentStep() != "Sửa" {
		t.Fatalf("current=%q", v.currentStep())
	}

	v.Title = strings.Repeat("ệ", maxTelegramRunes+100)
	got = v.Checklist(loc)
	if len([]rune(got)) > maxTelegramRunes || !strings.HasSuffix(got, "(cập nhật 10:04)") {
		t.Fatalf("runes=%d suffix=%q", len([]rune(got)), got[len(got)-20:])
	}

	card := recentCard{Workflows: []cardWorkflow{{Ref: "WF-1", Title: "Một"}, {Ref: "WF-2", Title: "Hai"}}}
	if text := progressClarification(card); text != "Anh muốn xem tiến độ workflow nào: WF-1 · Một, WF-2 · Hai?" {
		t.Fatalf("clarification=%q", text)
	}
	for state, want := range map[string]string{
		orchestrator.TaskSucceeded: "✓", orchestrator.TaskSkipped: "✓", orchestrator.TaskRunning: "▶",
		orchestrator.TaskFailed: "✗", orchestrator.TaskBlocked: "✗", orchestrator.TaskPending: "·", orchestrator.TaskReady: "·",
	} {
		if mark := progressTaskMark(state); mark != want {
			t.Fatalf("mark(%s)=%q want %q", state, mark, want)
		}
	}
}

// TC-34..TC-37 (REQ-10): progress is a tier-none router decision, requires
// an empty model reply, and multi-reference input cannot select a workflow.
func TestGD2ProgressRouterDecisionAndTargetSafety(t *testing.T) {
	d, err := parseRouterDecisionWithCandidates([]byte(`{"route":"answer","reply":"","tier":"none","intent":"progress"}`), 1)
	if err != nil || d.route != routeAnswer || d.intent != routeProgress || d.reply != "" {
		t.Fatalf("decision=%+v err=%v", d, err)
	}
	// D6: a progress decision with a non-empty reply is accepted, the reply is
	// never kept (so never shown).
	d, err = parseRouterDecisionWithCandidates([]byte(`{"route":"answer","reply":"fabricated","tier":"none","intent":"progress"}`), 1)
	if err != nil || d.intent != routeProgress || d.reply != "" {
		t.Fatalf("progress with reply: decision=%+v err=%v", d, err)
	}
	for raw, code := range map[string]string{
		`{"route":"escalate","reply":"","tier":"work","intent":"progress"}`: routerErrBadIntent,
		`{"route":"answer","reply":"","tier":"work","intent":"progress"}`:   routerErrBadTier,
		`{"route":"answer","reply":"","tier":"deep","intent":"progress"}`:   routerErrBadTier,
	} {
		if _, err := parseRouterDecisionWithCandidates([]byte(raw), 1); routerErrorCode(err) != code {
			t.Fatalf("raw=%s err=%v", raw, err)
		}
	}
	w := &InboxWorker{}
	text, clarify, ok := w.assistantProgressText(t.Context(), assistantJob{text: "WF-1 và WF-2"}, recentCard{}, 0)
	if text != "" || clarify || ok {
		t.Fatalf("multi-ref text=%q clarify=%v ok=%v", text, clarify, ok)
	}
	text, clarify, ok = w.assistantProgressText(t.Context(), assistantJob{}, recentCard{Workflows: []cardWorkflow{{Ref: "WF-1"}, {Ref: "WF-2"}}}, 0)
	if !ok || !clarify || !strings.Contains(text, "WF-1") || !strings.Contains(text, "WF-2") {
		t.Fatalf("text=%q clarify=%v ok=%v", text, clarify, ok)
	}
}
