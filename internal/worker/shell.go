package worker

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Reason codes of a failed shell check, logged once at worker start.
const (
	ShellReasonOS            = "os"
	ShellReasonBwrap         = "bwrap"
	ShellReasonSocat         = "socat"
	ShellReasonExecutor      = "executor"
	ShellReasonClaudeVersion = "claude_version"
)

// DefaultShellDomains is the network allow list of sandboxed Bash when
// claude.shell.allowed_domains is empty.
var DefaultShellDomains = []string{
	"proxy.golang.org", "sum.golang.org",
	"codeload.github.com", "objects.githubusercontent.com", "raw.githubusercontent.com", "pkg.go.dev",
}

// ShellCheck is the result of the start-up shell check.
type ShellCheck struct {
	OK     bool
	Reason string
}

// CheckShell reports whether this device can run Bash inside Claude Code's
// bubblewrap sandbox: Linux, bwrap and socat on PATH, the claude executor
// at ShellMinVersion or newer (older releases ignore the sandbox keys).
func CheckShell(goos string, lookPath func(string) (string, error), executor, version string) ShellCheck {
	if goos != "linux" {
		return ShellCheck{Reason: ShellReasonOS}
	}
	if lookPath == nil {
		return ShellCheck{Reason: ShellReasonBwrap}
	}
	if _, err := lookPath("bwrap"); err != nil {
		return ShellCheck{Reason: ShellReasonBwrap}
	}
	if _, err := lookPath("socat"); err != nil {
		return ShellCheck{Reason: ShellReasonSocat}
	}
	if executor != ExecutorClaude {
		return ShellCheck{Reason: ShellReasonExecutor}
	}
	if !versionAtLeast(version, ShellMinVersion) {
		return ShellCheck{Reason: ShellReasonClaudeVersion}
	}
	return ShellCheck{OK: true}
}

func versionAtLeast(v, minVersion string) bool {
	got, ok := parseClaudeVersion(v)
	if !ok {
		return false
	}
	min, _ := parseClaudeVersion(minVersion)
	for i := range got {
		if got[i] != min[i] {
			return got[i] > min[i]
		}
	}
	return true
}

var lookPathFunc = exec.LookPath

// currentShellCheck runs CheckShell against the real machine.
func currentShellCheck(exec Executor, version string) ShellCheck {
	name := ""
	if exec != nil {
		name = exec.Name()
	}
	return CheckShell(runtime.GOOS, lookPathFunc, name, version)
}

// ShellSpec describes the sandbox of one session run. WriteDirs holds every
// writable directory (the worktree, the temp dir, the Go caches); ReadDirs
// re-opens read access under the denied roots (the worktree, its clone's
// .git directory). DenyRead adds to the credential paths that
// ClaudeSettingsJSON always denies.
type ShellSpec struct {
	TempDir   string
	WriteDirs []string
	ReadDirs  []string
	DenyRead  []string
	Domains   []string
	Mailbox   string
	// Worker-private Go caches of the run; empty keeps the inherited ones.
	GoModCache   string
	GoBuildCache string
}

// allWriteDirs is WriteDirs plus TempDir, without duplicates.
func (s *ShellSpec) allWriteDirs() []string {
	return dedupe(append(append([]string{}, s.WriteDirs...), s.TempDir))
}

// homeDenyRead are the locations under the owner's home that Bash must not
// read: the whole home dir (allowRead re-opens only what the job needs, the
// narrower path wins) plus the credential locations by name.
func homeDenyRead(home string) []string {
	if home == "" {
		return nil
	}
	rel := []string{".claude/.credentials.json", ".claude.json", ".ssh", ".config", ".gnupg", ".aws", ".local/state", ".netrc", ".git-credentials"}
	out := make([]string, 0, len(rel)+1)
	out = append(out, home)
	for _, r := range rel {
		out = append(out, filepath.Join(home, filepath.FromSlash(r)))
	}
	return out
}

func dedupe(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, p := range in {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

type settingsPermissions struct {
	BlockReads  bool `json:"blockReadsOutsideWorkingDirectories"`
	BlockWrites bool `json:"blockWritesOutsideWorkingDirectories"`
}

type settingsFilesystem struct {
	AllowWrite []string `json:"allowWrite"`
	DenyRead   []string `json:"denyRead"`
	AllowRead  []string `json:"allowRead"`
}

type settingsNetwork struct {
	AllowedDomains  []string `json:"allowedDomains"`
	StrictAllowlist bool     `json:"strictAllowlist"`
}

type settingsSandbox struct {
	Enabled                  bool               `json:"enabled"`
	FailIfUnavailable        bool               `json:"failIfUnavailable"`
	AllowUnsandboxedCommands bool               `json:"allowUnsandboxedCommands"`
	Filesystem               settingsFilesystem `json:"filesystem"`
	Network                  settingsNetwork    `json:"network"`
}

type shellSettings struct {
	Permissions settingsPermissions `json:"permissions"`
	Sandbox     settingsSandbox     `json:"sandbox"`
}

// ClaudeSettingsJSON is the inline `claude --settings` value. nil is the
// permission-only block of file-tool runs, byte for byte. A spec adds the
// fail-closed Bash sandbox.
func ClaudeSettingsJSON(s *ShellSpec) string {
	if s == nil {
		return claudeSettingsJSON
	}
	home, _ := os.UserHomeDir()
	domains := dedupe(s.Domains)
	if len(domains) == 0 {
		domains = append([]string(nil), DefaultShellDomains...)
	}
	v := shellSettings{
		Permissions: settingsPermissions{BlockReads: true, BlockWrites: true},
		Sandbox: settingsSandbox{
			Enabled: true, FailIfUnavailable: true, AllowUnsandboxedCommands: false,
			Filesystem: settingsFilesystem{
				AllowWrite: absAll(s.allWriteDirs()),
				DenyRead:   absAll(dedupe(append(homeDenyRead(home), s.DenyRead...))),
				AllowRead:  absAll(dedupe(append(append([]string{}, s.ReadDirs...), s.TempDir))),
			},
			Network: settingsNetwork{AllowedDomains: domains, StrictAllowlist: true},
		},
	}
	b, err := json.Marshal(v)
	if err != nil { // cannot happen: plain structs of strings and bools
		return claudeSettingsJSON
	}
	return string(b)
}

func absAll(in []string) []string {
	out := make([]string, 0, len(in))
	for _, p := range in {
		if a, err := filepath.Abs(p); err == nil {
			p = a
		}
		out = append(out, p)
	}
	return out
}

// ShellEnv turns an executor environment into the environment of a shell
// run (L5): no GH_CONFIG_DIR, SHELL=/bin/bash, TMPDIR and NEXUS_DIR under
// the job's temp dir, and <temp>/bin first on PATH. nhPath is the nh
// binary behind <temp>/bin/nexus; the caller links it, so it does not
// change the environment.
func ShellEnv(env []string, s ShellSpec, nhPath string) []string {
	_ = nhPath
	oldPath := ""
	out := make([]string, 0, len(env)+4)
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "GH_CONFIG_DIR", "SHELL", "TMPDIR", "NEXUS_DIR":
			continue
		case "PATH":
			oldPath = v
			continue
		}
		out = append(out, kv)
	}
	bin := filepath.Join(s.TempDir, "bin")
	path := bin
	if oldPath != "" {
		path = bin + string(os.PathListSeparator) + oldPath
	}
	out = append(out, "SHELL=/bin/bash", "TMPDIR="+s.TempDir, "NEXUS_DIR="+s.Mailbox, "PATH="+path)
	if s.GoModCache != "" && s.GoBuildCache != "" {
		out = withGoCaches(out, s.GoModCache, s.GoBuildCache)
	}
	return out
}

// withGoCaches replaces GOMODCACHE and GOCACHE in env.
func withGoCaches(env []string, mod, build string) []string {
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if k == "GOMODCACHE" || k == "GOCACHE" {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOMODCACHE="+mod, "GOCACHE="+build)
}

// shellPathReadDirs are the directories under home that stay readable for
// Bash: every PATH directory below home (for example ~/.local/bin,
// ~/go/bin) and the directory of the worker executable. A directory that is
// home itself, or is or lies inside a credential location, is never opened.
func shellPathReadDirs(home, pathEnv, exe string) []string {
	if home == "" {
		return nil
	}
	home = filepath.Clean(home)
	banned := homeDenyRead(home)[1:]
	banned = append(banned, filepath.Join(home, ".claude"))
	ok := func(d string) bool {
		d = filepath.Clean(d)
		if !filepath.IsAbs(d) || !strings.HasPrefix(d, home+string(filepath.Separator)) {
			return false
		}
		for _, b := range banned {
			if d == b || strings.HasPrefix(d, b+string(filepath.Separator)) || strings.HasPrefix(b, d+string(filepath.Separator)) {
				return false
			}
		}
		return true
	}
	var out []string
	for _, d := range filepath.SplitList(pathEnv) {
		if d != "" && ok(d) {
			out = append(out, filepath.Clean(d))
		}
	}
	if exe != "" {
		if d := filepath.Dir(exe); ok(d) {
			out = append(out, d)
		}
	}
	return dedupe(out)
}
