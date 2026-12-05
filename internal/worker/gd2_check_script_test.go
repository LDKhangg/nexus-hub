package worker

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// GĐ2 P3b tests for scripts/check.sh (REQ-8) and the docs text (REQ-9).
// The script runs in a throwaway git repo with a PATH that holds only stub
// toolchain commands and the few system tools the script itself needs; the
// real go, make, goose and sqlc are never started.

func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "check.sh")); err != nil {
		t.Fatalf("scripts/check.sh not found: %v", err)
	}
	return root
}

func stub(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

type checkOpts struct {
	goBuildFails bool
	gofmtOutput  string
	noGoose      bool
	noSqlc       bool
	generateEdit bool
	docsFail     bool
}

func runCheck(t *testing.T, o checkOpts) (string, int) {
	t.Helper()
	script, err := os.ReadFile(filepath.Join(repoRoot(t), "scripts", "check.sh"))
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	bin := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "scripts", "check.sh"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	// System tools the script itself uses.
	for _, tool := range []string{"bash", "git", "mktemp", "tail", "sed", "diff", "dirname", "rm", "cat", "sh", "env", "touch", "printf", "echo"} {
		p, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		_ = os.Symlink(p, filepath.Join(bin, tool))
	}
	if _, err := os.Stat(filepath.Join(bin, "bash")); err != nil {
		t.Fatal("bash not found on this machine; check.sh cannot be tested")
	}
	build := "exit 0"
	if o.goBuildFails {
		build = `[ "$1" = build ] && { echo "build exploded"; exit 1; }; exit 0`
	}
	stub(t, bin, "go", build)
	stub(t, bin, "gofmt", "printf '%s' '"+o.gofmtOutput+"'; [ -n '"+o.gofmtOutput+"' ] && echo; exit 0")
	mk := `case "$1" in
docs-check) ` + map[bool]string{true: "echo docs broken; exit 1", false: "exit 0"}[o.docsFail] + ` ;;
generate) ` + map[bool]string{true: "echo drift > generated.txt; exit 0", false: "exit 0"}[o.generateEdit] + ` ;;
esac
exit 0`
	stub(t, bin, "make", mk)
	if !o.noGoose {
		stub(t, bin, "goose", "exit 0")
	}
	if !o.noSqlc {
		stub(t, bin, "sqlc", "exit 0")
	}
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "init"}} {
		c := exec.Command(filepath.Join(bin, "git"), args...)
		c.Dir = repo
		c.Env = []string{"PATH=" + bin, "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	c := exec.Command(filepath.Join(bin, "bash"), filepath.Join(repo, "scripts", "check.sh"))
	c.Dir = repo
	c.Env = []string{"PATH=" + bin, "HOME=" + t.TempDir(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err = c.Run()
	rc := 0
	if ee, ok := err.(*exec.ExitError); ok {
		rc = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), rc
}

func hasLine(out, line string) bool {
	for _, l := range strings.Split(out, "\n") {
		if l == line {
			return true
		}
	}
	return false
}

// K1
func TestCheckScript_AllStepsOK(t *testing.T) {
	out, rc := runCheck(t, checkOpts{})
	for _, l := range []string{"ok build", "ok vet", "ok gofmt", "ok docs", "ok migrations", "ok generate"} {
		if !hasLine(out, l) {
			t.Errorf("missing %q in:\n%s", l, out)
		}
	}
	if rc != 0 || strings.Contains(out, "fail ") {
		t.Errorf("rc %d:\n%s", rc, out)
	}
}

// K2
func TestCheckScript_GofmtOutputFails(t *testing.T) {
	out, rc := runCheck(t, checkOpts{gofmtOutput: "internal/x/bad.go"})
	if rc != 1 || !hasLine(out, "fail gofmt") || !strings.Contains(out, "internal/x/bad.go") {
		t.Fatalf("rc %d:\n%s", rc, out)
	}
	if !hasLine(out, "ok build") {
		t.Errorf("earlier steps must still report:\n%s", out)
	}
}

// K3
func TestCheckScript_FailureDoesNotStopLaterSteps(t *testing.T) {
	out, rc := runCheck(t, checkOpts{goBuildFails: true})
	if rc != 1 || !hasLine(out, "fail build") || !strings.Contains(out, "build exploded") {
		t.Fatalf("rc %d:\n%s", rc, out)
	}
	for _, l := range []string{"ok vet", "ok gofmt", "ok docs", "ok migrations", "ok generate"} {
		if !hasLine(out, l) {
			t.Errorf("step after the failure did not run: %q missing:\n%s", l, out)
		}
	}
	out, rc = runCheck(t, checkOpts{docsFail: true})
	if rc != 1 || !hasLine(out, "fail docs") {
		t.Fatalf("docs fail: rc %d:\n%s", rc, out)
	}
}

// K4
func TestCheckScript_MissingToolsAreSkippedNotFailed(t *testing.T) {
	out, rc := runCheck(t, checkOpts{noGoose: true, noSqlc: true})
	if rc != 0 || !hasLine(out, "skip migrations") || !hasLine(out, "skip generate") || strings.Contains(out, "fail ") {
		t.Fatalf("rc %d:\n%s", rc, out)
	}
	out, rc = runCheck(t, checkOpts{noGoose: true})
	if rc != 0 || !hasLine(out, "skip migrations") || !hasLine(out, "ok generate") {
		t.Fatalf("goose only: rc %d:\n%s", rc, out)
	}
}

// K5
func TestCheckScript_GenerateDriftFails(t *testing.T) {
	out, rc := runCheck(t, checkOpts{generateEdit: true})
	if rc != 1 || !hasLine(out, "fail generate") {
		t.Fatalf("rc %d:\n%s", rc, out)
	}
}

// K6 (REQ-9): the docs name what the owner needs to enable and use shell.v1.
func TestDocs_ShellRunbookAndWorkerRole(t *testing.T) {
	root := repoRoot(t)
	rb, err := os.ReadFile(filepath.Join(root, "docs", "runbooks", "self-host-home.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"shell.v1", "bwrap", "socat", "2.1.337", "allowed_domains", "nexus"} {
		if !strings.Contains(string(rb), s) {
			t.Errorf("runbook lacks %q", s)
		}
	}
	ag, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	row := ""
	for _, l := range strings.Split(string(ag), "\n") {
		if strings.Contains(l, "**Hub session worker**") {
			row = l
		}
	}
	if row == "" {
		t.Fatal("AGENTS.md has no Hub session worker role row")
	}
	for _, s := range []string{"scripts/check.sh", "nexus ci", "pushes"} {
		if !strings.Contains(row, s) {
			t.Errorf("role row lacks %q", s)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "scripts", "check.sh")); err != nil {
		t.Error(err)
	}
	fi, _ := os.Stat(filepath.Join(root, "scripts", "check.sh"))
	if fi != nil && fi.Mode()&0o111 == 0 {
		t.Error("scripts/check.sh is not executable")
	}
}
