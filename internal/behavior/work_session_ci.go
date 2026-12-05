package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Texts of the session helper (owner-facing, Vietnamese).
const (
	MsgSessionCINoBranch      = "Chưa có CI: branch chưa được đẩy."
	msgSessionCILogsMissing   = "Không đọc được log test (thiếu quyền actions:read hoặc artifact)."
	msgSessionNoShell         = "Máy này chưa bật được shell sandbox, worker chỉ dùng công cụ file."
	sessionCIMaxBytes         = 4000
	sessionCIMaxChecks        = 30
	sessionSayLimit           = 5
	sessionHelperMapLimit     = 4096
	sessionSayPrefix          = "💬 "
	sessionCIFailureHeader    = "Dòng cuối của test đầu tiên lỗi:"
	sessionCIFailedTestsLabel = "Test lỗi: "
)

var (
	// ErrNotSessionJob: the job is not a work-session job with a topic.
	ErrNotSessionJob = fmt.Errorf("%w: not a session job", ErrConflict)
	// ErrSessionSayLimit: the job already posted its five notes.
	ErrSessionSayLimit = errors.New("behavior: session say limit reached")
	// ErrSessionNoteNotSent: the topic message could not be delivered.
	ErrSessionNoteNotSent = errors.New("behavior: session note not sent")
)

// SessionCIReader returns the CI text of a session branch (already
// rendered, see RenderSessionCI). The branch not being on GitHub is not an
// error: the text is MsgSessionCINoBranch.
type SessionCIReader interface {
	SessionCI(ctx context.Context, ws, repo, branch string) (string, error)
}

// WorkerSessionHelper serves the CI and say calls of the worker's helper for
// a session job whose lease the caller already checked. *WorkerNotifier
// implements it.
type WorkerSessionHelper interface {
	SessionCI(ctx context.Context, job WorkerJob) (string, error)
	SessionSay(ctx context.Context, job WorkerJob, text string) error
}

// SessionCICheck is one check run of a branch head.
type SessionCICheck struct{ Name, Status, Conclusion string }

// SessionCISummary is the CI state of a session branch (the github adapter's
// CISummary, copied by the wiring so behavior stays free of adapters).
type SessionCISummary struct {
	HeadSHA, RunURL, Conclusion string
	Checks                      []SessionCICheck
	FailedTests, FirstFailure   []string
	LogsUnavailable             bool
}

// RenderSessionCI renders the summary as plain text of at most 4,000 bytes.
// When it is too long the failure lines go first.
func RenderSessionCI(c SessionCISummary) string {
	for keep := len(c.FirstFailure); ; keep /= 2 {
		text := renderSessionCI(c, keep)
		if len(text) <= sessionCIMaxBytes || keep == 0 {
			text, _ = capBytes(text, sessionCIMaxBytes)
			return text
		}
	}
}

func renderSessionCI(c SessionCISummary, failureLines int) string {
	var b strings.Builder
	conclusion := c.Conclusion
	if conclusion == "" {
		conclusion = "chưa có workflow run"
	}
	fmt.Fprintf(&b, "CI %s: %s", shortSHA(c.HeadSHA), conclusion)
	if c.RunURL != "" {
		b.WriteString("\n" + c.RunURL)
	}
	for i, ch := range c.Checks {
		if i == sessionCIMaxChecks {
			fmt.Fprintf(&b, "\n… và %d check nữa", len(c.Checks)-i)
			break
		}
		state := ch.Conclusion
		if state == "" {
			state = ch.Status
		}
		fmt.Fprintf(&b, "\n- %s: %s", ch.Name, state)
	}
	if len(c.FailedTests) > 0 {
		b.WriteString("\n" + sessionCIFailedTestsLabel + strings.Join(c.FailedTests, ", "))
	}
	if failureLines > 0 && len(c.FirstFailure) > 0 {
		lines := c.FirstFailure
		if len(lines) > failureLines {
			lines = lines[len(lines)-failureLines:]
		}
		b.WriteString("\n" + sessionCIFailureHeader + "\n" + strings.Join(lines, "\n"))
	}
	if c.LogsUnavailable {
		b.WriteString("\n" + msgSessionCILogsMissing)
	}
	return b.String()
}

// sessionJobTarget reads the repo and branch of a session job's payload.
func sessionJobTarget(job WorkerJob) (repo, branch string, ok bool) {
	var p localJobPayload
	if json.Unmarshal(job.Payload, &p) != nil || p.Session == nil || p.Repo == "" || p.Session.Branch == "" {
		return "", "", false
	}
	return p.Repo, p.Session.Branch, true
}

// SessionCI implements WorkerSessionHelper.
func (n *WorkerNotifier) SessionCI(ctx context.Context, job WorkerJob) (string, error) {
	repo, branch, ok := sessionJobTarget(job)
	if !ok {
		return "", ErrNotSessionJob
	}
	if n.d.SessionCI == nil {
		return "", ErrNotAvailable
	}
	return n.d.SessionCI.SessionCI(ctx, job.WorkspaceID, repo, branch)
}

// SessionSay implements WorkerSessionHelper: it posts "💬 text" in the
// topic of the session job, at most five times per job. The text is never
// logged.
func (n *WorkerNotifier) SessionSay(ctx context.Context, job WorkerJob, text string) error {
	if _, _, ok := sessionJobTarget(job); !ok || job.ExecutionID <= 0 || n.d.Routes == nil {
		return ErrNotSessionJob
	}
	route, err := n.d.Routes.GetRoute(ctx, job.WorkspaceID, job.ExecutionID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrNotSessionJob
		}
		return err
	}
	if route.SessionID == "" {
		return ErrNotSessionJob
	}
	n.mu.Lock()
	if n.sayCount == nil || len(n.sayCount) >= sessionHelperMapLimit {
		n.sayCount = map[string]int{}
	}
	if n.sayCount[job.ID] >= sessionSayLimit {
		n.mu.Unlock()
		return ErrSessionSayLimit
	}
	n.sayCount[job.ID]++
	n.mu.Unlock()
	if n.say(ctx, route, sessionSayPrefix+text, nil) <= 0 {
		return ErrSessionNoteNotSent
	}
	return nil
}

// noteNoShell posts the L10 note once per session when a session run's
// result says the device ran without a shell. A nil flag (older worker)
// posts nothing.
func (n *WorkerNotifier) noteNoShell(ctx context.Context, route LocalTaskRoute, job WorkerJob) {
	if route.SessionID == "" || route.Mode == "publish" || job.Result == nil || job.Result.Shell == nil || *job.Result.Shell {
		return
	}
	n.mu.Lock()
	if n.shellNoted == nil || len(n.shellNoted) >= sessionHelperMapLimit {
		n.shellNoted = map[string]bool{}
	}
	done := n.shellNoted[route.SessionID]
	n.shellNoted[route.SessionID] = true
	n.mu.Unlock()
	if !done {
		n.say(ctx, route, msgSessionNoShell, nil)
	}
}
