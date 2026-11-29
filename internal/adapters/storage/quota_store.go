package storage

import (
	"context"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
)

// OpenQuotaRequest opens a refresh request, or reuses a matching request made
// during the last 120 seconds. A new request wakes waiting worker polls.
func (s *WorkerStore) OpenQuotaRequest(ctx context.Context, workspaceID, deviceID string, chat behavior.ChatRef) (bool, error) {
	ws, dev, err := parseScopedIDs(workspaceID, deviceID)
	if err != nil {
		return false, err
	}
	if chat.WorkspaceID != "" && chat.WorkspaceID != workspaceID {
		return false, invalid("chat workspace")
	}
	integration, err := parseDBID(chat.IntegrationID)
	if err != nil || chat.ChatID == 0 || chat.ThreadID < 0 {
		return false, invalid("chat")
	}
	created, err := s.q.OpenQuotaRequest(ctx, sqlc.OpenQuotaRequestParams{
		DeviceID: dev, IntegrationID: integration, ChatID: chat.ChatID,
		ThreadID: chat.ThreadID, WorkspaceID: ws,
	})
	if err != nil {
		return false, err
	}
	if created {
		s.signal()
	}
	return created, nil
}

// PendingQuotaRequests lists all requests that have not been answered or
// expired. now is accepted for the domain clock used by the follow-up loop.
func (s *WorkerStore) PendingQuotaRequests(ctx context.Context, now time.Time) ([]behavior.QuotaRequest, error) {
	_ = now
	rows, err := s.q.ListOpenQuotaRequests(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]behavior.QuotaRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, behavior.QuotaRequest{
			ID: r.ID, WorkspaceID: uuidString(r.WorkspaceID), DeviceID: uuidString(r.DeviceID),
			Chat: behavior.ChatRef{
				WorkspaceID: uuidString(r.WorkspaceID), IntegrationID: uuidString(r.IntegrationID),
				ChatID: r.ChatID, ThreadID: r.ThreadID,
			},
			RequestedAt: r.RequestedAt.Time,
		})
	}
	return out, nil
}

// CloseQuotaRequest marks a request answered or expired.
func (s *WorkerStore) CloseQuotaRequest(ctx context.Context, id int64, answered bool) error {
	if id <= 0 {
		return invalid("quota request")
	}
	return s.q.CloseQuotaRequest(ctx, sqlc.CloseQuotaRequestParams{Answered: answered, ID: id})
}

// DeviceHasOpenQuotaRequest reports whether a recent request still needs a
// quota snapshot observed after that request.
func (s *WorkerStore) DeviceHasOpenQuotaRequest(ctx context.Context, deviceID string, now time.Time) (bool, error) {
	dev, err := parseDBID(deviceID)
	if err != nil {
		return false, err
	}
	return s.q.DeviceHasRefreshableQuotaRequest(ctx, sqlc.DeviceHasRefreshableQuotaRequestParams{
		DeviceID: dev, Now: ts(now),
	})
}
