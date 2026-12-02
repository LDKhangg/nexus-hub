package behavior

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

type gd2TZProfiles struct{ tz string }

func (p gd2TZProfiles) GetProfile(context.Context, string) (Profile, error) {
	return Profile{Timezone: p.tz}, nil
}
func (gd2TZProfiles) SaveProfile(_ context.Context, _ string, p Profile) (Profile, error) {
	return p, nil
}

var gd2ProgressLine = regexp.MustCompile(`^(WF-\d+) · review · RUNNING · cập nhật \d\d:\d\d$`)

func gd2LinesOf(text string) []string { return strings.Split(strings.TrimSpace(text), "\n") }

// TC-30 (REQ-9): list, checklist, usage, not-found and empty texts with no
// assistant job or model call.
func TestGD2ProgressCommandTexts(t *testing.T) {
	t.Run("list of active workflows bound to the chat, newest first", func(t *testing.T) {
		e := newB1Env(b1States(2, 44))
		e.c.bound = []int64{44, 101, 102}
		out := e.cmd(0, 0, "/progress", "")
		lines := gd2LinesOf(e.m.last(t).Text)
		if out.code != "" || len(lines) != 2 || !gd2ProgressLine.MatchString(lines[0]) || !gd2ProgressLine.MatchString(lines[1]) {
			t.Fatalf("out=%+v lines=%q", out, lines)
		}
		if !strings.HasPrefix(lines[0], "WF-102 ") || !strings.HasPrefix(lines[1], "WF-101 ") || strings.Contains(strings.Join(lines, "\n"), "WF-44") {
			t.Fatalf("lines=%q", lines)
		}
		if _, queued := e.job(); queued || e.stored() != 0 {
			t.Fatal("/progress queued model work or stored an instruction")
		}
	})
	t.Run("checklist for an explicit id", func(t *testing.T) {
		e := newB1Env(b1States(1))
		e.r.details[101] = func() workflow.ExecutionDetail {
			d := e.r.details[101]
			d.UpdatedAt = time.Date(2026, 12, 1, 7, 30, 0, 0, time.UTC)
			return d
		}()
		e.cmd(0, 0, "/progress", "WF-101")
		if got := e.m.last(t).Text; got != "WF-101 · review\n▶ RUNNING\n(cập nhật 07:30)" {
			t.Fatalf("checklist=%q", got)
		}
	})
	t.Run("invalid syntax", func(t *testing.T) {
		e := newB1Env(b1States(1))
		for _, args := range []string{"xyz", "101", "WF-", "WF-0", "WF-1 WF-2", "WF-101; huỷ"} {
			out := e.cmd(0, 0, "/progress", args)
			if out.code != "usage" || e.m.last(t).Text != "Cú pháp: /progress [WF-id]" {
				t.Fatalf("args=%q out=%+v text=%q", args, out, e.m.last(t).Text)
			}
		}
	})
	t.Run("unknown and foreign ids look the same", func(t *testing.T) {
		e := newB1Env(b1States(1))
		for _, args := range []string{"WF-999", "WF-45"} {
			out := e.cmd(0, 0, "/progress", args)
			if out.code != "not_found" || e.m.last(t).Text != msgNotFound {
				t.Fatalf("args=%q out=%+v text=%q", args, out, e.m.last(t).Text)
			}
		}
	})
	t.Run("no active work", func(t *testing.T) {
		e := newB1Env(b1States(0, 44))
		e.c.bound = []int64{44}
		e.cmd(0, 0, "/progress", "")
		if got := e.m.last(t).Text; got != "Không có việc nào đang chạy." {
			t.Fatalf("empty=%q", got)
		}
	})
}

// TC-31 (REQ-9): inside a task topic /progress filters by that task. One
// workflow opens its checklist; none or several give the list.
func TestGD2ProgressInTaskTopic(t *testing.T) {
	t.Run("one active workflow opens the checklist", func(t *testing.T) {
		e := newB1Env(b1States(1))
		e.cmd(b1Thread, 0, "/progress", "")
		if got := e.m.last(t).Text; !strings.HasPrefix(got, "WF-101 · review\n▶ RUNNING\n(cập nhật ") {
			t.Fatalf("text=%q", got)
		}
	})
	t.Run("several active workflows list only the task's candidates", func(t *testing.T) {
		e := newB1Env(b1States(2))
		e.c.bound = []int64{300}
		e.cmd(b1Thread, 0, "/progress", "")
		lines := gd2LinesOf(e.m.last(t).Text)
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "WF-102 ") || !strings.HasPrefix(lines[1], "WF-101 ") {
			t.Fatalf("lines=%q", lines)
		}
	})
	t.Run("none active says so", func(t *testing.T) {
		e := newB1Env(b1States(0, 44))
		e.c.bound = []int64{300}
		e.cmd(b1Thread, 0, "/progress", "")
		if got := e.m.last(t).Text; got != "Không có việc nào đang chạy." {
			t.Fatalf("text=%q", got)
		}
	})
	t.Run("explicit id wins over the topic", func(t *testing.T) {
		e := newB1Env(b1States(2))
		e.cmd(b1Thread, 0, "/progress", "WF-101")
		if got := e.m.last(t).Text; !strings.HasPrefix(got, "WF-101 · review\n") {
			t.Fatalf("text=%q", got)
		}
	})
}

// TC-32 (REQ-9): orchestrated and ordinary workflows render every state mark,
// worker counts, the wait reason and the owner-timezone timestamp.
func TestGD2ProgressChecklistStatesWaitsAndTimezone(t *testing.T) {
	s := newB2Status(orchestrator.WorkflowSourceOrchestratedTask, workflow.StateRunning)
	updated := time.Date(2026, 12, 1, 7, 30, 0, 0, time.UTC)
	d := s.reader.details[42]
	d.UpdatedAt = updated
	d.Waits = []workflow.WaitView{
		{StepKey: "need_pc", Kind: "worker_online", CreatedAt: updated.Add(-time.Minute)},
		{StepKey: "closed", Kind: "approval", CreatedAt: updated, ClosedAt: &updated},
	}
	s.reader.details[42] = d
	s.plans.plans = []orchestrator.PlanRecord{{ID: 1, Version: 1}, {ID: 2, Version: 2}}
	long := strings.Repeat("ệ", 300)
	s.plans.tasks = []orchestrator.PlanTaskRecord{
		b2Task(1, "old", "Kế hoạch cũ", "investigate", orchestrator.TaskSucceeded),
		b2Task(2, "a", "Lên kế hoạch", "investigate", orchestrator.TaskSucceeded),
		{PlanID: 2, Key: "b", Title: "Worker đang sửa", State: orchestrator.TaskRunning, ResultStepID: "run_01"},
		b2Task(2, "c", "Đánh giá", "", orchestrator.TaskPending),
		b2Task(2, "d", "Kiểm tra", "", orchestrator.TaskFailed),
		b2Task(2, "e", long, "", orchestrator.TaskPending),
	}
	s.w.d.WorkerJobs = &b3Jobs{found: true, job: WorkerJob{Progress: &WorkerProgress{Counts: WorkerProgressCounts{FilesChanged: 3, TestsPassed: 12, Turns: 7}, At: updated.Add(time.Minute)}, UpdatedAt: updated}}
	s.w.d.Profiles = gd2TZProfiles{tz: "Asia/Ho_Chi_Minh"}
	view, err := s.w.loadProgressView(context.Background(), p4WS, 42)
	if err != nil {
		t.Fatal(err)
	}
	text := view.Checklist(s.w.progressLocation(context.Background(), p4WS))
	lines := gd2LinesOf(text)
	wantStart := []string{"WF-42 · review", "✓ Lên kế hoạch", "▶ Worker đang sửa · 3 tệp · test 12 đạt · 7 lượt", "· Đánh giá", "✗ Kiểm tra"}
	for i, want := range wantStart {
		if lines[i] != want {
			t.Fatalf("line %d=%q want %q\n%s", i, lines[i], want, text)
		}
	}
	if strings.Contains(text, "Kế hoạch cũ") || strings.Contains(text, "closed (approval)") {
		t.Fatalf("stale plan or closed wait shown: %s", text)
	}
	if lines[len(lines)-2] != "⏸ Đang chờ: need_pc (worker_online)" || lines[len(lines)-1] != "(cập nhật 14:31)" {
		t.Fatalf("tail=%q", lines[len(lines)-2:])
	}
	if n := len([]rune(text)); n > maxTelegramRunes {
		t.Fatalf("runes=%d", n)
	}

	t.Run("ordinary workflow shows state, current step and waits", func(t *testing.T) {
		s := newB2Status("", workflow.StateWaitingForApproval)
		d := s.reader.details[42]
		d.UpdatedAt = updated
		d.LiveJob = &workflow.JobView{StepKey: "review_step"}
		d.Waits = []workflow.WaitView{{StepKey: "approve", Kind: "approval", CreatedAt: updated}}
		s.reader.details[42] = d
		s.w.d.Profiles = gd2TZProfiles{tz: "Asia/Ho_Chi_Minh"}
		view, err := s.w.loadProgressView(context.Background(), p4WS, 42)
		if err != nil {
			t.Fatal(err)
		}
		got := view.Checklist(s.w.progressLocation(context.Background(), p4WS))
		want := "WF-42 · review\n▶ " + string(d.State) + " · review_step\n⏸ Đang chờ: approve (approval)\n(cập nhật 14:30)"
		if got != want {
			t.Fatalf("got=%q want=%q", got, want)
		}
	})
	t.Run("bad timezone falls back to UTC", func(t *testing.T) {
		s := newB2Status("", workflow.StateRunning)
		d := s.reader.details[42]
		d.UpdatedAt = updated
		s.reader.details[42] = d
		s.w.d.Profiles = gd2TZProfiles{tz: "Not/AZone"}
		view, _ := s.w.loadProgressView(context.Background(), p4WS, 42)
		if got := view.Checklist(s.w.progressLocation(context.Background(), p4WS)); !strings.HasSuffix(got, "(cập nhật 07:30)") {
			t.Fatalf("got=%q", got)
		}
	})
}

// TC-33 (REQ-9): /status output is byte-identical to the pre-/progress output
// and /help lists /progress.
func TestGD2StatusUnchangedAndHelpListsProgress(t *testing.T) {
	e := newB1Env(b1States(1))
	e.cmd(0, 0, "/status", "WF-101")
	if got := e.m.last(t).Text; got != "WF-101 · review · RUNNING" {
		t.Fatalf("/status=%q", got)
	}
	d := e.r.details[101]
	d.LiveJob = &workflow.JobView{StepKey: "step_a"}
	d.Waits = []workflow.WaitView{{StepKey: "w1", Kind: "approval"}}
	e.r.details[101] = d
	e.cmd(0, 0, "/status", "WF-101")
	if got := e.m.last(t).Text; got != "WF-101 · review · RUNNING\nBước hiện tại: step_a\nĐang chờ: 1\nw1 (approval)" {
		t.Fatalf("/status=%q", got)
	}
	e.cmd(0, 0, "/status", "WF-999")
	const baselineNotFound = "Không tìm thấy workflow đang hoạt động phù hợp. Hãy ghi rõ mã WF-id, ví dụ: WF-123 <nội dung>."
	if got := e.m.last(t).Text; got != baselineNotFound {
		t.Fatalf("/status unknown=%q", got)
	}

	help := e.w.helpText(context.Background(), p4WS)
	if !strings.Contains(help, "/progress [WF-id]: tiến độ") || !strings.Contains(help, "/status [WF-id]: trạng thái workflow") {
		t.Fatalf("help=%q", help)
	}
}
