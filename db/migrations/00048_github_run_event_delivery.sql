-- +goose Up
-- GĐ2 CI notify: delivery state of a stored workflow_run event. The consumer
-- leases a pending row, retries with backoff, and marks it sent or skipped.
-- run_key (repo, run id, run attempt) is set only when the message was sent;
-- the partial unique index keeps one sent message per run attempt even when
-- GitHub delivered the run under two delivery ids.
ALTER TABLE public.github_run_events
    ADD COLUMN attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ADD COLUMN next_attempt_at timestamptz NOT NULL DEFAULT now(),
    ADD COLUMN lease_until timestamptz,
    ADD COLUMN last_code text CHECK (last_code IS NULL OR octet_length(last_code) <= 64),
    ADD COLUMN run_key text CHECK (run_key IS NULL OR octet_length(run_key) <= 512);
CREATE UNIQUE INDEX github_run_events_sent_run_key
    ON public.github_run_events (workspace_id, run_key) WHERE status = 'sent' AND run_key IS NOT NULL;

-- +goose Down
DROP INDEX public.github_run_events_sent_run_key;
ALTER TABLE public.github_run_events
    DROP COLUMN run_key,
    DROP COLUMN last_code,
    DROP COLUMN lease_until,
    DROP COLUMN next_attempt_at,
    DROP COLUMN attempts;
