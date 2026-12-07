package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The executor reads its task from this file in the worktree's private
// .nexus directory (git-excluded, never committed). Prompts on argv are
// fixed text only.
const (
	privateDirName      = ".nexus"
	instructionFileName = "instructions.md"
	execPrompt          = "Read .nexus/instructions.md in the current directory and carry out the task it describes in this repository. Edit files only inside this directory. Do not commit, push, or open pull requests; the worker does that after you finish. End with a short summary of what you changed."
	followUpPrompt      = "The owner added follow-up instructions at the end of .nexus/instructions.md (section \"Follow-up\"). Apply them in this repository, then end with a short summary of everything you changed."
	quotaProbePrompt    = "Reply with OK."
	maxClaudeStreamLine = 1 << 20
	maxSummaryRunes     = 2000
)

// ExecRequest is one executor run.
type ExecRequest struct {
	Dir      string        // the worktree
	MaxTurns int           // remaining turn budget
	Timeout  time.Duration // remaining wall time
	Resume   string        // executor session to continue ("" = new)
	FollowUp bool          // use the follow-up prompt
	Env      []string      // nil: the scrubbed worker environment (ExecutorEnv in a job)
	Shell    *ShellSpec    // non-nil: Bash runs inside the sandbox (claude only)
	Model    string        // "" = the executor's configured model
	OnStart  func(pid int)
}

// ExecResult is what an executor run produced. FinalMessage is the
// executor's last message (bounded); it is shown only to the owner.
type ExecResult struct {
	ExitCode          int
	TimedOut          bool
	TurnLimit         bool
	Cancelled         bool
	FinalMessage      string
	SessionID         string
	Turns             int64
	InputTokens       int64
	OutputTokens      int64
	RateLimit         *RateLimitSnapshot
	SubscriptionLimit bool
	SessionMissing    bool
}

// QuotaProber is an optional executor capability used while the worker is idle.
type QuotaProber interface {
	Probe(ctx context.Context) (*RateLimitSnapshot, error)
}

// Executor runs a coding agent in a worktree. Tests use a fake.
type Executor interface {
	Name() string
	Run(ctx context.Context, req ExecRequest) (ExecResult, error)
	// Version returns the executor's version string, or "" when unknown.
	Version(ctx context.Context) string
}

// ClaudeExecutor runs `claude -p` with the owner's subscription login.
// Permissions: --permission-mode acceptEdits plus an explicit
// --allowedTools allow-list and --disallowedTools deny-list; never
// --dangerously-skip-permissions. Anything not allowed is refused in
// headless mode.
type ClaudeExecutor struct {
	Bin          string
	Model        string
	ProbeModel   string
	AllowedTools []string
	Runner       Runner
}

// Name implements Executor.
func (e *ClaudeExecutor) Name() string { return ExecutorClaude }

// Run implements Executor.
func (e *ClaudeExecutor) Run(ctx context.Context, req ExecRequest) (ExecResult, error) {
	prompt := execPrompt
	if req.FollowUp {
		prompt = followUpPrompt
	}
	allowed, disallowed := e.AllowedTools, claudeDisallowedTools
	if req.Shell != nil {
		allowed = append(append([]string{}, e.AllowedTools...), "Bash")
		disallowed = make([]string, 0, len(claudeDisallowedTools))
		for _, t := range claudeDisallowedTools {
			if t != "Bash" {
				disallowed = append(disallowed, t)
			}
		}
	}
	args := []string{"-p", prompt, "--output-format", "stream-json", "--verbose", "--max-turns", strconv.Itoa(max(req.MaxTurns, 1)),
		"--permission-mode", "acceptEdits",
		"--allowedTools", strings.Join(allowed, ","),
		"--disallowedTools", strings.Join(disallowed, ","),
		"--settings", ClaudeSettingsJSON(req.Shell)}
	if req.Shell != nil {
		for _, d := range req.Shell.allWriteDirs() {
			if filepath.Clean(d) != filepath.Clean(req.Dir) {
				args = append(args, "--add-dir", d)
			}
		}
	}
	if m := firstNonEmpty(req.Model, e.Model); m != "" {
		args = append(args, "--model", m)
	}
	if req.Resume != "" && sessionIDRE.MatchString(req.Resume) {
		args = append(args, "--resume", req.Resume)
	}
	out := newClaudeStream(time.Now)
	missingOut := newFixedMatcher("No conversation found with session ID")
	missingErr := newFixedMatcher("No conversation found with session ID")
	res, err := runExec(ctx, e.Runner, Cmd{Dir: req.Dir, Name: e.Bin, Args: args, Env: req.Env,
		Stdout: io.MultiWriter(out, missingOut), Stderr: missingErr, OnStart: req.OnStart}, req.Timeout)
	res.SessionMissing = req.Resume != "" && (missingOut.Found() || missingErr.Found())
	if err != nil {
		return res, err
	}
	out.apply(&res)
	res.SessionMissing = req.Resume != "" && (missingOut.Found() || missingErr.Found())
	return res, nil
}

// fixedMatcher detects one fixed executor diagnostic without retaining or
// exposing the executor output.
type fixedMatcher struct {
	needle []byte
	tail   []byte
	found  bool
}

func newFixedMatcher(needle string) *fixedMatcher {
	return &fixedMatcher{needle: []byte(needle)}
}

func (m *fixedMatcher) Write(p []byte) (int, error) {
	n := len(p)
	if m.found || len(m.needle) == 0 {
		return n, nil
	}
	if bytes.Contains(p, m.needle) {
		m.found = true
		m.tail = nil
		return n, nil
	}
	keep := len(m.needle) - 1
	prefix := p
	if len(prefix) > keep {
		prefix = prefix[:keep]
	}
	boundary := make([]byte, 0, len(m.tail)+len(prefix))
	boundary = append(boundary, m.tail...)
	boundary = append(boundary, prefix...)
	if bytes.Contains(boundary, m.needle) {
		m.found = true
		m.tail = nil
		return n, nil
	}
	if len(p) >= keep {
		m.tail = append(m.tail[:0], p[len(p)-keep:]...)
		return n, nil
	}
	m.tail = append(m.tail, p...)
	if len(m.tail) > keep {
		copy(m.tail, m.tail[len(m.tail)-keep:])
		m.tail = m.tail[:keep]
	}
	return n, nil
}

func (m *fixedMatcher) Found() bool { return m.found }

var sessionIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// parseClaudeJSON reads the last result-shaped object from Claude output.
func parseClaudeJSON(out string, res *ExecResult) {
	out = strings.TrimSpace(out)
	if i := strings.LastIndex(out, "\n{"); i >= 0 {
		out = out[i+1:]
	}
	parseClaudeResult([]byte(out), res)
}

func parseClaudeResult(out []byte, res *ExecResult) bool {
	var r struct {
		Type      string `json:"type"`
		Subtype   string `json:"subtype"`
		IsError   bool   `json:"is_error"`
		NumTurns  int64  `json:"num_turns"`
		Result    string `json:"result"`
		SessionID string `json:"session_id"`
		Usage     struct {
			InputTokens         int64 `json:"input_tokens"`
			OutputTokens        int64 `json:"output_tokens"`
			CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
			CacheReadTokens     int64 `json:"cache_read_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(out, &r) != nil || (r.Type != "" && r.Type != "result") {
		return false
	}
	res.FinalMessage = clipRunes(r.Result, maxSummaryRunes)
	if sessionIDRE.MatchString(r.SessionID) {
		res.SessionID = r.SessionID
	}
	res.Turns = max(r.NumTurns, 0)
	res.InputTokens = max(r.Usage.InputTokens+r.Usage.CacheCreationTokens+r.Usage.CacheReadTokens, 0)
	res.OutputTokens = max(r.Usage.OutputTokens, 0)
	if r.Subtype == "error_max_turns" {
		res.TurnLimit = true
	}
	return r.IsError
}

type claudeStream struct {
	now       func() time.Time
	line      []byte
	overflow  bool
	result    []byte
	rateLimit *RateLimitSnapshot
}

func newClaudeStream(now func() time.Time) *claudeStream {
	return &claudeStream{now: now, line: make([]byte, 0, 4096)}
}

func (s *claudeStream) Write(p []byte) (int, error) {
	for _, b := range p {
		if b == '\n' {
			s.consume()
			continue
		}
		if !s.overflow {
			if len(s.line) < maxClaudeStreamLine {
				s.line = append(s.line, b)
			} else {
				s.overflow = true
				s.line = s.line[:0]
			}
		}
	}
	return len(p), nil
}

func (s *claudeStream) consume() {
	if !s.overflow && len(bytes.TrimSpace(s.line)) > 0 {
		line := bytes.TrimSpace(s.line)
		var header struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &header) == nil {
			switch header.Type {
			case "rate_limit_event":
				if snapshot := parseRateLimitEvent(line, s.now()); snapshot != nil {
					s.rateLimit = mergeRateLimit(s.rateLimit, snapshot)
				}
			case "result":
				s.result = append(s.result[:0], line...)
			case "":
				// Keep compatibility with older Claude JSON output and fakes.
				var probe ExecResult
				if parseClaudeResult(line, &probe) {
					s.result = append(s.result[:0], line...)
				} else if probe.FinalMessage != "" || probe.SessionID != "" || probe.Turns != 0 {
					s.result = append(s.result[:0], line...)
				}
			}
		}
	}
	s.line = s.line[:0]
	s.overflow = false
}

func (s *claudeStream) apply(res *ExecResult) {
	s.consume()
	if len(s.result) > 0 {
		isError := parseClaudeResult(s.result, res)
		lower := strings.ToLower(res.FinalMessage)
		res.SubscriptionLimit = isError && (strings.Contains(lower, "usage limit") ||
			strings.Contains(lower, "hit your limit") || strings.Contains(lower, "rate limit"))
	}
	res.RateLimit = s.rateLimit
	if s.rateLimit.rejected() {
		res.SubscriptionLimit = true
	}
}

// Probe requests a fresh Claude rate-limit event without exposing tools or MCP servers.
func (e *ClaudeExecutor) Probe(ctx context.Context) (*RateLimitSnapshot, error) {
	dir, err := os.MkdirTemp("", "nexus-hub-quota-")
	if err != nil {
		return nil, errors.New("quota probe temporary directory unavailable")
	}
	defer os.RemoveAll(dir)
	model := e.ProbeModel
	if model == "" {
		model = DefaultClaudeProbeModel
	}
	args := []string{"-p", quotaProbePrompt, "--output-format", "stream-json", "--verbose", "--max-turns", "1",
		"--model", model, "--no-session-persistence", "--strict-mcp-config", "--tools", "",
		"--allowedTools", "", "--disallowedTools", strings.Join(claudeDisallowedTools, ","), "--settings", claudeSettingsJSON}
	out := newClaudeStream(time.Now)
	_, runErr := runExec(ctx, e.Runner, Cmd{Dir: dir, Name: e.Bin, Args: args, Stdout: out}, 60*time.Second)
	if runErr != nil {
		return nil, runErr
	}
	var result ExecResult
	out.apply(&result)
	if result.RateLimit == nil {
		return nil, errors.New("quota probe returned no rate-limit event")
	}
	return result.RateLimit, nil
}

var _ io.Writer = (*claudeStream)(nil)

// OpencodeExecutor runs `opencode run`. It has no turn limit flag, so only
// the wall-clock limit applies; usage is unknown (0).
type OpencodeExecutor struct {
	Bin    string
	Model  string
	Agent  string
	Runner Runner
}

// Name implements Executor.
func (e *OpencodeExecutor) Name() string { return ExecutorOpencode }

// Run implements Executor.
func (e *OpencodeExecutor) Run(ctx context.Context, req ExecRequest) (ExecResult, error) {
	args := []string{"run"}
	if m := firstNonEmpty(req.Model, e.Model); m != "" {
		args = append(args, "--model", m)
	}
	if e.Agent != "" {
		args = append(args, "--agent", e.Agent)
	}
	prompt := execPrompt
	if req.FollowUp {
		prompt = followUpPrompt
		args = append(args, "--continue")
	}
	args = append(args, prompt)
	out := newTailBuffer(64 << 10)
	res, err := runExec(ctx, e.Runner, Cmd{Dir: req.Dir, Name: e.Bin, Args: args, Env: req.Env, Stdout: out, OnStart: req.OnStart}, req.Timeout)
	if err != nil {
		return res, err
	}
	res.FinalMessage = clipRunesTail(strings.TrimSpace(stripANSI(out.String())), maxSummaryRunes)
	return res, nil
}

// runExec runs c with a wall-clock timeout. A timeout or a cancel is a
// result, not an error; err is only "could not start".
func runExec(ctx context.Context, r Runner, c Cmd, timeout time.Duration) (ExecResult, error) {
	if timeout <= 0 {
		return ExecResult{ExitCode: -1, TimedOut: true}, nil
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	exit, err := r.Run(tctx, c)
	res := ExecResult{ExitCode: exit}
	switch {
	case errors.Is(err, ErrNotStarted):
		return res, ErrNotStarted
	case err != nil && ctx.Err() != nil:
		res.Cancelled = true
	case err != nil:
		res.TimedOut = true
	}
	return res, nil
}

var versionRE = regexp.MustCompile(`[0-9]+\.[0-9]+(\.[0-9]+)?([A-Za-z0-9.+_-]*)?`)

func binVersion(ctx context.Context, r Runner, bin string) string {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out := newCapBuffer(4 << 10)
	if exit, err := r.Run(ctx, Cmd{Name: bin, Args: []string{"--version"}, Stdout: out}); err != nil || exit != 0 {
		return ""
	}
	v := versionRE.FindString(out.String())
	if len(v) > 64 {
		v = v[:64]
	}
	return v
}

// Version implements Executor.
func (e *ClaudeExecutor) Version(ctx context.Context) string { return binVersion(ctx, e.Runner, e.Bin) }

// Version implements Executor.
func (e *OpencodeExecutor) Version(ctx context.Context) string {
	return binVersion(ctx, e.Runner, e.Bin)
}

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

func stripANSI(s string) string { return ansiRE.ReplaceAllString(s, "") }

// clipRunes keeps the first n runes of valid UTF-8.
func clipRunes(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// clipRunesTail keeps the last n runes.
func clipRunesTail(s string, n int) string {
	s = strings.ToValidUTF8(s, "")
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return "…" + string(r[len(r)-n+1:])
}
