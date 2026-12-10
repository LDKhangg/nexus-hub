package storage

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/LDKhangg/nexus-hub/internal/adapters/storage/sqlc"
	"github.com/LDKhangg/nexus-hub/internal/domain"
	"github.com/LDKhangg/nexus-hub/internal/relay"
	"github.com/jackc/pgx/v5"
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
