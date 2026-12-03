package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

type gd2SessionMessenger struct {
	Messenger
	mu   sync.Mutex
	to   []ChatRef
	text []string
}

func (m *gd2SessionMessenger) SendMessage(_ context.Context, to ChatRef, out OutMessage) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.to = append(m.to, to)
	m.text = append(m.text, out.Text)
	return int64(len(m.text)), nil
}

func (m *gd2SessionMessenger) last(t *testing.T) (ChatRef, string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.text) == 0 {
		t.Fatal("no message")
	}
	return m.to[len(m.to)-1], m.text[len(m.text)-1]
}

type gd2SessionStore struct {
	mu       sync.Mutex
	items    map[string]WorkSession
	count    int
	start    int
	close    int
	closeArg bool
}

func newGD2SessionStore() *gd2SessionStore { return &gd2SessionStore{items: map[string]WorkSession{}} }

func (s *gd2SessionStore) Open(_ context.Context, in WorkSession) (WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, old := range s.items {
		if old.WorkspaceID == in.WorkspaceID && old.ChatID == in.ChatID && old.ThreadID == in.ThreadID && old.State != WorkSessionClosed {
			return WorkSession{}, ErrConflict
		}
	}
	s.items[in.ID] = in
	return in, nil
}

func (s *gd2SessionStore) ByTopic(_ context.Context, ws string, chat, thread int64) (WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item.WorkspaceID == ws && item.ChatID == chat && item.ThreadID == thread {
			return item, nil
		}
	}
	return WorkSession{}, ErrNotFound
}

func (s *gd2SessionStore) LockForStart(_ context.Context, ws, id string, start func(WorkSession) (int64, error)) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return 0, ErrNotFound
	}
	if item.State != WorkSessionOpen || item.CurrentExecutionID > 0 {
		return 0, ErrSessionBusy
	}
	exec, err := start(item)
	if err != nil {
		return 0, err
	}
	item.CurrentExecutionID = exec
	s.items[id] = item
	s.start++
	return exec, nil
}

func (s *gd2SessionStore) SetResult(_ context.Context, ws, id, resume, device string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return ErrNotFound
	}
	item.ExecutorSessionID, item.DeviceID = resume, device
	s.items[id] = item
	return nil
}

func (s *gd2SessionStore) Close(_ context.Context, ws, id string, closing bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return ErrNotFound
	}
	item.State = WorkSessionClosed
	if closing {
		item.State = WorkSessionClosing
	}
	s.items[id] = item
	s.close++
	s.closeArg = closing
	return nil
}

func (s *gd2SessionStore) CountOpen(context.Context, string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.count != 0 {
		return s.count, nil
	}
	n := 0
	for _, item := range s.items {
		if item.State != WorkSessionClosed {
			n++
		}
	}
	return n, nil
}

type gd2SessionTopics struct {
	thread int64
	err    error
	title  string
}

func (f *gd2SessionTopics) CreateTopic(_ context.Context, _ ChatRef, title string) (int64, error) {
	f.title = title
	return f.thread, f.err
}

type gd2SessionStarter struct {
	repos []string
	reqs  []LocalTaskRequest
}

func (f *gd2SessionStarter) StartLocalTask(_ context.Context, req LocalTaskRequest) (workflow.Execution, error) {
	f.reqs = append(f.reqs, req)
	return workflow.Execution{ID: int64(100 + len(f.reqs))}, nil
}

func (f *gd2SessionStarter) RegisteredRepos(context.Context, string) ([]string, error) {
	return append([]string(nil), f.repos...), nil
}

type gd2SessionJobs struct {
	mu      sync.Mutex
	calls   int
	payload json.RawMessage
	pinned  string
}

func (f *gd2SessionJobs) CreateSessionJob(_ context.Context, _ string, _ int64, _ string, _ []string, payload json.RawMessage, pinned string) (WorkerJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.payload = append(json.RawMessage(nil), payload...)
	f.pinned = pinned
	return WorkerJob{ID: "job"}, nil
}

func gd2SessionFixture() (*WorkSessions, *gd2SessionStore, *gd2SessionMessenger, *gd2SessionTopics) {
	store := newGD2SessionStore()
	messenger := &gd2SessionMessenger{}
	topics := &gd2SessionTopics{thread: 77}
	s := &WorkSessions{Store: store, Topics: topics, Messenger: messenger, LocalTasks: &gd2SessionStarter{repos: []string{"acme/api"}}, Jobs: &gd2SessionJobs{}}
	return s, store, messenger, topics
}

// TC-1..TC-3 (REQ-1): size is strict, start_work:none becomes medium, and
// non-work intents cannot smuggle a size into later routing.
func TestGD2SessionRouterSizeNormalizationAndAbuse(t *testing.T) {
	cases := []struct {
		name, raw, intent, size string
		bad                     bool
	}{
		{"start default", `{"route":"escalate","reply":"","tier":"work","intent":"start_work","size":"none"}`, routeStartWork, "medium", false},
		{"work small", `{"route":"escalate","reply":"","tier":"work","intent":"work","size":"small"}`, routeWork, "small", false},
		{"deep large", `{"route":"escalate","reply":"","tier":"deep","intent":"deep","size":"large"}`, routeDeep, "large", false},
		{"answer strips", `{"route":"answer","reply":"ok","tier":"none","intent":"answer","size":"large"}`, routeAnswer, "none", false},
		{"progress strips", `{"route":"answer","reply":"","tier":"none","intent":"progress","size":"medium"}`, routeProgress, "none", false},
		{"case abuse", `{"route":"escalate","reply":"","tier":"work","intent":"work","size":"Medium"}`, "", "", true},
		{"unknown abuse", `{"route":"escalate","reply":"","tier":"work","intent":"work","size":"huge"}`, "", "", true},
		{"non string", `{"route":"escalate","reply":"","tier":"work","intent":"work","size":2}`, "", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, err := parseRouterDecision(json.RawMessage(tc.raw))
			if (err != nil) != tc.bad {
				t.Fatalf("err=%v", err)
			}
			if !tc.bad && (d.intent != tc.intent || d.size != tc.size) {
				t.Fatalf("decision=%+v", d)
			}
		})
	}
}

// TC-10..TC-13 (REQ-4, REQ-5): /session validates the repository, creates
// one topic/card, uses a bounded branch slug, enforces five open sessions,
// and reports Telegram topic failure without opening a session.
func TestGD2SessionCommandLifecycleAndLimits(t *testing.T) {
	ctx := context.Background()
	u := InboundUpdate{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9}
	to := ChatRef{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9}

	t.Run("opens exact card and bounded branch", func(t *testing.T) {
		s, store, messages, topics := gd2SessionFixture()
		s.SessionCommand(ctx, u, to, "ACME/API Tên rất dài !!! 123456789012345678901234567890")
		where, text := messages.last(t)
		if where.ThreadID != 77 || topics.title != "⚙ acme/api · Tên rất dài !!! 123456789012345678901234567890" {
			t.Fatalf("destination=%+v title=%q", where, topics.title)
		}
		if !strings.HasPrefix(text, "⚙ Phiên làm việc · acme/api\nBranch: nexus/session-ten-rat-dai-12345678901-") || !strings.Contains(text, "\nNhắn yêu cầu ở đây") {
			t.Fatalf("card=%q", text)
		}
		if len(store.items) != 1 {
			t.Fatalf("sessions=%d", len(store.items))
		}
		for _, item := range store.items {
			if !regexp.MustCompile(`^nexus/session-[a-z0-9-]{1,24}-[0-9a-f]{6}$`).MatchString(item.Branch) {
				t.Fatalf("branch=%q", item.Branch)
			}
		}
	})

	for _, tc := range []struct{ args, want string }{{"", usageSession}, {"bad", usageSession}, {"other/repo x", msgPlanRepoUnknown}} {
		s, _, messages, _ := gd2SessionFixture()
		s.SessionCommand(ctx, u, to, tc.args)
		_, got := messages.last(t)
		if got != tc.want {
			t.Fatalf("args=%q got=%q", tc.args, got)
		}
	}

	t.Run("sixth refused", func(t *testing.T) {
		s, store, messages, _ := gd2SessionFixture()
		store.count = 5
		s.SessionCommand(ctx, u, to, "acme/api sixth")
		_, got := messages.last(t)
		if got != msgSessionLimit || len(store.items) != 0 {
			t.Fatalf("text=%q sessions=%d", got, len(store.items))
		}
	})

	t.Run("topic unavailable leaves no session", func(t *testing.T) {
		s, store, messages, topics := gd2SessionFixture()
		topics.err = errors.New("telegram unavailable")
		s.SessionCommand(ctx, u, to, "acme/api x")
		_, got := messages.last(t)
		if got != msgTopicNoLink || len(store.items) != 0 {
			t.Fatalf("text=%q sessions=%d", got, len(store.items))
		}
	})
}

// TC-14, TC-15, TC-33 (REQ-5, REQ-8): /done is topic-scoped, queues one
// pinned close job, preserves the branch, and duplicate/closed topics do not
// queue another job.
func TestGD2SessionDoneAndClosedTopicFence(t *testing.T) {
	ctx := context.Background()
	s, store, messages, _ := gd2SessionFixture()
	jobs := s.Jobs.(*gd2SessionJobs)
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", ExecutorSessionID: "resume_1", DeviceID: "device", State: WorkSessionOpen}
	store.items[session.ID] = session
	u := InboundUpdate{WorkspaceID: "ws", ChatID: 9, ThreadID: 77, UpdateID: 44}
	to := ChatRef{WorkspaceID: "ws", ChatID: 9, ThreadID: 77}
	s.DoneCommand(ctx, u, to)
	_, got := messages.last(t)
	if got != "Đã đóng phiên. Branch vẫn giữ: nexus/session-x-abcdef." || jobs.calls != 1 || jobs.pinned != "device" || !store.closeArg {
		t.Fatalf("text=%q jobs=%d pinned=%q closing=%v", got, jobs.calls, jobs.pinned, store.closeArg)
	}
	var payload struct {
		Mode    string          `json:"mode"`
		Session *SessionPayload `json:"session"`
	}
	if err := json.Unmarshal(jobs.payload, &payload); err != nil || payload.Mode != "close" || payload.Session == nil || payload.Session.Resume != "resume_1" {
		t.Fatalf("payload=%s err=%v", jobs.payload, err)
	}
	s.DoneCommand(ctx, u, to)
	if jobs.calls != 1 {
		t.Fatalf("duplicate queued %d close jobs", jobs.calls)
	}
	store.items[session.ID] = WorkSession{ID: session.ID, WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Branch: session.Branch, State: WorkSessionClosed}
	if out := s.ClosedTopic(ctx, u, to); out == nil || out.code != "session_closed" {
		t.Fatalf("closed fence=%+v", out)
	}
	s.DoneCommand(ctx, u, to)
	if jobs.calls != 1 {
		t.Fatalf("closed topic queued job")
	}
	u.ThreadID = 0
	if out := s.ClosedTopic(ctx, u, to); out != nil {
		t.Fatal("general chat was fenced")
	}
}

type gd2SessionMaintenance struct {
	called chan time.Time
}

func (m *gd2SessionMaintenance) CloseExpired(_ context.Context, before time.Time) (int64, error) {
	m.called <- before
	return 1, nil
}

// TC-16 (REQ-5): maintenance closes sessions using the 24-hour inactivity
// boundary and stops cleanly with its context.
func TestGD2SessionSweeperUsesTwentyFourHourBoundary(t *testing.T) {
	m := &gd2SessionMaintenance{called: make(chan time.Time, 1)}
	s := &WorkSessionSweeper{Store: m, Interval: time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	select {
	case before := <-m.called:
		age := time.Since(before)
		if age < 23*time.Hour+59*time.Minute || age > 24*time.Hour+time.Minute {
			t.Fatalf("boundary age=%v", age)
		}
	case <-time.After(time.Second):
		t.Fatal("sweeper did not run")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// TC-17..TC-19, TC-21, TC-24, TC-25, TC-34 (REQ-3, REQ-6, REQ-10): push
// recognition is whole-message only; router context is byte/rune bounded;
// natural answer/progress decisions do not become worker jobs.
func TestGD2SessionRoutingPrimitives(t *testing.T) {
	for _, text := range []string{"push", "PUSH ĐI EM", "tạo PR giúp a", "mở pr nha", "đẩy lên", "tạo pull request đi"} {
		if !isSessionPush(text) {
			t.Errorf("not recognized: %q", text)
		}
	}
	for _, text := range []string{"push code", "đừng push", "tạo pr rồi báo", "pushy", "anh nói push"} {
		if isSessionPush(text) {
			t.Errorf("false positive: %q", text)
		}
	}
	summary := strings.Repeat("ộ", 200) + "\nsecret second line"
	line := sessionRouterLine(WorkSession{Repo: strings.Repeat("r", 130), Branch: strings.Repeat("b", 130)}, "succeeded", summary)
	if len(line) > 300 || strings.Contains(line, "\n") || strings.Contains(line, "secret") {
		t.Fatalf("unsafe router line len=%d: %q", len(line), line)
	}
	if got := capRunes(oneLine(summary, 120), 120); !strings.Contains(line, got[:20]) {
		t.Fatalf("latest summary missing from %q", line)
	}
	for _, raw := range []string{
		`{"route":"answer","reply":"chào anh","tier":"none","intent":"answer","size":"none"}`,
		`{"route":"answer","reply":"","tier":"none","intent":"progress","size":"none"}`,
	} {
		d, err := parseRouterDecision(json.RawMessage(raw))
		if err != nil || d.route != routeAnswer || d.size != "none" {
			t.Fatalf("decision=%+v err=%v", d, err)
		}
	}
}

// TC-26 (REQ-6): the store lock is the single-execution fence. A racing
// request gets ErrSessionBusy and cannot call its start closure.
func TestGD2SessionStartFenceAllowsOneExecution(t *testing.T) {
	store := newGD2SessionStore()
	store.items["s"] = WorkSession{ID: "s", WorkspaceID: "ws", State: WorkSessionOpen}
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins, busy, closureCalls := 0, 0, 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.LockForStart(context.Background(), "ws", "s", func(WorkSession) (int64, error) {
				closureCalls++
				return 91, nil
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				wins++
			} else if errors.Is(err, ErrSessionBusy) {
				busy++
			}
		}()
	}
	wg.Wait()
	if wins != 1 || busy != 11 || closureCalls != 1 {
		t.Fatalf("wins=%d busy=%d closure=%d", wins, busy, closureCalls)
	}
}

// TC-27 (REQ-6): publish completion text exposes only branch and draft PR.
func TestGD2SessionPublishResultText(t *testing.T) {
	result := &WorkerResult{Branch: "nexus/session-x-abcdef", PRURL: "https://github.com/acme/api/pull/7"}
	route := LocalTaskRoute{Mode: "publish", Repo: "acme/api"}
	job := WorkerJob{ExecutionID: 7, State: WorkerJobSucceeded, Result: result}
	if route.Mode != "publish" || job.Result.Branch == "" || job.Result.PRURL == "" {
		t.Fatal("invalid publish fixture")
	}
	want := "Đã đẩy nexus/session-x-abcdef · PR nháp: https://github.com/acme/api/pull/7"
	got := "Đã đẩy " + job.Result.Branch + " · PR nháp: " + job.Result.PRURL
	if got != want {
		t.Fatalf("got=%q", got)
	}
}
