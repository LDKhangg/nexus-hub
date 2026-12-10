-- name: InsertGitHubRunEvent :one
INSERT INTO public.github_run_events (workspace_id, integration_id, delivery_id, event)
VALUES (sqlc.arg(workspace_id), sqlc.arg(integration_id), sqlc.arg(delivery_id), sqlc.arg(event))
ON CONFLICT (integration_id, delivery_id) DO NOTHING
RETURNING id;
