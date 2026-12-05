package worker

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	gitTimeout      = 10 * time.Minute
	worktreesSubdir = ".nexus-worktrees"
	sessionsSubdir  = "sessions"
	branchPrefix    = "nexus/"
)

// Repos does the git and gh work of a job with the owner's local
// credentials. Every command is argv-only (no shell).
type Repos struct {
	Git       string
	GH        string
	CloneWith string // gh | git
	ReposDir  string
	Runner    Runner
	Env       []string // GitEnv(os.Environ()) when nil
}

var (
	errWorkspace = errors.New("workspace preparation failed")
	shaRE        = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	refNameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,199}$`)
	prURLRE      = regexp.MustCompile(`https://github\.com/[A-Za-z0-9-]+/[A-Za-z0-9._-]+/pull/[0-9]+`)
)

func (r *Repos) env() []string {
	if r.Env != nil {
		return r.Env
	}
	return GitEnv(os.Environ())
}

// run runs a git/gh command and returns its exit code and bounded stdout.
// Inside a job worktree it first checks that the worktree's .git link
// still points to its own git directory, and every command runs with
// repository settings that execute code turned off (gitSafetyEnv): the
// executor can write files in the worktree, never code the worker runs.
func (r *Repos) run(ctx context.Context, dir, bin string, args ...string) (int, string, error) {
	if err := r.checkGitLink(dir); err != nil {
		return -1, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()
	out := newCapBuffer(1 << 20)
	exit, err := r.Runner.Run(ctx, Cmd{Dir: dir, Name: bin, Args: args, Env: gitSafetyEnv(r.env()), Stdout: out})
	return exit, out.String(), err
}

// gitSafetyEnv overrides, with command-line precedence (GIT_CONFIG_COUNT),
// the git settings that make git run a program on add, diff, commit or
// push: core.fsmonitor and hooks. Inherited config overrides, GIT_DIR and
// GIT_WORK_TREE are dropped so the worktree's own git directory is used.
func gitSafetyEnv(env []string) []string {
	out := make([]string, 0, len(env)+5)
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		u := strings.ToUpper(k)
		if u == "GIT_CONFIG_COUNT" || u == "GIT_CONFIG_PARAMETERS" || u == "GIT_DIR" || u == "GIT_WORK_TREE" ||
			strings.HasPrefix(u, "GIT_CONFIG_KEY_") || strings.HasPrefix(u, "GIT_CONFIG_VALUE_") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GIT_CONFIG_COUNT=2",
		"GIT_CONFIG_KEY_0=core.fsmonitor", "GIT_CONFIG_VALUE_0=false",
		"GIT_CONFIG_KEY_1=core.hooksPath", "GIT_CONFIG_VALUE_1="+os.DevNull)
}

var errGitLink = errors.New("the worktree git link was changed")

// realPath resolves symlinks (macOS /var -> /private/var); p itself when it
// cannot be resolved.
func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// checkGitLink refuses a command inside a job worktree whose .git is not
// the regular file git wrote, pointing into <clone>/.git/worktrees/. An
// executor that rewrote it could point git at a directory it controls
// (with its own config and hooks).
func (r *Repos) checkGitLink(dir string) error {
	if r.ReposDir == "" || dir == "" {
		return nil
	}
	sep := string(filepath.Separator)
	clean := filepath.Clean(dir)
	root := filepath.Join(r.ReposDir, worktreesSubdir) + sep
	if strings.HasPrefix(clean, filepath.Join(r.ReposDir, sessionsSubdir)+sep) {
		root = filepath.Join(r.ReposDir, sessionsSubdir) + sep
	} else if !strings.HasPrefix(clean, root) {
		return nil // not inside a job worktree
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(clean, root), sep)
	if first == "" {
		return nil
	}
	wt := root + first
	link := filepath.Join(wt, ".git")
	fi, err := os.Lstat(link)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > 4096 {
		return errGitLink
	}
	data, err := os.ReadFile(link)
	if err != nil {
		return errGitLink
	}
	p, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	p = strings.TrimSpace(p)
	if !ok || p == "" || strings.ContainsAny(p, "\n\r\x00") {
		return errGitLink
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(wt, p)
	}
	p = realPath(filepath.Clean(p))
	repos := realPath(filepath.Clean(r.ReposDir))
	if !strings.HasPrefix(p, repos+sep) || strings.HasPrefix(p+sep, filepath.Join(repos, worktreesSubdir)+sep) ||
		!strings.Contains(p, sep+".git"+sep+"worktrees"+sep) {
		return errGitLink
	}
	return nil
}

func (r *Repos) git(ctx context.Context, dir string, args ...string) (string, error) {
	exit, out, err := r.run(ctx, dir, r.Git, args...)
	if err != nil {
		return "", err
	}
	if exit != 0 {
		return out, fmt.Errorf("git %s failed", args[0])
	}
	return out, nil
}

// ClonePath is where repo ("owner/name") is cloned.
func (r *Repos) ClonePath(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	return filepath.Join(r.ReposDir, owner, name)
}

// WorktreePath is the worktree of a job. A job id that is not a plain id
// (jobIDRE) never becomes a path element: it maps to "x-<hash>" (D-B-3).
func (r *Repos) WorktreePath(jobID string) string {
	return filepath.Join(r.ReposDir, worktreesSubdir, safeJobName(jobID))
}

// SessionWorktreePath is the stable worktree of one work session.
func (r *Repos) SessionWorktreePath(key string) string {
	return filepath.Join(r.ReposDir, sessionsSubdir, key)
}

func (r *Repos) isSessionWorktreePath(path string) bool {
	root := filepath.Join(r.ReposDir, sessionsSubdir) + string(filepath.Separator)
	return strings.HasPrefix(filepath.Clean(path), root)
}

func safeJobName(jobID string) string {
	if jobIDRE.MatchString(jobID) {
		return jobID
	}
	sum := sha256.Sum256([]byte(jobID))
	return "x-" + hex.EncodeToString(sum[:8])
}

// EnsureClone clones repo when missing, else fetches origin (W9).
func (r *Repos) EnsureClone(ctx context.Context, repo string) (string, error) {
	if !ValidRepo(repo) {
		return "", errWorkspace
	}
	dir := r.ClonePath(repo)
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() {
		if _, err := r.git(ctx, dir, "fetch", "--prune", "--quiet", "origin"); err != nil {
			return "", errWorkspace
		}
		return dir, nil
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return "", errWorkspace
	}
	if _, err := os.Stat(dir); err == nil {
		return "", errWorkspace // something else is there; never overwrite it
	}
	var exit int
	var err error
	if r.CloneWith == "git" {
		exit, _, err = r.run(ctx, filepath.Dir(dir), r.Git, "clone", "--quiet", "https://github.com/"+repo+".git", dir)
	} else {
		exit, _, err = r.run(ctx, filepath.Dir(dir), r.GH, "repo", "clone", repo, dir, "--", "--quiet")
	}
	if err != nil || exit != 0 {
		_ = os.RemoveAll(dir)
		return "", errWorkspace
	}
	return dir, nil
}

// DefaultBranch returns origin's default branch name.
func (r *Repos) DefaultBranch(ctx context.Context, clone string) (string, error) {
	out, err := r.git(ctx, clone, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD")
	if err != nil {
		if _, err := r.git(ctx, clone, "remote", "set-head", "origin", "--auto"); err != nil {
			return "", errWorkspace
		}
		if out, err = r.git(ctx, clone, "symbolic-ref", "--quiet", "--short", "refs/remotes/origin/HEAD"); err != nil {
			return "", errWorkspace
		}
	}
	b, ok := strings.CutPrefix(strings.TrimSpace(out), "origin/")
	if !ok || !refNameRE.MatchString(b) || strings.Contains(b, "..") {
		return "", errWorkspace
	}
	return b, nil
}

// BranchName is nexus/<task-id>-<short> (REQ-5).
func BranchName(taskID, jobID string) string {
	t := strings.ToLower(taskID)
	var sb strings.Builder
	for _, c := range t {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			sb.WriteRune(c)
		case c == '-' || c == '_' || c == '.':
			sb.WriteByte('-')
		}
	}
	t = strings.Trim(sb.String(), "-")
	if len(t) > 40 {
		t = strings.Trim(t[:40], "-")
	}
	if t == "" {
		t = "job"
	}
	var sh strings.Builder
	for _, c := range strings.ToLower(safeJobName(jobID)) {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			sh.WriteRune(c)
		}
	}
	short := sh.String()
	if len(short) > 8 {
		short = short[:8]
	}
	if short == "" {
		short = "x"
	}
	return branchPrefix + t + "-" + short
}

// PrepareWorktree creates (or reuses, on a resumed attempt) the job's
// worktree on branch from origin/<defaultBranch>, and creates the private
// .nexus directory (never staged, see StageAndDiff). It returns the base
// commit.
func (r *Repos) PrepareWorktree(ctx context.Context, clone, jobID, branch, defaultBranch string) (string, string, error) {
	wt := r.WorktreePath(jobID)
	base, err := r.git(ctx, clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+defaultBranch+"^{commit}")
	base = strings.TrimSpace(base)
	if err != nil || !shaRE.MatchString(base) {
		return "", "", errWorkspace
	}
	if fi, err := os.Stat(filepath.Join(wt, ".git")); err == nil && !fi.IsDir() {
		cur, err := r.git(ctx, wt, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || strings.TrimSpace(cur) != branch {
			return "", "", errWorkspace
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
			return "", "", errWorkspace
		}
		_, _ = r.git(ctx, clone, "worktree", "prune")
		if _, err := r.git(ctx, clone, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			_, err = r.git(ctx, clone, "worktree", "add", "--quiet", wt, branch)
			if err != nil {
				return "", "", errWorkspace
			}
		} else if _, err := r.git(ctx, clone, "worktree", "add", "--quiet", "--no-track", "-b", branch, wt, base); err != nil {
			return "", "", errWorkspace
		}
	}
	if err := r.excludePrivate(ctx, wt); err != nil {
		return "", "", errWorkspace
	}
	if err := os.MkdirAll(filepath.Join(wt, privateDirName), 0o700); err != nil {
		return "", "", errWorkspace
	}
	return wt, base, nil
}

// PrepareSessionWorktree creates or reuses a stable session worktree. A new
// worktree starts from the existing local session branch, or origin/default.
func (r *Repos) PrepareSessionWorktree(ctx context.Context, clone, key, branch, defaultBranch string) (string, error) {
	if !sessionKeyRE.MatchString(key) || !validJobBranch(branch) || !strings.HasPrefix(branch, "nexus/session-") {
		return "", errWorkspace
	}
	wt := r.SessionWorktreePath(key)
	if fi, err := os.Stat(filepath.Join(wt, ".git")); err == nil && !fi.IsDir() {
		cur, err := r.git(ctx, wt, "rev-parse", "--abbrev-ref", "HEAD")
		if err != nil || strings.TrimSpace(cur) != branch {
			return "", errWorkspace
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(wt), 0o700); err != nil {
			return "", errWorkspace
		}
		_, _ = r.git(ctx, clone, "worktree", "prune")
		if _, err := r.git(ctx, clone, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
			if _, err = r.git(ctx, clone, "worktree", "add", "--quiet", wt, branch); err != nil {
				return "", errWorkspace
			}
		} else if _, err = r.git(ctx, clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
			if _, err = r.git(ctx, clone, "worktree", "add", "--quiet", "--track", "-b", branch, wt, "origin/"+branch); err != nil {
				return "", errWorkspace
			}
		} else {
			base, baseErr := r.git(ctx, clone, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+defaultBranch+"^{commit}")
			base = strings.TrimSpace(base)
			if baseErr != nil || !shaRE.MatchString(base) {
				return "", errWorkspace
			}
			if _, err = r.git(ctx, clone, "worktree", "add", "--quiet", "--no-track", "-b", branch, wt, base); err != nil {
				return "", errWorkspace
			}
		}
	}
	if err := r.excludePrivate(ctx, wt); err != nil {
		return "", errWorkspace
	}
	if err := os.MkdirAll(filepath.Join(wt, privateDirName), 0o700); err != nil {
		return "", errWorkspace
	}
	return wt, nil
}

// excludePrivate makes sure the private .nexus directory is NOT listed in
// the clone's info/exclude (earlier versions wrote "/.nexus/" there). It
// is kept out of commits by the ":(exclude).nexus" pathspec of
// StageAndDiff instead: git add fails ("paths are ignored") when an
// exclude pathspec names an ignored path, because git matches exclude
// pathspec items against ignored entries too (B-CI-1).
func (r *Repos) excludePrivate(ctx context.Context, wt string) error {
	common, err := r.git(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return err
	}
	common = strings.TrimSpace(common)
	if !filepath.IsAbs(common) {
		return nil
	}
	path := filepath.Join(common, "info", "exclude")
	data, err := os.ReadFile(path)
	if err != nil {
		return nil // no exclude file: nothing to undo
	}
	line := "/" + privateDirName + "/"
	var kept []string
	found := false
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == line {
			found = true
			continue
		}
		kept = append(kept, sc.Text())
	}
	if !found {
		return nil
	}
	out := strings.Join(kept, "\n")
	if out != "" {
		out += "\n"
	}
	return os.WriteFile(path, []byte(out), 0o644)
}

// DiffStat is the change of a worktree against its base commit. Binary
// counts the changed binary files (numstat "-"), which have no lines.
type DiffStat struct {
	Files, Added, Removed, Binary int64
}

// BinaryFileWeight is how many changed lines one binary file counts as
// against limits.max_changed_lines.
const BinaryFileWeight = 100

// Changed is added + removed lines.
func (d DiffStat) Changed() int64 { return d.Added + d.Removed }

// Weighted is Changed plus BinaryFileWeight per binary file: the size the
// diff limit is checked against.
func (d DiffStat) Weighted() int64 { return d.Changed() + d.Binary*BinaryFileWeight }

// StageAndDiff stages every change except .nexus and returns the diff
// against base (committed by the executor or not).
func (r *Repos) StageAndDiff(ctx context.Context, wt, base string) (DiffStat, error) {
	// git itself never stages a path with a .git component (verify_path);
	// a nested repository is at most a gitlink, never its .git contents.
	if _, err := r.git(ctx, wt, "add", "--all", "--", ".", ":(exclude)"+privateDirName); err != nil {
		return DiffStat{}, err
	}
	out, err := r.git(ctx, wt, "diff", "--cached", "--numstat", "--no-renames", base, "--")
	if err != nil {
		return DiffStat{}, err
	}
	var d DiffStat
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		d.Files++
		if f[0] == "-" && f[1] == "-" {
			d.Binary++
		}
		a, _ := strconv.ParseInt(f[0], 10, 64) // "-" for binary files counts 0 lines
		b, _ := strconv.ParseInt(f[1], 10, 64)
		d.Added += a
		d.Removed += b
	}
	return d, nil
}

// CurrentBranch is the checked-out branch of wt.
func (r *Repos) CurrentBranch(ctx context.Context, wt string) (string, error) {
	out, err := r.git(ctx, wt, "rev-parse", "--abbrev-ref", "HEAD")
	return strings.TrimSpace(out), err
}

// Commit commits the staged changes with the message in msgFile; nothing
// staged is not an error.
func (r *Repos) Commit(ctx context.Context, wt, msgFile string) error {
	exit, _, err := r.run(ctx, wt, r.Git, "diff", "--cached", "--quiet")
	if err != nil {
		return err
	}
	if exit == 0 {
		return nil // nothing staged (the executor committed, or no change)
	}
	_, err = r.git(ctx, wt, "commit", "--quiet", "-F", msgFile)
	return err
}

// Push pushes branch to origin. It refuses the default branch and any
// branch outside nexus/, and never forces.
func (r *Repos) Push(ctx context.Context, wt, branch, defaultBranch string) error {
	if !validJobBranch(branch) || branch == defaultBranch {
		return errors.New("refusing to push this branch")
	}
	_, err := r.git(ctx, wt, "push", "--quiet", "-u", "origin", "refs/heads/"+branch+":refs/heads/"+branch)
	return err
}

// validJobBranch checks a nexus/ branch against git's ref-name rules
// (git check-ref-format): a non-empty name after nexus/, no "..", no empty
// or dot-led component, no trailing "/", "." or ".lock", no "@{" (D-B-2).
func validJobBranch(branch string) bool {
	rest, ok := strings.CutPrefix(branch, branchPrefix)
	if !ok || rest == "" || !refNameRE.MatchString(branch) || strings.Contains(branch, "..") || strings.Contains(branch, "@{") ||
		strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") {
		return false
	}
	for _, c := range strings.Split(rest, "/") {
		if c == "" || strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// CreateDraftPR opens a draft PR with the owner's gh login and returns
// its URL.
func (r *Repos) CreateDraftPR(ctx context.Context, wt, repo, branch, defaultBranch, title, bodyFile string) (string, error) {
	exit, out, err := r.run(ctx, wt, r.GH, "pr", "create", "--draft", "--repo", repo, "--head", branch,
		"--base", defaultBranch, "--title", title, "--body-file", bodyFile)
	if err != nil || exit != 0 {
		return "", errors.New("gh pr create failed")
	}
	u := prURLRE.FindString(out)
	if u == "" {
		return "", errors.New("gh pr create gave no URL")
	}
	return u, nil
}

// ExistingPR returns the open PR URL for branch, or an empty string.
func (r *Repos) ExistingPR(ctx context.Context, wt, repo, branch string) (string, error) {
	exit, out, err := r.run(ctx, wt, r.GH, "pr", "list", "--repo", repo, "--head", branch, "--state", "open", "--json", "url", "--limit", "1")
	if err != nil || exit != 0 {
		return "", errors.New("gh pr list failed")
	}
	return prURLRE.FindString(out), nil
}

// CommitSubjects returns commit subjects on the branch since origin/default.
func (r *Repos) CommitSubjects(ctx context.Context, wt, defaultBranch string) (string, error) {
	out, err := r.git(ctx, wt, "log", "--format=%s", "refs/remotes/origin/"+defaultBranch+"..HEAD")
	return strings.TrimSpace(out), err
}

// RemoveWorktree removes a finished job's worktree (local branch kept;
// it is on origin when pushed).
func (r *Repos) RemoveWorktree(ctx context.Context, clone, wt string) error {
	if clone != "" {
		if _, err := os.Stat(clone); err == nil {
			if _, err := r.git(ctx, clone, "worktree", "remove", "--force", wt); err == nil {
				_, _ = r.git(ctx, clone, "worktree", "prune")
				return nil
			}
		}
	}
	jobRoot := filepath.Join(r.ReposDir, worktreesSubdir) + string(filepath.Separator)
	if !strings.HasPrefix(filepath.Clean(wt), jobRoot) && !r.isSessionWorktreePath(wt) {
		return errors.New("refusing to remove a path outside the worktrees directory")
	}
	if err := os.RemoveAll(wt); err != nil {
		return err
	}
	if clone != "" {
		_, _ = r.git(ctx, clone, "worktree", "prune")
	}
	return nil
}
