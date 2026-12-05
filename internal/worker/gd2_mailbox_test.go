package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// GĐ2 P3b mailbox tests (REQ-7): serveMailbox and jobHelper with fakes.

const mbWait = 10 * time.Second

type mbReply struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
}

func mbDir(t *testing.T) string { return filepath.Join(t.TempDir(), "nexus") }

func mbStart(t *testing.T, dir string, h helperHandler) func() {
	t.Helper()
	stop, err := serveMailbox(context.Background(), dir, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	return stop
}

const mbID = "0123456789abcdef"

func mbPut(t *testing.T, dir, id string, body []byte) {
	t.Helper()
	tmp := filepath.Join(dir, "req-"+id+".json.tmp")
	if err := os.WriteFile(tmp, body, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "req-"+id+".json")); err != nil {
		t.Fatal(err)
	}
}

func mbReq(cmd, arg string) []byte {
	b, _ := json.Marshal(map[string]string{"cmd": cmd, "arg": arg})
	return b
}

func mbWaitReply(t *testing.T, dir, id string) mbReply {
	t.Helper()
	p := filepath.Join(dir, "resp-"+id+".json")
	deadline := time.Now().Add(mbWait)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(p); err == nil {
			var r mbReply
			if err := json.Unmarshal(b, &r); err != nil {
				t.Fatalf("reply not JSON: %q", b)
			}
			return r
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no reply %s", p)
	return mbReply{}
}

func mbAsk(t *testing.T, dir, id string, body []byte) mbReply {
	t.Helper()
	mbPut(t, dir, id, body)
	return mbWaitReply(t, dir, id)
}

type fakeHandler struct {
	mu    sync.Mutex
	calls []string
	fn    func(ctx context.Context, cmd, arg string) (string, bool)
}

func (f *fakeHandler) Handle(ctx context.Context, cmd, arg string) (string, bool) {
	f.mu.Lock()
	f.calls = append(f.calls, cmd+"|"+arg)
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return "pong", true
	}
	return fn(ctx, cmd, arg)
}

func (f *fakeHandler) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type fakeSessionHub struct {
	jobHub
	ciText string
	ciErr  error
	sayErr error
	mu2    sync.Mutex
	says   []string
	leases []string
}

func (h *fakeSessionHub) CI(_ context.Context, jobID, lease string) (string, error) {
	h.mu2.Lock()
	h.leases = append(h.leases, jobID+"/"+lease)
	h.mu2.Unlock()
	return h.ciText, h.ciErr
}

func (h *fakeSessionHub) Say(_ context.Context, jobID, lease, text string) error {
	h.mu2.Lock()
	h.says = append(h.says, text)
	h.leases = append(h.leases, jobID+"/"+lease)
	h.mu2.Unlock()
	return h.sayErr
}

type fakeTasks struct {
	task ClickUpTask
	err  error
	ids  []string
}

func (f *fakeTasks) FetchTask(_ context.Context, id string) (ClickUpTask, error) {
	f.ids = append(f.ids, id)
	return f.task, f.err
}

func newJobHelperFor(h Hub, tf TaskFetcher, logf func(string, ...any)) *jobHelper {
	return &jobHelper{hub: h, task: tf, jobID: "job-1", logf: logf, token: func() string { return "lease-A" }}
}

// H1
func TestMailbox_CIRoundTrip(t *testing.T) {
	hub := &fakeSessionHub{ciText: "CI: ok (3 checks)"}
	dir := mbDir(t)
	mbStart(t, dir, newJobHelperFor(hub, nil, nil))
	r := mbAsk(t, dir, mbID, mbReq("ci", ""))
	if !r.OK || r.Text != "CI: ok (3 checks)" {
		t.Fatalf("reply %+v", r)
	}
	if len(hub.leases) != 1 || hub.leases[0] != "job-1/lease-A" {
		t.Fatalf("hub saw %v", hub.leases)
	}
}

// H2, H3, H4
func TestMailbox_SayOutcomes(t *testing.T) {
	cases := []struct {
		name string
		err  error
		ok   bool
		text string
	}{
		{"H2 ok", nil, true, "Đã gửi."},
		{"H3 limit", ErrSayLimit, false, "Đã gửi đủ 5 tin cho việc này."},
		{"H4 conflict", ErrHelperConflict, false, "Không gọi được hub lúc này."},
		{"H4 other", errors.New("boom secret-detail"), false, "Không gọi được hub lúc này."},
	}
	for _, c := range cases {
		hub := &fakeSessionHub{sayErr: c.err}
		dir := mbDir(t)
		stop := mbStart(t, dir, newJobHelperFor(hub, nil, nil))
		r := mbAsk(t, dir, mbID, mbReq("say", "hello owner"))
		stop()
		if r.OK != c.ok || r.Text != c.text {
			t.Errorf("%s: %+v", c.name, r)
		}
		if len(hub.says) != 1 || hub.says[0] != "hello owner" {
			t.Errorf("%s: hub says %v", c.name, hub.says)
		}
	}
	hub := &fakeSessionHub{ciErr: ErrHelperConflict}
	dir := mbDir(t)
	mbStart(t, dir, newJobHelperFor(hub, nil, nil))
	if r := mbAsk(t, dir, mbID, mbReq("ci", "")); r.OK || r.Text != "Không gọi được hub lúc này." {
		t.Errorf("H4 ci conflict: %+v", r)
	}
}

// H5
func TestMailbox_TaskRendersFields(t *testing.T) {
	long := strings.Repeat("d", 2000)
	var comments []string
	for i := 1; i <= 5; i++ {
		comments = append(comments, fmt.Sprintf("c%d-%s", i, strings.Repeat("x", 400)))
	}
	tf := &fakeTasks{task: ClickUpTask{ID: "AB-1", Name: "Fix login", Status: "open", URL: "https://app.clickup.com/t/AB-1", Description: long, Comments: comments}}
	dir := mbDir(t)
	mbStart(t, dir, newJobHelperFor(&fakeSessionHub{}, tf, nil))
	r := mbAsk(t, dir, mbID, mbReq("task", "AB-1"))
	if !r.OK || len(tf.ids) != 1 || tf.ids[0] != "AB-1" {
		t.Fatalf("reply %+v ids %v", r, tf.ids)
	}
	for _, want := range []string{"Fix login", "open", "https://app.clickup.com/t/AB-1"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("reply lacks %q", want)
		}
	}
	if strings.Contains(r.Text, strings.Repeat("d", 1501)) || !strings.Contains(r.Text, strings.Repeat("d", 1400)) {
		t.Errorf("description not clipped to 1500 runes")
	}
	if strings.Contains(r.Text, "c1-") || strings.Contains(r.Text, "c2-") || !strings.Contains(r.Text, "c3-") || !strings.Contains(r.Text, "c5-") {
		t.Errorf("not the last 3 comments")
	}
	if strings.Contains(r.Text, strings.Repeat("x", 301)) {
		t.Errorf("comment not clipped to 300 runes")
	}
	if len(r.Text) > helperMaxReply {
		t.Errorf("reply %d bytes", len(r.Text))
	}
}

// H6, H7
func TestMailbox_TaskErrors(t *testing.T) {
	dir := mbDir(t)
	mbStart(t, dir, newJobHelperFor(&fakeSessionHub{}, nil, nil))
	if r := mbAsk(t, dir, mbID, mbReq("task", "AB-1")); r.OK || r.Text != "Chưa cấu hình ClickUp trên máy worker." {
		t.Errorf("H6 %+v", r)
	}
	tf := &fakeTasks{task: ClickUpTask{Name: "n"}}
	dir2 := mbDir(t)
	mbStart(t, dir2, newJobHelperFor(&fakeSessionHub{}, tf, nil))
	n := 0
	for _, bad := range []string{"../x", "a b", "", "http://evil.example/nothing", "ftp://x/t/AB-1", strings.Repeat("a", 65), "AB-1;rm"} {
		n++
		if r := mbAsk(t, dir2, fmt.Sprintf("%016x", n), mbReq("task", bad)); r.OK || r.Text != "Lệnh không hợp lệ." {
			t.Errorf("H7 %q: %+v", bad, r)
		}
	}
	if len(tf.ids) != 0 {
		t.Errorf("H7 fetcher called with %v", tf.ids)
	}
	for i, u := range []string{"https://app.clickup.com/t/123/ABC-1", "https://app.clickup.com/t/ABC-1?x=1", "ABC-1"} {
		if r := mbAsk(t, dir2, fmt.Sprintf("%016x", 100+i), mbReq("task", u)); !r.OK {
			t.Errorf("H7 good %q: %+v", u, r)
		}
	}
	if len(tf.ids) != 3 || tf.ids[0] != "ABC-1" || tf.ids[1] != "ABC-1" || tf.ids[2] != "ABC-1" {
		t.Errorf("H7 parsed ids %v", tf.ids)
	}
	tf.err = errors.New("clickup 500 token=secret")
	if r := mbAsk(t, dir2, fmt.Sprintf("%016x", 200), mbReq("task", "ABC-1")); r.OK || r.Text != "Không đọc được task ClickUp." {
		t.Errorf("task fetch error: %+v", r)
	}
}

// H8
func TestMailbox_UnknownCommand(t *testing.T) {
	dir := mbDir(t)
	mbStart(t, dir, newJobHelperFor(&fakeSessionHub{}, nil, nil))
	for i, c := range []string{"", "rm", "CI", "ci; ls", "shell"} {
		if r := mbAsk(t, dir, fmt.Sprintf("%016x", i+1), mbReq(c, "")); r.OK || r.Text != "Lệnh không hợp lệ." {
			t.Errorf("cmd %q: %+v", c, r)
		}
	}
}

// H9: a symlink planted where the reply temp file goes is not followed.
func TestMailbox_ReplySymlinkNotFollowed(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("precious"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := mbDir(t)
	mbStart(t, dir, &fakeHandler{})
	if err := os.Symlink(victim, filepath.Join(dir, "resp-"+mbID+".json.tmp")); err != nil {
		t.Fatal(err)
	}
	mbPut(t, dir, mbID, mbReq("ci", ""))
	time.Sleep(1500 * time.Millisecond) // several poll ticks
	got, _ := os.ReadFile(victim)
	if string(got) != "precious" {
		t.Fatalf("victim overwritten: %q", got)
	}
}

// H10, H11
func TestMailbox_RequestSymlinksNotRead(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(secret, mbReq("ci", "SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &fakeHandler{}
	dir := mbDir(t)
	mbStart(t, dir, h)
	if err := os.Symlink(secret, filepath.Join(dir, "req-"+mbID+".json")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	if h.count() != 0 {
		t.Fatalf("H10 handler ran on a symlinked request: %v", h.calls)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("H10 target damaged: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "req-"+mbID+".json")); !os.IsNotExist(err) {
		t.Errorf("H10 link not dropped: %v", err)
	}
	// H11: a planted .work symlink is never read or written through.
	id2 := "fedcba9876543210"
	if err := os.Symlink(secret, filepath.Join(dir, "req-"+id2+".work")); err != nil {
		t.Fatal(err)
	}
	mbPut(t, dir, id2, mbReq("ci", ""))
	time.Sleep(1200 * time.Millisecond)
	if b, _ := os.ReadFile(secret); string(b) != string(mbReq("ci", "SECRET")) {
		t.Errorf("H11 target modified: %q", b)
	}
	for _, c := range h.calls {
		if strings.Contains(c, "SECRET") {
			t.Errorf("H11 handler saw secret: %v", h.calls)
		}
	}
}

// H12
func TestMailbox_BadNamesIgnored(t *testing.T) {
	h := &fakeHandler{}
	dir := mbDir(t)
	mbStart(t, dir, h)
	for _, n := range []string{"req-xyz.json", "req-0123456789abcdef0.json", "req-0123456789abcde.json", "req-0123456789ABCDEF.json", "req-0123456789abcdef.json.tmp", "req-0123456789abcdef.txt", "xreq-0123456789abcdef.json", "../req-0123456789abcdef.json"} {
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(n)), mbReq("ci", ""), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(1200 * time.Millisecond)
	if h.count() != 0 {
		t.Fatalf("handler called for bad names: %v", h.calls)
	}
}

// H13
func TestMailbox_OversizeAndBadJSON(t *testing.T) {
	h := &fakeHandler{}
	dir := mbDir(t)
	mbStart(t, dir, h)
	big, _ := json.Marshal(map[string]string{"cmd": "say", "arg": strings.Repeat("a", 9000)})
	if r := mbAsk(t, dir, "00000000000000a1", big); r.OK || r.Text != "Lệnh không hợp lệ." {
		t.Errorf("oversize: %+v", r)
	}
	if r := mbAsk(t, dir, "00000000000000a2", []byte("{not json")); r.OK || r.Text != "Lệnh không hợp lệ." {
		t.Errorf("bad json: %+v", r)
	}
	if r := mbAsk(t, dir, "00000000000000a3", []byte("")); r.OK || r.Text != "Lệnh không hợp lệ." {
		t.Errorf("empty: %+v", r)
	}
	if h.count() != 0 {
		t.Errorf("handler called %d times for bad requests", h.count())
	}
	// exactly at the limit still works
	pad := helperMaxRequest - len(mbReq("say", ""))
	body := mbReq("say", strings.Repeat("a", pad))
	for len(body) > helperMaxRequest {
		pad--
		body = mbReq("say", strings.Repeat("a", pad))
	}
	if r := mbAsk(t, dir, "00000000000000a4", body); !r.OK {
		t.Errorf("request of %d bytes refused: %+v", len(body), r)
	}
}

// H14
func TestMailbox_AtMostFourInFlight(t *testing.T) {
	var cur, peak atomic.Int32
	release := make(chan struct{})
	h := &fakeHandler{fn: func(ctx context.Context, cmd, arg string) (string, bool) {
		n := cur.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		cur.Add(-1)
		return "done " + arg, true
	}}
	dir := mbDir(t)
	mbStart(t, dir, h)
	const total = 12
	for i := 0; i < total; i++ {
		mbPut(t, dir, fmt.Sprintf("%016x", i+1), mbReq("ci", fmt.Sprint(i)))
	}
	time.Sleep(1500 * time.Millisecond)
	if p := peak.Load(); p != 4 {
		t.Errorf("peak in flight %d, want 4 while blocked", p)
	}
	close(release)
	for i := 0; i < total; i++ {
		if r := mbWaitReply(t, dir, fmt.Sprintf("%016x", i+1)); !r.OK {
			t.Errorf("request %d: %+v", i, r)
		}
	}
	if peak.Load() > 4 {
		t.Errorf("peak %d exceeded 4", peak.Load())
	}
}

// H15
func TestMailbox_StopRemovesDirAndWaits(t *testing.T) {
	started := make(chan struct{})
	var finished atomic.Bool
	h := &fakeHandler{fn: func(ctx context.Context, cmd, arg string) (string, bool) {
		close(started)
		time.Sleep(400 * time.Millisecond)
		finished.Store(true)
		return "x", true
	}}
	dir := mbDir(t)
	stop, err := serveMailbox(context.Background(), dir, h)
	if err != nil {
		t.Fatal(err)
	}
	mbPut(t, dir, mbID, mbReq("ci", ""))
	select {
	case <-started:
	case <-time.After(mbWait):
		t.Fatal("handler never started")
	}
	stop()
	if !finished.Load() {
		t.Error("stop returned before the in-flight handler ended")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("dir remains: %v", err)
	}
	stop() // idempotent
	before := h.count()
	_ = os.MkdirAll(dir, 0o700)
	mbPut(t, dir, "1111111111111111", mbReq("ci", ""))
	time.Sleep(800 * time.Millisecond)
	if h.count() != before {
		t.Error("request served after stop")
	}
	if _, err := os.Stat(filepath.Join(dir, "resp-1111111111111111.json")); err == nil {
		t.Error("reply written after stop")
	}
}

func TestMailbox_ContextEndStopsServing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	h := &fakeHandler{}
	dir := mbDir(t)
	stop, err := serveMailbox(ctx, dir, h)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	cancel()
	time.Sleep(500 * time.Millisecond)
	mbPut(t, dir, mbID, mbReq("ci", ""))
	time.Sleep(800 * time.Millisecond)
	if h.count() != 0 {
		t.Error("served after ctx end")
	}
}

// H16
func TestMailbox_ReplyClippedOnRuneBoundary(t *testing.T) {
	h := &fakeHandler{fn: func(context.Context, string, string) (string, bool) {
		return strings.Repeat("é", 3000), true // 6000 bytes
	}}
	dir := mbDir(t)
	mbStart(t, dir, h)
	r := mbAsk(t, dir, mbID, mbReq("ci", ""))
	if len(r.Text) > helperMaxReply || !utf8.ValidString(r.Text) || len(r.Text) < helperMaxReply-3 {
		t.Fatalf("reply %d bytes valid=%v", len(r.Text), utf8.ValidString(r.Text))
	}
	if got := clipBytes("aé", 2); got != "a" {
		t.Errorf("clipBytes cut inside a rune: %q", got)
	}
}

// H17
func TestMailbox_DirIs0700AndStaleContentRemoved(t *testing.T) {
	dir := mbDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "resp-"+mbID+".json"), []byte(`{"ok":true,"text":"stale"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mbStart(t, dir, &fakeHandler{})
	fi, err := os.Stat(dir)
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "resp-"+mbID+".json")); !os.IsNotExist(err) {
		t.Errorf("stale reply survived: %v", err)
	}
}

// H18
func TestMailbox_HandlerContextHasDeadline(t *testing.T) {
	var dl time.Duration
	h := &fakeHandler{fn: func(ctx context.Context, cmd, arg string) (string, bool) {
		d, ok := ctx.Deadline()
		if ok {
			dl = time.Until(d)
		} else {
			dl = -1
		}
		return "x", true
	}}
	dir := mbDir(t)
	mbStart(t, dir, h)
	mbAsk(t, dir, mbID, mbReq("ci", ""))
	if dl <= 0 || dl > helperConnTime {
		t.Fatalf("handler deadline in %v", dl)
	}
}

// H19
func TestMailbox_HelperLogsCarryNoTextOrReply(t *testing.T) {
	var mu sync.Mutex
	var lines []string
	logf := func(f string, a ...any) {
		mu.Lock()
		lines = append(lines, fmt.Sprintf(f, a...))
		mu.Unlock()
	}
	hub := &fakeSessionHub{ciText: "REPLY-CANARY-55"}
	dir := mbDir(t)
	stop := mbStart(t, dir, newJobHelperFor(hub, nil, logf))
	mbAsk(t, dir, "00000000000000b1", mbReq("say", "SAY-CANARY-77"))
	mbAsk(t, dir, "00000000000000b2", mbReq("ci", ""))
	mbAsk(t, dir, "00000000000000b3", mbReq("weird-CMD-CANARY", "ARG-CANARY"))
	stop()
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 3 {
		t.Fatalf("log lines %v", lines)
	}
	all := strings.Join(lines, "\n")
	for _, bad := range []string{"SAY-CANARY-77", "REPLY-CANARY-55", "CANARY"} {
		if strings.Contains(all, bad) {
			t.Errorf("log leaks %q:\n%s", bad, all)
		}
	}
}
