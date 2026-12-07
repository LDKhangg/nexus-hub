package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// Hub settings applied by the worker (plan gd2-worker-config, REQ-7).

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }

// runLease runs one lease carrying hub settings and returns its single new result.
// leaseID gives each n a distinct 8-char prefix: branch and worktree names use only that prefix.
func leaseID(n int) string { return fmt.Sprintf("%08x-0000-4000-8000-%012d", 0x0123abcd+n, n) }

func runLease(t *testing.T, e *jobEnv, n int, payload string, s behavior.WorkerSettings) behavior.WorkerResult {
	t.Helper()
	before := len(e.hub.resultList())
	l := jobLease(leaseID(n), payload)
	l.Settings = s
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	e.w.handleLease(ctx, l)
	rs := e.hub.resultList()
	if len(rs) != before+1 {
		t.Fatalf("hub got %d new results, want 1: %+v", len(rs)-before, rs)
	}
	return rs[len(rs)-1]
}

func settingsCfg(t *testing.T, extra string) *Config {
	t.Helper()
	return mustConfig(t, "claude:\n  model: yaml-model\nlimits:\n  wall_minutes: 60\n  max_turns: 40\n  max_changed_lines: 500\n"+extra)
}

// TC-W1 (REQ-7): per key, a valid hub value wins, unset keeps worker.yaml, invalid falls back and is rejected.
func TestEffectiveSettings_PerKeyHubOverWorkerYAML(t *testing.T) {
	cfg := settingsCfg(t, "")
	long := strings.Repeat("a", 129)
	cases := []struct {
		name     string
		hub      behavior.WorkerSettings
		model    string
		lim      jobLimits
		rejected []string
	}{
		{"unset", behavior.WorkerSettings{}, "yaml-model", jobLimits{60, 40, 500}, nil},
		{"all valid", behavior.WorkerSettings{ClaudeModel: sp("sonnet"), WallMinutes: ip(5), MaxTurns: ip(7), MaxChangedLines: ip(9)}, "sonnet", jobLimits{5, 7, 9}, nil},
		{"model with space", behavior.WorkerSettings{ClaudeModel: sp("a b")}, "yaml-model", jobLimits{60, 40, 500}, []string{"claude_model"}},
		{"model flag-like", behavior.WorkerSettings{ClaudeModel: sp("-x")}, "yaml-model", jobLimits{60, 40, 500}, []string{"claude_model"}},
		{"model too long", behavior.WorkerSettings{ClaudeModel: sp(long)}, "yaml-model", jobLimits{60, 40, 500}, []string{"claude_model"}},
		{"wall 0", behavior.WorkerSettings{WallMinutes: ip(0)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_wall_minutes"}},
		{"wall 1441", behavior.WorkerSettings{WallMinutes: ip(1441)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_wall_minutes"}},
		{"turns 0", behavior.WorkerSettings{MaxTurns: ip(0)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_max_turns"}},
		{"turns 1001", behavior.WorkerSettings{MaxTurns: ip(1001)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_max_turns"}},
		{"lines 0", behavior.WorkerSettings{MaxChangedLines: ip(0)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_max_changed_lines"}},
		{"lines 1000001", behavior.WorkerSettings{MaxChangedLines: ip(1000001)}, "yaml-model", jobLimits{60, 40, 500}, []string{"limits_max_changed_lines"}},
		{"one bad, others apply", behavior.WorkerSettings{MaxTurns: ip(5000), WallMinutes: ip(3)}, "yaml-model", jobLimits{3, 40, 500}, []string{"limits_max_turns"}},
	}
	for _, c := range cases {
		model, lim, rej := effectiveSettings(cfg, c.hub)
		if model != c.model || lim != c.lim || !reflect.DeepEqual(rej, c.rejected) {
			t.Errorf("%s: got %q %+v %v, want %q %+v %v", c.name, model, lim, rej, c.model, c.lim, c.rejected)
		}
	}
}

// TC-W2 (REQ-7): rejected codes follow WorkerSettingCodes order.
func TestEffectiveSettings_RejectedOrderFollowsCodes(t *testing.T) {
	cfg := settingsCfg(t, "")
	hub := behavior.WorkerSettings{MaxChangedLines: ip(0), MaxTurns: ip(0), WallMinutes: ip(0), ClaudeModel: sp("a b")}
	_, _, rej := effectiveSettings(cfg, hub)
	want := []string{"claude_model", "limits_wall_minutes", "limits_max_turns", "limits_max_changed_lines"}
	if !reflect.DeepEqual(rej, want) {
		t.Fatalf("rejected %v, want %v", rej, want)
	}
	pos := -1
	for _, c := range rej {
		i := -1
		for k, code := range behavior.WorkerSettingCodes {
			if code == c {
				i = k
			}
		}
		if i <= pos {
			t.Fatalf("order broken: %v", rej)
		}
		pos = i
	}
}

// TC-W3 (REQ-7): a model for the other executor is ignored, never rejected.
func TestEffectiveSettings_ForeignExecutorModelIgnored(t *testing.T) {
	oc := settingsCfg(t, "")
	oc.Executor = ExecutorOpencode // ParseConfig refuses opencode today; set it directly
	oc.Opencode.Model = "oc-yaml"
	for _, bad := range []*string{sp("sonnet"), sp("a b")} {
		model, _, rej := effectiveSettings(oc, behavior.WorkerSettings{ClaudeModel: bad})
		if model != "oc-yaml" || len(rej) != 0 {
			t.Errorf("opencode worker, claude_model %q: model %q rejected %v", *bad, model, rej)
		}
	}
	if model, _, rej := effectiveSettings(oc, behavior.WorkerSettings{OpencodeModel: sp("openai/gpt")}); model != "openai/gpt" || len(rej) != 0 {
		t.Errorf("opencode_model not applied: %q %v", model, rej)
	}
	if model, _, rej := effectiveSettings(oc, behavior.WorkerSettings{OpencodeModel: sp("a b")}); model != "oc-yaml" || !reflect.DeepEqual(rej, []string{"opencode_model"}) {
		t.Errorf("bad opencode_model: %q %v", model, rej)
	}
	cl := settingsCfg(t, "")
	for _, m := range []*string{sp("openai/gpt"), sp("a b")} {
		model, _, rej := effectiveSettings(cl, behavior.WorkerSettings{OpencodeModel: m})
		if model != "yaml-model" || len(rej) != 0 {
			t.Errorf("claude worker, opencode_model %q: %q %v", *m, model, rej)
		}
	}
}

// TC-W4 (REQ-7): effectiveSettings never changes cfg; empty hub settings equal worker.yaml.
func TestEffectiveSettings_DoesNotMutateConfig(t *testing.T) {
	cfg := settingsCfg(t, "")
	before := *cfg
	model, lim, rej := effectiveSettings(cfg, behavior.WorkerSettings{ClaudeModel: sp("sonnet"), MaxTurns: ip(7), WallMinutes: ip(0)})
	if !reflect.DeepEqual(before, *cfg) {
		t.Fatal("cfg changed")
	}
	if model != "sonnet" || lim.MaxTurns != 7 || len(rej) != 1 {
		t.Fatalf("got %q %+v %v", model, lim, rej)
	}
	model, lim, rej = effectiveSettings(cfg, behavior.WorkerSettings{})
	if model != "yaml-model" || lim != (jobLimits{60, 40, 500}) || rej != nil {
		t.Fatalf("empty hub: %q %+v %v", model, lim, rej)
	}
}

// TC-W17 (REQ-7): boundary values pass the hub check the same as worker.yaml.
func TestEffectiveSettings_BoundaryValuesAccepted(t *testing.T) {
	cfg := settingsCfg(t, "")
	maxModel := "a" + strings.Repeat("b", 127)
	model, lim, rej := effectiveSettings(cfg, behavior.WorkerSettings{ClaudeModel: &maxModel, WallMinutes: ip(1440), MaxTurns: ip(1000), MaxChangedLines: ip(1000000)})
	if model != maxModel || lim != (jobLimits{1440, 1000, 1000000}) || len(rej) != 0 {
		t.Fatalf("got %d-char model %+v %v", len(model), lim, rej)
	}
	_, lim, rej = effectiveSettings(cfg, behavior.WorkerSettings{WallMinutes: ip(1), MaxTurns: ip(1), MaxChangedLines: ip(1)})
	if lim != (jobLimits{1, 1, 1}) || len(rej) != 0 {
		t.Fatalf("lower bound: %+v %v", lim, rej)
	}
}

// TC-W5 (REQ-7): the lease turn limit feeds the executor and the limit message; cfg stays.
func TestJob_LeaseMaxTurnsUsedAndCfgUntouched(t *testing.T) {
	e := newJobEnv(t, "")
	yaml := e.w.Cfg.Limits.MaxTurns
	e.ex.run = func(_ context.Context, _ int, _ ExecRequest) (ExecResult, error) {
		return ExecResult{TurnLimit: true, Turns: 7}, nil
	}
	res := runLease(t, e, 1, jobPayload, behavior.WorkerSettings{MaxTurns: ip(7)})
	reqs := e.ex.requests()
	if len(reqs) != 1 || reqs[0].MaxTurns != 7 {
		t.Fatalf("requests %+v", reqs)
	}
	if res.Status != behavior.WorkerStatusFailed || res.ReasonCode != ReasonTurnLimit || !strings.Contains(res.Summary, "The executor hit the 7-turn limit") {
		t.Fatalf("result %+v", res)
	}
	if e.w.Cfg.Limits.MaxTurns != yaml {
		t.Fatalf("cfg max_turns changed to %d", e.w.Cfg.Limits.MaxTurns)
	}
}

// TC-W6 (REQ-7): the lease wall minutes set the executor deadline and the timeout message.
func TestJob_LeaseWallMinutesSetsDeadline(t *testing.T) {
	e := newJobEnv(t, "")
	e.ex.run = func(_ context.Context, _ int, _ ExecRequest) (ExecResult, error) {
		return ExecResult{TimedOut: true}, nil
	}
	res := runLease(t, e, 1, jobPayload, behavior.WorkerSettings{WallMinutes: ip(3)})
	reqs := e.ex.requests()
	if len(reqs) != 1 || reqs[0].Timeout > 3*time.Minute || reqs[0].Timeout <= 2*time.Minute {
		t.Fatalf("requests %+v", reqs)
	}
	if res.ReasonCode != ReasonExecutorTimeout || !strings.Contains(res.Summary, "3-minute wall-clock limit") {
		t.Fatalf("result %+v", res)
	}
}

// TC-W7 (REQ-7): the lease changed-line cap blocks a bigger diff and shows in the instructions.
func TestJob_LeaseMaxChangedLinesCapsDiff(t *testing.T) {
	e := newJobEnv(t, "")
	var rules string
	e.ex.run = func(_ context.Context, _ int, req ExecRequest) (ExecResult, error) {
		b, _ := os.ReadFile(filepath.Join(req.Dir, ".nexus", "instructions.md"))
		rules = string(b)
		_ = os.WriteFile(filepath.Join(req.Dir, "big.go"), []byte(strings.Repeat("// line\n", 10)), 0o600)
		return ExecResult{FinalMessage: "wrote big.go"}, nil
	}
	res := runLease(t, e, 1, jobPayload, behavior.WorkerSettings{MaxChangedLines: ip(2)})
	if res.Status != behavior.WorkerStatusNeedsInput || res.ReasonCode != ReasonDiffTooLarge || !strings.Contains(res.Summary, "over the limit of 2") {
		t.Fatalf("result %+v", res)
	}
	if e.hasRef("refs/heads/"+BranchName("FC-1", leaseID(1))) || e.gh.Load() != 0 {
		t.Fatal("an oversized change was pushed")
	}
	if !strings.Contains(rules, "under 2 changed lines") {
		t.Fatalf("instructions do not carry the cap:\n%s", rules)
	}
}

// TC-W8 (REQ-7): the lease model reaches every ExecRequest, also for a session run and its follow-up run.
func TestJob_LeaseModelReachesEveryExecRequest(t *testing.T) {
	e := newJobEnv(t, "")
	e.ex.run = func(_ context.Context, n int, req ExecRequest) (ExecResult, error) {
		writeSessionChange(req, fmt.Sprintf("c-%d.txt", n))
		return ExecResult{SessionID: fmt.Sprintf("s_%d", n)}, nil
	}
	s := behavior.WorkerSettings{ClaudeModel: sp("sonnet")}
	runLease(t, e, 1, sessionRunPayload(t, "", ""), s)
	runLease(t, e, 2, sessionRunPayload(t, "s_1", "earlier"), s)
	runLease(t, e, 3, jobPayload, s)
	reqs := e.ex.requests()
	if len(reqs) < 3 {
		t.Fatalf("requests %d", len(reqs))
	}
	for i, r := range reqs {
		if r.Model != "sonnet" {
			t.Errorf("request %d model %q", i, r.Model)
		}
	}
}

// TC-W9 (REQ-7): the per-request model beats the configured one in claude and opencode argv.
func TestClaudeExecutor_RequestModelOverridesConfigured(t *testing.T) {
	out := `{"subtype":"success","num_turns":1,"result":"ok","session_id":"s","usage":{}}`
	for _, c := range []struct{ cfg, req, want string }{{"sonnet", "opus", "opus"}, {"sonnet", "", "sonnet"}, {"", "", ""}, {"", "opus", "opus"}} {
		run := claudeRunner(out, 0)
		e := &ClaudeExecutor{Bin: "claude", Model: c.cfg, AllowedTools: DefaultClaudeAllowedTools, Runner: run}
		if _, err := e.Run(context.Background(), ExecRequest{Dir: "/wt", MaxTurns: 3, Timeout: time.Minute, Model: c.req}); err != nil {
			t.Fatal(err)
		}
		args := run.calls()[0].Args
		n := 0
		for _, a := range args {
			if a == "--model" {
				n++
			}
		}
		if argAfter(args, "--model") != c.want || (c.want == "" && n != 0) || (c.want != "" && n != 1) {
			t.Errorf("cfg %q req %q: argv %v", c.cfg, c.req, args)
		}
	}
}

func TestOpencodeExecutor_RequestModelOverridesConfigured(t *testing.T) {
	for _, c := range []struct{ cfg, req, want string }{{"openai/gpt", "x/y", "x/y"}, {"openai/gpt", "", "openai/gpt"}, {"", "", ""}} {
		run := claudeRunner("final\n", 0)
		e := &OpencodeExecutor{Bin: "opencode", Model: c.cfg, Runner: run}
		if _, err := e.Run(context.Background(), ExecRequest{Dir: "/wt", Timeout: time.Minute, Model: c.req}); err != nil {
			t.Fatal(err)
		}
		args := run.calls()[0].Args
		n := 0
		for _, a := range args {
			if a == "--model" {
				n++
			}
		}
		if argAfter(args, "--model") != c.want || (c.want == "" && n != 0) || (c.want != "" && n != 1) {
			t.Errorf("cfg %q req %q: argv %v", c.cfg, c.req, args)
		}
	}
}

// TC-W10 (REQ-7): version skew falls back to worker.yaml and reports the codes in order.
func TestJob_VersionSkewFallsBackAndReportsRejected(t *testing.T) {
	e := newJobEnv(t, "")
	addFile(e)
	res := runLease(t, e, 1, jobPayload, behavior.WorkerSettings{ClaudeModel: sp("bad model"), MaxTurns: ip(5000)})
	reqs := e.ex.requests()
	if len(reqs) != 1 || reqs[0].MaxTurns != e.w.Cfg.Limits.MaxTurns || reqs[0].Model != e.w.Cfg.Claude.Model {
		t.Fatalf("requests %+v", reqs)
	}
	if !reflect.DeepEqual(res.SettingsRejected, []string{"claude_model", "limits_max_turns"}) || res.Status != behavior.WorkerStatusSucceeded {
		t.Fatalf("result %+v", res)
	}
}

// TC-W11 (REQ-7): the rejected codes ride on success, failure, limit and cancel results.
func TestJob_SettingsRejectedOnEveryResultKind(t *testing.T) {
	bad := behavior.WorkerSettings{MaxChangedLines: ip(0)}
	want := []string{"limits_max_changed_lines"}
	kinds := map[string]func(e *jobEnv){
		"success": addFile,
		"crash": func(e *jobEnv) {
			e.ex.run = func(context.Context, int, ExecRequest) (ExecResult, error) { return ExecResult{ExitCode: 2}, nil }
		},
		"turn limit": func(e *jobEnv) {
			e.ex.run = func(context.Context, int, ExecRequest) (ExecResult, error) { return ExecResult{TurnLimit: true}, nil }
		},
		"cancel": func(e *jobEnv) { e.hub.first = HeartbeatReply{Cancel: true} },
	}
	for name, setup := range kinds {
		e := newJobEnv(t, "")
		setup(e)
		res := runLease(t, e, 1, jobPayload, bad)
		if !reflect.DeepEqual(res.SettingsRejected, want) {
			t.Errorf("%s: status %s rejected %v", name, res.Status, res.SettingsRejected)
		}
	}
}

// TC-W12 (REQ-7): a lease from an old hub, with no settings key, behaves as before.
func TestJob_LeaseWithoutSettingsIsToday(t *testing.T) {
	var l Lease
	raw := `{"job_id":"0123abcd-0000-4000-8000-000000000001","attempt":1,"lease_token":"t","heartbeat_interval_seconds":30,"payload":` + jobPayload + `}`
	if err := json.Unmarshal([]byte(raw), &l); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(l.Settings, behavior.WorkerSettings{}) {
		t.Fatalf("settings %+v", l.Settings)
	}
	e := newJobEnv(t, "")
	addFile(e)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	e.w.handleLease(ctx, &l)
	rs := e.hub.resultList()
	if len(rs) != 1 || rs[0].Status != behavior.WorkerStatusSucceeded || len(rs[0].SettingsRejected) != 0 {
		t.Fatalf("results %+v", rs)
	}
	reqs := e.ex.requests()
	if len(reqs) != 1 || reqs[0].MaxTurns != e.w.Cfg.Limits.MaxTurns || reqs[0].Model != e.w.Cfg.Claude.Model {
		t.Fatalf("requests %+v", reqs)
	}
	b, _ := json.Marshal(rs[0])
	if strings.Contains(string(b), "settings_rejected") {
		t.Fatalf("result JSON carries settings_rejected: %s", b)
	}
}

// TC-W13 (REQ-7): limits are per job; the next job does not inherit them.
func TestJob_SettingsDoNotLeakBetweenJobs(t *testing.T) {
	e := newJobEnv(t, "")
	e.ex.run = func(_ context.Context, _ int, _ ExecRequest) (ExecResult, error) {
		return ExecResult{TurnLimit: true}, nil
	}
	runLease(t, e, 1, jobPayload, behavior.WorkerSettings{MaxTurns: ip(7), ClaudeModel: sp("sonnet")})
	runLease(t, e, 2, jobPayload, behavior.WorkerSettings{})
	reqs := e.ex.requests()
	if len(reqs) != 2 {
		t.Fatalf("executor got %d requests, want 2", len(reqs))
	}
	if reqs[0].MaxTurns != 7 || reqs[0].Model != "sonnet" {
		t.Fatalf("first request model %q turns %d", reqs[0].Model, reqs[0].MaxTurns)
	}
	if reqs[1].MaxTurns != e.w.Cfg.Limits.MaxTurns || reqs[1].Model != e.w.Cfg.Claude.Model {
		t.Fatalf("second request leaked settings: model %q turns %d dir %s", reqs[1].Model, reqs[1].MaxTurns, reqs[1].Dir)
	}
}

// TC-W14 (REQ-7): telemetry reports worker.yaml values in local_settings.
func TestTelemetry_LocalSettingsFromWorkerYAML(t *testing.T) {
	e := newJobEnv(t, "")
	e.w.Cfg = settingsCfg(t, "")
	tel := e.w.telemetry(context.Background(), "idle")
	ls := tel.LocalSettings
	if ls == nil || ls.ClaudeModel == nil || *ls.ClaudeModel != "yaml-model" || ls.OpencodeModel != nil ||
		ls.WallMinutes == nil || *ls.WallMinutes != 60 || ls.MaxTurns == nil || *ls.MaxTurns != 40 || ls.MaxChangedLines == nil || *ls.MaxChangedLines != 500 {
		t.Fatalf("local settings %+v", ls)
	}
	b, _ := json.Marshal(tel)
	if !strings.Contains(string(b), `"local_settings"`) {
		t.Fatalf("telemetry JSON lacks local_settings: %s", b)
	}
	oc := settingsCfg(t, "")
	oc.Executor = ExecutorOpencode
	oc.Opencode.Model = "oc/m"
	if l := localSettings(oc); l.OpencodeModel == nil || *l.OpencodeModel != "oc/m" || l.ClaudeModel != nil {
		t.Fatalf("opencode local settings %+v", l)
	}
	nomodel := mustConfig(t, "")
	if l := localSettings(nomodel); l.ClaudeModel != nil || l.OpencodeModel != nil || l.MaxTurns == nil {
		t.Fatalf("no-model local settings %+v", l)
	}
	if localSettings(nil) != nil {
		t.Fatal("nil config must give nil")
	}
}

// TC-W15 (REQ-7, abuse): hostile lease settings never reach the executor.
func TestJob_HostileLeaseSettingsNeverReachExecutor(t *testing.T) {
	models := []string{"--dangerously-skip-permissions", "a b", "x\nY", strings.Repeat("m", 10000), "$(id)", ""}
	for i, m := range models {
		e := newJobEnv(t, "")
		addFile(e)
		m := m
		res := runLease(t, e, i+1, jobPayload, behavior.WorkerSettings{ClaudeModel: &m, MaxTurns: ip(-5), WallMinutes: ip(1 << 40), MaxChangedLines: ip(-1)})
		reqs := e.ex.requests()
		if len(reqs) != 1 || reqs[0].Model != e.w.Cfg.Claude.Model || reqs[0].MaxTurns != e.w.Cfg.Limits.MaxTurns {
			t.Fatalf("model %q: requests %+v", m, reqs)
		}
		// An empty model is invalid too: clearing a setting is unset, not "".
		if res.Status != behavior.WorkerStatusSucceeded || len(res.SettingsRejected) != 4 {
			t.Errorf("model %q: result %+v", m, res)
		}
	}
	// A lease whose settings have the wrong JSON types must not panic.
	var l Lease
	_ = json.Unmarshal([]byte(`{"job_id":"x","settings":{"limits_max_turns":"7","claude_model":5,"limits_wall_minutes":1.5}}`), &l)
}

// TC-W16 (REQ-7): worker.yaml limit bounds and error texts are unchanged.
func TestConfig_LimitBoundsUnchanged(t *testing.T) {
	for _, c := range []struct{ yaml, msg string }{
		{"limits:\n  wall_minutes: 1441\n", "limits.wall_minutes (1-1440)"},
		{"limits:\n  max_turns: 1001\n", "limits.max_turns (1-1000)"},
		{"limits:\n  max_changed_lines: 1000001\n", "limits.max_changed_lines (1-1000000)"},
	} {
		_, err := ParseConfig(baseYAML(t, c.yaml), testHome)
		if err == nil || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("%q: err %v, want %q", c.yaml, err, c.msg)
		}
	}
	cfg, err := ParseConfig(baseYAML(t, "limits:\n  wall_minutes: 1440\n  max_turns: 1000\n  max_changed_lines: 1000000\n"), testHome)
	if err != nil || cfg.Limits != (Limits{1440, 1000, 1000000}) {
		t.Fatalf("boundary config: %+v %v", cfg, err)
	}
}
