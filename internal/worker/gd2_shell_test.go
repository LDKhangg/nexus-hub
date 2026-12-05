package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// GĐ2 P3b tests: the shell check (REQ-2), the sandbox settings and executor
// args (REQ-1), the job wiring (REQ-1..4, REQ-9). No real claude, bwrap or
// socat runs: lookPath is stubbed and the executor is a fake.

// preP3bSettings is the permission-only block as shipped before P3b.
const preP3bSettings = `{"permissions":{"blockReadsOutsideWorkingDirectories":true,"blockWritesOutsideWorkingDirectories":true}}`

func lookAll(names ...string) func(string) (string, error) {
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	return func(n string) (string, error) {
		if have[n] {
			return "/usr/bin/" + n, nil
		}
		return "", errors.New("not found")
	}
}

// A1..A7
func TestCheckShell_ReasonCodes(t *testing.T) {
	calls := 0
	spy := func(n string) (string, error) { calls++; return "/x/" + n, nil }
	for _, goos := range []string{"darwin", "windows", "freebsd", ""} {
		if got := CheckShell(goos, spy, ExecutorClaude, "2.1.337"); got.OK || got.Reason != ShellReasonOS {
			t.Errorf("A1 %q: %+v", goos, got)
		}
	}
	if calls != 0 {
		t.Errorf("A1 lookPath called %d times on a non-linux OS", calls)
	}
	cases := []struct {
		name     string
		look     func(string) (string, error)
		executor string
		version  string
		want     string
	}{
		{"A2 no bwrap", lookAll("socat"), ExecutorClaude, "2.1.337", ShellReasonBwrap},
		{"A3 no socat", lookAll("bwrap"), ExecutorClaude, "2.1.337", ShellReasonSocat},
		{"A4 nil lookPath", nil, ExecutorClaude, "2.1.337", ShellReasonBwrap},
		{"A5 opencode", lookAll("bwrap", "socat"), "opencode", "2.1.337", ShellReasonExecutor},
		{"A5 empty executor", lookAll("bwrap", "socat"), "", "2.1.337", ShellReasonExecutor},
		{"A6 2.1.336", lookAll("bwrap", "socat"), ExecutorClaude, "2.1.336", ShellReasonClaudeVersion},
		{"A6 empty version", lookAll("bwrap", "socat"), ExecutorClaude, "", ShellReasonClaudeVersion},
		{"A6 garbage version", lookAll("bwrap", "socat"), ExecutorClaude, "abc", ShellReasonClaudeVersion},
		{"A6 1.99.999", lookAll("bwrap", "socat"), ExecutorClaude, "1.99.999", ShellReasonClaudeVersion},
		{"A7 neither tool: bwrap first", lookAll(), ExecutorClaude, "2.1.337", ShellReasonBwrap},
		{"A7 opencode and old claude: executor first", lookAll("bwrap", "socat"), "opencode", "1.0.0", ShellReasonExecutor},
	}
	for _, c := range cases {
		got := CheckShell("linux", c.look, c.executor, c.version)
		if got.OK || got.Reason != c.want {
			t.Errorf("%s: got %+v want reason %s", c.name, got, c.want)
		}
	}
}

func TestCheckShell_VersionBoundaries(t *testing.T) {
	for _, v := range []string{"2.1.337", "2.1.338", "2.1.1000", "2.2.0", "2.10.0", "3.0.0", "2.1.337 (Claude Code)", " 2.1.337\n"} {
		if got := CheckShell("linux", lookAll("bwrap", "socat"), ExecutorClaude, v); !got.OK || got.Reason != "" {
			t.Errorf("A6 version %q: %+v", v, got)
		}
	}
}

type captureLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *captureLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *captureLog) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func runWorkerBriefly(t *testing.T, version string) string {
	t.Helper()
	old := lookPathFunc
	lookPathFunc = lookAll("bwrap", "socat")
	t.Cleanup(func() { lookPathFunc = old })
	e := newJobEnv(t, "")
	e.ex.ver = &version
	cl := &captureLog{}
	e.w.Log = log.New(cl, "", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	_ = e.w.Run(ctx)
	return cl.String()
}

// A8: one log line at start, reason code only.
func TestWorkerRun_LogsShellVerdictOnce(t *testing.T) {
	out := runWorkerBriefly(t, "2.1.336")
	if strings.Count(out, "worker: shell off (") != 1 || strings.Contains(out, "worker: shell on") {
		t.Fatalf("log:\n%s", out)
	}
	want := ShellReasonClaudeVersion
	if runtime.GOOS != "linux" {
		want = ShellReasonOS
	}
	if !strings.Contains(out, "worker: shell off ("+want+")") {
		t.Fatalf("want reason %s in:\n%s", want, out)
	}
	out = runWorkerBriefly(t, "2.1.337")
	if runtime.GOOS == "linux" {
		if strings.Count(out, "worker: shell on") != 1 || strings.Contains(out, "shell off") {
			t.Fatalf("log:\n%s", out)
		}
	} else if !strings.Contains(out, "worker: shell off (os)") {
		t.Fatalf("log:\n%s", out)
	}
}

// A8: poll features carry shell.v1 only when the check passed.
func TestHTTPHub_PollAdvertisesShellOnlyWhenOK(t *testing.T) {
	for _, shell := range []bool{true, false} {
		var body map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewDecoder(r.Body).Decode(&body)
			w.WriteHeader(http.StatusNoContent)
		}))
		h := NewHTTPHub(srv.URL, "fake-token", nil)
		h.Shell = shell
		if _, err := h.Poll(context.Background(), time.Second, nil); err != nil {
			t.Fatal(err)
		}
		srv.Close()
		features, _ := body["features"].([]any)
		has := false
		hasSession := false
		for _, f := range features {
			has = has || f == behavior.FeatureShell
			hasSession = hasSession || f == behavior.CapabilitySession
		}
		if has != shell || !hasSession {
			t.Errorf("shell=%v features %v", shell, features)
		}
	}
}

func sampleSpec() *ShellSpec {
	return &ShellSpec{
		TempDir:      "/state/jobs/j1/tmp",
		WriteDirs:    []string{"/state/sessions/wt", "/state/shell-cache/gomod", "/state/shell-cache/gobuild"},
		ReadDirs:     []string{"/state/sessions/wt", "/repos/o/n/.git", "/state/shell-cache/gomod", "/state/shell-cache/gobuild"},
		DenyRead:     []string{"/state", "/repos"},
		Mailbox:      "/state/jobs/j1/tmp/nexus",
		GoModCache:   "/state/shell-cache/gomod",
		GoBuildCache: "/state/shell-cache/gobuild",
	}
}

func parseSettings(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("settings not JSON: %v\n%s", err, s)
	}
	return m
}

func strList(t *testing.T, v any) []string {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("not a list: %#v", v)
	}
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, x.(string))
	}
	return out
}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func walkKeys(v any, f func(k string)) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			f(k)
			walkKeys(c, f)
		}
	case []any:
		for _, c := range x {
			walkKeys(c, f)
		}
	}
}

func sandboxOf(t *testing.T, m map[string]any) (sb, fs, nw map[string]any) {
	t.Helper()
	sb = m["sandbox"].(map[string]any)
	return sb, sb["filesystem"].(map[string]any), sb["network"].(map[string]any)
}

// B1
func TestClaudeSettingsJSON_NilIsTodaysConstant(t *testing.T) {
	if got := ClaudeSettingsJSON(nil); got != preP3bSettings {
		t.Fatalf("got %s", got)
	}
}

// B2, B3
func TestClaudeSettingsJSON_FailClosedKeys(t *testing.T) {
	raw := ClaudeSettingsJSON(sampleSpec())
	m := parseSettings(t, raw)
	sb, _, nw := sandboxOf(t, m)
	if sb["enabled"] != true || sb["failIfUnavailable"] != true || sb["allowUnsandboxedCommands"] != false || nw["strictAllowlist"] != true {
		t.Fatalf("sandbox %v", sb)
	}
	perm := m["permissions"].(map[string]any)
	if perm["blockReadsOutsideWorkingDirectories"] != true || perm["blockWritesOutsideWorkingDirectories"] != true {
		t.Fatalf("permissions %v", perm)
	}
	walkKeys(m, func(k string) {
		switch k {
		case "allowUnixSockets", "allowAllUnixSockets", "excludedCommands":
			t.Errorf("B3 forbidden key %q in settings", k)
		}
	})
	if strings.Contains(strings.ToLower(raw), "unixsocket") {
		t.Errorf("B3 settings mention a unix socket: %s", raw)
	}
}

// B4
func TestClaudeSettingsJSON_DenyReadCoversCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	_, fs, _ := sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(sampleSpec())))
	deny := strList(t, fs["denyRead"])
	for _, rel := range []string{".claude/.credentials.json", ".claude.json", ".ssh", ".config", ".gnupg", ".aws", ".local/state", ".netrc", ".git-credentials"} {
		if !has(deny, filepath.Join(home, rel)) {
			t.Errorf("denyRead lacks %s: %v", rel, deny)
		}
	}
	for _, p := range []string{"/state", "/repos"} {
		if !has(deny, p) {
			t.Errorf("denyRead lacks spec path %s", p)
		}
	}
	for _, p := range deny {
		if !filepath.IsAbs(p) {
			t.Errorf("relative deny path %q", p)
		}
	}
	// The review-focus examples sit under denied roots.
	for _, f := range []string{".config/gh/hosts.yml", ".ssh/id_ed25519"} {
		full := filepath.Join(home, f)
		covered := false
		for _, d := range deny {
			if full == d || strings.HasPrefix(full, d+string(filepath.Separator)) {
				covered = true
			}
		}
		if !covered {
			t.Errorf("%s not covered by denyRead", full)
		}
	}
}

// B5, plus the private-cache ruling.
func TestClaudeSettingsJSON_AllowListsAndPrivateCaches(t *testing.T) {
	_, fs, _ := sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(sampleSpec())))
	write, read := strList(t, fs["allowWrite"]), strList(t, fs["allowRead"])
	for _, p := range []string{"/state/sessions/wt", "/state/jobs/j1/tmp", "/state/shell-cache/gomod", "/state/shell-cache/gobuild"} {
		if !has(write, p) {
			t.Errorf("allowWrite lacks %s: %v", p, write)
		}
	}
	for _, p := range []string{"/state/sessions/wt", "/repos/o/n/.git", "/state/jobs/j1/tmp", "/state/shell-cache/gomod", "/state/shell-cache/gobuild"} {
		if !has(read, p) {
			t.Errorf("allowRead lacks %s: %v", p, read)
		}
	}
	for _, l := range [][]string{write, read} {
		seen := map[string]bool{}
		for _, p := range l {
			if seen[p] {
				t.Errorf("duplicate %s in %v", p, l)
			}
			seen[p] = true
		}
	}
}

// B6
func TestClaudeSettingsJSON_Domains(t *testing.T) {
	_, _, nw := sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(sampleSpec())))
	got := strList(t, nw["allowedDomains"])
	if strings.Join(got, ",") != strings.Join(DefaultShellDomains, ",") {
		t.Fatalf("default domains %v", got)
	}
	s := sampleSpec()
	s.Domains = []string{"example.com", "*.example.org", "example.com"}
	_, _, nw = sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(s)))
	if got := strList(t, nw["allowedDomains"]); strings.Join(got, ",") != "example.com,*.example.org" {
		t.Fatalf("custom domains %v", got)
	}
}

// B7
func TestClaudeSettingsJSON_NoHomeStillDeniesSpecPaths(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	_, fs, _ := sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(sampleSpec())))
	deny := strList(t, fs["denyRead"])
	if !has(deny, "/state") || !has(deny, "/repos") {
		t.Fatalf("denyRead %v", deny)
	}
}

// B8: the owner's own caches never reach the settings or the args.
func TestShell_OwnerCachesNeverInSettingsOrArgs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	ownerMod := filepath.Join(home, "go", "pkg", "mod")
	ownerBuild := filepath.Join(home, ".cache", "go-build")
	t.Setenv("GOMODCACHE", ownerMod)
	t.Setenv("GOCACHE", ownerBuild)
	t.Setenv("GOPATH", filepath.Join(home, "go"))
	e := shellJobEnv(t, true)
	var req ExecRequest
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) { req = r; return ExecResult{}, nil }
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if req.Shell == nil {
		t.Fatal("no shell spec")
	}
	settings := ClaudeSettingsJSON(req.Shell)
	args := strings.Join(claudeArgsFor(t, req), "\x00")
	for _, owner := range []string{ownerMod, ownerBuild} {
		if strings.Contains(settings, owner) || strings.Contains(args, owner) {
			t.Errorf("owner cache %s leaked into settings or args", owner)
		}
	}
	mod, build := sessionShellCacheDirs(e.w.Cfg.StateDir, testSessionKey)
	for _, p := range []string{mod, build} {
		if !strings.Contains(settings, p) || !strings.Contains(args, p) {
			t.Errorf("private cache %s missing from settings or args", p)
		}
		if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("cache dir %s: %v %v", p, fi, err)
		}
	}
	for want, dir := range map[string]string{"GOMODCACHE": mod, "GOCACHE": build} {
		if v, ok := envLast(req.Env, want); !ok || v != dir {
			t.Errorf("%s=%q want %q", want, v, dir)
		}
	}
}

// C1..C3
func TestConfig_ShellAllowedDomainsValidation(t *testing.T) {
	list := func(ds ...string) string {
		var sb strings.Builder
		sb.WriteString("claude:\n  shell:\n    allowed_domains:\n")
		for _, d := range ds {
			sb.WriteString(fmt.Sprintf("      - %q\n", d))
		}
		return sb.String()
	}
	parse := func(extra string) error {
		_, err := ParseConfig(baseYAML(t, extra), testHome)
		return err
	}
	var ok32, ok33 []string
	for i := 0; i < 33; i++ {
		d := fmt.Sprintf("h%d.example.com", i)
		if i < 32 {
			ok32 = append(ok32, d)
		}
		ok33 = append(ok33, d)
	}
	if err := parse(list(ok32...)); err != nil {
		t.Errorf("C1 32 entries: %v", err)
	}
	if err := parse(list(ok33...)); err == nil {
		t.Error("C1 33 entries accepted")
	}
	for _, bad := range []string{"a b", "-x.com", "http://x.com", "x.com/path", "*", "*x.com", "", strings.Repeat("a", 254), "a;b.com", "x.com:443", "a..b", "$(id).com"} {
		if err := parse(list(bad)); err == nil {
			t.Errorf("C2 %q accepted", bad)
		}
	}
	for _, good := range []string{"*.example.com", "example.com", "a-b.c.io", "localhost"} {
		if err := parse(list(good)); err != nil {
			t.Errorf("C3 %q rejected: %v", good, err)
		}
	}
}

// D1: shell nil is exactly today's args.
type argRecorder struct {
	cmds []Cmd
}

func (a *argRecorder) Run(_ context.Context, c Cmd) (int, error) {
	a.cmds = append(a.cmds, c)
	return 0, nil
}

func claudeArgs(t *testing.T, shell *ShellSpec, dir string) []string {
	t.Helper()
	rec := &argRecorder{}
	e := &ClaudeExecutor{Bin: "claude", Runner: rec, AllowedTools: DefaultClaudeAllowedTools}
	_, _ = e.Run(context.Background(), ExecRequest{Dir: dir, MaxTurns: 5, Timeout: time.Minute, Shell: shell})
	if len(rec.cmds) != 1 {
		t.Fatalf("runner got %d commands", len(rec.cmds))
	}
	return rec.cmds[0].Args
}

func claudeArgsFor(t *testing.T, req ExecRequest) []string {
	return claudeArgs(t, req.Shell, req.Dir)
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func csv(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func TestClaudeExecutor_NoShellArgsAreUnchanged(t *testing.T) {
	args := claudeArgs(t, nil, "/wt")
	allowed := csv(argValue(args, "--allowedTools"))
	disallowed := csv(argValue(args, "--disallowedTools"))
	if has(allowed, "Bash") || !has(disallowed, "Bash") {
		t.Fatalf("allowed %v disallowed %v", allowed, disallowed)
	}
	if strings.Join(disallowed, ",") != strings.Join(claudeDisallowedTools, ",") {
		t.Fatalf("deny list changed: %v", disallowed)
	}
	if argValue(args, "--settings") != preP3bSettings {
		t.Fatalf("settings %s", argValue(args, "--settings"))
	}
	for _, a := range args {
		if a == "--add-dir" {
			t.Fatal("--add-dir without shell")
		}
	}
}

// D2..D5
func TestClaudeExecutor_ShellArgs(t *testing.T) {
	spec := sampleSpec()
	args := claudeArgs(t, spec, "/state/sessions/wt")
	allowed := csv(argValue(args, "--allowedTools"))
	disallowed := csv(argValue(args, "--disallowedTools"))
	if !has(allowed, "Bash") {
		t.Errorf("D2 Bash not allowed: %v", allowed)
	}
	if has(disallowed, "Bash") {
		t.Errorf("D2 bare Bash still denied: %v", disallowed)
	}
	for _, d := range claudeDisallowedTools {
		if d != "Bash" && !has(disallowed, d) {
			t.Errorf("D3 deny entry %q missing", d)
		}
	}
	for _, must := range []string{"Bash(git push:*)", "Bash(git commit:*)", "Bash(git reset:*)", "Bash(git checkout:*)", "Bash(git switch:*)", "Bash(git rebase:*)", "Bash(git merge:*)", "Bash(gh:*)", "WebFetch", "WebSearch", "Read(~/.ssh/**)"} {
		if !has(disallowed, must) {
			t.Errorf("D3 %q missing", must)
		}
	}
	var dirs []string
	for i, a := range args {
		if a == "--add-dir" && i+1 < len(args) {
			dirs = append(dirs, args[i+1])
		}
	}
	for _, p := range []string{"/state/jobs/j1/tmp", "/state/shell-cache/gomod", "/state/shell-cache/gobuild"} {
		if !has(dirs, p) {
			t.Errorf("D4 --add-dir %s missing: %v", p, dirs)
		}
	}
	if has(dirs, "/state/sessions/wt") {
		t.Errorf("D4 worktree passed as --add-dir: %v", dirs)
	}
	if argValue(args, "--settings") != ClaudeSettingsJSON(spec) {
		t.Errorf("D5 --settings differs from ClaudeSettingsJSON")
	}
}

// F1..F3
func TestShellEnv(t *testing.T) {
	s := *sampleSpec()
	in := []string{"GH_CONFIG_DIR=/x", "SHELL=/bin/zsh", "TMPDIR=/tmp", "NEXUS_DIR=/old", "GOCACHE=/owner/c", "GOMODCACHE=/owner/m", "KEEP=1", "PATH=/usr/bin:/bin"}
	out := ShellEnv(in, s, "")
	for k, want := range map[string]string{
		"SHELL": "/bin/bash", "TMPDIR": s.TempDir, "NEXUS_DIR": s.Mailbox, "KEEP": "1",
		"PATH": s.TempDir + "/bin:/usr/bin:/bin", "GOCACHE": s.GoBuildCache, "GOMODCACHE": s.GoModCache,
	} {
		if v, ok := envLast(out, k); !ok || v != want {
			t.Errorf("F1 %s=%q want %q", k, v, want)
		}
		n := 0
		for _, kv := range out {
			if strings.HasPrefix(kv, k+"=") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("F1 %s appears %d times", k, n)
		}
	}
	if _, ok := envLast(out, "GH_CONFIG_DIR"); ok {
		t.Error("F1 GH_CONFIG_DIR kept")
	}
	out = ShellEnv([]string{"A=1"}, s, "")
	if v, _ := envLast(out, "PATH"); v != s.TempDir+"/bin" {
		t.Errorf("F2 PATH %q", v)
	}
	if len(in) != 8 || in[0] != "GH_CONFIG_DIR=/x" {
		t.Error("input env mutated")
	}
}

// stubShellCapable makes the per-job shell re-check pass (Fix 1 / R4): the
// executor reports ShellMinVersion and bwrap and socat resolve.
func stubShellCapable(t *testing.T, e *jobEnv) {
	t.Helper()
	old := lookPathFunc
	lookPathFunc = lookAll("bwrap", "socat")
	t.Cleanup(func() { lookPathFunc = old })
	v := ShellMinVersion
	e.ex.ver = &v
}

// E-series helpers.
func shellJobEnv(t *testing.T, shellOK bool) *jobEnv {
	t.Helper()
	e := newJobEnv(t, "")
	e.w.shell = ShellCheck{OK: shellOK}
	if !shellOK {
		e.w.shell.Reason = ShellReasonBwrap
	}
	stubShellCapable(t, e)
	return e
}

// E1, E2, E4, E7
func TestSessionRun_ShellOnCapableWorker(t *testing.T) {
	t.Setenv("GH_CONFIG_DIR", "/owner/gh")
	e := shellJobEnv(t, true)
	var req ExecRequest
	var tmp string
	var mailboxMode os.FileMode
	var linkTarget string
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
		req = r
		tmp, _ = envLast(r.Env, "TMPDIR")
		if fi, err := os.Stat(filepath.Join(tmp, "nexus")); err == nil {
			mailboxMode = fi.Mode().Perm()
		}
		linkTarget, _ = os.Readlink(filepath.Join(tmp, "bin", "nexus"))
		return ExecResult{}, nil
	}
	res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if req.Shell == nil || res.Shell == nil || !*res.Shell {
		t.Fatalf("E1 shell spec %v result.Shell %v", req.Shell, res.Shell)
	}
	if v, _ := envLast(req.Env, "GH_CONFIG_DIR"); v == "/owner/gh" {
		t.Error("E4 owner GH_CONFIG_DIR passed on")
	}
	if v, _ := envLast(req.Env, "SHELL"); v != "/bin/bash" {
		t.Errorf("E4 SHELL=%q", v)
	}
	jobDir := filepath.Join(e.w.Cfg.StateDir, "jobs")
	if !strings.HasPrefix(tmp, jobDir) || filepath.Base(tmp) != "tmp" {
		t.Errorf("E4 TMPDIR %q not under %s", tmp, jobDir)
	}
	if nd, _ := envLast(req.Env, "NEXUS_DIR"); nd != filepath.Join(tmp, "nexus") {
		t.Errorf("E4 NEXUS_DIR %q", nd)
	}
	path, _ := envLast(req.Env, "PATH")
	if !strings.HasPrefix(path, filepath.Join(tmp, "bin")+string(os.PathListSeparator)) && path != filepath.Join(tmp, "bin") {
		t.Errorf("E4 PATH %q", path)
	}
	exe, _ := os.Executable()
	if linkTarget != exe {
		t.Errorf("E4 bin/nexus -> %q want %q", linkTarget, exe)
	}
	if mailboxMode != 0o700 {
		t.Errorf("E7 mailbox mode %v", mailboxMode)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("E5 temp dir remains after success: %v", err)
	}
}

func TestSessionRun_NoShellOnIncapableWorker(t *testing.T) {
	e := shellJobEnv(t, false)
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
		if _, ok := envLast(r.Env, "NEXUS_DIR"); ok {
			t.Error("E2 NEXUS_DIR set without shell")
		}
		return ExecResult{}, nil
	}
	res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	reqs := e.ex.requests()
	if len(reqs) != 1 || reqs[0].Shell != nil {
		t.Fatalf("E2 requests %+v", reqs)
	}
	if res.Shell == nil || *res.Shell {
		t.Fatalf("E2 result.Shell %v", res.Shell)
	}
	args := claudeArgs(t, reqs[0].Shell, reqs[0].Dir)
	if argValue(args, "--settings") != preP3bSettings || has(csv(argValue(args, "--allowedTools")), "Bash") {
		t.Errorf("E2 args differ from pre-P3b")
	}
}

// E3
func TestShell_OnlyForSessionRunJobs(t *testing.T) {
	e := shellJobEnv(t, true)
	e.ex.run = func(_ context.Context, _ int, req ExecRequest) (ExecResult, error) {
		writeSessionChange(req, "x.txt")
		return ExecResult{SessionID: "s_1"}, nil
	}
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	e.w.Repos.Runner = &sessionRepoRunner{}
	for n, mode := range []string{sessionModePublish, sessionModeClose} {
		res := runPayload(t, e, 2+n, sessionPayload(t, mode, testSessionKey, testSessionBranch, "", "", ""))
		if res.Shell != nil {
			t.Errorf("E3 %s result carries shell=%v", mode, *res.Shell)
		}
	}
	if n := len(e.ex.requests()); n != 1 {
		t.Fatalf("E3 executor ran %d times", n)
	}
	// A non-session job on a shell-capable worker.
	e2 := shellJobEnv(t, true)
	addFile(e2)
	res := e2.runJob(t)
	if res.Shell != nil {
		t.Errorf("E3 non-session result carries shell=%v", *res.Shell)
	}
	if reqs := e2.ex.requests(); len(reqs) != 1 || reqs[0].Shell != nil {
		t.Errorf("E3 non-session got a shell spec")
	} else if _, ok := envLast(reqs[0].Env, "NEXUS_DIR"); ok {
		t.Errorf("E3 non-session env has NEXUS_DIR")
	}
}

// E5: failure and cancel clean the temp dir too.
func TestSessionRun_ShellTempRemovedOnFailureAndCancel(t *testing.T) {
	e := shellJobEnv(t, true)
	var tmp string
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
		tmp, _ = envLast(r.Env, "TMPDIR")
		if err := os.WriteFile(filepath.Join(tmp, "junk"), []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
		return ExecResult{ExitCode: 1}, nil
	}
	res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if res.Status == behavior.WorkerStatusSucceeded {
		t.Fatalf("expected failure: %+v", res)
	}
	if tmp == "" {
		t.Fatal("executor never ran")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("E5 temp dir remains after failure: %v", err)
	}

	e = shellJobEnv(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tmp = ""
	e.ex.run = func(c context.Context, _ int, r ExecRequest) (ExecResult, error) {
		tmp, _ = envLast(r.Env, "TMPDIR")
		cancel()
		<-c.Done()
		return ExecResult{}, c.Err()
	}
	e.w.handleLease(ctx, jobLease("0123abcd-0000-4000-8000-000000000099", sessionRunPayload(t, "", "")))
	if tmp == "" {
		t.Fatal("executor never ran")
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("E5 temp dir remains after cancel: %v", err)
	}
}

// E6
func TestSessionRun_StaleTempDoesNotTurnShellOff(t *testing.T) {
	e := shellJobEnv(t, true)
	id := fmt.Sprintf("0123abcd-0000-4000-8000-%012d", 1)
	stale := filepath.Join(e.w.Cfg.StateDir, "jobs", id, "tmp")
	if err := os.MkdirAll(filepath.Join(stale, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "junk"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent", filepath.Join(stale, "bin", "nexus")); err != nil {
		t.Fatal(err)
	}
	var sawJunk bool
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
		tmp, _ := envLast(r.Env, "TMPDIR")
		_, err := os.Lstat(filepath.Join(tmp, "junk"))
		sawJunk = err == nil
		return ExecResult{}, nil
	}
	res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if res.Shell == nil || !*res.Shell || e.ex.requests()[0].Shell == nil {
		t.Fatalf("E6 shell went off: %+v", res.Shell)
	}
	if sawJunk {
		t.Error("E6 stale junk survived into the new run")
	}
}

// E8
func TestSessionRun_InstructionsToolsSectionOnlyWithShell(t *testing.T) {
	read := func(shell bool) string {
		e := shellJobEnv(t, shell)
		var text string
		e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
			b, err := os.ReadFile(filepath.Join(r.Dir, privateDirName, instructionFileName))
			if err != nil {
				t.Error(err)
			}
			text = string(b)
			return ExecResult{}, nil
		}
		runPayload(t, e, 1, sessionRunPayload(t, "", ""))
		return text
	}
	with, without := read(true), read(false)
	if strings.Contains(without, "## Tools") || strings.Contains(without, "nexus ") || strings.Contains(without, "check.sh") {
		t.Errorf("E8 file without shell mentions tools:\n%s", without)
	}
	i := strings.Index(with, "\n## Tools\n")
	if i < 0 {
		t.Fatalf("E8 no Tools section:\n%s", with)
	}
	for _, s := range []string{"sandbox", "scripts/check.sh", "go test", "nexus ci", "nexus say", "nexus task"} {
		if !strings.Contains(with[i:], s) {
			t.Errorf("E8 Tools section lacks %q", s)
		}
	}
	// Without the Tools section (history is appended after it) the files are byte-identical.
	end := len(with)
	if h := strings.Index(with[i+1:], "\n## "); h >= 0 {
		end = i + 1 + h
	}
	if with[:i]+with[end:] != without {
		t.Errorf("E8 shell file differs from the shell-less file outside the Tools section")
	}
}

// E9: the log carries no instruction, helper text or say text.
func TestSessionRun_ShellLogsHaveNoPayloadText(t *testing.T) {
	e := shellJobEnv(t, true)
	cl := &captureLog{}
	e.w.Log = log.New(cl, "", 0)
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) { return ExecResult{}, nil }
	payload := sessionPayload(t, sessionModeRun, testSessionKey, testSessionBranch, "", "", "CANARY-INSTRUCTION-7731")
	runPayload(t, e, 1, payload)
	if strings.Contains(cl.String(), "CANARY-INSTRUCTION-7731") {
		t.Errorf("log leaks instruction:\n%s", cl.String())
	}
}
