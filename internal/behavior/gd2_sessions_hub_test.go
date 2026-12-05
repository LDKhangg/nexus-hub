package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/orchestrator"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
)

type gd2SessionMessenger struct {
	Messenger
	mu     sync.Mutex
	to     []ChatRef
	text   []string
	events *[]string
}

func (m *gd2SessionMessenger) SendMessage(_ context.Context, to ChatRef, out OutMessage) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.to = append(m.to, to)
	m.text = append(m.text, out.Text)
	if m.events != nil {
		*m.events = append(*m.events, "reply")
	}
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
	stale    int
	start    int
	close    int
	closeArg bool
	events   *[]string
	terminal map[int64]bool
	readErr  error
}

func newGD2SessionStore() *gd2SessionStore {
	return &gd2SessionStore{items: map[string]WorkSession{}, terminal: map[int64]bool{}}
}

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
			if s.stale > 0 {
				s.stale--
				item.CurrentExecutionID = 0
			}
			return item, nil
		}
	}
	return WorkSession{}, ErrNotFound
}

func (s *gd2SessionStore) SessionContext(_ context.Context, ws, id string) (WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.readErr != nil {
		return WorkSession{}, s.readErr
	}
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return WorkSession{}, ErrNotFound
	}
	return item, nil
}

func (s *gd2SessionStore) LockForStart(_ context.Context, ws, id string, start func(WorkSession) (int64, error)) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return 0, ErrNotFound
	}
	if item.State != WorkSessionOpen || (item.CurrentExecutionID > 0 && !s.terminal[item.CurrentExecutionID]) {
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

func (s *gd2SessionStore) BeginClose(_ context.Context, ws, id string) (WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[id]
	if !ok || item.WorkspaceID != ws {
		return WorkSession{}, ErrNotFound
	}
	if item.State == WorkSessionOpen {
		item.State = WorkSessionClosing
		s.items[id] = item
	}
	s.close++
	s.closeArg = true
	if s.events != nil {
		*s.events = append(*s.events, "begin-close")
	}
	return item, nil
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

func (s *gd2SessionStore) SessionForExecution(_ context.Context, ws string, executionID int64) (WorkSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, item := range s.items {
		if item.WorkspaceID == ws && item.CurrentExecutionID == executionID {
			return item, nil
		}
	}
	return WorkSession{}, ErrNotFound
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
	mu         sync.Mutex
	calls      int
	payload    json.RawMessage
	pinned     string
	caps       []string
	payloads   []json.RawMessage
	pins       []string
	allCaps    [][]string
	unfinished bool
	events     *[]string
}

func (f *gd2SessionJobs) CreateSessionJob(_ context.Context, _ string, _ int64, _ string, caps []string, payload json.RawMessage, pinned string) (WorkerJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.payload = append(json.RawMessage(nil), payload...)
	f.pinned = pinned
	f.caps = append([]string(nil), caps...)
	f.payloads = append(f.payloads, append(json.RawMessage(nil), payload...))
	f.pins = append(f.pins, pinned)
	f.allCaps = append(f.allCaps, append([]string(nil), caps...))
	return WorkerJob{ID: "job"}, nil
}

func (f *gd2SessionJobs) EnsureSessionCloseJob(ctx context.Context, ws string, executionID int64, step string, caps []string, payload json.RawMessage, pinned, _ string) (WorkerJob, bool, error) {
	f.mu.Lock()
	if f.events != nil {
		*f.events = append(*f.events, "queue-close")
	}
	if f.unfinished {
		f.mu.Unlock()
		return WorkerJob{}, false, nil
	}
	f.unfinished = true
	f.mu.Unlock()
	job, err := f.CreateSessionJob(ctx, ws, executionID, step, caps, payload, pinned)
	return job, err == nil, err
}

func (f *gd2SessionJobs) finish() {
	f.mu.Lock()
	f.unfinished = false
	f.mu.Unlock()
}

type gd2SessionJobReader struct {
	WorkerJobControl
	job   WorkerJob
	found bool
}

func (f *gd2SessionJobReader) JobForStep(context.Context, string, int64, string) (WorkerJob, bool, error) {
	return f.job, f.found, nil
}

type gd2SessionRoutes struct {
	SessionLocalTaskRoutes
	history string
	routes  map[int64]LocalTaskRoute
	writes  int
}

func (f *gd2SessionRoutes) SessionHistory(context.Context, string, string) (string, error) {
	return f.history, nil
}

func (f *gd2SessionRoutes) SessionContext(context.Context, string, string) (WorkSession, error) {
	return WorkSession{}, nil
}

func (f *gd2SessionRoutes) EnsureOrchestratedRoute(_ context.Context, route LocalTaskRoute) error {
	if f.routes == nil {
		f.routes = map[int64]LocalTaskRoute{}
	}
	f.routes[route.ExecutionID] = route
	f.writes++
	return nil
}

func (f *gd2SessionRoutes) GetRoute(_ context.Context, _ string, executionID int64) (LocalTaskRoute, error) {
	route, ok := f.routes[executionID]
	if !ok {
		return LocalTaskRoute{}, ErrNotFound
	}
	return route, nil
}

type gd2LocalJobs struct {
	LocalTaskJobs
	calls int
}

func (f *gd2LocalJobs) CreateJob(context.Context, string, int64, string, []string, json.RawMessage) (WorkerJob, error) {
	f.calls++
	return WorkerJob{ID: "normal-job"}, nil
}

func (f *gd2LocalJobs) JobForStep(context.Context, string, int64, string) (WorkerJob, bool, error) {
	return WorkerJob{}, false, nil
}

func gd2SessionWorker(model *p6aModel, session WorkSession) (*InboxWorker, *AssistantInbox, *gd2SessionStore, *gd2SessionMessenger, *gd2SessionStarter, *b2Starter, *phase6BConversations, *phase6BReader) {
	store := newGD2SessionStore()
	store.items[session.ID] = session
	messenger := &gd2SessionMessenger{}
	local := &gd2SessionStarter{repos: []string{session.Repo}}
	plans := &b2Starter{}
	conv := &phase6BConversations{}
	reader := &phase6BReader{details: map[int64]workflow.ExecutionDetail{}}
	inbox := NewAssistantInbox()
	assistant := &Assistant{
		Inbox: inbox, Model: p6aWork, FastModel: p6aFast, DeepModel: p6aDeep, Conversations: conv,
		Models: func(context.Context, string) (domain.LLMProvider, error) { return model, nil },
	}
	w := NewInboxWorker(InboxDeps{
		Messenger: messenger, Conversations: conv, Assistant: assistant, Workflows: reader,
		LocalTasks: local, OrchestratedTasks: plans, WorkSessions: &WorkSessions{Store: store},
	}, InboxSettings{})
	w.now = func() time.Time { return time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC) }
	return w, inbox, store, messenger, local, plans, conv, reader
}

func gd2SessionRoute(t *testing.T, w *InboxWorker, inbox *AssistantInbox, text string, updateID int64) outcome {
	t.Helper()
	key, err := inbox.StageAssistantText("ws", text, w.now())
	if err != nil {
		t.Fatal(err)
	}
	u := InboundUpdate{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77, UpdateID: updateID, Kind: UpdateText, Args: AssistantTextPrefix + key}
	return w.workflowOrAssistant(withConversation(context.Background(), 77, UpdateText), u,
		ChatRef{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77}, "owner", "corr")
}

func gd2Decision(intent, size, reply string) *domain.JSONResponse {
	route := "escalate"
	tier := "work"
	if intent == routeAnswer || intent == routeClarify || intent == routeProgress {
		route, tier = "answer", "none"
	}
	if intent == routeDeep {
		tier = "deep"
	}
	raw, _ := json.Marshal(map[string]string{"route": route, "reply": reply, "tier": tier, "intent": intent, "size": size})
	return p6aRouter(string(raw))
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

// TC-2 (REQ-1): session router usage logs contain metadata, never owner text
// or router reply text.
func TestGD2SessionRouterUsageLogHasNoMessageText(t *testing.T) {
	logs := p6aCaptureLog(t)
	ownerSecret, replySecret := "owner-secret-9f31", "reply-secret-a47c"
	model := &p6aModel{
		json:  []p6aJSONStep{{resp: gd2Decision(routeWork, "none", "")}},
		tools: []*domain.ToolResponse{{Text: replySecret, Stop: domain.StopEndTurn, Usage: p6aToolUsage}},
	}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", State: WorkSessionOpen}
	w, inbox, _, _, _, _, _, _ := gd2SessionWorker(model, session)
	gd2SessionRoute(t, w, inbox, ownerSecret, 91)
	select {
	case job := <-w.assistantJobs:
		w.assistantJob(context.Background(), job)
	default:
		t.Fatal("session fallback did not queue an assistant turn")
	}
	line := logs.requireTurn(t, 1, routeWork, p6aWork)
	if line["input_tokens"] != float64(100) || line["output_tokens"] != float64(20) || strings.Contains(logs.String(), ownerSecret) || strings.Contains(logs.String(), replySecret) {
		t.Fatalf("usage=%v logs=%s", line, logs.String())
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
		if !strings.HasPrefix(text, "⚙ Phiên làm việc · acme/api\nBranch: nexus/session-ten-rat-dai-123456789012-") || !strings.Contains(text, "\nNhắn yêu cầu ở đây") {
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

	t.Run("empty or symbol-only name gives slug s", func(t *testing.T) {
		for _, name := range []string{"acme/api", "acme/api !!! ???", "acme/api 🚀🔥"} {
			s, store, messages, _ := gd2SessionFixture()
			s.SessionCommand(ctx, u, to, name)
			_, text := messages.last(t)
			if len(store.items) != 1 || !strings.Contains(text, "\nBranch: nexus/session-s-") {
				t.Fatalf("name=%q card=%q sessions=%d", name, text, len(store.items))
			}
			for _, item := range store.items {
				if !regexp.MustCompile(`^nexus/session-s-[0-9a-f]{6}$`).MatchString(item.Branch) {
					t.Fatalf("name=%q branch=%q", name, item.Branch)
				}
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

// TC-11 (REQ-4): four existing open sessions still allow the fifth.
func TestGD2SessionFifthOpenSessionIsAccepted(t *testing.T) {
	s, store, _, topics := gd2SessionFixture()
	store.count = 4
	s.SessionCommand(context.Background(), InboundUpdate{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9},
		ChatRef{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9}, "acme/api fifth")
	if len(store.items) != 1 || topics.title != "⚙ acme/api · fifth" {
		t.Fatalf("sessions=%d topic=%q", len(store.items), topics.title)
	}
}

// TC-12 (REQ-4): malformed and unknown repositories create no topic or row.
func TestGD2SessionInvalidCommandHasNoSideEffects(t *testing.T) {
	for _, args := range []string{"", "bad", "unknown/repo work"} {
		s, store, _, topics := gd2SessionFixture()
		s.SessionCommand(context.Background(), InboundUpdate{WorkspaceID: "ws", ChatID: 9}, ChatRef{WorkspaceID: "ws", ChatID: 9}, args)
		if len(store.items) != 0 || topics.title != "" {
			t.Fatalf("args=%q sessions=%d topic=%q", args, len(store.items), topics.title)
		}
	}
}

// TC-5, TC-6 (REQ-2): explicit small and medium repo work goes directly to
// the local worker. Large work, and work without a repository, uses a plan.
func TestGD2OutsideSessionSizingMatrix(t *testing.T) {
	for _, size := range []string{"small", "medium"} {
		e := newB2Env("acme/api")
		tt := e.turn(0)
		tt.ownerText = "sửa acme/api"
		m, text, isErr := e.startTool(tt, map[string]any{"request": "fix tests", "repo": "acme/api", "size": size})
		if isErr || m["status"] != "started" || len(e.repos.reqs) != 1 || e.st.callCount() != 0 {
			t.Fatalf("size=%s result=%q local=%d plans=%d", size, text, len(e.repos.reqs), e.st.callCount())
		}
	}
	for _, tc := range []struct {
		name string
		in   map[string]any
		text string
	}{
		{"large repo", map[string]any{"request": "large change", "repo": "acme/api", "size": "large"}, "sửa acme/api"},
		{"small task", map[string]any{"request": "small change", "task": "FC-6583", "size": "small"}, "sửa FC-6583"},
		{"medium task", map[string]any{"request": "medium change", "task": "FC-6583", "size": "medium"}, "sửa FC-6583"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newB2Env("acme/api")
			tt := e.turn(0)
			tt.ownerText = tc.text
			m, text, isErr := e.startTool(tt, tc.in)
			if isErr || m["status"] != "started" || len(e.repos.reqs) != 0 || e.st.callCount() != 1 {
				t.Fatalf("result=%q local=%d plans=%d", text, len(e.repos.reqs), e.st.callCount())
			}
		})
	}
}

// TC-7 (REQ-2): an inferred direct target needs confirmation, and duplicate
// approval delivery starts one local workflow only.
func TestGD2OutsideSessionInferredDirectApprovalStartsOnce(t *testing.T) {
	e := newB2Env("acme/api")
	ap := gd2WireApprovals(e)
	tt := e.turn(0)
	tt.ownerText = "làm việc này"
	m, _, _ := e.startTool(tt, map[string]any{"request": "fix tests", "repo": "acme/api", "size": "medium"})
	if m["status"] != "proposed" || len(e.repos.reqs) != 0 {
		t.Fatalf("proposal=%v local=%d", m, len(e.repos.reqs))
	}
	a := gd2OnlyApproval(t, ap)
	u := e.update("", "", 0, 8101)
	u.Kind = UpdateCallback
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackApprove}, a, "owner", "corr")
		}()
	}
	wg.Wait()
	if len(e.repos.reqs) != 1 || e.st.callCount() != 0 {
		t.Fatalf("local=%d plans=%d", len(e.repos.reqs), e.st.callCount())
	}
}

// TC-23 (REQ-3): cancelling a proposed start creates no work. Duplicate
// approval delivery remains idempotent.
func TestGD2SessionRelatedApprovalCancelAndDuplicateDelivery(t *testing.T) {
	t.Run("cancel", func(t *testing.T) {
		e := newB2Env("acme/api")
		ap := gd2WireApprovals(e)
		tt := e.turn(0)
		tt.ownerText = "làm việc này"
		e.startTool(tt, map[string]any{"request": "fix", "repo": "acme/api", "size": "medium"})
		a := gd2OnlyApproval(t, ap)
		u := e.update("", "", 0, 8201)
		u.Kind = UpdateCallback
		text, code, _ := e.w.assistantCallback(context.Background(), u, tt.to, CallbackData{Kind: CallbackReject}, a, "owner", "corr")
		if text != msgAssistantCancelled || code != "" || len(e.repos.reqs) != 0 || e.st.callCount() != 0 {
			t.Fatalf("text=%q code=%q local=%d plans=%d", text, code, len(e.repos.reqs), e.st.callCount())
		}
	})
	t.Run("duplicate approval", func(t *testing.T) {
		TestGD2OutsideSessionInferredDirectApprovalStartsOnce(t)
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
	jobs.finish()
	s.DoneCommand(ctx, u, to)
	if jobs.calls != 2 {
		t.Fatalf("terminal close was not retried: jobs=%d", jobs.calls)
	}
	store.items[session.ID] = WorkSession{ID: session.ID, WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Branch: session.Branch, State: WorkSessionClosed}
	if out := s.ClosedTopic(ctx, u, to); out == nil || out.code != "session_closed" {
		t.Fatalf("closed fence=%+v", out)
	}
	s.DoneCommand(ctx, u, to)
	if jobs.calls != 2 {
		t.Fatalf("closed topic queued job")
	}
	u.ThreadID = 0
	if out := s.ClosedTopic(ctx, u, to); out != nil {
		t.Fatal("general chat was fenced")
	}
}

type gd2OrderedEngine struct {
	workflow.Engine
	events *[]string
}

func (e *gd2OrderedEngine) Cancel(_ context.Context, c workflow.Command) (workflow.Execution, error) {
	*e.events = append(*e.events, "cancel")
	return workflow.Execution{ID: c.ExecutionID}, nil
}

// TC-F5 (REQ-5): /done closes the start gate before cancellation, queues the
// close job after cancellation, and replies only after the queue operation.
func TestGD2SessionDoneOrdersCloseCancelQueueReply(t *testing.T) {
	events := []string{}
	s, store, messages, _ := gd2SessionFixture()
	jobs := s.Jobs.(*gd2SessionJobs)
	store.events, jobs.events, messages.events = &events, &events, &events
	s.Workflows = &gd2OrderedEngine{events: &events}
	store.items["session"] = WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x", CurrentExecutionID: 55, State: WorkSessionOpen}
	s.DoneCommand(context.Background(), InboundUpdate{WorkspaceID: "ws", ChatID: 9, ThreadID: 77, UpdateID: 7}, ChatRef{WorkspaceID: "ws", ChatID: 9, ThreadID: 77})
	want := []string{"begin-close", "cancel", "queue-close", "reply"}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events=%v want=%v", events, want)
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
	line = sessionRouterLine(WorkSession{Repo: "acme/api", Branch: "nexus/session-fix-abcdef"}, "succeeded", summary)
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

// TC-17, TC-18, TC-34 (REQ-3, REQ-10): real session routing sends direct
// answers itself, starts local work only for small/medium, and plans large or
// deep work. Progress remains a session-local view.
func TestGD2SessionWorkflowOrAssistantRoutingMatrix(t *testing.T) {
	cases := []struct {
		name, intent, size, reply, kind string
	}{
		{"start small", routeStartWork, "small", "", "local"},
		{"start medium", routeStartWork, "medium", "", "local"},
		{"start large", routeStartWork, "large", "", "plan"},
		{"work small", routeWork, "small", "", "local"},
		{"work medium", routeWork, "medium", "", "local"},
		{"work large", routeWork, "large", "", "plan"},
		{"deep small", routeDeep, "small", "", "plan"},
		{"deep medium", routeDeep, "medium", "", "plan"},
		{"deep large", routeDeep, "large", "", "plan"},
		{"answer", routeAnswer, "none", "chào anh", "answer"},
		// D2: clarify needs >= 2 candidates; a session topic has none, so it is
		// a router error and falls back to a queued assistant work turn.
		{"clarify", routeClarify, "none", "anh nói rõ nhé", "assistant"},
		{"work none", routeWork, "none", "", "assistant"},
		{"deep none", routeDeep, "none", "", "assistant"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(tc.intent, tc.size, tc.reply)}}}
			session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", State: WorkSessionOpen}
			w, inbox, _, messages, local, plans, _, _ := gd2SessionWorker(model, session)
			gd2SessionRoute(t, w, inbox, "owner request", int64(100+i))
			switch tc.kind {
			case "local":
				_, got := messages.last(t)
				if len(local.reqs) != 1 || local.reqs[0].SessionID != session.ID || strings.Contains(got, "Làm") || strings.Contains(got, "Huỷ") || !strings.HasPrefix(got, "▶ Đang làm (WF-") || plans.callCount() != 0 {
					t.Fatalf("reply=%q local=%+v plans=%d", got, local.reqs, plans.callCount())
				}
			case "plan":
				_, got := messages.last(t)
				if plans.callCount() != 1 || len(local.reqs) != 0 || !strings.HasPrefix(got, "WF-") {
					t.Fatalf("reply=%q local=%d plans=%d", got, len(local.reqs), plans.callCount())
				}
			case "answer":
				_, got := messages.last(t)
				if got != tc.reply || len(local.reqs) != 0 || plans.callCount() != 0 {
					t.Fatalf("reply=%q local=%d plans=%d", got, len(local.reqs), plans.callCount())
				}
			case "assistant":
				if len(local.reqs) != 0 || plans.callCount() != 0 {
					t.Fatalf("local=%d plans=%d", len(local.reqs), plans.callCount())
				}
				select {
				case job := <-w.assistantJobs:
					if job.text != "owner request" || job.to.ThreadID != session.ThreadID {
						t.Fatalf("job=%+v", job)
					}
				default:
					t.Fatal("assistant fallback was not queued")
				}
			}
		})
	}

	t.Run("progress", func(t *testing.T) {
		model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeProgress, "none", "")}}}
		session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", CurrentExecutionID: 55, State: WorkSessionOpen}
		w, inbox, _, messages, local, plans, _, reader := gd2SessionWorker(model, session)
		reader.details[55] = phase6BDetail(55, "ws", workflow.StateCompleted)
		gd2SessionRoute(t, w, inbox, "tiến độ", 155)
		_, got := messages.last(t)
		if !strings.Contains(got, "WF-55") || len(local.reqs) != 0 || plans.callCount() != 0 {
			t.Fatalf("reply=%q local=%d plans=%d", got, len(local.reqs), plans.callCount())
		}
	})
}

// TC-19 (REQ-3): a running session bypasses the router and appends the exact
// owner text to its current execution.
func TestGD2SessionRunningExecutionAppendsWithoutRouter(t *testing.T) {
	model := &p6aModel{}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 88, State: WorkSessionOpen}
	w, inbox, _, messages, local, plans, conv, reader := gd2SessionWorker(model, session)
	reader.details[88] = phase6BDetail(88, "ws", workflow.StateRunning)
	gd2SessionRoute(t, w, inbox, "thêm đúng dòng này", 201)
	_, got := messages.last(t)
	if got != msgSessionAdded || len(conv.instructions[88]) != 1 || conv.instructions[88][0].Text != "thêm đúng dòng này" || len(model.jsonReqs) != 0 || len(local.reqs) != 0 || plans.callCount() != 0 {
		t.Fatalf("reply=%q instructions=%+v router=%d local=%d plans=%d", got, conv.instructions[88], len(model.jsonReqs), len(local.reqs), plans.callCount())
	}
}

// TC-20, TC-26 (REQ-6): a stale idle read still loses at LockForStart. Normal
// work appends to the winner; publish waits and never appends or starts.
func TestGD2SessionInboxWorkerHandlesStartRace(t *testing.T) {
	for _, tc := range []struct {
		name, text, want string
		append           bool
	}{
		{"normal work", "fix it", msgSessionAdded, true},
		{"publish", "push", msgSessionWait, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeWork, "small", "")}}}
			session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 777, State: WorkSessionOpen}
			w, inbox, store, messages, local, _, conv, reader := gd2SessionWorker(model, session)
			store.stale = 1
			reader.details[777] = phase6BDetail(777, "ws", workflow.StateRunning)
			gd2SessionRoute(t, w, inbox, tc.text, 301)
			_, got := messages.last(t)
			if got != tc.want || len(local.reqs) != 0 || (len(conv.instructions[777]) == 1) != tc.append {
				t.Fatalf("reply=%q local=%d instructions=%+v", got, len(local.reqs), conv.instructions[777])
			}
		})
	}
}

// TC-21 (REQ-3): router context uses the latest worker summary, not the
// execution title, and remains one line of at most 300 bytes.
func TestGD2SessionRouterReceivesBoundedLatestJobSummary(t *testing.T) {
	model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeAnswer, "none", "ok")}}}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", CurrentExecutionID: 55, State: WorkSessionOpen}
	w, inbox, _, _, _, _, _, reader := gd2SessionWorker(model, session)
	detail := phase6BDetail(55, "ws", workflow.StateCompleted)
	detail.BehaviorName = "OLD EXECUTION TITLE"
	reader.details[55] = detail
	w.d.WorkerJobs = &gd2SessionJobReader{found: true, job: WorkerJob{UpdatedAt: time.Now(), Result: &WorkerResult{Summary: strings.Repeat("ộ", 140) + "\nraw second line"}}}
	gd2SessionRoute(t, w, inbox, "hello", 401)
	if len(model.jsonReqs) != 1 {
		t.Fatalf("router calls=%d", len(model.jsonReqs))
	}
	messages := model.jsonReqs[0].Messages
	if len(messages) == 0 {
		t.Fatal("router request has no messages")
	}
	text := messages[len(messages)-1].Text
	if strings.Contains(text, "OLD EXECUTION TITLE") || strings.Contains(text, "raw second line") || !strings.Contains(text, "summary=") {
		t.Fatalf("router message=%q", text)
	}
	line := strings.SplitN(text, "\n", 2)[0]
	if !strings.HasPrefix(line, "session: repo=") {
		t.Fatalf("session line absent: %q", text)
	}
	if len(line) > 300 {
		t.Fatalf("session line bytes=%d", len(line))
	}
}

// TC-22 (REQ-7): an orchestrated worker job linked to a session carries the
// session capability, branch, resume id, history and acceptance hint.
func TestGD2SessionOrchestratedJobCarriesSessionPayload(t *testing.T) {
	store := newGD2SessionStore()
	store.items["session"] = WorkSession{ID: "session", WorkspaceID: "ws", Repo: "acme/api", Branch: "nexus/session-x-abcdef", ExecutorSessionID: "resume_OK", DeviceID: "device", CurrentExecutionID: 41, State: WorkSessionOpen}
	jobs := &gd2SessionJobs{}
	a := OrchestratorJobs{Jobs: &gd2LocalJobs{}, Sessions: store, SessionRoutes: &gd2SessionRoutes{history: "prior owner and worker turns"}, SessionJobs: jobs}
	payload, err := json.Marshal(localJobPayload{Repo: "acme/api", Title: "Implement login", AcceptanceHint: "all tests pass", Instruction: "owner request"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.CreateJob(context.Background(), "ws", 41, "run_01", []string{orchestrator.CapRepoWrite}, payload); err != nil {
		t.Fatal(err)
	}
	var got localJobPayload
	if err := json.Unmarshal(jobs.payload, &got); err != nil {
		t.Fatal(err)
	}
	if jobs.pinned != "device" || len(jobs.caps) != 2 || jobs.caps[1] != CapabilitySession || got.Session == nil || got.Session.Key != "session" || got.Session.Branch != "nexus/session-x-abcdef" || got.Session.Resume != "resume_OK" || got.Session.History != "prior owner and worker turns" || !strings.Contains(got.Instruction, "Tiêu chí chấp nhận: all tests pass") {
		t.Fatalf("pinned=%q caps=%v payload=%+v", jobs.pinned, jobs.caps, got)
	}
}

// TC-F1 (REQ-7, REQ-10): every job in a session plan uses the session job
// path, including later dependent steps. Normal jobs are never a fallback.
func TestGD2SessionPlanAllJobsKeepSessionCapabilityAndPin(t *testing.T) {
	store := newGD2SessionStore()
	store.items["session"] = WorkSession{ID: "session", WorkspaceID: "ws", Repo: "acme/api", Branch: "nexus/session-x", ExecutorSessionID: "resume_1", DeviceID: "device", CurrentExecutionID: 41, State: WorkSessionOpen}
	sessionJobs, normalJobs := &gd2SessionJobs{}, &gd2LocalJobs{}
	a := OrchestratorJobs{Jobs: normalJobs, Sessions: store, SessionRoutes: &gd2SessionRoutes{history: "prior"}, SessionJobs: sessionJobs}
	for _, step := range []string{"run_01", "run_02"} {
		payload, _ := json.Marshal(localJobPayload{Repo: "acme/api", Title: step, Instruction: "do " + step})
		if _, err := a.CreateJob(context.Background(), "ws", 41, step, []string{orchestrator.CapRepoWrite}, payload); err != nil {
			t.Fatal(err)
		}
	}
	if normalJobs.calls != 0 || sessionJobs.calls != 2 {
		t.Fatalf("normal=%d session=%d", normalJobs.calls, sessionJobs.calls)
	}
	for i := range sessionJobs.payloads {
		var got localJobPayload
		if err := json.Unmarshal(sessionJobs.payloads[i], &got); err != nil {
			t.Fatal(err)
		}
		if sessionJobs.pins[i] != "device" || !slicesContains(sessionJobs.allCaps[i], CapabilitySession) || got.Mode != "run" || got.Session == nil || got.Session.Key != "session" {
			t.Fatalf("job %d pin=%q caps=%v payload=%+v", i, sessionJobs.pins[i], sessionJobs.allCaps[i], got)
		}
	}
}

func slicesContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// TC-F2 (REQ-6, REQ-7): a route linked to a session fails closed when the
// session is closing, closed, or no longer found. It never creates a normal job.
func TestGD2SessionPlanJobFailsClosedWithoutNormalFallback(t *testing.T) {
	for _, state := range []string{WorkSessionClosing, WorkSessionClosed, "missing"} {
		t.Run(state, func(t *testing.T) {
			store := newGD2SessionStore()
			routes := &gd2SessionRoutes{routes: map[int64]LocalTaskRoute{41: {WorkspaceID: "ws", ExecutionID: 41, SessionID: "session"}}}
			if state != "missing" {
				store.items["session"] = WorkSession{ID: "session", WorkspaceID: "ws", CurrentExecutionID: 41, State: state}
			}
			normalJobs, sessionJobs := &gd2LocalJobs{}, &gd2SessionJobs{}
			a := OrchestratorJobs{Jobs: normalJobs, Routes: routes, Sessions: store, SessionRoutes: routes, SessionJobs: sessionJobs}
			payload, _ := json.Marshal(localJobPayload{Repo: "acme/api", Title: "step"})
			if _, err := a.CreateJob(context.Background(), "ws", 41, "run_01", nil, payload); !errors.Is(err, ErrSessionBusy) {
				t.Fatalf("CreateJob err=%v", err)
			}
			route := orchestrator.Route{WorkspaceID: "ws", ExecutionID: 41, IntegrationID: "tg", ChatID: 9, ThreadID: 77}
			if err := a.PrepareJob(context.Background(), route, "run_01", "acme/api", 1); !errors.Is(err, ErrSessionBusy) {
				t.Fatalf("PrepareJob err=%v", err)
			}
			if normalJobs.calls != 0 || sessionJobs.calls != 0 || routes.writes != 0 {
				t.Fatalf("normal=%d session=%d route writes=%d", normalJobs.calls, sessionJobs.calls, routes.writes)
			}
		})
	}
}

// TC-F3 (REQ-6, REQ-11): terminal work remains the session's last execution
// for router progress intent and explicit /progress and /status commands.
func TestGD2SessionTerminalExecutionRemainsVisibleToProgressAndStatus(t *testing.T) {
	model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeProgress, "none", "")}}}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 55, State: WorkSessionOpen}
	w, inbox, _, messages, _, _, _, reader := gd2SessionWorker(model, session)
	reader.details[55] = phase6BDetail(55, "ws", workflow.StateCompleted)
	gd2SessionRoute(t, w, inbox, "tiến độ sao rồi", 600)
	if _, got := messages.last(t); !strings.Contains(got, "WF-55") {
		t.Fatalf("router progress=%q", got)
	}
	for _, command := range []string{"/progress", "/status"} {
		u := InboundUpdate{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77, Kind: UpdateCommand, Command: command}
		w.workflowControlCommand(context.Background(), u, ChatRef{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77}, "owner", "corr")
		_, got := messages.last(t)
		if !strings.Contains(got, "WF-55") || strings.Contains(got, "Không có việc nào") {
			t.Fatalf("%s=%q", command, got)
		}
	}
}

// TC-F4 (REQ-6, REQ-8, REQ-11): terminal last work permits a new publish,
// while active work keeps the session busy.
func TestGD2SessionTerminalAllowsPublishButActiveRefuses(t *testing.T) {
	terminal := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 55, State: WorkSessionOpen}
	w, inbox, store, _, local, _, _, reader := gd2SessionWorker(&p6aModel{}, terminal)
	store.terminal[55] = true
	reader.details[55] = phase6BDetail(55, "ws", workflow.StateCompleted)
	gd2SessionRoute(t, w, inbox, "push", 601)
	if len(local.reqs) != 1 || local.reqs[0].Mode != "publish" || store.items["session"].CurrentExecutionID == 55 {
		t.Fatalf("terminal publish requests=%+v session=%+v", local.reqs, store.items["session"])
	}

	active := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 66, State: WorkSessionOpen}
	w2, inbox2, _, messages2, local2, _, _, reader2 := gd2SessionWorker(&p6aModel{}, active)
	reader2.details[66] = phase6BDetail(66, "ws", workflow.StateRunning)
	gd2SessionRoute(t, w2, inbox2, "push", 602)
	if _, got := messages2.last(t); got != msgSessionWait || len(local2.reqs) != 0 {
		t.Fatalf("active reply=%q requests=%+v", got, local2.reqs)
	}
}

// TC-F9 (REQ-5): interrupted and failed close jobs send their distinct fixed
// notices once, while interrupted non-close work keeps the generic notice.
func TestGD2SessionCloseFailureNoticeExactlyOnce(t *testing.T) {
	closePayload, _ := json.Marshal(localJobPayload{Mode: "close", Session: &SessionPayload{Key: "session"}, CloseNotice: &SessionCloseNotice{WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77}})
	closeJob := WorkerJob{ID: "close-failed", WorkspaceID: "ws", State: WorkerJobFailed, Payload: closePayload}

	for _, tc := range []struct {
		name    string
		session WorkSession
		readErr error
		want    string
	}{
		{
			name:    "closed session names preserved branch without done hint",
			session: WorkSession{ID: "session", WorkspaceID: "ws", State: WorkSessionClosed, Branch: "nexus/session-abc123"},
			want:    "Phiên đã tự đóng; worktree trên máy giữ phiên có thể vẫn còn, branch vẫn giữ: nexus/session-abc123.",
		},
		{
			name:    "closing session keeps done hint",
			session: WorkSession{ID: "session", WorkspaceID: "ws", State: WorkSessionClosing, Branch: "nexus/session-abc123"},
			want:    msgSessionCloseFailed,
		},
		{
			name:    "session read error keeps done hint",
			readErr: errors.New("session read failed"),
			want:    msgSessionCloseFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := &gd2SessionMessenger{}
			sessions := newGD2SessionStore()
			if tc.session.ID != "" {
				sessions.items[tc.session.ID] = tc.session
			}
			sessions.readErr = tc.readErr
			n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages, Sessions: sessions})
			n.handle(context.Background(), workerNotice{kind: WorkerChangeFinished, job: closeJob})
			if len(messages.text) != 1 || messages.text[0] != tc.want {
				t.Fatalf("messages=%q want=%q", messages.text, tc.want)
			}
			if tc.session.State == WorkSessionClosed && strings.Contains(messages.text[0], "/done") {
				t.Fatalf("closed session message contains /done: %q", messages.text[0])
			}
		})
	}

	t.Run("interrupted ignores closed session", func(t *testing.T) {
		messages := &gd2SessionMessenger{}
		sessions := newGD2SessionStore()
		sessions.items["session"] = WorkSession{ID: "session", WorkspaceID: "ws", State: WorkSessionClosed, Branch: "nexus/session-abc123"}
		n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages, Sessions: sessions})
		job := WorkerJob{ID: "close-interrupted", WorkspaceID: "ws", State: WorkerJobInterrupted, Payload: closePayload}
		n.handle(context.Background(), workerNotice{kind: WorkerChangeInterrupted, job: job})
		if len(messages.text) != 1 || messages.text[0] != msgSessionCloseInterrupted || strings.Contains(messages.text[0], "/done") {
			t.Fatalf("messages=%q", messages.text)
		}
	})

	t.Run("interrupted then failed", func(t *testing.T) {
		messages := &gd2SessionMessenger{}
		n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages})
		job := WorkerJob{ID: "close-retried", State: WorkerJobInterrupted, Payload: closePayload}
		n.handle(context.Background(), workerNotice{kind: WorkerChangeInterrupted, job: job})
		now := time.Now()
		job.State = WorkerJobFailed
		job.InterruptedAt = &now
		n.handle(context.Background(), workerNotice{kind: WorkerChangeFinished, job: job})
		if len(messages.text) != 2 || messages.text[0] != msgSessionCloseInterrupted || messages.text[1] != msgSessionCloseFailed {
			t.Fatalf("messages=%q", messages.text)
		}
	})

	t.Run("non-close interruption", func(t *testing.T) {
		messages := &gd2SessionMessenger{}
		routes := newB3Routes()
		n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages, Routes: routes})
		job := WorkerJob{ID: "run-interrupted", WorkspaceID: p4WS, ExecutionID: 41, State: WorkerJobInterrupted}
		n.handle(context.Background(), workerNotice{kind: WorkerChangeInterrupted, job: job})
		want := "WF-41: Máy local mất kết nối nên việc bị gián đoạn. Máy cũ có thể tiếp tục trong 24 giờ, hoặc chọn Thử lại / Huỷ."
		if len(messages.text) != 1 || messages.text[0] != want || messages.text[0] == msgSessionCloseInterrupted || messages.text[0] == msgSessionCloseFailed {
			t.Fatalf("messages=%q", messages.text)
		}
	})
}

// TC-24 (REQ-6): every accepted L6 phrase starts a session publish task when
// idle. A running session gets the exact wait reply and no write.
func TestGD2SessionPushPhrasesUsePublishRoute(t *testing.T) {
	for i, text := range []string{"push", "PUSH ĐI EM", "tạo PR giúp a", "mở pr nha", "đẩy lên", "push lên", "tạo pull request đi"} {
		model := &p6aModel{}
		session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", State: WorkSessionOpen}
		w, inbox, _, messages, local, _, _, _ := gd2SessionWorker(model, session)
		gd2SessionRoute(t, w, inbox, text, int64(500+i))
		_, got := messages.last(t)
		if len(local.reqs) != 1 || local.reqs[0].Mode != "publish" || local.reqs[0].SessionID != "session" || !strings.HasPrefix(got, "▶ Đang làm (WF-") {
			t.Fatalf("text=%q reply=%q reqs=%+v", text, got, local.reqs)
		}
	}
	model := &p6aModel{}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 66, State: WorkSessionOpen}
	w, inbox, _, messages, local, _, conv, reader := gd2SessionWorker(model, session)
	reader.details[66] = phase6BDetail(66, "ws", workflow.StateRunning)
	gd2SessionRoute(t, w, inbox, "push", 599)
	_, got := messages.last(t)
	if got != msgSessionWait || len(local.reqs) != 0 || len(conv.instructions[66]) != 0 {
		t.Fatalf("reply=%q local=%d instructions=%+v", got, len(local.reqs), conv.instructions[66])
	}
}

// TC-27 (REQ-6): actual notifier publish completion uses exact safe text for
// each terminal state and never exposes executor session ids.
func TestGD2SessionWorkerNotifierPublishResultText(t *testing.T) {
	for _, tc := range []struct {
		name, state, want string
		result            *WorkerResult
	}{
		{"success", WorkerJobSucceeded, "Đã đẩy nexus/session-x-abcdef · PR nháp: https://github.com/acme/api/pull/7", &WorkerResult{Branch: "nexus/session-x-abcdef", PRURL: "https://github.com/acme/api/pull/7", ExecutorSessionID: "raw-secret"}},
		{"failed", WorkerJobFailed, workerFailureText(&WorkerResult{ReasonCode: "tests_failed", Summary: "safe summary"}), &WorkerResult{ReasonCode: "tests_failed", Summary: "safe summary", ExecutorSessionID: "raw-secret"}},
		{"needs input", WorkerJobNeedsInput, workerFailureText(&WorkerResult{ReasonCode: "no_changes"}), &WorkerResult{ReasonCode: "no_changes", ExecutorSessionID: "raw-secret"}},
		{"interrupted", WorkerJobInterrupted, workerFailureText(&WorkerResult{ReasonCode: "lease_lost"}), &WorkerResult{ReasonCode: "lease_lost", ExecutorSessionID: "raw-secret"}},
		{"cancelled", WorkerJobCancelled, "WF-7: đã huỷ.", &WorkerResult{ExecutorSessionID: "raw-secret"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := &gd2SessionMessenger{}
			n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages})
			n.finished(context.Background(), LocalTaskRoute{Mode: "publish", WorkspaceID: "ws", IntegrationID: "tg", ChatID: 9, ThreadID: 77, Repo: "acme/api"}, WorkerJob{ExecutionID: 7, State: tc.state, Result: tc.result})
			_, got := messages.last(t)
			if got != tc.want || strings.Contains(got, "raw-secret") {
				t.Fatalf("got=%q want=%q", got, tc.want)
			}
		})
	}
}

// TC-30 (REQ-8): a queued job pinned to an offline device emits the session
// notice once for that job and records the job-specific notice key.
func TestGD2SessionPinnedOfflineNoticeIsSentOncePerJob(t *testing.T) {
	routes := newB3Routes()
	messages := &gd2SessionMessenger{}
	n := NewWorkerNotifier(WorkerNotifierDeps{Messenger: messages, Routes: routes, Devices: &gd2Workers{}})
	job := WorkerJob{ID: "job-7", WorkspaceID: p4WS, ExecutionID: 41, PinnedDeviceID: "device-offline", RequiredCapabilities: []string{CapabilitySession}}

	route := routes.route(41)
	n.queued(context.Background(), route, job)
	route = routes.route(41)
	n.queued(context.Background(), route, job)

	if route.WaitingNotice != workerNoticeOffline+":"+job.ID || len(messages.text) != 1 || messages.text[0] != "WF-41: "+msgSessionDeviceOffline {
		t.Fatalf("notice=%q messages=%q", route.WaitingNotice, messages.text)
	}
}

// gd2RunQueuedJob runs the one assistant job a session route queued.
func gd2RunQueuedJob(t *testing.T, w *InboxWorker) {
	t.Helper()
	select {
	case job := <-w.assistantJobs:
		w.assistantJob(context.Background(), job)
	default:
		t.Fatal("no assistant job was queued")
	}
}

func gd2SessionHistoryTexts(w *InboxWorker) []string {
	h, _ := w.d.Assistant.threadHistoryFor("ws", "tg", 9, 77)
	var out []string
	for _, m := range h.messagesForTurns(10) {
		out = append(out, m.Text)
	}
	return out
}

func gd2RequireNoSessionText(t *testing.T, logs *p6aLog, secrets ...string) {
	t.Helper()
	out := logs.String()
	for _, s := range append(secrets, "session:") {
		if s != "" && strings.Contains(out, s) {
			t.Fatalf("log leaks %q: %s", s, out)
		}
	}
}

// Regression for S4b (REQ-3, REQ-10): a session router answer or progress
// view is logged as one usage line and kept in the thread history.
func TestGD2SessionRouterAnswerAndProgressLogUsageAndHistory(t *testing.T) {
	const owner, reply = "owner-secret-1b7e", "reply-secret-5c2d"
	t.Run("answer", func(t *testing.T) {
		logs := p6aCaptureLog(t)
		model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeAnswer, "none", reply)}}}
		session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", State: WorkSessionOpen}
		w, inbox, _, messages, local, plans, _, _ := gd2SessionWorker(model, session)
		gd2SessionRoute(t, w, inbox, owner, 501)
		_, got := messages.last(t)
		line := logs.requireTurn(t, 1, routeAnswer, p6aFast)
		if got != reply || len(local.reqs) != 0 || plans.callCount() != 0 ||
			line["input_tokens"] != float64(10) || line["output_tokens"] != float64(2) ||
			line["cache_read_tokens"] != float64(3) || line["cache_write_tokens"] != float64(4) ||
			line["router_model"] != "" || line["router_input_tokens"] != float64(0) {
			t.Fatalf("reply=%q line=%v", got, line)
		}
		if h := gd2SessionHistoryTexts(w); len(h) != 2 || h[0] != owner || h[1] != reply {
			t.Fatalf("history=%q", h)
		}
		gd2RequireNoSessionText(t, logs, owner, reply)
	})
	t.Run("progress", func(t *testing.T) {
		logs := p6aCaptureLog(t)
		model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeProgress, "none", "")}}}
		session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", CurrentExecutionID: 55, State: WorkSessionOpen}
		w, inbox, _, messages, local, plans, _, reader := gd2SessionWorker(model, session)
		reader.details[55] = phase6BDetail(55, "ws", workflow.StateCompleted)
		gd2SessionRoute(t, w, inbox, owner, 502)
		_, got := messages.last(t)
		line := logs.requireTurn(t, 1, routeProgress, "")
		if !strings.Contains(got, "WF-55") || len(local.reqs) != 0 || plans.callCount() != 0 ||
			line["router_model"] != p6aFast || line["router_input_tokens"] != float64(10) || line["router_output_tokens"] != float64(2) {
			t.Fatalf("reply=%q line=%v", got, line)
		}
		if h := gd2SessionHistoryTexts(w); len(h) != 2 || h[0] != owner || h[1] != got {
			t.Fatalf("history=%q reply=%q", h, got)
		}
		gd2RequireNoSessionText(t, logs, owner)
	})
}

// Regression for S4b (REQ-3): start_work logs the router usage before the
// local task starts, so the router call is not lost.
func TestGD2SessionStartWorkLogsRouterUsage(t *testing.T) {
	const owner = "owner-secret-77aa"
	logs := p6aCaptureLog(t)
	model := &p6aModel{json: []p6aJSONStep{{resp: gd2Decision(routeStartWork, "small", "")}}}
	session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", State: WorkSessionOpen}
	w, inbox, _, _, local, plans, _, _ := gd2SessionWorker(model, session)
	gd2SessionRoute(t, w, inbox, owner, 503)
	line := logs.requireTurn(t, 1, routeStartWork, "")
	if len(local.reqs) != 1 || plans.callCount() != 0 || line["size"] != "small" || line["router_model"] != p6aFast ||
		line["router_input_tokens"] != float64(10) || line["router_output_tokens"] != float64(2) ||
		line["router_cache_read_tokens"] != float64(3) || line["router_cache_write_tokens"] != float64(4) {
		t.Fatalf("local=%d line=%v", len(local.reqs), line)
	}
	gd2RequireNoSessionText(t, logs, owner)
}

// Regression for S4b (REQ-3, REQ-10): a queued session work turn keeps the
// router metadata; a router error is work_fallback with the error code; the
// owner turn has no "size: " line for size none.
func TestGD2SessionQueuedTurnKeepsRouterMetadata(t *testing.T) {
	const owner = "owner-secret-93cd"
	cases := []struct {
		name      string
		step      p6aJSONStep
		route     string
		routerErr string
		in        float64
	}{
		{"work none", p6aJSONStep{resp: gd2Decision(routeWork, "none", "")}, routeWork, "", 10},
		{"router error", p6aJSONStep{err: errors.New("boom-secret")}, routeWorkFallback, routerErrProvider, 0},
		{"clarify without candidates", p6aJSONStep{resp: gd2Decision(routeClarify, "none", "anh nói rõ nhé")}, routeWorkFallback, routerErrBadIntent, 10},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := p6aCaptureLog(t)
			model := &p6aModel{json: []p6aJSONStep{tc.step}}
			session := WorkSession{ID: "session", WorkspaceID: "ws", ChatID: 9, ThreadID: 77, Repo: "acme/api", Branch: "nexus/session-x-abcdef", State: WorkSessionOpen}
			w, inbox, _, _, local, plans, _, _ := gd2SessionWorker(model, session)
			gd2SessionRoute(t, w, inbox, owner, int64(510+i))
			if len(local.reqs) != 0 || plans.callCount() != 0 {
				t.Fatalf("local=%d plans=%d", len(local.reqs), plans.callCount())
			}
			gd2RunQueuedJob(t, w)
			line := logs.requireTurn(t, 1, tc.route, p6aWork)
			if line["router_model"] != p6aFast || line["router_error"] != tc.routerErr || line["router_input_tokens"] != tc.in || line["size"] != "none" {
				t.Fatalf("line=%v", line)
			}
			if len(model.toolReqs) != 1 {
				t.Fatalf("tool requests=%d", len(model.toolReqs))
			}
			sent := fmt.Sprintf("%+v", model.toolReqs[0].Turns)
			if !strings.Contains(sent, owner) || strings.Contains(sent, "size: ") {
				t.Fatalf("owner turn=%q", sent)
			}
			gd2RequireNoSessionText(t, logs, owner, "boom-secret", "anh nói rõ nhé")
		})
	}
}
