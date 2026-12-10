package behavior

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSettingsStore is an in-memory WorkerSettingsStore that applies the real
// WorkerSettings rules, like the storage adapter does.
type fakeSettingsStore struct {
	mu      sync.Mutex
	devices map[string]WorkerDevice
	set     map[string]WorkerSettings
	calls   []string // "name|code|value|actor"
}

func newFakeSettingsStore(devs ...WorkerDevice) *fakeSettingsStore {
	f := &fakeSettingsStore{devices: map[string]WorkerDevice{}, set: map[string]WorkerSettings{}}
	for _, d := range devs {
		if d.RevokedAt == nil {
			f.devices[d.Name] = d
		}
	}
	return f
}

func (f *fakeSettingsStore) DeviceSettings(_ context.Context, _, name string) (WorkerDevice, WorkerSettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.devices[name]
	if !ok {
		return WorkerDevice{}, WorkerSettings{}, ErrWorkerDeviceNotFound
	}
	return d, f.set[name], nil
}

func (f *fakeSettingsStore) SetDeviceSetting(_ context.Context, _, name, code string, value *string, actor string) (*string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := "<nil>"
	if value != nil {
		v = *value
	}
	f.calls = append(f.calls, name+"|"+code+"|"+v+"|"+actor)
	if _, ok := f.devices[name]; !ok {
		return nil, ErrWorkerDeviceNotFound
	}
	st := f.set[name]
	var old *string
	if o, ok := st.Get(code); ok {
		old = &o
	}
	if value != nil {
		if err := st.Set(code, *value); err != nil {
			return nil, err
		}
	} else {
		st.Unset(code)
	}
	f.set[name] = st
	return old, nil
}

type fakeTelemetry struct {
	recs []WorkerTelemetryRecord
	err  error
}

func (f fakeTelemetry) ListTelemetry(context.Context, string) ([]WorkerTelemetryRecord, error) {
	return f.recs, f.err
}

// settingsCmd runs "/worker <args>" through the inbox worker and returns the
// reply text and outcome code.
func settingsCmd(t *testing.T, admin WorkerAdmin, store WorkerSettingsStore, tel WorkerTelemetryReader, args string) (string, string) {
	t.Helper()
	m := &captureMessenger{}
	d := InboxDeps{Messenger: m, WorkerSettings: store}
	if admin != nil {
		d.Workers = admin
	}
	if tel != nil {
		d.WorkerTelemetry = tel
	}
	w := NewInboxWorker(d, InboxSettings{})
	out := w.dispatch(context.Background(), InboundUpdate{
		WorkspaceID: "ws", IntegrationID: "bot", ChatID: 5, Kind: UpdateCommand, Command: "/worker", Args: args,
	}, "corr")
	if len(m.texts) != 1 {
		t.Fatalf("want one reply, got %v", m.texts)
	}
	return m.texts[0], out.code
}

func settingsDevice(name string, features ...string) WorkerDevice {
	seen := time.Now()
	return WorkerDevice{ID: "id-" + name, WorkspaceID: "ws", Name: name, LastSeenAt: &seen, CreatedAt: seen, Features: features}
}

func settingsFixture(devs ...WorkerDevice) (*fakeWorkerAdmin, *fakeSettingsStore) {
	return &fakeWorkerAdmin{devices: devs}, newFakeSettingsStore(devs...)
}

// TC-21 (REQ-3): no devices, one device, several devices (revoked skipped).
func TestWorkerConfigNoNameDeviceCounts(t *testing.T) {
	admin, store := settingsFixture()
	if text, _ := settingsCmd(t, admin, store, nil, "config"); text != msgWorkerNoDevices {
		t.Fatalf("zero devices: %q", text)
	}
	pc, nb := settingsDevice("pc", FeatureSettings), settingsDevice("nb", FeatureSettings)
	now := time.Now()
	gone := settingsDevice("old")
	gone.RevokedAt = &now
	admin, store = settingsFixture(pc)
	text, _ := settingsCmd(t, admin, store, nil, "config")
	if !strings.Contains(text, "pc") || strings.Count(text, "🖥") != 1 {
		t.Fatalf("one device: %q", text)
	}
	admin, store = settingsFixture(pc, nb, gone)
	text, _ = settingsCmd(t, admin, store, nil, "config")
	if strings.Count(text, "🖥") != 2 || !strings.Contains(text, "pc") || !strings.Contains(text, "nb") || strings.Contains(text, "old") {
		t.Fatalf("several devices: %q", text)
	}
	text, _ = settingsCmd(t, admin, store, nil, "config nb")
	if strings.Count(text, "🖥") != 1 || !strings.Contains(text, "nb") || strings.Contains(text, "pc") {
		t.Fatalf("named device: %q", text)
	}
}

// TC-22 (REQ-3): value sources hub, máy, theo worker.yaml.
func TestWorkerConfigShowsSources(t *testing.T) {
	pc := settingsDevice("pc", FeatureSettings)
	admin, store := settingsFixture(pc)
	store.set["pc"] = WorkerSettings{MaxTurns: wsInt(30), WallMinutes: wsInt(10)}
	tel := fakeTelemetry{recs: []WorkerTelemetryRecord{{DeviceID: pc.ID, Snapshot: WorkerTelemetry{
		State: "idle", LocalSettings: &WorkerSettings{MaxTurns: wsInt(99), ClaudeModel: wsStr("local-model")},
	}}}}
	text, _ := settingsCmd(t, admin, store, tel, "config pc")
	for _, want := range []string{
		"limits.max_turns: 30 (hub)", "limits.wall_minutes: 10 (hub)", "claude.model: local-model (máy)",
		"opencode.model: theo worker.yaml", "limits.max_changed_lines: theo worker.yaml",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "99") {
		t.Fatalf("local value shown although hub value wins:\n%s", text)
	}
	last := -1
	for _, k := range WorkerSettingKeys {
		i := strings.Index(text, k+":")
		if i <= last {
			t.Fatalf("keys not in fixed order:\n%s", text)
		}
		last = i
	}
}

// TC-23 (REQ-3): unused-model marker by executor; old worker notice.
func TestWorkerConfigExecutorAndOldFeatures(t *testing.T) {
	pc := settingsDevice("pc", FeatureSettings)
	old := settingsDevice("old")
	admin, store := settingsFixture(pc, old)
	tel := fakeTelemetry{recs: []WorkerTelemetryRecord{
		{DeviceID: pc.ID, Snapshot: WorkerTelemetry{State: "idle", Executor: "opencode"}},
		{DeviceID: old.ID, Snapshot: WorkerTelemetry{State: "idle", Executor: "claude"}},
	}}
	text, _ := settingsCmd(t, admin, store, tel, "config pc")
	if !strings.Contains(text, "claude.model: theo worker.yaml · không dùng") || strings.Contains(text, "opencode.model: theo worker.yaml · không dùng") {
		t.Fatalf("opencode executor:\n%s", text)
	}
	if strings.Contains(text, "Máy chưa cập nhật") {
		t.Fatalf("current worker flagged old:\n%s", text)
	}
	text, _ = settingsCmd(t, admin, store, tel, "config old")
	if !strings.Contains(text, "opencode.model: theo worker.yaml · không dùng") || strings.Contains(text, "claude.model: theo worker.yaml · không dùng") {
		t.Fatalf("claude executor:\n%s", text)
	}
	if !strings.Contains(text, "Máy chưa cập nhật") {
		t.Fatalf("old worker not flagged:\n%s", text)
	}
}

// TC-24 (REQ-3): wrong device, extra args, nil store, telemetry failure.
func TestWorkerConfigErrorsAndFallbacks(t *testing.T) {
	pc := settingsDevice("pc", FeatureSettings)
	admin, store := settingsFixture(pc)
	if text, _ := settingsCmd(t, admin, store, nil, "config nope"); text != "Không có máy nope." {
		t.Fatalf("unknown device: %q", text)
	}
	if text, code := settingsCmd(t, admin, store, nil, "config pc extra"); code != "usage" || !strings.Contains(text, "/worker config") {
		t.Fatalf("extra arg: %q %q", text, code)
	}
	if text, code := settingsCmd(t, admin, nil, nil, "config"); code != "not_available" || text != msgNotAvailable {
		t.Fatalf("nil store: %q %q", text, code)
	}
	text, _ := settingsCmd(t, admin, store, fakeTelemetry{err: errors.New("pq: password=hunter2")}, "config pc")
	if !strings.Contains(text, "limits.max_turns") || strings.Contains(text, "hunter2") {
		t.Fatalf("telemetry failure: %q", text)
	}
}

// TC-25 (REQ-4): exact reply texts for set.
func TestWorkerSetReplyTexts(t *testing.T) {
	admin, store := settingsFixture(settingsDevice("pc", FeatureSettings))
	cases := []struct{ args, want string }{
		{"set pc limits.max_turns 30", "limits.max_turns: chưa đặt → 30. Áp dụng từ job tiếp theo."},
		{"set pc limits.max_turns 40", "limits.max_turns: 30 → 40. Áp dụng từ job tiếp theo."},
		{"set pc limits.max_turns 40", "limits.max_turns đã là 40."},
		{"set pc claude.model claude-opus-4-5", "claude.model: chưa đặt → claude-opus-4-5. Áp dụng từ job tiếp theo."},
	}
	for _, c := range cases {
		if text, code := settingsCmd(t, admin, store, nil, c.args); text != c.want || code == "usage" {
			t.Fatalf("%q: %q (code %q)", c.args, text, code)
		}
	}
	st := store.set["pc"]
	if got, _ := st.Get("limits_max_turns"); got != "40" {
		t.Fatalf("stored %q", got)
	}
}

// TC-26 (REQ-4): typos and probing never reach storage and say what is wrong.
func TestWorkerSetErrorPaths(t *testing.T) {
	admin, store := settingsFixture(settingsDevice("pc", FeatureSettings))
	for _, key := range []string{"tools", "claude.shell.allowed_domains", "limits.max_turn", "LIMITS.MAX_TURNS"} {
		text, _ := settingsCmd(t, admin, store, nil, "set pc "+key+" 5")
		for _, k := range WorkerSettingKeys {
			if !strings.Contains(text, k) {
				t.Fatalf("key %q: reply lacks %s: %q", key, k, text)
			}
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("bad key reached the store: %v", store.calls)
	}
	for _, v := range []string{"99999", "abc", "-1", "+5", "1e3", "0"} {
		text, _ := settingsCmd(t, admin, store, nil, "set pc limits.max_turns "+v)
		if !strings.Contains(text, "limits.max_turns") || !strings.Contains(text, "1000") {
			t.Fatalf("value %q: %q", v, text)
		}
	}
	if text, _ := settingsCmd(t, admin, store, nil, "set pc claude.model bad;model"); !strings.Contains(text, "tên model không hợp lệ") {
		t.Fatalf("model error: %q", text)
	}
	if !store.set["pc"].IsZero() {
		t.Fatalf("an invalid command stored a value: %+v", store.set["pc"])
	}
	if text, _ := settingsCmd(t, admin, store, nil, "set ghost limits.max_turns 5"); text != "Không có máy ghost." {
		t.Fatalf("unknown device: %q", text)
	}
	if text, _ := settingsCmd(t, admin, store, nil, "unset ghost limits.max_turns"); text != "Không có máy ghost." {
		t.Fatalf("unknown device unset: %q", text)
	}
	before := len(store.calls)
	for _, args := range []string{"set", "set pc", "set pc limits.max_turns", "set pc limits.max_turns 5 6", "unset", "unset pc", "unset pc limits.max_turns 5"} {
		if text, code := settingsCmd(t, admin, store, nil, args); code != "usage" || !strings.Contains(text, "/worker set") {
			t.Fatalf("%q: %q %q", args, text, code)
		}
	}
	if len(store.calls) != before {
		t.Fatal("malformed command reached the store")
	}
}

// TC-27 (REQ-5): unset reply, same reply when nothing was set, usage text.
func TestWorkerUnsetReplyAndUsage(t *testing.T) {
	admin, store := settingsFixture(settingsDevice("pc", FeatureSettings))
	settingsCmd(t, admin, store, nil, "set pc limits.max_turns 30")
	want := "limits.max_turns: bỏ cài đặt hub, dùng worker.yaml."
	for i := 0; i < 2; i++ {
		if text, _ := settingsCmd(t, admin, store, nil, "unset pc limits.max_turns"); text != want {
			t.Fatalf("round %d: %q", i, text)
		}
	}
	if !store.set["pc"].IsZero() {
		t.Fatal("value still set")
	}
	text, code := settingsCmd(t, admin, store, nil, "frobnicate")
	if code != "usage" {
		t.Fatalf("code %q", code)
	}
	for _, w := range []string{"/worker config", "/worker set", "/worker unset"} {
		if !strings.Contains(text, w) {
			t.Fatalf("usage lacks %q: %q", w, text)
		}
	}
}

// TC-28 (REQ-5): same gate as enroll (no worker admin wired: not available)
// and the actor is the chat identity.
func TestWorkerSettingsCommandsAuthorizedLikeEnroll(t *testing.T) {
	_, store := settingsFixture(settingsDevice("pc", FeatureSettings))
	for _, args := range []string{"enroll", "config", "set pc limits.max_turns 5", "unset pc limits.max_turns"} {
		text, code := settingsCmd(t, nil, store, nil, args)
		if code != "not_available" || text != msgNotAvailable {
			t.Fatalf("%q without worker admin: %q %q", args, text, code)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("store called without the gate: %v", store.calls)
	}
	admin := &fakeWorkerAdmin{devices: []WorkerDevice{settingsDevice("pc", FeatureSettings)}}
	settingsCmd(t, admin, store, nil, "set pc limits.max_turns 5")
	settingsCmd(t, admin, store, nil, "unset pc limits.max_turns")
	want := []string{"pc|limits_max_turns|5|telegram:5", "pc|limits_max_turns|<nil>|telegram:5"}
	if strings.Join(store.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("calls %v want %v", store.calls, want)
	}
}

// TC-29 (REQ-4, REQ-5): set/unset replies stay under 400 runes and show no
// internal error text, even for odd input.
func TestWorkerSettingsRepliesShortAndClean(t *testing.T) {
	admin, store := settingsFixture(settingsDevice("pc", FeatureSettings))
	inputs := []string{
		"set pc claude.model mô-hình", "set pc claude.model 😀", "set pc limits.max_turns " + strings.Repeat("9", 500),
		"set pc claude.model " + strings.Repeat("a", 500), "set pc limits.max_turns 5", "unset pc limits.max_turns",
		"set pc " + strings.Repeat("k", 300) + " 1", "unset pc tools",
	}
	for _, args := range inputs {
		text, _ := settingsCmd(t, admin, store, nil, args)
		if n := len([]rune(text)); n >= 400 {
			t.Fatalf("%.40q: reply is %d runes", args, n)
		}
		if strings.Contains(text, "ErrInvalid") || strings.Contains(text, "behavior:") || strings.Contains(text, "invalid:") {
			t.Fatalf("internal error text leaked: %q", text)
		}
	}
	st := store.set["pc"]
	if bad := st.Invalid(); len(bad) > 0 {
		t.Fatalf("invalid values stored: %v", bad)
	}
}
