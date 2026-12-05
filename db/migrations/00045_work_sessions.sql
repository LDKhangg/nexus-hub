-- +goose Up
CREATE TABLE public.work_sessions (
    id uuid PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES public.workspaces(id) ON DELETE CASCADE,
    chat_id bigint NOT NULL,
    thread_id bigint NOT NULL CHECK (thread_id > 0),
    repo text NOT NULL,
    name text NOT NULL,
    branch text NOT NULL,
    executor_session_id text CHECK (executor_session_id ~ '^[A-Za-z0-9_-]{1,128}$'),
    device_id uuid,
    state text NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'closing', 'closed')),
    current_execution_id bigint,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    closed_at timestamptz,
    UNIQUE (workspace_id, id),
    FOREIGN KEY (workspace_id, device_id) REFERENCES public.worker_devices(workspace_id, id),
    FOREIGN KEY (workspace_id, current_execution_id) REFERENCES public.workflow_executions(workspace_id, id)
);

CREATE UNIQUE INDEX work_sessions_one_open_topic
    ON public.work_sessions (workspace_id, chat_id, thread_id)
    WHERE state <> 'closed';

ALTER TABLE public.worker_jobs
    ADD COLUMN pinned_device_id uuid,
    ADD CONSTRAINT worker_jobs_pinned_device_fkey
        FOREIGN KEY (workspace_id, pinned_device_id) REFERENCES public.worker_devices(workspace_id, id);

ALTER TABLE public.worker_task_routes
    ADD COLUMN session_id uuid,
    ADD COLUMN mode text NOT NULL DEFAULT 'run' CHECK (mode IN ('run', 'publish', 'close')),
    ADD CONSTRAINT worker_task_routes_session_fkey
        FOREIGN KEY (workspace_id, session_id) REFERENCES public.work_sessions(workspace_id, id);

-- +goose Down
ALTER TABLE public.worker_task_routes DROP CONSTRAINT worker_task_routes_session_fkey;
ALTER TABLE public.worker_task_routes DROP COLUMN mode;
ALTER TABLE public.worker_task_routes DROP COLUMN session_id;
ALTER TABLE public.worker_jobs DROP CONSTRAINT worker_jobs_pinned_device_fkey;
ALTER TABLE public.worker_jobs DROP COLUMN pinned_device_id;
DROP TABLE public.work_sessions;
