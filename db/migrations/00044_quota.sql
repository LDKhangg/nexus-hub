-- +goose Up
CREATE TABLE public.worker_quota_requests (
    id bigserial PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES public.workspaces(id),
    device_id uuid NOT NULL,
    integration_id uuid NOT NULL,
    chat_id bigint NOT NULL CHECK (chat_id <> 0),
    thread_id bigint NOT NULL DEFAULT 0 CHECK (thread_id >= 0),
    requested_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    outcome text CHECK (outcome IN ('answered', 'expired')),
    FOREIGN KEY (workspace_id, device_id) REFERENCES public.worker_devices(workspace_id, id),
    FOREIGN KEY (workspace_id, integration_id) REFERENCES public.integrations(workspace_id, id),
    CHECK ((closed_at IS NULL) = (outcome IS NULL))
);
CREATE INDEX worker_quota_requests_open_device_idx
    ON public.worker_quota_requests (device_id) WHERE closed_at IS NULL;
ALTER TABLE public.worker_quota_requests ENABLE ROW LEVEL SECURITY;

CREATE TABLE public.llm_budget_notices (
    workspace_id uuid NOT NULL REFERENCES public.workspaces(id),
    day date NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (workspace_id, day)
);
ALTER TABLE public.llm_budget_notices ENABLE ROW LEVEL SECURITY;

-- +goose Down
DROP TABLE public.llm_budget_notices;
DROP TABLE public.worker_quota_requests;
