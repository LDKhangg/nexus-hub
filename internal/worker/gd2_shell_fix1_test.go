package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// GĐ2 P3b Fix 1 regressions (R1..R5 of Review Report #1). No real claude,
// bwrap or socat runs; lookPath is stubbed and the executor is a fake.

const (
	fix1SecondSession = "6ba7b810-9dad-11d1-80b4-00c04fd430c8"
	fix1SecondBranch  = "nexus/session-demo-b4c5d6"
)

func fix1Outside(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func fix1Unchanged(t *testing.T, path, want, what string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Errorf("%s: outside file changed: %q, %v", what, got, err)
	}
}

func fix1Plant(t *testing.T, link, target string) {
	t.Helper()
	_ = os.RemoveAll(link)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// R1: a symlink at .nexus/instructions.md, planted between two session
// jobs, is replaced and never written through.
func TestFix1_R1_SymlinkAtInstructionsBetweenJobs(t *testing.T) {
	e := shellJobEnv(t, true)
	outside := fix1Outside(t, "victim.txt", "SECRET\n")
	var seen string
	var regular bool
	e.ex.run = func(_ context.Context, n int, r ExecRequest) (ExecResult, error) {
		writeSessionChange(r, fmt.Sprintf("c%d.txt", n))
		if n == 2 {
			p := filepath.Join(r.Dir, privateDirName, instructionFileName)
			fi, err := os.Lstat(p)
			regular = err == nil && fi.Mode().IsRegular()
			b, _ := os.ReadFile(p)
			seen = string(b)
		}
		return ExecResult{SessionID: fmt.Sprintf("s_%d", n)}, nil
	}
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	fix1Plant(t, filepath.Join(sessionWorktree(e), privateDirName, instructionFileName), outside)
	res := runPayload(t, e, 2, sessionRunPayload(t, "s_1", ""))
	if res.Status != behavior.WorkerStatusSucceeded {
		t.Fatalf("job 2: %+v", res)
	}
	fix1Unchanged(t, outside, "SECRET\n", "R1 instructions.md")
	if !regular || !strings.Contains(seen, "# Task") {
		t.Errorf("R1 instruction file regular=%v text %q", regular, seen)
	}
}

// R1: .nexus itself turned into a symlink to an outside directory, between
// two jobs and by the executor just before the commit.
func TestFix1_R1_SymlinkAtPrivateDir(t *testing.T) {
	for _, when := range []string{"between jobs", "executor end"} {
		t.Run(when, func(t *testing.T) {
			e := shellJobEnv(t, true)
			outDir := t.TempDir()
			sentinel := filepath.Join(outDir, "sentinel.txt")
			if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
				t.Fatal(err)
			}
			var regularDir bool
			e.ex.run = func(_ context.Context, n int, r ExecRequest) (ExecResult, error) {
				writeSessionChange(r, fmt.Sprintf("c%d.txt", n))
				if n == 1 && when == "executor end" {
					fix1Plant(t, filepath.Join(r.Dir, privateDirName), outDir)
				}
				if n == 2 {
					fi, err := os.Lstat(filepath.Join(r.Dir, privateDirName))
					regularDir = err == nil && fi.Mode().IsDir()
				}
				return ExecResult{SessionID: fmt.Sprintf("s_%d", n)}, nil
			}
			res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
			if res.Status != behavior.WorkerStatusSucceeded {
				t.Fatalf("job 1: %+v", res)
			}
			if when == "between jobs" {
				fix1Plant(t, filepath.Join(sessionWorktree(e), privateDirName), outDir)
			}
			res = runPayload(t, e, 2, sessionRunPayload(t, "s_1", ""))
			if res.Status != behavior.WorkerStatusSucceeded {
				t.Fatalf("job 2: %+v", res)
			}
			entries, err := os.ReadDir(outDir)
			if err != nil || len(entries) != 1 || entries[0].Name() != "sentinel.txt" {
				t.Errorf("R1 outside dir was written: %v, %v", entries, err)
			}
			fix1Unchanged(t, sentinel, "keep", "R1 .nexus")
			if !regularDir {
				t.Error("R1 .nexus is not a real directory during job 2")
			}
			if n := commitCount(t, sessionWorktree(e)); n == "" {
				t.Error("no commit")
			}
		})
	}
}

// R1: symlinks at the old .nexus/commit-msg.txt and .nexus/pr-body.md
// paths are never followed; the commit and the draft PR still work.
func TestFix1_R1_OldCommitMsgAndPRBodyPathsNotWritten(t *testing.T) {
	e := shellJobEnv(t, true)
	msgVictim := fix1Outside(t, "msg.txt", "M")
	bodyVictim := fix1Outside(t, "body.md", "B")
	e.ex.run = func(_ context.Context, n int, r ExecRequest) (ExecResult, error) {
		writeSessionChange(r, "plant.txt")
		fix1Plant(t, filepath.Join(r.Dir, privateDirName, "commit-msg.txt"), msgVictim)
		fix1Plant(t, filepath.Join(r.Dir, privateDirName, "pr-body.md"), bodyVictim)
		return ExecResult{SessionID: "s_1"}, nil
	}
	res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if res.Status != behavior.WorkerStatusSucceeded {
		t.Fatalf("run: %+v", res)
	}
	wt := sessionWorktree(e)
	if msg := gitIn(t, wt, "log", "-1", "--format=%B"); !strings.Contains(msg, "Created by the Nexus-Hub local worker") {
		t.Fatalf("commit message %q", msg)
	}
	runner := &sessionRepoRunner{}
	e.w.Repos.Runner = runner
	res = runPayload(t, e, 2, sessionPayload(t, sessionModePublish, testSessionKey, testSessionBranch, "", "", ""))
	if res.Status != behavior.WorkerStatusSucceeded || res.PRURL != jobPRURL {
		t.Fatalf("publish: %+v", res)
	}
	fix1Unchanged(t, msgVictim, "M", "R1 commit-msg.txt")
	fix1Unchanged(t, bodyVictim, "B", "R1 pr-body.md")
	stateJobs := filepath.Join(e.w.Cfg.StateDir, "jobs") + string(filepath.Separator)
	found := false
	runner.mu.Lock()
	for _, c := range runner.cmds {
		for i, a := range c.Args {
			if a == "--body-file" && i+1 < len(c.Args) {
				found = true
				if !strings.HasPrefix(c.Args[i+1], stateJobs) {
					t.Errorf("R1 PR body file %q is not in the job state dir", c.Args[i+1])
				}
			}
		}
	}
	runner.mu.Unlock()
	if !found {
		t.Error("R1 gh pr create had no --body-file")
	}
}

// R2: the settings of a real job deny the whole home, re-open only what the
// job needs and never a credential location.
func TestFix1_R2_SettingsDenyHomeAllowNoCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	localBin := filepath.Join(home, ".local", "bin")
	goBin := filepath.Join(home, "go", "bin")
	badDirs := []string{
		filepath.Join(home, ".claude", "bin"), filepath.Join(home, ".config", "tool", "bin"),
		filepath.Join(home, ".ssh"), filepath.Join(home, ".gnupg", "bin"), filepath.Join(home, ".aws", "bin"),
		filepath.Join(home, ".local", "state", "x"), home,
	}
	path := strings.Join(append([]string{localBin, goBin, "/usr/bin"}, badDirs...), string(os.PathListSeparator))
	t.Setenv("PATH", path)
	e := shellJobEnv(t, true)
	var req ExecRequest
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) { req = r; return ExecResult{}, nil }
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	if req.Shell == nil {
		t.Fatal("no shell spec")
	}
	_, fs, nw := sandboxOf(t, parseSettings(t, ClaudeSettingsJSON(req.Shell)))
	deny, read := strList(t, fs["denyRead"]), strList(t, fs["allowRead"])
	if !has(deny, home) {
		t.Errorf("R2 denyRead lacks $HOME: %v", deny)
	}
	for _, want := range []string{localBin, goBin, sessionWorktree(e)} {
		if !has(read, want) {
			t.Errorf("R2 allowRead lacks %s: %v", want, read)
		}
	}
	for _, p := range read {
		if p == home {
			t.Errorf("R2 allowRead re-opens $HOME itself")
		}
		for _, rel := range []string{".claude", ".config", ".ssh", ".gnupg", ".aws", ".local/state"} {
			root := filepath.Join(home, rel)
			if p == root || strings.HasPrefix(p, root+string(filepath.Separator)) {
				t.Errorf("R2 allowRead has credential path %s", p)
			}
		}
	}
	want := []string{"proxy.golang.org", "sum.golang.org", "codeload.github.com", "objects.githubusercontent.com", "raw.githubusercontent.com", "pkg.go.dev"}
	if got := strList(t, nw["allowedDomains"]); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("R2 default domains %v", got)
	}
	if got := strings.Join(DefaultShellDomains, ","); got != strings.Join(want, ",") {
		t.Errorf("R2 DefaultShellDomains %v", DefaultShellDomains)
	}
}

// R2: unit view of shellPathReadDirs.
func TestFix1_R2_ShellPathReadDirs(t *testing.T) {
	home := "/home/u"
	pathEnv := strings.Join([]string{"/usr/bin", home + "/.local/bin", home + "/go/bin", home + "/.claude/local", home + "/.config/x", home + "/.local/state/y", home + "/.ssh", home, home + "/.local", "relative/bin", ""}, ":")
	got := shellPathReadDirs(home, pathEnv, home+"/bin/nh")
	want := []string{home + "/.local/bin", home + "/go/bin", home + "/bin"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v want %v", got, want)
	}
	if got := shellPathReadDirs("", pathEnv, "/x/nh"); len(got) != 0 {
		t.Errorf("no home: %v", got)
	}
}

func fix1Helper(hub *fakeSessionHub, now *time.Time) *jobHelper {
	j := newJobHelperFor(hub, nil, nil)
	j.nowFunc = func() time.Time { return *now }
	return j
}

// R3: at most 30 hub ci calls per job; the 31st distinct call is refused.
func TestFix1_R3_CILimit(t *testing.T) {
	hub := &fakeSessionHub{ciText: "CI: ok"}
	now := time.Unix(1_000_000, 0)
	j := fix1Helper(hub, &now)
	for i := 0; i < 30; i++ {
		if text, ok := j.handle(context.Background(), "ci", ""); !ok || text != "CI: ok" {
			t.Fatalf("call %d: %q %v", i+1, text, ok)
		}
		now = now.Add(helperCICache + time.Second)
	}
	if len(hub.leases) != 30 {
		t.Fatalf("hub saw %d calls", len(hub.leases))
	}
	text, ok := j.handle(context.Background(), "ci", "")
	if ok || text != "Đã kiểm tra CI quá nhiều lần cho việc này." {
		t.Errorf("31st call: %q %v", text, ok)
	}
	if len(hub.leases) != 30 {
		t.Errorf("31st call reached the hub: %d", len(hub.leases))
	}
}

// R3: a reply within 30 s comes from the cache; an empty reply is not cached.
func TestFix1_R3_CICache(t *testing.T) {
	hub := &fakeSessionHub{ciText: "CI: ok"}
	now := time.Unix(1_000_000, 0)
	j := fix1Helper(hub, &now)
	for i := 0; i < 5; i++ {
		if text, ok := j.handle(context.Background(), "ci", ""); !ok || text != "CI: ok" {
			t.Fatalf("call %d: %q %v", i, text, ok)
		}
		now = now.Add(5 * time.Second)
	}
	if len(hub.leases) != 1 {
		t.Fatalf("cache hits called the hub: %d", len(hub.leases))
	}
	now = now.Add(helperCICache)
	_, _ = j.handle(context.Background(), "ci", "")
	if len(hub.leases) != 2 {
		t.Errorf("expired cache did not refetch: %d", len(hub.leases))
	}

	empty := &fakeSessionHub{ciText: ""}
	j2 := fix1Helper(empty, &now)
	_, _ = j2.handle(context.Background(), "ci", "")
	_, _ = j2.handle(context.Background(), "ci", "")
	if len(empty.leases) != 2 {
		t.Errorf("empty reply was cached: %d hub calls", len(empty.leases))
	}
}

// R3: cache hits are free: after the limit is spent, a fresh cache entry
// is still served.
func TestFix1_R3_CacheHitsDoNotCountTowardLimit(t *testing.T) {
	hub := &fakeSessionHub{ciText: "CI: ok"}
	now := time.Unix(1_000_000, 0)
	j := fix1Helper(hub, &now)
	for i := 0; i < 30; i++ {
		_, _ = j.handle(context.Background(), "ci", "")
		if i < 29 {
			now = now.Add(helperCICache + time.Second)
		}
	}
	for i := 0; i < 10; i++ { // all inside 30 s of the last real call
		if text, ok := j.handle(context.Background(), "ci", ""); !ok || text != "CI: ok" {
			t.Fatalf("cache hit %d refused: %q %v", i, text, ok)
		}
	}
	if len(hub.leases) != 30 {
		t.Errorf("hub calls %d", len(hub.leases))
	}
}

// R4: the job-time re-check turns the shell off for that job only.
func TestFix1_R4_JobTimeRecheckTurnsShellOff(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(e *jobEnv)
		reason string
	}{
		{"old claude", func(e *jobEnv) { v := "2.1.336"; e.ex.ver = &v }, ShellReasonClaudeVersion},
		{"bwrap missing", func(e *jobEnv) { lookPathFunc = lookAll("socat") }, ShellReasonBwrap},
		{"socat missing", func(e *jobEnv) { lookPathFunc = lookAll("bwrap") }, ShellReasonSocat},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := shellJobEnv(t, true) // the start check said OK
			cl := &captureLog{}
			e.w.Log = log.New(cl, "", 0)
			c.mutate(e)
			e.ex.run = func(_ context.Context, n int, r ExecRequest) (ExecResult, error) {
				if _, ok := envLast(r.Env, "NEXUS_DIR"); ok && n == 1 {
					t.Error("R4 NEXUS_DIR set although the shell is off")
				}
				return ExecResult{}, nil
			}
			res := runPayload(t, e, 1, sessionRunPayload(t, "", ""))
			reqs := e.ex.requests()
			if len(reqs) != 1 || reqs[0].Shell != nil {
				t.Fatalf("R4 requests %+v", reqs)
			}
			if res.Shell == nil || *res.Shell {
				t.Errorf("R4 result.Shell %v", res.Shell)
			}
			args := claudeArgs(t, reqs[0].Shell, reqs[0].Dir)
			if has(csv(argValue(args, "--allowedTools")), "Bash") || argValue(args, "--settings") != preP3bSettings {
				t.Error("R4 args still carry the shell")
			}
			id := fmt.Sprintf("0123abcd-0000-4000-8000-%012d", 1)
			if want := "worker: shell off for job " + id + " (" + c.reason + ")"; !strings.Contains(cl.String(), want) {
				t.Errorf("R4 log lacks %q:\n%s", want, cl.String())
			}
			// Later jobs get the shell back once the host is capable again.
			lookPathFunc = lookAll("bwrap", "socat")
			v := ShellMinVersion
			e.ex.ver = &v
			res = runPayload(t, e, 2, sessionRunPayload(t, "", ""))
			if res.Shell == nil || !*res.Shell {
				t.Errorf("R4 shell stayed off for the next job: %v", res.Shell)
			}
		})
	}
}

// R5: each session has its own Go caches under <state>/shell-cache/<key>;
// closing the session removes only its own directory.
func TestFix1_R5_PerSessionCachesAndCloseCleanup(t *testing.T) {
	e := shellJobEnv(t, true)
	specs := map[string]*ShellSpec{}
	e.ex.run = func(_ context.Context, n int, r ExecRequest) (ExecResult, error) {
		specs[r.Dir] = r.Shell
		writeSessionChange(r, fmt.Sprintf("c%d.txt", n))
		return ExecResult{SessionID: fmt.Sprintf("s_%d", n)}, nil
	}
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	runPayload(t, e, 2, sessionPayload(t, sessionModeRun, fix1SecondSession, fix1SecondBranch, "", "", "change the repository"))
	s1, s2 := specs[sessionWorktree(e)], specs[e.w.Repos.SessionWorktreePath(fix1SecondSession)]
	if s1 == nil || s2 == nil {
		t.Fatalf("specs %v", specs)
	}
	if s1.GoModCache == s2.GoModCache || s1.GoBuildCache == s2.GoBuildCache {
		t.Errorf("R5 sessions share caches: %s %s", s1.GoModCache, s2.GoModCache)
	}
	base := filepath.Join(e.w.Cfg.StateDir, "shell-cache")
	k1, k2 := filepath.Join(base, testSessionKey), filepath.Join(base, fix1SecondSession)
	if s1.GoModCache != filepath.Join(k1, "gomod") || s1.GoBuildCache != filepath.Join(k1, "gobuild") ||
		s2.GoModCache != filepath.Join(k2, "gomod") || s2.GoBuildCache != filepath.Join(k2, "gobuild") {
		t.Errorf("R5 cache paths %+v %+v", s1, s2)
	}
	if err := os.WriteFile(filepath.Join(k1, "gomod", "blob"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	res := runPayload(t, e, 3, sessionPayload(t, sessionModeClose, testSessionKey, testSessionBranch, "", "", ""))
	if res.Status != behavior.WorkerStatusSucceeded {
		t.Fatalf("close: %+v", res)
	}
	if _, err := os.Stat(k1); !os.IsNotExist(err) {
		t.Errorf("R5 close left %s: %v", k1, err)
	}
	if _, err := os.Stat(filepath.Join(k2, "gomod")); err != nil {
		t.Errorf("R5 close removed the other session's cache: %v", err)
	}
}

// N1: closing a session removes a module cache made of read-only trees
// (0555 dirs, 0444 files), like Go's own.
func TestFix1_N1_CloseRemovesReadOnlyModuleCache(t *testing.T) {
	e := shellJobEnv(t, true)
	e.ex.run = func(_ context.Context, _ int, r ExecRequest) (ExecResult, error) {
		writeSessionChange(r, "c.txt")
		return ExecResult{SessionID: "s_1"}, nil
	}
	runPayload(t, e, 1, sessionRunPayload(t, "", ""))
	mod, _ := sessionShellCacheDirs(e.w.Cfg.StateDir, testSessionKey)
	deep := filepath.Join(mod, "cache", "download", "example.com", "m@v1.0.0")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(deep, "go.mod"), []byte("module m\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{deep, filepath.Dir(deep), filepath.Join(mod, "cache", "download", "example.com"), filepath.Join(mod, "cache", "download"), filepath.Join(mod, "cache"), mod} {
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
	}
	key := filepath.Join(e.w.Cfg.StateDir, "shell-cache", testSessionKey)
	t.Cleanup(func() { _ = removeTree(key) }) // never leave a 0555 tree for TempDir cleanup
	res := runPayload(t, e, 2, sessionPayload(t, sessionModeClose, testSessionKey, testSessionBranch, "", "", ""))
	if res.Status != behavior.WorkerStatusSucceeded {
		t.Fatalf("close: %+v", res)
	}
	if _, err := os.Lstat(key); !os.IsNotExist(err) {
		t.Errorf("N1 read-only cache remains: %v", err)
	}
}

// N1: removeTree never follows a symlink: the outside directory keeps its
// mode and contents, and the link itself is removed.
func TestFix1_N1_RemoveTreeDoesNotFollowSymlinks(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(outside, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(outside, 0o700) })
	tree := filepath.Join(t.TempDir(), "tree")
	if err := os.MkdirAll(filepath.Join(tree, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(tree, "sub", "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(tree, "sub"), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := removeTree(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !os.IsNotExist(err) {
		t.Errorf("tree remains: %v", err)
	}
	fi, err := os.Stat(outside)
	if err != nil || fi.Mode().Perm() != 0o555 {
		t.Errorf("outside dir mode %v, %v", fi, err)
	}
	if b, err := os.ReadFile(filepath.Join(outside, "keep.txt")); err != nil || string(b) != "keep" {
		t.Errorf("outside content %q, %v", b, err)
	}
}
