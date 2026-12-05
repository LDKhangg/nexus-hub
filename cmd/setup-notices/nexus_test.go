package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// GĐ2 P3b nexus client tests (REQ-7). A goroutine plays the worker.

var reqNameRE = regexp.MustCompile(`^req-([0-9a-f]{16})\.json$`)

func fastNexus(t *testing.T, wait time.Duration) {
	t.Helper()
	w, p := nexusReplyWait, nexusPollEvery
	nexusReplyWait, nexusPollEvery = wait, 5*time.Millisecond
	t.Cleanup(func() { nexusReplyWait, nexusPollEvery = w, p })
}

func envOf(dir string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		if k == "NEXUS_DIR" && dir != "" {
			return dir, true
		}
		return "", false
	}
}

type seenReq struct {
	Cmd string `json:"cmd"`
	Arg string `json:"arg"`
}

// respond answers every request file it sees with reply(raw bytes of the
// request) written to resp-<id>.json via a temp file; it records requests.
func respond(t *testing.T, dir string, reply func(id string, req seenReq) []byte) (seen func() []seenReq, stop func()) {
	t.Helper()
	done := make(chan struct{})
	var once sync.Once
	stopped := make(chan struct{})
	var got []seenReq
	var mu chan struct{} = make(chan struct{}, 1)
	mu <- struct{}{}
	go func() {
		defer close(stopped)
		handled := map[string]bool{}
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				m := reqNameRE.FindStringSubmatch(e.Name())
				if m == nil || handled[m[1]] {
					continue
				}
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				var r seenReq
				if json.Unmarshal(data, &r) != nil {
					t.Errorf("partial or invalid request file visible: %q", data)
					continue
				}
				handled[m[1]] = true
				<-mu
				got = append(got, r)
				mu <- struct{}{}
				out := reply(m[1], r)
				if out == nil {
					continue
				}
				tmp := filepath.Join(dir, "resp-"+m[1]+".tmp")
				_ = os.WriteFile(tmp, out, 0o600)
				_ = os.Rename(tmp, filepath.Join(dir, "resp-"+m[1]+".json"))
			}
		}
	}()
	return func() []seenReq {
			<-mu
			defer func() { mu <- struct{}{} }()
			return append([]seenReq(nil), got...)
		}, func() {
			once.Do(func() { close(done) })
			<-stopped
		}
}

func okReply(text string) func(string, seenReq) []byte {
	return func(string, seenReq) []byte {
		b, _ := json.Marshal(map[string]any{"ok": true, "text": text})
		return b
	}
}

func runNexus(args []string, dir string) (int, string, string) {
	var out, errb bytes.Buffer
	rc := runNexusHelper(args, &out, &errb, envOf(dir))
	return rc, out.String(), errb.String()
}

// J1
func TestNexus_NoMailboxDirIsExit2(t *testing.T) {
	rc, _, stderr := runNexus([]string{"ci"}, "")
	if rc != 2 || !strings.Contains(stderr, "chỉ dùng được trong phiên worker") {
		t.Fatalf("rc %d stderr %q", rc, stderr)
	}
	var out, errb bytes.Buffer
	rc = runNexusHelper([]string{"ci"}, &out, &errb, func(string) (string, bool) { return "", true })
	if rc != 2 {
		t.Fatalf("empty NEXUS_DIR rc %d", rc)
	}
}

// J2
func TestNexus_UsageErrorsAreExit2(t *testing.T) {
	dir := t.TempDir()
	for _, a := range [][]string{nil, {"bogus"}, {"ci", "extra"}, {"task"}, {"task", "  "}, {"say"}, {"say", " ", "  "}, {"CI"}} {
		rc, stdout, stderr := runNexus(a, dir)
		if rc != 2 || stdout != "" || !strings.Contains(stderr, "usage: nexus") {
			t.Errorf("%v: rc %d stdout %q stderr %q", a, rc, stdout, stderr)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("usage error wrote files: %v", entries)
	}
}

// J3, J5, J6
func TestNexus_RoundTripsAndRequestShape(t *testing.T) {
	fastNexus(t, 5*time.Second)
	dir := t.TempDir()
	seen, stop := respond(t, dir, okReply("the reply"))
	defer stop()
	for _, tc := range []struct {
		args     []string
		cmd, arg string
	}{
		{[]string{"ci"}, "ci", ""},
		{[]string{"task", "AB-1"}, "task", "AB-1"},
		{[]string{"say", "hello", "big", "world"}, "say", "hello big world"},
	} {
		rc, stdout, stderr := runNexus(tc.args, dir)
		if rc != 0 || stdout != "the reply\n" || stderr != "" {
			t.Errorf("%v: rc %d out %q err %q", tc.args, rc, stdout, stderr)
		}
	}
	stop()
	got := seen()
	if len(got) != 3 || got[0] != (seenReq{"ci", ""}) || got[1] != (seenReq{"task", "AB-1"}) || got[2] != (seenReq{"say", "hello big world"}) {
		t.Fatalf("requests %+v", got)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "resp-") && strings.HasSuffix(e.Name(), ".json") {
			t.Errorf("reply file left behind: %s", e.Name())
		}
	}
}

// J4
func TestNexus_NotOKPrintsTextAndExit1(t *testing.T) {
	fastNexus(t, 5*time.Second)
	dir := t.TempDir()
	_, stop := respond(t, dir, func(string, seenReq) []byte {
		return []byte(`{"ok":false,"text":"Không gọi được hub lúc này."}`)
	})
	defer stop()
	rc, stdout, _ := runNexus([]string{"ci"}, dir)
	if rc != 1 || stdout != "Không gọi được hub lúc này.\n" {
		t.Fatalf("rc %d out %q", rc, stdout)
	}
}

// J8
func TestNexus_BadReplyJSONIsExit1(t *testing.T) {
	fastNexus(t, 5*time.Second)
	dir := t.TempDir()
	_, stop := respond(t, dir, func(string, seenReq) []byte { return []byte("not json") })
	defer stop()
	rc, stdout, stderr := runNexus([]string{"ci"}, dir)
	if rc != 1 || stdout != "" || !strings.Contains(stderr, "không kết nối được worker") {
		t.Fatalf("rc %d out %q err %q", rc, stdout, stderr)
	}
}

// J9
func TestNexus_ReplyReadIsCapped(t *testing.T) {
	fastNexus(t, 5*time.Second)
	dir := t.TempDir()
	big := []byte(`{"ok":true,"text":"` + strings.Repeat("a", 40<<10) + `"}`)
	_, stop := respond(t, dir, func(string, seenReq) []byte { return big })
	defer stop()
	rc, stdout, _ := runNexus([]string{"ci"}, dir)
	// A reply cut at the cap is invalid JSON: the client must fail, never print 40 KiB.
	if rc != 1 || len(stdout) > nexusMaxReplyLen {
		t.Fatalf("rc %d, stdout %d bytes", rc, len(stdout))
	}
}

// J10
func TestNexus_MissingMailboxDirIsExit1(t *testing.T) {
	fastNexus(t, 200*time.Millisecond)
	rc, _, stderr := runNexus([]string{"ci"}, filepath.Join(t.TempDir(), "gone"))
	if rc != 1 || !strings.Contains(stderr, "không kết nối được worker") {
		t.Fatalf("rc %d err %q", rc, stderr)
	}
}

// J-timeout
func TestNexus_TimeoutRemovesRequest(t *testing.T) {
	fastNexus(t, 150*time.Millisecond)
	dir := t.TempDir()
	start := time.Now()
	rc, stdout, stderr := runNexus([]string{"ci"}, dir)
	if rc != 1 || stdout != "" || !strings.Contains(stderr, "nexus: worker không trả lời") {
		t.Fatalf("rc %d out %q err %q", rc, stdout, stderr)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %v", time.Since(start))
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("request file left behind: %v", entries)
	}
}

// J7: a link planted at the reply name is never followed.
func TestNexus_ReplySymlinkNotFollowed(t *testing.T) {
	fastNexus(t, 400*time.Millisecond)
	dir := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret.json")
	if err := os.WriteFile(secret, []byte(`{"ok":true,"text":"STOLEN"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stop := respond(t, dir, func(id string, _ seenReq) []byte {
		_ = os.Symlink(secret, filepath.Join(dir, "resp-"+id+".json"))
		return nil
	})
	defer stop()
	rc, stdout, _ := runNexus([]string{"ci"}, dir)
	if strings.Contains(stdout, "STOLEN") || rc == 0 {
		t.Fatalf("followed the symlink: rc %d out %q", rc, stdout)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Errorf("link target removed: %v", err)
	}
}
