package worker

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

func TestGD2ClaudeStreamBoundsAndCompatibility(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s := newClaudeStream(func() time.Time { return now })
	oversized := append([]byte(strings.Repeat("x", maxClaudeStreamLine+1)), '\n')
	for range 8 {
		if _, err := s.Write(oversized); err != nil {
			t.Fatal(err)
		}
	}
	input := strings.Join([]string{
		`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.25,"resetsAt":1790000000},"seven_day":{"utilization":0.5}}}}`,
		`{"type":"result","subtype":"success","result":"after bounded noise","num_turns":2}`,
	}, "\n")
	_, _ = s.Write([]byte(input))
	var got ExecResult
	s.apply(&got)
	if got.FinalMessage != "after bounded noise" || got.Turns != 2 || got.RateLimit == nil || got.RateLimit.Session.LeftPct != 75 || got.RateLimit.Weekly.LeftPct != 50 {
		t.Fatalf("stream result %+v", got)
	}

	old := newClaudeStream(func() time.Time { return now })
	_, _ = old.Write([]byte(`{"subtype":"success","result":"old fake","num_turns":1}`))
	got = ExecResult{}
	old.apply(&got)
	if got.FinalMessage != "old fake" || got.Turns != 1 {
		t.Fatalf("old JSON result %+v", got)
	}
	for _, raw := range [][]byte{nil, []byte("{"), oversized, []byte(`{"type":"message","result":"usage limit"}`)} {
		junk := newClaudeStream(func() time.Time { return now })
		_, _ = junk.Write(raw)
		got = ExecResult{}
		junk.apply(&got)
		if got.SubscriptionLimit || got.FinalMessage != "" {
			t.Fatalf("junk produced user-visible result: %+v", got)
		}
	}
}

func TestGD2ClaudeStreamMergesWindowsAcrossEvents(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s := newClaudeStream(func() time.Time { return now })
	_, _ = s.Write([]byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.25}}}}` + "\n"))
	now = now.Add(time.Minute)
	_, _ = s.Write([]byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"seven_day":{"utilization":0.4}}}}` + "\n"))

	var got ExecResult
	s.apply(&got)
	if got.RateLimit == nil || got.RateLimit.Session == nil || got.RateLimit.Session.LeftPct != 75 {
		t.Fatalf("five-hour window was not retained: %+v", got.RateLimit)
	}
	if got.RateLimit.Weekly == nil || got.RateLimit.Weekly.LeftPct != 60 {
		t.Fatalf("seven-day window missing: %+v", got.RateLimit)
	}
	if !got.RateLimit.ObservedAt.Equal(now) {
		t.Fatalf("observed at %v, want latest event %v", got.RateLimit.ObservedAt, now)
	}
}

func TestGD2RateLimitParsingEdgesAndNoUnifiedFallback(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		raw  string
		left *int64
		rej  bool
	}{
		{"missing utilization", `{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","status":"allowed"}}`, nil, false},
		{"negative clamps", `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":-2}}}}`, i64(100), false},
		{"over one clamps", `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":3}}}}`, i64(0), false},
		{"rejected needs no utilization", `{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"status":"rejected"}}}}`, i64(0), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := parseRateLimitEvent([]byte(tc.raw), now)
			if s == nil {
				t.Fatal("event ignored")
			}
			if tc.left == nil {
				if s.Session != nil {
					t.Fatalf("unknown became %+v", s.Session)
				}
				return
			}
			if s.Session == nil || s.Session.LeftPct != *tc.left || s.Session.Rejected != tc.rej || !s.ObservedAt.Equal(now) {
				t.Fatalf("snapshot %+v", s)
			}
		})
	}
	raw := `{"type":"rate_limit_event","rate_limit_info":{"rateLimitType":"five_hour","status":"rejected","unifiedWindows":{"seven_day":{"utilization":0.2}}}}`
	s := parseRateLimitEvent([]byte(raw), now)
	if s == nil || s.Session != nil || s.Weekly == nil || s.Weekly.LeftPct != 80 {
		t.Fatalf("unifiedWindows must not mix legacy fallback: %+v", s)
	}
}

func i64(v int64) *int64 { return &v }

func TestGD2WorkerMergesQuotaAndTelemetryUsesWorkerClock(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute)
	oldReset := now.Add(time.Hour)
	w := &Worker{Now: func() time.Time { return now }}
	w.setRateLimit(&RateLimitSnapshot{Session: &WindowQuota{LeftPct: 30, ResetAt: &oldReset}, ObservedAt: now.Add(-time.Hour)})
	now = now.Add(time.Minute)
	w.setRateLimit(&RateLimitSnapshot{Weekly: &WindowQuota{LeftPct: 70}, ObservedAt: now.Add(24 * time.Hour)})
	tel := w.telemetry(context.Background(), "idle")
	if tel.ClaudeSessionLeftPct == nil || *tel.ClaudeSessionLeftPct != 30 || tel.ClaudeWeeklyLeftPct == nil || *tel.ClaudeWeeklyLeftPct != 70 {
		t.Fatalf("merged telemetry %+v", tel)
	}
	if tel.ClaudeObservedAt == nil || !tel.ClaudeObservedAt.Equal(now) || tel.ClaudeSeenAt != nil {
		t.Fatalf("timestamps %+v", tel)
	}
}

type gd2QuotaHub struct {
	*jobHub
	take bool
}

func (h *gd2QuotaHub) TakeQuotaRefresh() bool {
	if !h.take {
		return false
	}
	h.take = false
	return true
}

type gd2Prober struct {
	calls int
	snap  *RateLimitSnapshot
	err   error
}

func (p *gd2Prober) Name() string                                         { return ExecutorClaude }
func (p *gd2Prober) Run(context.Context, ExecRequest) (ExecResult, error) { return ExecResult{}, nil }
func (p *gd2Prober) Version(context.Context) string                       { return "" }
func (p *gd2Prober) Probe(context.Context) (*RateLimitSnapshot, error) {
	p.calls++
	return p.snap, p.err
}

func TestGD2QuotaRefreshIsRequestedAndSpaced(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	h := &gd2QuotaHub{jobHub: &jobHub{}, take: true}
	p := &gd2Prober{snap: &RateLimitSnapshot{Session: &WindowQuota{LeftPct: 44}}}
	w := &Worker{Hub: h, Exec: p, Now: func() time.Time { return now }}
	w.refreshQuota(context.Background())
	if p.calls != 1 || w.rateLimit == nil {
		t.Fatalf("calls=%d snapshot=%+v", p.calls, w.rateLimit)
	}
	h.take = true
	now = now.Add(29 * time.Second)
	w.refreshQuota(context.Background())
	if p.calls != 1 {
		t.Fatalf("probe repeated inside spacing: %d", p.calls)
	}
	h.take = true
	now = now.Add(time.Second)
	w.refreshQuota(context.Background())
	if p.calls != 2 {
		t.Fatalf("probe missing at spacing boundary: %d", p.calls)
	}

	before := w.rateLimit
	h.take = true
	now = now.Add(30 * time.Second)
	p.err = errors.New("secret CLI output /home/owner/private")
	w.refreshQuota(context.Background())
	if w.rateLimit != before {
		t.Fatal("failed probe replaced last snapshot")
	}
}

type gd2DeadlineRunner struct {
	cmd      Cmd
	deadline time.Time
}

func (r *gd2DeadlineRunner) Run(ctx context.Context, c Cmd) (int, error) {
	r.cmd = c
	r.deadline, _ = ctx.Deadline()
	_, _ = c.Stdout.Write([]byte(`{"type":"rate_limit_event","rate_limit_info":{"unifiedWindows":{"five_hour":{"utilization":0.1}}}}` + "\n"))
	return 0, nil
}

func TestGD2QuotaProbeUsesSafeIsolatedCommand(t *testing.T) {
	r := &gd2DeadlineRunner{}
	start := time.Now()
	e := &ClaudeExecutor{Bin: "/fake/claude", Model: "dangerous-main", ProbeModel: "tiny-safe", AllowedTools: []string{"Bash"}, Runner: r}
	s, err := e.Probe(context.Background())
	if err != nil || s == nil || s.Session == nil || s.Session.LeftPct != 90 {
		t.Fatalf("probe %+v err=%v", s, err)
	}
	if r.cmd.Name != "/fake/claude" || argAfter(r.cmd.Args, "-p") != quotaProbePrompt || argAfter(r.cmd.Args, "--model") != "tiny-safe" {
		t.Fatalf("command %+v", r.cmd)
	}
	for _, flag := range []string{"--no-session-persistence", "--strict-mcp-config"} {
		if !hasArg(r.cmd.Args, flag) {
			t.Fatalf("missing %s: %v", flag, r.cmd.Args)
		}
	}
	if argAfter(r.cmd.Args, "--tools") != "" || argAfter(r.cmd.Args, "--allowedTools") != "" || strings.Contains(strings.Join(r.cmd.Args, " "), "dangerous-main") {
		t.Fatalf("unsafe probe argv %v", r.cmd.Args)
	}
	if r.cmd.Dir == "" || r.cmd.Dir == "." || r.cmd.Env != nil {
		t.Fatalf("probe isolation %+v", r.cmd)
	}
	if _, err := os.Stat(r.cmd.Dir); !os.IsNotExist(err) {
		t.Fatalf("temporary directory survived: %v", err)
	}
	if d := r.deadline.Sub(start); d < 55*time.Second || d > 61*time.Second {
		t.Fatalf("deadline %v", d)
	}
}

func TestGD2SubscriptionLimitClassificationAndSummaryPrivacy(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	for _, result := range []string{"You've hit your usage limit", "RATE LIMIT reached"} {
		s := newClaudeStream(func() time.Time { return now })
		_, _ = s.Write([]byte(`{"type":"result","is_error":true,"result":"` + result + `"}`))
		var got ExecResult
		s.apply(&got)
		if !got.SubscriptionLimit {
			t.Fatalf("not classified: %+v", got)
		}
	}
	s := newClaudeStream(func() time.Time { return now })
	_, _ = s.Write([]byte(`{"type":"result","is_error":false,"result":"docs mention usage limit"}`))
	var got ExecResult
	s.apply(&got)
	if got.SubscriptionLimit {
		t.Fatal("successful lookalike classified as limit")
	}
	secret := "token-ghp_SECRET /home/owner/private injected text"
	summary := subscriptionLimitSummary(ExecResult{FinalMessage: secret + " weekly", RateLimit: &RateLimitSnapshot{Weekly: &WindowQuota{Rejected: true, ResetAt: &reset}}})
	if strings.Contains(summary, secret) || !strings.Contains(summary, "7-day") || !strings.Contains(summary, reset.Format(time.RFC3339)) {
		t.Fatalf("unsafe or incomplete summary %q", summary)
	}
	if summary != subscriptionLimitSummary(ExecResult{FinalMessage: "weekly", RateLimit: &RateLimitSnapshot{Weekly: &WindowQuota{Rejected: true, ResetAt: &reset}}}) {
		t.Fatal("arbitrary executor text affected fixed summary")
	}
	_ = behavior.WorkerStatusFailed
}
