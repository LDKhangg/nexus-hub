package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// --- RenderSessionCI (HB26-HB29) ---

func hbChecks(n int) []SessionCICheck {
	var out []SessionCICheck
	for i := 0; i < n; i++ {
		out = append(out, SessionCICheck{Name: fmt.Sprintf("check-%02d", i), Status: "completed", Conclusion: "success"})
	}
	return out
}

// HB26: huge input stays within 4,000 bytes and valid UTF-8 even when the
// cut falls inside a multi-byte rune.
func TestHBRenderSessionCIHugeInputIsRuneSafe(t *testing.T) {
	for _, r := range []string{"ế", "é", "💬", "a"} {
		var failed []string
		for i := 0; i < 20; i++ {
			failed = append(failed, strings.Repeat(r, 300))
		}
		var lines []string
		for i := 0; i < 40; i++ {
			lines = append(lines, strings.Repeat(r, 300))
		}
		got := RenderSessionCI(SessionCISummary{
			HeadSHA: "abc1234567", Conclusion: "failure", RunURL: "https://github.com/o/r/actions/runs/1",
			Checks: hbChecks(200), FailedTests: failed, FirstFailure: lines, LogsUnavailable: true,
		})
		if len(got) > 4000 || !utf8.ValidString(got) || got == "" {
			t.Fatalf("rune %q: len=%d valid=%v", r, len(got), utf8.ValidString(got))
		}
	}
	// One enormous name that cannot be shortened by dropping failure lines.
	got := RenderSessionCI(SessionCISummary{HeadSHA: "abc", FailedTests: []string{strings.Repeat("ế", 5000)}})
	if len(got) > 4000 || !utf8.ValidString(got) {
		t.Fatalf("len=%d valid=%v", len(got), utf8.ValidString(got))
	}
}

// HB27: the failure lines are dropped first; checks past 30 are summarised.
func TestHBRenderSessionCIDropsFailureLinesFirst(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("L%02d %s", i, strings.Repeat("x", 300)))
	}
	got := RenderSessionCI(SessionCISummary{
		HeadSHA: "abc1234567", Conclusion: "failure", Checks: hbChecks(30),
		FailedTests: []string{"TestAlpha", "TestBeta"}, FirstFailure: lines,
	})
	if len(got) > 4000 {
		t.Fatalf("len=%d", len(got))
	}
	for i := 0; i < 30; i++ {
		if !strings.Contains(got, fmt.Sprintf("check-%02d", i)) {
			t.Fatalf("check %d dropped before failure lines", i)
		}
	}
	if !strings.Contains(got, "TestAlpha, TestBeta") || !strings.Contains(got, "L39 ") || strings.Contains(got, "L00 ") {
		t.Fatalf("failure lines must shrink from the front while names stay: %.300q", got)
	}
	many := RenderSessionCI(SessionCISummary{HeadSHA: "abc", Checks: hbChecks(35)})
	if !strings.Contains(many, "… và 5 check nữa") || strings.Contains(many, "check-30") {
		t.Fatalf("many=%q", many)
	}
}

// HB28: exact owner-facing texts of plan L7.
func TestHBRenderSessionCIExactTexts(t *testing.T) {
	if MsgSessionCINoBranch != "Chưa có CI: branch chưa được đẩy." {
		t.Fatalf("no-branch text %q", MsgSessionCINoBranch)
	}
	got := RenderSessionCI(SessionCISummary{HeadSHA: "abc1234567", Conclusion: "failure", Checks: hbChecks(1), LogsUnavailable: true})
	if !strings.HasSuffix(got, "\nKhông đọc được log test (thiếu quyền actions:read hoặc artifact).") {
		t.Fatalf("logs-unavailable text missing: %q", got)
	}
	ok := RenderSessionCI(SessionCISummary{HeadSHA: "abc1234567", Conclusion: "success"})
	if strings.Contains(ok, "Không đọc được log test") {
		t.Fatalf("logs note on a healthy summary: %q", ok)
	}
}

// HB29
func TestHBRenderSessionCIEmptyConclusion(t *testing.T) {
	got := RenderSessionCI(SessionCISummary{HeadSHA: "abc1234567"})
	if !strings.Contains(got, "chưa có workflow run") || !strings.HasPrefix(got, "CI abc1234:") {
		t.Fatalf("got %q", got)
	}
}

// --- notifier: say, ci, no-shell note (HB37-HB41) ---

type hbRoutes struct {
	LocalTaskRoutes
	routes map[int64]LocalTaskRoute
}

func (r *hbRoutes) GetRoute(_ context.Context, _ string, id int64) (LocalTaskRoute, error) {
	route, ok := r.routes[id]
	if !ok {
		return LocalTaskRoute{}, ErrNotFound
	}
	return route, nil
}

type hbTopics struct {
	mu      sync.Mutex
	intents []TopicIntent
	thread  int64
}

func (f *hbTopics) Destination(_ context.Context, base ChatRef, in TopicIntent) ChatRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.intents = append(f.intents, in)
	base.ThreadID = f.thread
	return base
}
func (f *hbTopics) Recover(context.Context, ChatRef, error) (ChatRef, bool) { return ChatRef{}, false }
func (f *hbTopics) NoteSent(ChatRef)                                        {}

type hbCIReader struct {
	text             string
	err              error
	ws, repo, branch string
	calls            int
}

func (r *hbCIReader) SessionCI(_ context.Context, ws, repo, branch string) (string, error) {
	r.calls++
	r.ws, r.repo, r.branch = ws, repo, branch
	return r.text, r.err
}

func hbSessionJob(id string, exec int64) WorkerJob {
	payload, _ := json.Marshal(map[string]any{"repo": "o/r", "session": map[string]string{"key": "k", "branch": "nexus/s1"}})
	return WorkerJob{ID: id, WorkspaceID: "ws", ExecutionID: exec, Payload: payload}
}

func hbNotifier(sessionID string) (*WorkerNotifier, *gd2SessionMessenger, *hbTopics, *hbCIReader) {
	messages := &gd2SessionMessenger{}
	topics := &hbTopics{thread: 77}
	reader := &hbCIReader{text: "CI text"}
	routes := &hbRoutes{routes: map[int64]LocalTaskRoute{
		41: {WorkspaceID: "ws", ExecutionID: 41, IntegrationID: "tg", ChatID: 9, ThreadID: 77, Repo: "o/r", SessionID: sessionID},
		42: {WorkspaceID: "ws", ExecutionID: 42, IntegrationID: "tg", ChatID: 9, Repo: "o/r"}, // not a session
	}}
	n := NewWorkerNotifier(WorkerNotifierDeps{Routes: routes, Messenger: messages, Topics: topics, SessionCI: reader})
	return n, messages, topics, reader
}

// HB37
func TestHBSessionSayPostsInTopic(t *testing.T) {
	n, messages, topics, _ := hbNotifier("s1")
	if err := n.SessionSay(context.Background(), hbSessionJob("job-1", 41), "đang chờ CI"); err != nil {
		t.Fatal(err)
	}
	to, text := messages.last(t)
	if text != "💬 đang chờ CI" || to.ThreadID != 77 || to.ChatID != 9 || to.WorkspaceID != "ws" {
		t.Fatalf("to=%+v text=%q", to, text)
	}
	if len(topics.intents) != 1 || topics.intents[0].ExecutionID != 41 {
		t.Fatalf("topic intent %+v", topics.intents)
	}
}

// HB38: the sixth note of one job is refused and not posted; another job
// has its own five.
func TestHBSessionSaySixthRefused(t *testing.T) {
	n, messages, _, _ := hbNotifier("s1")
	ctx := context.Background()
	for i := 1; i <= 5; i++ {
		if err := n.SessionSay(ctx, hbSessionJob("job-1", 41), fmt.Sprintf("n%d", i)); err != nil {
			t.Fatalf("say %d: %v", i, err)
		}
	}
	err := n.SessionSay(ctx, hbSessionJob("job-1", 41), "n6")
	if !errors.Is(err, ErrSessionSayLimit) {
		t.Fatalf("sixth err=%v", err)
	}
	if len(messages.text) != 5 {
		t.Fatalf("posted %d messages: %q", len(messages.text), messages.text)
	}
	for _, m := range messages.text {
		if strings.Contains(m, "n6") {
			t.Fatalf("sixth text was posted")
		}
	}
	if err := n.SessionSay(ctx, hbSessionJob("job-2", 41), "other job"); err != nil {
		t.Fatalf("other job: %v", err)
	}
}

// HB39: the counter is forgotten when the job finishes.
func TestHBSessionSayCounterForgottenAfterJobFinished(t *testing.T) {
	n, messages, _, _ := hbNotifier("s1")
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		if err := n.SessionSay(ctx, hbSessionJob("job-1", 41), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.SessionSay(ctx, hbSessionJob("job-1", 41), "x"); !errors.Is(err, ErrSessionSayLimit) {
		t.Fatalf("err=%v", err)
	}
	done := hbSessionJob("job-1", 41)
	done.State = WorkerJobCancelled
	n.handle(ctx, workerNotice{kind: WorkerChangeFinished, job: done})
	before := len(messages.text)
	if err := n.SessionSay(ctx, hbSessionJob("job-1", 41), "again"); err != nil {
		t.Fatalf("after finish: %v", err)
	}
	if len(messages.text) != before+1 {
		t.Fatalf("messages %d -> %d", before, len(messages.text))
	}
}

// HB40: a non-session job never posts, for say and for ci.
func TestHBSessionHelperNonSessionJob(t *testing.T) {
	n, messages, _, reader := hbNotifier("s1")
	ctx := context.Background()
	noSession := WorkerJob{ID: "j", WorkspaceID: "ws", ExecutionID: 41, Payload: json.RawMessage(`{"repo":"o/r"}`)}
	noBranch := WorkerJob{ID: "j", WorkspaceID: "ws", ExecutionID: 41, Payload: json.RawMessage(`{"repo":"o/r","session":{"key":"k"}}`)}
	badPayload := WorkerJob{ID: "j", WorkspaceID: "ws", ExecutionID: 41, Payload: json.RawMessage(`not json`)}
	noExec := hbSessionJob("j", 0)
	routeNoSession := hbSessionJob("j", 42)
	routeMissing := hbSessionJob("j", 99)
	for name, job := range map[string]WorkerJob{"no session": noSession, "no branch": noBranch, "bad payload": badPayload, "no execution": noExec, "route without session": routeNoSession, "route missing": routeMissing} {
		if err := n.SessionSay(ctx, job, "hi"); !errors.Is(err, ErrNotSessionJob) || !errors.Is(err, ErrConflict) {
			t.Errorf("%s: say err=%v", name, err)
		}
	}
	for name, job := range map[string]WorkerJob{"no session": noSession, "no branch": noBranch, "bad payload": badPayload} {
		if _, err := n.SessionCI(ctx, job); !errors.Is(err, ErrNotSessionJob) {
			t.Errorf("%s: ci err=%v", name, err)
		}
	}
	if len(messages.text) != 0 || reader.calls != 0 {
		t.Fatalf("posted=%q reader calls=%d", messages.text, reader.calls)
	}
	// And a real session job reaches the reader with its repo and branch.
	text, err := n.SessionCI(ctx, hbSessionJob("job-1", 41))
	if err != nil || text != "CI text" || reader.ws != "ws" || reader.repo != "o/r" || reader.branch != "nexus/s1" {
		t.Fatalf("text=%q err=%v reader=%+v", text, err, reader)
	}
}

// HB41: the no-shell note is posted once per session, only for shell=false.
func TestHBNoShellNoteOncePerSession(t *testing.T) {
	boolPtr := func(b bool) *bool { return &b }
	notes := func(m *gd2SessionMessenger) int {
		c := 0
		for _, text := range m.text {
			if text == "Máy này chưa bật được shell sandbox, worker chỉ dùng công cụ file." {
				c++
			}
		}
		return c
	}
	finish := func(n *WorkerNotifier, job WorkerJob, shell *bool) {
		job.State = WorkerJobSucceeded
		job.Result = &WorkerResult{Status: "succeeded", Summary: "done", Shell: shell}
		n.handle(context.Background(), workerNotice{kind: WorkerChangeFinished, job: job})
	}
	t.Run("false: once, second result silent", func(t *testing.T) {
		n, messages, _, _ := hbNotifier("s1")
		finish(n, hbSessionJob("job-1", 41), boolPtr(false))
		if notes(messages) != 1 {
			t.Fatalf("after first: %q", messages.text)
		}
		finish(n, hbSessionJob("job-2", 41), boolPtr(false))
		if notes(messages) != 1 {
			t.Fatalf("note repeated: %q", messages.text)
		}
	})
	t.Run("a new session posts again", func(t *testing.T) {
		n, messages, _, _ := hbNotifier("s1")
		finish(n, hbSessionJob("job-1", 41), boolPtr(false))
		n.d.Routes.(*hbRoutes).routes[41] = LocalTaskRoute{WorkspaceID: "ws", ExecutionID: 41, IntegrationID: "tg", ChatID: 9, Repo: "o/r", SessionID: "s2"}
		finish(n, hbSessionJob("job-3", 41), boolPtr(false))
		if notes(messages) != 2 {
			t.Fatalf("messages: %q", messages.text)
		}
	})
	t.Run("true and absent post nothing", func(t *testing.T) {
		n, messages, _, _ := hbNotifier("s1")
		finish(n, hbSessionJob("job-1", 41), boolPtr(true))
		finish(n, hbSessionJob("job-2", 41), nil)
		if notes(messages) != 0 {
			t.Fatalf("messages: %q", messages.text)
		}
	})
	t.Run("non-session route posts nothing", func(t *testing.T) {
		n, messages, _, _ := hbNotifier("s1")
		finish(n, hbSessionJob("job-1", 42), boolPtr(false))
		if notes(messages) != 0 {
			t.Fatalf("messages: %q", messages.text)
		}
	})
	t.Run("publish mode posts nothing", func(t *testing.T) {
		n, messages, _, _ := hbNotifier("s1")
		n.d.Routes.(*hbRoutes).routes[41] = LocalTaskRoute{WorkspaceID: "ws", ExecutionID: 41, IntegrationID: "tg", ChatID: 9, Repo: "o/r", SessionID: "s1", Mode: "publish"}
		finish(n, hbSessionJob("job-1", 41), boolPtr(false))
		if notes(messages) != 0 {
			t.Fatalf("messages: %q", messages.text)
		}
	})
}
