package storage

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/behavior"
	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/relay"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// GitHubRunEventStore keeps GitHub workflow_run events, one row per
// delivery id. It is separate from the ClickUp notice path, so the notice
// worker never sees these events.
type GitHubRunEventStore struct{ queries *sqlc.Queries }

func NewGitHubRunEventStore(pool *pgxpool.Pool) (*GitHubRunEventStore, error) {
	if pool == nil {
		return nil, errors.New("github run event store requires a pool")
	}
	return &GitHubRunEventStore{queries: sqlc.New(pool)}, nil
}

var _ relay.NoticeAcceptor = (*GitHubRunEventStore)(nil)

// Accept stores each workflow_run event once per (integration, delivery id);
// a repeated delivery counts as a duplicate.
func (s *GitHubRunEventStore) Accept(ctx context.Context, events []domain.NormalizedEvent) (relay.AcceptResult, error) {
	var result relay.AcceptResult
	for _, e := range events {
		if e.Source != domain.SourceGithub || e.EventType != domain.EventWorkflowRun || e.EventKey == "" {
			return relay.AcceptResult{}, errors.New("invalid github event")
		}
		ws, err := parseDBID(e.WorkspaceID)
		if err != nil {
			return relay.AcceptResult{}, err
		}
		integration, err := parseDBID(e.IntegrationID)
		if err != nil {
			return relay.AcceptResult{}, err
		}
		encoded, err := json.Marshal(e)
		if err != nil {
			return relay.AcceptResult{}, err
		}
		_, err = s.queries.InsertGitHubRunEvent(ctx, sqlc.InsertGitHubRunEventParams{WorkspaceID: ws, IntegrationID: integration, DeliveryID: e.EventKey, Event: encoded})
		switch {
		case err == nil:
			result.Accepted++
		case errors.Is(err, pgx.ErrNoRows):
			result.Duplicates++
		default:
			return relay.AcceptResult{}, err
		}
	}
	return result, nil
}

var _ behavior.CIRunStore = (*GitHubRunEventStore)(nil)

// Claim leases up to limit due pending events in id order. Each claim counts
// as one attempt; the lease keeps a second claimer away until it ends.
func (s *GitHubRunEventStore) Claim(ctx context.Context, now time.Time, lease time.Duration, limit int) ([]behavior.CIRunEvent, error) {
	rows, err := s.queries.ClaimGitHubRunEvents(ctx, sqlc.ClaimGitHubRunEventsParams{
		LeaseUntil: pgtype.Timestamptz{Time: now.Add(lease), Valid: true},
		Now:        pgtype.Timestamptz{Time: now, Valid: true},
		Batch:      int32(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]behavior.CIRunEvent, 0, len(rows))
	for _, row := range rows {
		var e domain.NormalizedEvent
		ev := behavior.CIRunEvent{
			ID: row.ID, Attempts: int(row.Attempts), WorkspaceID: uuidString(row.WorkspaceID),
			IntegrationID: uuidString(row.IntegrationID), DeliveryID: row.DeliveryID,
		}
		if json.Unmarshal(row.Event, &e) == nil {
			ev.Meta = e.Metadata
		}
		out = append(out, ev)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// MarkSent records the message as sent under runKey. A row already settled
// (not pending) is left alone.
func (s *GitHubRunEventStore) MarkSent(ctx context.Context, id int64, runKey string) error {
	_, err := s.queries.MarkGitHubRunEventSent(ctx, sqlc.MarkGitHubRunEventSentParams{ID: id, RunKey: pgtype.Text{String: runKey, Valid: true}})
	return err
}

func (s *GitHubRunEventStore) MarkSkipped(ctx context.Context, id int64, code string) error {
	return s.queries.MarkGitHubRunEventSkipped(ctx, sqlc.MarkGitHubRunEventSkippedParams{ID: id, LastCode: pgtype.Text{String: code, Valid: true}})
}

func (s *GitHubRunEventStore) Retry(ctx context.Context, id int64, at time.Time, code string) error {
	return s.queries.RetryGitHubRunEvent(ctx, sqlc.RetryGitHubRunEventParams{
		ID: id, NextAttemptAt: pgtype.Timestamptz{Time: at, Valid: true}, LastCode: pgtype.Text{String: code, Valid: true},
	})
}

// RunSent reports whether a message for runKey was already sent.
func (s *GitHubRunEventStore) RunSent(ctx context.Context, workspaceID, runKey string) (bool, error) {
	ws, err := parseDBID(workspaceID)
	if err != nil {
		return false, err
	}
	return s.queries.GitHubRunSent(ctx, sqlc.GitHubRunSentParams{WorkspaceID: ws, RunKey: pgtype.Text{String: runKey, Valid: true}})
}
