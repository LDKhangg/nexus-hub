package storage

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

var _ behavior.WorkSessionStore = (*WorkSessionStore)(nil)

type WorkSessionStore struct {
	pool *pgxpool.Pool
	q    *sqlc.Queries
}

func NewWorkSessionStore(pool *pgxpool.Pool) (*WorkSessionStore, error) {
	if pool == nil {
		return nil, errors.New("work session store requires pool")
	}
	return &WorkSessionStore{pool: pool, q: sqlc.New(pool)}, nil
}

func mapWorkSession(row sqlc.WorkSession) behavior.WorkSession {
	return behavior.WorkSession{
		ID: uuidString(row.ID), WorkspaceID: uuidString(row.WorkspaceID), ChatID: row.ChatID, ThreadID: row.ThreadID,
		Repo: row.Repo, Name: row.Name, Branch: row.Branch, ExecutorSessionID: row.ExecutorSessionID.String,
		DeviceID: uuidString(row.DeviceID), State: row.State, CurrentExecutionID: row.CurrentExecutionID.Int64,
	}
}

func (s *WorkSessionStore) Open(ctx context.Context, session behavior.WorkSession) (behavior.WorkSession, error) {
	id, err := parseDBID(session.ID)
	if err != nil {
		return behavior.WorkSession{}, invalid("session_id")
	}
	ws, err := parseDBID(session.WorkspaceID)
	if err != nil || session.ChatID == 0 || session.ThreadID <= 0 || !tenant.ValidRepo(session.Repo) ||
		strings.TrimSpace(session.Name) == "" || len(session.Name) > 128 || len(session.Branch) > 200 {
		return behavior.WorkSession{}, invalid("work session")
	}
	row, err := s.q.InsertWorkSession(ctx, sqlc.InsertWorkSessionParams{
		ID: id, WorkspaceID: ws, ChatID: session.ChatID, ThreadID: session.ThreadID,
		Repo: session.Repo, Name: session.Name, Branch: session.Branch,
	})
	if err != nil {
		return behavior.WorkSession{}, topicError(err)
	}
	return mapWorkSession(row), nil
}

func (s *WorkSessionStore) ByTopic(ctx context.Context, workspaceID string, chatID, threadID int64) (behavior.WorkSession, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil || chatID == 0 || threadID <= 0 {
		return behavior.WorkSession{}, behavior.ErrNotFound
	}
	row, err := s.q.GetWorkSessionByTopic(ctx, sqlc.GetWorkSessionByTopicParams{WorkspaceID: ws, ChatID: chatID, ThreadID: threadID})
	if err != nil {
		return behavior.WorkSession{}, notFound(err)
	}
	return mapWorkSession(row), nil
}

func (s *WorkSessionStore) SessionForExecution(ctx context.Context, workspaceID string, executionID int64) (behavior.WorkSession, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil || executionID <= 0 {
		return behavior.WorkSession{}, behavior.ErrNotFound
	}
	row, err := s.q.GetWorkSessionByExecution(ctx, sqlc.GetWorkSessionByExecutionParams{WorkspaceID: ws, CurrentExecutionID: pgtype.Int8{Int64: executionID, Valid: true}})
	if err != nil {
		return behavior.WorkSession{}, notFound(err)
	}
	return mapWorkSession(row), nil
}

// OpenByRepoBranch returns the open session of the workspace on repo and
// branch; ErrNotFound when there is none.
func (s *WorkSessionStore) OpenByRepoBranch(ctx context.Context, workspaceID, repo, branch string) (behavior.WorkSession, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil || strings.TrimSpace(repo) == "" || strings.TrimSpace(branch) == "" {
		return behavior.WorkSession{}, behavior.ErrNotFound
	}
	row, err := s.q.GetOpenWorkSessionByRepoBranch(ctx, sqlc.GetOpenWorkSessionByRepoBranchParams{WorkspaceID: ws, Repo: repo, Branch: branch})
	if err != nil {
		return behavior.WorkSession{}, notFound(err)
	}
	return mapWorkSession(row), nil
}

func (s *WorkSessionStore) CountOpen(ctx context.Context, workspaceID string) (int, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return 0, invalid("workspace_id")
	}
	n, err := s.q.CountOpenWorkSessions(ctx, ws)
	return int(n), err
}

func (s *WorkSessionStore) LockForStart(ctx context.Context, workspaceID, sessionID string, start func(behavior.WorkSession) (int64, error)) (int64, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return 0, invalid("workspace_id")
	}
	id, err := parseDBID(sessionID)
	if err != nil || start == nil {
		return 0, invalid("session_id")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	row, err := q.LockWorkSession(ctx, sqlc.LockWorkSessionParams{WorkspaceID: ws, ID: id})
	if err != nil {
		return 0, notFound(err)
	}
	if row.State != behavior.WorkSessionOpen {
		return 0, behavior.ErrSessionBusy
	}
	if row.CurrentExecutionID.Valid {
		active, err := q.WorkSessionExecutionActive(ctx, sqlc.WorkSessionExecutionActiveParams{WorkspaceID: ws, ExecutionID: row.CurrentExecutionID.Int64})
		if err != nil {
			return 0, err
		}
		if active {
			return 0, behavior.ErrSessionBusy
		}
	}
	executionID, err := start(mapWorkSession(row))
	if err != nil {
		return 0, err
	}
	if executionID <= 0 {
		return 0, invalid("execution_id")
	}
	if err := q.SetWorkSessionExecution(ctx, sqlc.SetWorkSessionExecutionParams{
		ExecutionID: pgtype.Int8{Int64: executionID, Valid: true}, WorkspaceID: ws, ID: id,
	}); err != nil {
		return 0, err
	}
	return executionID, tx.Commit(ctx)
}

// BeginClose serializes with LockForStart and atomically moves an open session
// to closing. A closing session is returned so /done can retry its close job.
func (s *WorkSessionStore) BeginClose(ctx context.Context, workspaceID, sessionID string) (behavior.WorkSession, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return behavior.WorkSession{}, invalid("workspace_id")
	}
	id, err := parseDBID(sessionID)
	if err != nil {
		return behavior.WorkSession{}, invalid("session_id")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return behavior.WorkSession{}, err
	}
	defer tx.Rollback(ctx)
	q := s.q.WithTx(tx)
	row, err := q.LockWorkSession(ctx, sqlc.LockWorkSessionParams{WorkspaceID: ws, ID: id})
	if err != nil {
		return behavior.WorkSession{}, notFound(err)
	}
	if row.State == behavior.WorkSessionOpen {
		if err := q.SetWorkSessionState(ctx, sqlc.SetWorkSessionStateParams{State: behavior.WorkSessionClosing, WorkspaceID: ws, ID: id}); err != nil {
			return behavior.WorkSession{}, err
		}
		row.State = behavior.WorkSessionClosing
	}
	if err := tx.Commit(ctx); err != nil {
		return behavior.WorkSession{}, err
	}
	return mapWorkSession(row), nil
}

func (s *WorkSessionStore) SetResult(ctx context.Context, workspaceID, sessionID, executorSessionID, deviceID string) error {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return invalid("workspace_id")
	}
	id, err := parseDBID(sessionID)
	if err != nil {
		return invalid("session_id")
	}
	var executor pgtype.Text
	if executorSessionID != "" {
		executor = pgtype.Text{String: executorSessionID, Valid: true}
	}
	var device pgtype.UUID
	if deviceID != "" {
		device, err = parseDBID(deviceID)
		if err != nil {
			return invalid("device_id")
		}
	}
	return s.q.SetWorkSessionResult(ctx, sqlc.SetWorkSessionResultParams{ExecutorSessionID: executor, DeviceID: device, WorkspaceID: ws, ID: id})
}

func (s *WorkSessionStore) Close(ctx context.Context, workspaceID, sessionID string, closing bool) error {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return invalid("workspace_id")
	}
	id, err := parseDBID(sessionID)
	if err != nil {
		return invalid("session_id")
	}
	state := behavior.WorkSessionClosed
	if closing {
		state = behavior.WorkSessionClosing
	}
	return s.q.SetWorkSessionState(ctx, sqlc.SetWorkSessionStateParams{State: state, WorkspaceID: ws, ID: id})
}

func (s *WorkSessionStore) CloseExpired(ctx context.Context, before time.Time) (int64, error) {
	return s.q.CloseExpiredWorkSessions(ctx, ts(before))
}
