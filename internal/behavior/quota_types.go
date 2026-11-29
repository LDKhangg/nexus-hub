package behavior

import (
	"context"
	"time"
)

// QuotaRequest tracks one chat waiting for a fresh worker quota snapshot.
type QuotaRequest struct {
	ID          int64
	WorkspaceID string
	DeviceID    string
	Chat        ChatRef
	RequestedAt time.Time
}

// QuotaRequests stores pending worker quota refresh requests.
type QuotaRequests interface {
	OpenQuotaRequest(ctx context.Context, workspaceID, deviceID string, chat ChatRef) (created bool, err error)
	PendingQuotaRequests(ctx context.Context, now time.Time) ([]QuotaRequest, error)
	CloseQuotaRequest(ctx context.Context, id int64, answered bool) error
	DeviceHasOpenQuotaRequest(ctx context.Context, deviceID string, now time.Time) (bool, error)
}

// BudgetNotices claims the one allowed budget notice per workspace and UTC day.
type BudgetNotices interface {
	ClaimBudgetNotice(ctx context.Context, workspaceID string, day time.Time) (claimed bool, err error)
}
