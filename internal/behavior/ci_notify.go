package behavior

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/tenant"
)

// CI notifications (GĐ2): a finished GitHub workflow run is reported to the
// topic of the work session on its branch, or to the fixed "CI" topic when
// the branch is a default branch.

const (
	// CITopicName is the fixed topic that gets default-branch runs.
	CITopicName = "CI"

	ciPollInterval  = 5 * time.Second
	ciBatch         = 20
	ciLease         = 5 * time.Minute
	ciEventTimeout  = 90 * time.Second
	ciMaxAttempts   = 8
	ciBackoffBase   = 30 * time.Second
	ciBackoffCap    = 30 * time.Minute
	ciMaxBytes      = 4000
	msgCICommitLogs = "Không đọc được log test của commit này."
	msgCIRunLogs    = "Không đọc được log test của workflow này."
)

// CIRunEvent is one stored workflow_run event leased by the notifier. Meta
// holds the parser's metadata keys (repo, head_repo, head_branch, ...).
type CIRunEvent struct {
	ID            int64
	Attempts      int
	WorkspaceID   string
	IntegrationID string
	DeliveryID    string
	Meta          map[string]string
}

// CIRunStore is the delivery state of stored workflow_run events.
type CIRunStore interface {
	// Claim leases up to limit due pending events in id order; every claim
	// counts as one attempt.
	Claim(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]CIRunEvent, error)
	MarkSent(ctx context.Context, id int64, runKey string) error
	MarkSkipped(ctx context.Context, id int64, code string) error
	Retry(ctx context.Context, id int64, at time.Time, code string) error
	RunSent(ctx context.Context, workspaceID, runKey string) (bool, error)
}

// CISessionFinder finds the open work session of a repo branch; ErrNotFound
// when there is none.
type CISessionFinder interface {
	OpenByRepoBranch(ctx context.Context, workspaceID, repo, branch string) (WorkSession, error)
}

// CITargets returns the owner chat of the Telegram integration the github
// webhook integration reports to.
type CITargets interface {
	CIChat(ctx context.Context, workspaceID, sourceIntegrationID string) (ChatRef, error)
}

// CITopics resolves the topic of an intent (the *TopicRouter); on any topic
// failure it returns the base chat itself.
type CITopics interface {
	Destination(ctx context.Context, base ChatRef, in TopicIntent) ChatRef
}

// CIDetails reads the CI state of a branch head (the `nexus ci` reader).
type CIDetails interface {
	CISummary(ctx context.Context, workspaceID, repo, branch string) (SessionCISummary, error)
}

// CINotifier is the background consumer of stored workflow_run events.
type CINotifier struct {
	Store     CIRunStore
	Sessions  CISessionFinder
	Targets   CITargets
	Topics    CITopics
	Details   CIDetails
	Messenger Messenger
	Now       func() time.Time
	// Poll and EventTimeout default to 5s and 90s.
	Poll         time.Duration
	EventTimeout time.Duration
}

// Run claims and reports events until ctx ends.
func (n *CINotifier) Run(ctx context.Context) error {
	if n == nil || n.Store == nil || n.Sessions == nil || n.Targets == nil || n.Messenger == nil {
		<-ctx.Done()
		return nil
	}
	poll := n.Poll
	if poll <= 0 {
		poll = ciPollInterval
	}
	for ctx.Err() == nil {
		full, err := n.RunOnce(ctx)
		if err != nil && ctx.Err() == nil {
			log.Print("ci notify: storage operation failed; pending events retained")
		}
		if err == nil && full {
			continue
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
	return nil
}

func (n *CINotifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

// RunOnce handles one batch; full is true when the batch was full.
func (n *CINotifier) RunOnce(ctx context.Context) (full bool, err error) {
	events, err := n.Store.Claim(ctx, n.now(), ciLease, ciBatch)
	if err != nil {
		return false, err
	}
	for _, ev := range events {
		if ctx.Err() != nil {
			return false, nil
		}
		if err := n.handle(ctx, ev); err != nil {
			return false, err
		}
	}
	return len(events) >= ciBatch, nil
}

// CIBackoff is the wait after the attempt-th failed attempt: 30s, doubling,
// capped at 30 minutes.
func CIBackoff(attempt int) time.Duration {
	d := ciBackoffBase
	for i := 1; i < attempt && d < ciBackoffCap; i++ {
		d *= 2
	}
	if d > ciBackoffCap {
		d = ciBackoffCap
	}
	return d
}

// CIRunKey identifies one message: repo, run id and run attempt.
func CIRunKey(meta map[string]string) (string, bool) {
	repo, run := strings.ToLower(strings.TrimSpace(meta["repo"])), strings.TrimSpace(meta["run_id"])
	if repo == "" || run == "" {
		return "", false
	}
	attempt := strings.TrimSpace(meta["run_attempt"])
	if attempt == "" {
		attempt = "1"
	}
	return repo + "#" + run + "#" + attempt, true
}

// CIVerdict is the outcome class of a run: green, red, or "" (not reported).
func CIVerdict(conclusion string) (green, red bool) {
	switch conclusion {
	case "success":
		return true, false
	case "failure", "timed_out":
		return false, true
	}
	return false, false
}

// ciDefaultBranch reports whether branch gets the fixed CI topic.
func ciDefaultBranch(branch, defaultBranch string) bool {
	if branch == "" {
		return false
	}
	return branch == "develop" || branch == "main" || (defaultBranch != "" && branch == defaultBranch)
}

// ciSkipCode returns why a run is not reported by its own fields ("" when it
// may be reported).
func ciSkipCode(meta map[string]string) string {
	green, red := CIVerdict(meta["conclusion"])
	if !green && !red {
		return "not_reported"
	}
	repo := strings.TrimSpace(meta["repo"])
	if !tenant.ValidRepo(repo) || strings.TrimSpace(meta["run_id"]) == "" {
		return "invalid_event"
	}
	if !strings.EqualFold(strings.TrimSpace(meta["head_repo"]), repo) {
		return "fork"
	}
	return ""
}

func (n *CINotifier) handle(ctx context.Context, ev CIRunEvent) error {
	ectx, cancel := context.WithTimeout(ctx, n.eventTimeout())
	defer cancel()
	route, code, retry := n.process(ectx, ev)
	n.logEvent(ev, route, code)
	if ctx.Err() != nil {
		return nil // shutdown: the lease expires and the event is retried
	}
	switch {
	case !retry && route == "sent":
		runKey, _ := CIRunKey(ev.Meta)
		return n.Store.MarkSent(context.WithoutCancel(ctx), ev.ID, runKey)
	case !retry:
		return n.Store.MarkSkipped(ctx, ev.ID, code)
	case ev.Attempts >= ciMaxAttempts:
		return n.Store.MarkSkipped(ctx, ev.ID, code)
	}
	return n.Store.Retry(ctx, ev.ID, n.now().Add(CIBackoff(ev.Attempts)), code)
}

func (n *CINotifier) eventTimeout() time.Duration {
	if n.EventTimeout > 0 {
		return n.EventTimeout
	}
	return ciEventTimeout
}

// process decides and sends. route is "sent" when Telegram accepted the
// message, else the skip or failure class; retry asks for another attempt.
func (n *CINotifier) process(ctx context.Context, ev CIRunEvent) (route, code string, retry bool) {
	meta := ev.Meta
	if c := ciSkipCode(meta); c != "" {
		return "skip", c, false
	}
	runKey, _ := CIRunKey(meta)
	done, err := n.Store.RunSent(ctx, ev.WorkspaceID, runKey)
	if err != nil {
		return "error", "store_failed", true
	}
	if done {
		return "skip", "duplicate_run", false
	}
	repo, branch := strings.TrimSpace(meta["repo"]), strings.TrimSpace(meta["head_branch"])
	var (
		to      ChatRef
		routeAs string
	)
	session, err := n.Sessions.OpenByRepoBranch(ctx, ev.WorkspaceID, repo, branch)
	switch {
	case err == nil:
		base, terr := n.Targets.CIChat(ctx, ev.WorkspaceID, ev.IntegrationID)
		if terr != nil {
			return "error", "target_unavailable", true
		}
		to = ChatRef{WorkspaceID: base.WorkspaceID, IntegrationID: base.IntegrationID, ChatID: session.ChatID, ThreadID: session.ThreadID}
		routeAs = "session"
	case errors.Is(err, ErrNotFound):
		if !ciDefaultBranch(branch, strings.TrimSpace(meta["default_branch"])) {
			return "skip", "no_route", false
		}
		base, terr := n.Targets.CIChat(ctx, ev.WorkspaceID, ev.IntegrationID)
		if terr != nil {
			return "error", "target_unavailable", true
		}
		to = base
		if n.Topics != nil {
			to = n.Topics.Destination(ctx, base, TopicIntent{Mode: CITopicName})
		}
		routeAs = "ci_topic"
	default:
		return "error", "session_lookup_failed", true
	}
	green, _ := CIVerdict(meta["conclusion"])
	text := RenderCIRun(meta, green, n.details(ctx, ev, green))
	if _, err := n.Messenger.SendMessage(ctx, to, OutMessage{Text: text}); err != nil {
		return routeAs, firstCode(sendCode(err), "send_failed"), true
	}
	return "sent", routeAs, false
}

// details reads the CI of a red run. A read error never blocks the message.
func (n *CINotifier) details(ctx context.Context, ev CIRunEvent, green bool) CIRunDetails {
	if green || n.Details == nil {
		return CIRunDetails{}
	}
	sum, err := n.Details.CISummary(ctx, ev.WorkspaceID, strings.TrimSpace(ev.Meta["repo"]), strings.TrimSpace(ev.Meta["head_branch"]))
	if err != nil {
		return CIRunDetails{ReadFailed: true}
	}
	return CIRunDetails{Summary: &sum}
}

func (n *CINotifier) logEvent(ev CIRunEvent, route, code string) {
	repo := ev.Meta["repo"]
	if !tenant.ValidRepo(repo) {
		repo = "?"
	}
	log.Printf("ci notify: event=%d delivery=%s repo=%s run=%s route=%s code=%s",
		ev.ID, sanitizeTopicName(ev.DeliveryID, 64), repo, sanitizeTopicName(ev.Meta["run_id"], 24), route, code)
}

// CIRunDetails is what the red message adds: the CI summary of the branch
// head, or ReadFailed when GitHub could not be read. The zero value adds
// nothing (green runs).
type CIRunDetails struct {
	Summary    *SessionCISummary
	ReadFailed bool
}

// RenderCIRun renders the message of one finished run (at most 4,000 bytes).
// Details are used only when the summary's head commit is the run's commit.
func RenderCIRun(meta map[string]string, green bool, d CIRunDetails) string {
	icon, verdict := "❌", "đỏ"
	if green {
		icon, verdict = "✅", "xanh"
	}
	repo := meta["repo"]
	if !tenant.ValidRepo(repo) {
		repo = sanitizeTopicName(repo, 100)
	}
	var head strings.Builder
	fmt.Fprintf(&head, "%s %s · %s@%s %s — %s", icon, sanitizeTopicName(meta["workflow"], 100), repo,
		sanitizeTopicName(meta["head_branch"], 120), ciSHA(meta["head_sha"]), verdict)
	if u := ciURL(meta["html_url"]); u != "" {
		head.WriteString("\n" + u)
	}
	if green {
		text, _ := capBytes(head.String(), ciMaxBytes)
		return text
	}
	for keep := ciFailureCap; ; keep /= 2 {
		text := head.String() + ciDetailLines(meta, d, keep)
		if len(text) <= ciMaxBytes || keep == 0 {
			text, _ = capBytes(text, ciMaxBytes)
			return text
		}
	}
}

const ciFailureCap = 40

func ciDetailLines(meta map[string]string, d CIRunDetails, failureLines int) string {
	if d.ReadFailed || d.Summary == nil {
		return "\n" + msgSessionCILogsMissing
	}
	s := d.Summary
	if s.HeadSHA == "" || !strings.EqualFold(s.HeadSHA, strings.TrimSpace(meta["head_sha"])) {
		return "\n" + msgCICommitLogs
	}
	if ciRunURL(s.RunURL) == "" || ciRunURL(s.RunURL) != ciRunURL(meta["html_url"]) {
		return "\n" + msgCIRunLogs
	}
	if s.LogsUnavailable {
		return "\n" + msgSessionCILogsMissing
	}
	var b strings.Builder
	if len(s.FailedTests) > 0 {
		b.WriteString("\n" + sessionCIFailedTestsLabel + sanitizeTopicName(strings.Join(s.FailedTests, ", "), 1500))
	}
	if failureLines > 0 && len(s.FirstFailure) > 0 {
		lines := s.FirstFailure
		if len(lines) > failureLines {
			lines = lines[len(lines)-failureLines:]
		}
		b.WriteString("\n" + sessionCIFailureHeader + "\n" + strings.Join(lines, "\n"))
	}
	if b.Len() == 0 && failureLines > 0 {
		return "\n" + msgSessionCILogsMissing
	}
	return b.String()
}

// ciSHA returns the first 7 hex characters of a commit id.
func ciSHA(sha string) string {
	sha = strings.ToLower(strings.TrimSpace(sha))
	for _, r := range sha {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return "?"
		}
	}
	return shortSHA(sha)
}

// ciURL keeps only an https link without blanks or control characters.
func ciURL(u string) string {
	u = strings.TrimSpace(u)
	if !strings.HasPrefix(u, "https://") || len(u) > 400 {
		return ""
	}
	for _, r := range u {
		if r <= ' ' || r == 0x7f {
			return ""
		}
	}
	return u
}

// ciRunURL normalizes a run link for comparison: trimmed, without query or
// fragment and without a trailing "/attempts/<n>" (GitHub adds it for re-runs).
func ciRunURL(u string) string {
	u = strings.TrimSpace(u)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	u = strings.TrimRight(u, "/")
	if i := strings.LastIndex(u, "/attempts/"); i >= 0 {
		rest := u[i+len("/attempts/"):]
		if rest != "" && strings.Trim(rest, "0123456789") == "" {
			u = u[:i]
		}
	}
	return u
}
