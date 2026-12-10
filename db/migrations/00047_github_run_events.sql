-- +goose Up
-- GĐ2 CI notify: GitHub workflow_run webhook events, stored once per delivery
-- until a consumer routes them. The event holds only the fields routing and
-- rendering need (no payload text).
ALTER TABLE public.credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE public.credentials ADD CONSTRAINT credentials_kind_check
    CHECK (kind IN ('telegram_bot','clickup_token','clickup_webhook','github_pat','github_app_key','anthropic_key','telegram_webhook','github_webhook'));

CREATE TABLE public.github_run_events (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workspace_id uuid NOT NULL,
    integration_id uuid NOT NULL,
    delivery_id text NOT NULL CHECK (btrim(delivery_id) <> '' AND octet_length(delivery_id) <= 128),
    event jsonb NOT NULL CHECK (jsonb_typeof(event) = 'object' AND octet_length(event::text) <= 8192),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','sent','skipped')),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (workspace_id, integration_id) REFERENCES public.integrations (workspace_id, id),
    UNIQUE (integration_id, delivery_id)
);
CREATE INDEX github_run_events_pending_idx ON public.github_run_events (status, id);
ALTER TABLE public.github_run_events ENABLE ROW LEVEL SECURITY;
COMMENT ON TABLE public.github_run_events IS 'Backend-only GitHub workflow_run events, one row per X-GitHub-Delivery.';

-- +goose Down
DROP TABLE public.github_run_events;
DELETE FROM public.credentials WHERE kind = 'github_webhook';
ALTER TABLE public.credentials DROP CONSTRAINT credentials_kind_check;
ALTER TABLE public.credentials ADD CONSTRAINT credentials_kind_check
    CHECK (kind IN ('telegram_bot','clickup_token','clickup_webhook','github_pat','github_app_key','anthropic_key','telegram_webhook'));
