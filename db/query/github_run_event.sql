-- name: InsertGitHubRunEvent :one
INSERT INTO public.github_run_events (workspace_id, integration_id, delivery_id, event)
VALUES (sqlc.arg(workspace_id), sqlc.arg(integration_id), sqlc.arg(delivery_id), sqlc.arg(event))
ON CONFLICT (integration_id, delivery_id) DO NOTHING
RETURNING id;

-- name: ClaimGitHubRunEvents :many
UPDATE public.github_run_events
SET attempts = attempts + 1, lease_until = sqlc.arg(lease_until)::timestamptz, updated_at = now()
WHERE id IN (
    SELECT g.id FROM public.github_run_events g
    WHERE g.status = 'pending'
      AND g.next_attempt_at <= sqlc.arg(now)::timestamptz
      AND (g.lease_until IS NULL OR g.lease_until <= sqlc.arg(now)::timestamptz)
    ORDER BY g.id
    LIMIT sqlc.arg(batch)::int
    FOR UPDATE SKIP LOCKED
)
RETURNING id, workspace_id, integration_id, delivery_id, event, attempts;

-- name: MarkGitHubRunEventSent :execrows
UPDATE public.github_run_events
SET status = 'sent', run_key = sqlc.arg(run_key), last_code = NULL, lease_until = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: MarkGitHubRunEventSkipped :exec
UPDATE public.github_run_events
SET status = 'skipped', last_code = sqlc.arg(last_code), lease_until = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: RetryGitHubRunEvent :exec
UPDATE public.github_run_events
SET next_attempt_at = sqlc.arg(next_attempt_at), last_code = sqlc.arg(last_code), lease_until = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND status = 'pending';

-- name: GitHubRunSent :one
SELECT EXISTS (
    SELECT 1 FROM public.github_run_events
    WHERE workspace_id = sqlc.arg(workspace_id) AND run_key = sqlc.arg(run_key) AND status = 'sent'
);
