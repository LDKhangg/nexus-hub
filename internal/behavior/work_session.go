package behavior

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/LDKhangg/nexus-hub/internal/workflow"
	"github.com/google/uuid"
)

const (
	CapabilitySession  = "session.v1"
	FeatureShell       = "shell.v1"
	WorkSessionOpen    = "open"
	WorkSessionClosing = "closing"
	WorkSessionClosed  = "closed"

	msgSessionLimit  = "Đang có 5 phiên mở; đóng bớt bằng /done trong topic phiên."
	msgSessionClosed = "Phiên này đã đóng. Mở phiên mới bằng /session."
	usageSession     = "Cú pháp: /session <owner/repo> [tên]"
)

var ErrSessionBusy = fmt.Errorf("%w: work session busy", ErrConflict)

// WorkSession is one owner work topic and its persistent worker context.
type WorkSession struct {
	ID                 string
	WorkspaceID        string
	ChatID             int64
	ThreadID           int64
	Repo               string
	Name               string
	Branch             string
	ExecutorSessionID  string
	DeviceID           string
	State              string
	CurrentExecutionID int64
}

type WorkSessionStore interface {
	Open(context.Context, WorkSession) (WorkSession, error)
	ByTopic(context.Context, string, int64, int64) (WorkSession, error)
	LockForStart(context.Context, string, string, func(WorkSession) (int64, error)) (int64, error)
	SetResult(context.Context, string, string, string, string) error
	Close(context.Context, string, string, bool) error
	CountOpen(context.Context, string) (int, error)
}

// SessionPayload is the bounded worker context for a persistent worktree.
type SessionPayload struct {
	Key     string `json:"key"`
	Branch  string `json:"branch"`
	Resume  string `json:"resume"`
	History string `json:"history"`
}

// SessionJobCreator queues modes that do not need a local-task workflow.
type SessionJobCreator interface {
	CreateSessionJob(context.Context, string, int64, string, []string, json.RawMessage, string) (WorkerJob, error)
}

type sessionCloseLocker interface {
	BeginClose(context.Context, string, string) (WorkSession, error)
}

type sessionCloseJobEnsurer interface {
	EnsureSessionCloseJob(context.Context, string, int64, string, []string, json.RawMessage, string, string) (WorkerJob, bool, error)
}

type WorkSessionTopics interface {
	CreateTopic(context.Context, ChatRef, string) (int64, error)
}

// WorkSessions handles /session, /done, and the closed-topic fence.
type WorkSessions struct {
	Store      WorkSessionStore
	Topics     WorkSessionTopics
	Messenger  Messenger
	LocalTasks LocalTaskStarter
	Jobs       SessionJobCreator
	Workflows  workflow.Engine
}

func (s *WorkSessions) SessionCommand(ctx context.Context, u InboundUpdate, to ChatRef, args string) outcome {
	if s == nil || s.Store == nil || s.Topics == nil || s.LocalTasks == nil {
		return sessionReply(ctx, s, to, msgNotAvailable, "not_available")
	}
	parts := strings.Fields(strings.TrimSpace(args))
	if len(parts) == 0 || !tenant.ValidRepo(parts[0]) {
		return sessionReply(ctx, s, to, usageSession, "usage")
	}
	repo := parts[0]
	repos, err := s.LocalTasks.RegisteredRepos(ctx, u.WorkspaceID)
	if err != nil {
		return sessionReply(ctx, s, to, msgFailed, "handler_failed")
	}
	found := false
	for _, registered := range repos {
		if strings.EqualFold(registered, repo) {
			repo, found = registered, true
			break
		}
	}
	if !found {
		return sessionReply(ctx, s, to, msgPlanRepoUnknown, "no_repo")
	}
	count, err := s.Store.CountOpen(ctx, u.WorkspaceID)
	if err != nil {
		return sessionReply(ctx, s, to, msgFailed, "handler_failed")
	}
	if count >= 5 {
		return sessionReply(ctx, s, to, msgSessionLimit, "session_limit")
	}
	name := "s"
	if len(parts) > 1 {
		name = strings.Join(parts[1:], " ")
	}
	id := uuid.NewString()
	branch := "nexus/session-" + sessionSlug(name) + "-" + strings.ReplaceAll(id, "-", "")[:6]
	title := "⚙ " + repo + " · " + name
	threadID, err := s.Topics.CreateTopic(ctx, ChatRef{WorkspaceID: to.WorkspaceID, IntegrationID: to.IntegrationID, ChatID: to.ChatID}, title)
	if err != nil {
		return sessionReply(ctx, s, to, msgTopicNoLink, "topic_unavailable")
	}
	session, err := s.Store.Open(ctx, WorkSession{ID: id, WorkspaceID: u.WorkspaceID, ChatID: u.ChatID, ThreadID: threadID, Repo: repo, Name: name, Branch: branch, State: WorkSessionOpen})
	if err != nil {
		return sessionReply(ctx, s, to, msgFailed, "handler_failed")
	}
	card := fmt.Sprintf("⚙ Phiên làm việc · %s\nBranch: %s\nNhắn yêu cầu ở đây, em giao worker làm tiếp trên branch này.\nViệc nhỏ/vừa: chạy luôn · việc lớn: em gửi kế hoạch để anh bấm Làm.\n\"push\" hoặc \"tạo PR\" để đẩy branch · /done để đóng phiên.", session.Repo, session.Branch)
	return sessionReply(ctx, s, ChatRef{WorkspaceID: to.WorkspaceID, IntegrationID: to.IntegrationID, ChatID: to.ChatID, ThreadID: threadID}, card, "")
}

func (s *WorkSessions) DoneCommand(ctx context.Context, u InboundUpdate, to ChatRef) outcome {
	if s == nil || s.Store == nil || s.Jobs == nil {
		return sessionReply(ctx, s, to, msgNotAvailable, "not_available")
	}
	session, err := s.Store.ByTopic(ctx, u.WorkspaceID, u.ChatID, u.ThreadID)
	if err != nil {
		return sessionReply(ctx, s, to, msgNotFound, "not_found")
	}
	if session.State == WorkSessionClosed {
		return sessionReply(ctx, s, to, msgSessionClosed, "session_closed")
	}
	if locker, ok := s.Store.(sessionCloseLocker); ok {
		session, err = locker.BeginClose(ctx, u.WorkspaceID, session.ID)
	} else if session.State == WorkSessionOpen {
		err = s.Store.Close(ctx, u.WorkspaceID, session.ID, true)
		session.State = WorkSessionClosing
	}
	if err != nil {
		return sessionReply(ctx, s, to, msgFailed, "handler_failed")
	}
	if session.State == WorkSessionClosed {
		return sessionReply(ctx, s, to, msgSessionClosed, "session_closed")
	}
	if session.CurrentExecutionID > 0 && s.Workflows != nil {
		_, err = s.Workflows.Cancel(ctx, workflow.Command{WorkspaceID: u.WorkspaceID, ExecutionID: session.CurrentExecutionID,
			IdempotencyKey: fmt.Sprintf("telegram:session-done:%s:%d", session.ID, u.UpdateID)})
		if err != nil && !errors.Is(err, workflow.ErrNotEligible) {
			return sessionReply(ctx, s, to, msgFailed, "handler_failed")
		}
	}
	payload, _ := json.Marshal(localJobPayload{Repo: session.Repo, Mode: "close", Session: &SessionPayload{
		Key: session.ID, Branch: session.Branch, Resume: session.ExecutorSessionID,
	}, CloseNotice: &SessionCloseNotice{WorkspaceID: to.WorkspaceID, IntegrationID: to.IntegrationID, ChatID: to.ChatID, ThreadID: to.ThreadID}})
	if jobs, ok := s.Jobs.(sessionCloseJobEnsurer); ok {
		_, _, err = jobs.EnsureSessionCloseJob(ctx, u.WorkspaceID, 0, "session-close", []string{CapabilitySession}, payload, session.DeviceID, session.ID)
	} else {
		_, err = s.Jobs.CreateSessionJob(ctx, u.WorkspaceID, 0, "session-close", []string{CapabilitySession}, payload, session.DeviceID)
	}
	if err != nil {
		return sessionReply(ctx, s, to, msgFailed, "handler_failed")
	}
	return sessionReply(ctx, s, to, fmt.Sprintf("Đã đóng phiên. Branch vẫn giữ: %s.", session.Branch), "")
}

func (s *WorkSessions) ClosedTopic(ctx context.Context, u InboundUpdate, to ChatRef) *outcome {
	if s == nil || s.Store == nil || u.ThreadID <= 0 {
		return nil
	}
	session, err := s.Store.ByTopic(ctx, u.WorkspaceID, u.ChatID, u.ThreadID)
	if err != nil || session.State != WorkSessionClosed {
		return nil
	}
	out := sessionReply(ctx, s, to, msgSessionClosed, "session_closed")
	return &out
}

func sessionReply(ctx context.Context, s *WorkSessions, to ChatRef, text, code string) outcome {
	if s == nil || s.Messenger == nil {
		return outcome{code: firstCode(code, "reply_failed")}
	}
	_, err := s.Messenger.SendMessage(ctx, to, OutMessage{Text: text})
	if err != nil {
		return outcome{code: firstCode(code, "reply_failed")}
	}
	return outcome{code: code}
}

var sessionDashRE = regexp.MustCompile(`-+`)

func sessionSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(foldVietnamese(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case unicode.IsSpace(r), r == '-', r == '_':
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(sessionDashRE.ReplaceAllString(b.String(), "-"), "-")
	if slug == "" {
		slug = "s"
	}
	if len(slug) > 24 {
		slug = strings.TrimRight(slug[:24], "-")
	}
	return slug
}

type WorkSessionMaintenance interface {
	CloseExpired(context.Context, time.Time) (int64, error)
}

type WorkSessionSweeper struct {
	Store    WorkSessionMaintenance
	Interval time.Duration
}

func (s *WorkSessionSweeper) Run(ctx context.Context) error {
	interval := s.Interval
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-ticker.C:
			_, _ = s.Store.CloseExpired(ctx, now.Add(-24*time.Hour))
		}
	}
}
