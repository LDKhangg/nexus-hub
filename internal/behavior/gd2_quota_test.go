package behavior

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/domain"
)

type gd2Workers struct {
	WorkerAdmin
	devices []WorkerDevice
}

func (f *gd2Workers) ListDevices(context.Context, string) ([]WorkerDevice, error) {
	return append([]WorkerDevice(nil), f.devices...), nil
}

type gd2Telemetry struct{ records []WorkerTelemetryRecord }

func (f *gd2Telemetry) ListTelemetry(context.Context, string) ([]WorkerTelemetryRecord, error) {
	return append([]WorkerTelemetryRecord(nil), f.records...), nil
}

type gd2Profiles struct {
	ProfileStore
	profile Profile
}

func (f *gd2Profiles) GetProfile(context.Context, string) (Profile, error) { return f.profile, nil }

type gd2Usage struct {
	day       time.Time
	from, to  time.Time
	today     float64
	summaries []domain.LLMUsageSummary
}

func (f *gd2Usage) LLMCostForDay(_ context.Context, _ string, day time.Time) (float64, error) {
	f.day = day
	return f.today, nil
}
func (f *gd2Usage) LLMUsageForRange(_ context.Context, _ string, from, to time.Time) ([]domain.LLMUsageSummary, error) {
	f.from, f.to = from, to
	return append([]domain.LLMUsageSummary(nil), f.summaries...), nil
}

type gd2Requests struct {
	mu       sync.Mutex
	requests []QuotaRequest
	closed   map[int64]bool
	opens    []ChatRef
}

func (f *gd2Requests) OpenQuotaRequest(_ context.Context, workspaceID, deviceID string, chat ChatRef) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opens = append(f.opens, chat)
	for _, r := range f.requests {
		if !f.closed[r.ID] && r.WorkspaceID == workspaceID && r.DeviceID == deviceID && r.Chat == chat {
			return false, nil
		}
	}
	f.requests = append(f.requests, QuotaRequest{ID: int64(len(f.requests) + 1), WorkspaceID: workspaceID, DeviceID: deviceID, Chat: chat})
	return true, nil
}
func (f *gd2Requests) PendingQuotaRequests(context.Context, time.Time) ([]QuotaRequest, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []QuotaRequest
	for _, r := range f.requests {
		if !f.closed[r.ID] {
			out = append(out, r)
		}
	}
	return out, nil
}
func (f *gd2Requests) CloseQuotaRequest(_ context.Context, id int64, answered bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed == nil {
		f.closed = map[int64]bool{}
	}
	f.closed[id] = true
	return nil
}
func (f *gd2Requests) DeviceHasOpenQuotaRequest(context.Context, string, time.Time) (bool, error) {
	return false, nil
}

type gd2Messenger struct {
	Messenger
	mu       sync.Mutex
	messages []OutMessage
	onSend   func()
}

func (m *gd2Messenger) SendMessage(_ context.Context, _ ChatRef, out OutMessage) (int64, error) {
	if m.onSend != nil {
		m.onSend()
	}
	m.mu.Lock()
	m.messages = append(m.messages, out)
	m.mu.Unlock()
	return int64(len(m.messages)), nil
}

func TestGD2QuotaCommandFreshExactTimezoneAndUTCSpend(t *testing.T) {
	now := time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)
	seen := now.Add(-30 * time.Second)
	sessionReset := time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC)
	weeklyReset := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)
	leftSession, leftWeekly := int64(75), int64(20)
	workers := &gd2Workers{devices: []WorkerDevice{{ID: "d1", Name: "Mac", State: "idle", LastSeenAt: &seen}}}
	tel := &gd2Telemetry{records: []WorkerTelemetryRecord{{DeviceID: "d1", Snapshot: WorkerTelemetry{State: "idle", Executor: "claude", ClaudeSessionLeftPct: &leftSession, ClaudeSessionResetAt: &sessionReset, ClaudeWeeklyLeftPct: &leftWeekly, ClaudeWeeklyResetAt: &weeklyReset, ClaudeSeenAt: &seen}}}}
	usage := &gd2Usage{today: 1.25, summaries: []domain.LLMUsageSummary{{Model: "cheap", CostUSD: 2}, {Model: "expensive", CostUSD: 5}}}
	w := NewInboxWorker(InboxDeps{Workers: workers, WorkerTelemetry: tel, Profiles: &gd2Profiles{profile: Profile{Timezone: "Asia/Ho_Chi_Minh"}}, QuotaUsage: usage, QuotaRequests: &gd2Requests{}}, InboxSettings{LLMDailyBudgetUSD: 10})
	w.now = func() time.Time { return now }
	got, err := w.quotaCommand(context.Background(), "ws", ChatRef{WorkspaceID: "ws", IntegrationID: "i", ChatID: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"📊 Quota — 29/11 16:30 (Asia/Ho_Chi_Minh)", "Mac (cập nhật vừa xong)", "5 giờ: dùng 25%   reset 18:00", "7 ngày: dùng 80%   reset 03/12 01:00", "Hôm nay (UTC): $1.25 / $10.00", "Tháng 11 (UTC): $7.00 — expensive $5.00 · cheap $2.00"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if usage.day.Location() != time.UTC || usage.from != (time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)) || !usage.to.Equal(now) {
		t.Fatalf("usage range day=%v from=%v to=%v", usage.day, usage.from, usage.to)
	}
	if !strings.Contains(w.helpText(context.Background(), "ws"), "/quota: hạn mức Claude và chi phí API") {
		t.Fatal("help omitted quota command")
	}
}

func TestGD2QuotaCommandRefreshesOnlyEligibleClaudeDevices(t *testing.T) {
	now := time.Date(2026, 11, 29, 9, 30, 0, 0, time.UTC)
	online := now.Add(-time.Second)
	offline := now.Add(-10 * time.Minute)
	stale := now.Add(-time.Hour)
	devices := []WorkerDevice{
		{ID: "idle", Name: "Idle", State: "idle", LastSeenAt: &online},
		{ID: "busy", Name: "Busy", State: "busy", LastSeenAt: &online},
		{ID: "off", Name: "Off", State: "idle", LastSeenAt: &offline},
		{ID: "open", Name: "OpenCode", State: "idle", LastSeenAt: &online},
		{ID: "none", Name: "No data", State: "idle", LastSeenAt: &online},
	}
	records := []WorkerTelemetryRecord{
		{DeviceID: "idle", Snapshot: WorkerTelemetry{State: "idle", Executor: "claude", ClaudeSeenAt: &stale}},
		{DeviceID: "busy", Snapshot: WorkerTelemetry{State: "busy", Executor: "claude", ClaudeSeenAt: &stale}},
		{DeviceID: "off", Snapshot: WorkerTelemetry{State: "idle", Executor: "claude", ClaudeSeenAt: &stale}},
		{DeviceID: "open", Snapshot: WorkerTelemetry{State: "idle", Executor: "opencode", ClaudeSeenAt: &stale}},
	}
	requests := &gd2Requests{}
	w := NewInboxWorker(InboxDeps{Workers: &gd2Workers{devices: devices}, WorkerTelemetry: &gd2Telemetry{records: records}, Profiles: &gd2Profiles{profile: Profile{Timezone: "Bad/Zone"}}, QuotaUsage: &gd2Usage{}, QuotaRequests: requests}, InboxSettings{})
	w.now = func() time.Time { return now }
	chat1 := ChatRef{WorkspaceID: "ws", IntegrationID: "i", ChatID: 1}
	got, err := w.quotaCommand(context.Background(), "ws", chat1)
	if err != nil {
		t.Fatal(err)
	}
	if len(requests.opens) != 1 || requests.opens[0] != chat1 || !strings.Contains(got, "Đang lấy số mới từ Idle…") || !strings.Contains(got, "Busy đang chạy việc") || !strings.Contains(got, "Off đang offline") || strings.Contains(got, "OpenCode") || strings.Contains(got, "No data") {
		t.Fatalf("opens=%+v reply:\n%s", requests.opens, got)
	}
	chat2 := ChatRef{WorkspaceID: "ws", IntegrationID: "i", ChatID: 2}
	_, _ = w.quotaCommand(context.Background(), "ws", chat1)
	_, _ = w.quotaCommand(context.Background(), "ws", chat2)
	if len(requests.requests) != 2 {
		t.Fatalf("requests=%+v", requests.requests)
	}
}

func TestGD2QuotaFollowUpClosesBeforeSendAndExpiresWithoutMessage(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	seen := now
	requests := &gd2Requests{requests: []QuotaRequest{
		{ID: 1, WorkspaceID: "ws", DeviceID: "d", Chat: ChatRef{ChatID: 1}, RequestedAt: now.Add(-time.Minute)},
		{ID: 2, WorkspaceID: "ws", DeviceID: "d", Chat: ChatRef{ChatID: 2}, RequestedAt: now.Add(-2 * time.Minute)},
	}}
	messenger := &gd2Messenger{}
	messenger.onSend = func() {
		requests.mu.Lock()
		closed := requests.closed[1]
		requests.mu.Unlock()
		if !closed {
			t.Error("follow-up sent before persistent close")
		}
	}
	q := &QuotaFollowUp{
		Requests: requests, Workers: &gd2Workers{devices: []WorkerDevice{{ID: "d", Name: "Laptop", LastSeenAt: &seen}}},
		Telemetry: &gd2Telemetry{records: []WorkerTelemetryRecord{{DeviceID: "d", Snapshot: WorkerTelemetry{State: "idle", Executor: "claude", ClaudeSeenAt: &seen}}}},
		Profiles:  &gd2Profiles{profile: Profile{Timezone: "UTC"}}, Messenger: messenger, Now: func() time.Time { return now },
	}
	q.check(context.Background())
	if !requests.closed[1] || !requests.closed[2] || len(messenger.messages) != 1 || !strings.HasPrefix(messenger.messages[0].Text, "Số mới:\n") {
		t.Fatalf("closed=%v messages=%+v", requests.closed, messenger.messages)
	}
	q2 := *q
	q2.check(context.Background())
	if len(messenger.messages) != 1 {
		t.Fatalf("restart duplicated follow-up: %+v", messenger.messages)
	}
}

func TestGD2QuotaTextUsesFixedLabelsAndKnownResetOnly(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	left := int64(40)
	secret := "INJECT token-ghp_SECRET /home/owner"
	text := quotaDeviceBlock(WorkerDeviceInfo{Name: "Laptop", Telemetry: &WorkerTelemetry{State: "idle", Executor: secret, ExecutorVersion: secret, ClaudeSessionLeftPct: &left}}, time.UTC, now)
	if strings.Contains(text, secret) || !strings.Contains(text, "5 giờ: dùng 60%   reset chưa rõ") || !strings.Contains(text, "7 ngày: chưa rõ") {
		t.Fatalf("unsafe quota text %q", text)
	}
}
