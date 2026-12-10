package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/LDKhangg/nexus-hub/internal/tenant"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const githubWebhookUsage = "usage: github-webhook init --workspace-id <uuid> [--target <telegram integration id>]   (the webhook secret is read from stdin, at least 20 characters)"

const (
	githubWebhookSecretName = "github-webhook-secret"
	githubWebhookSecretKind = "github_webhook"
	githubWebhookMinSecret  = 20
)

func githubWebhookCommand(ctx context.Context, pool *pgxpool.Pool, args []string, out io.Writer, lookup func(string) (string, bool)) error {
	if len(args) == 0 || args[0] != "init" {
		return errors.New(githubWebhookUsage)
	}
	f := commandFlags("github-webhook init")
	ws := f.String("workspace-id", "", "workspace UUID")
	target := f.String("target", "", "Telegram integration UUID that receives the CI notices")
	if f.Parse(args[1:]) != nil || f.NArg() != 0 || !tenant.ValidUUID(*ws) || (*target != "" && !tenant.ValidUUID(*target)) {
		return errors.New(githubWebhookUsage)
	}
	resolver, _, err := openResolver(pool, lookup)
	if err != nil {
		return err
	}
	secret, err := readSecretValue()
	if err != nil {
		return err
	}
	if len(secret) < githubWebhookMinSecret {
		return errors.New("webhook secret must be at least 20 characters")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return errors.New("setup transaction failed")
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(c)
	}()
	targetID, err := pickGitHubTarget(ctx, tx, *ws, *target)
	if err != nil {
		return err
	}
	// Reuse the workspace's github source integration (same id keeps the
	// callback URL); create one on the first run.
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM integrations WHERE workspace_id=$1 AND platform='github' AND role IN ('source','both') ORDER BY created_at, id LIMIT 1 FOR UPDATE`, *ws).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if id, err = setupID(""); err != nil {
			return err
		}
	} else if err != nil {
		return errors.New("integration lookup failed")
	}
	config := map[string]any{"webhook_secret_ref": githubWebhookSecretName, "target_integration_id": targetID}
	if _, err := tenant.ParseGitHubWebhookConfig(config); err != nil {
		return err
	}
	configJSON, _ := json.Marshal(config)
	var actual string
	err = tx.QueryRow(ctx, `INSERT INTO integrations(id,workspace_id,platform,role,config,is_enabled) VALUES($1,$2,'github','source',$3,true) ON CONFLICT(id) DO UPDATE SET config=integrations.config || EXCLUDED.config,is_enabled=true,updated_at=now() WHERE integrations.workspace_id=EXCLUDED.workspace_id AND integrations.platform='github' RETURNING id::text`, id, *ws, configJSON).Scan(&actual)
	if err != nil {
		return errors.New("integration setup failed")
	}
	if err := resolver.SetSecret(ctx, *ws, githubWebhookSecretName, githubWebhookSecretKind, secret); err != nil {
		return errors.New("secret not stored")
	}
	if tx.Commit(ctx) != nil {
		return errors.New("setup commit failed")
	}
	path := "/webhook/github/" + actual
	return json.NewEncoder(out).Encode(map[string]any{
		"workspace_id":          *ws,
		"integration_id":        actual,
		"target_integration_id": targetID,
		"callback_path":         path,
		"github_app": map[string]string{
			"webhook_url_path": path,
			"content_type":     "application/json",
			"secret":           "the value you just entered (not shown)",
			"event":            "Workflow runs",
			"permission":       "actions: read",
		},
	})
}

// pickGitHubTarget returns the Telegram integration the notices go to: the
// given one, or the workspace's only enabled Telegram integration.
func pickGitHubTarget(ctx context.Context, tx pgx.Tx, ws, requested string) (string, error) {
	if requested != "" {
		var id string
		err := tx.QueryRow(ctx, `SELECT id::text FROM integrations WHERE id=$1 AND workspace_id=$2 AND platform='telegram' AND is_enabled AND role IN ('control','both')`, requested, ws).Scan(&id)
		if err != nil {
			return "", errors.New("--target is not an enabled Telegram integration of this workspace")
		}
		return id, nil
	}
	rows, err := tx.Query(ctx, `SELECT id::text FROM integrations WHERE workspace_id=$1 AND platform='telegram' AND is_enabled AND role IN ('control','both') ORDER BY created_at, id`, ws)
	if err != nil {
		return "", errors.New("target lookup failed")
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) != nil {
			return "", errors.New("target lookup failed")
		}
		ids = append(ids, id)
	}
	if rows.Err() != nil {
		return "", errors.New("target lookup failed")
	}
	switch len(ids) {
	case 0:
		return "", errors.New("no enabled Telegram integration in this workspace")
	case 1:
		return ids[0], nil
	}
	return "", errors.New("several Telegram integrations: pass --target <id>")
}
