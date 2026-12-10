-- name: InsertWorkSession :one
INSERT INTO public.work_sessions (id, workspace_id, chat_id, thread_id, repo, name, branch)
VALUES (sqlc.arg(id), sqlc.arg(workspace_id), sqlc.arg(chat_id), sqlc.arg(thread_id), sqlc.arg(repo), sqlc.arg(name), sqlc.arg(branch))
RETURNING *;

-- name: GetWorkSessionByTopic :one
SELECT * FROM public.work_sessions
WHERE workspace_id = sqlc.arg(workspace_id) AND chat_id = sqlc.arg(chat_id) AND thread_id = sqlc.arg(thread_id)
ORDER BY created_at DESC LIMIT 1;

-- name: GetWorkSession :one
SELECT * FROM public.work_sessions
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: GetWorkSessionByExecution :one
SELECT s.* FROM public.work_sessions s
WHERE s.workspace_id = sqlc.arg(workspace_id)
  AND (
    s.current_execution_id = sqlc.arg(current_execution_id)
    OR s.id = (
      SELECT r.session_id FROM public.worker_task_routes r
      WHERE r.workspace_id = sqlc.arg(workspace_id)
        AND r.execution_id = sqlc.arg(current_execution_id)
        AND r.session_id IS NOT NULL
    )
  )
ORDER BY (s.current_execution_id = sqlc.arg(current_execution_id)) DESC, s.updated_at DESC
LIMIT 1;

-- name: CountOpenWorkSessions :one
SELECT count(*) FROM public.work_sessions
WHERE workspace_id = sqlc.arg(workspace_id) AND state <> 'closed';

-- name: LockWorkSession :one
SELECT * FROM public.work_sessions
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id)
FOR NO KEY UPDATE;

-- name: SetWorkSessionExecution :exec
UPDATE public.work_sessions SET current_execution_id = sqlc.arg(execution_id), updated_at = now()
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id) AND state = 'open';

-- name: SetWorkSessionResult :exec
UPDATE public.work_sessions
SET executor_session_id = COALESCE(sqlc.narg(executor_session_id), executor_session_id),
    device_id = COALESCE(sqlc.narg(device_id), device_id), updated_at = now()
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: SetWorkSessionState :exec
UPDATE public.work_sessions
SET state = sqlc.arg(state), updated_at = now(),
    closed_at = CASE WHEN sqlc.arg(state)::text = 'closed' THEN now() ELSE NULL END
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id);

-- name: PinWorkSessionDevice :one
UPDATE public.work_sessions SET device_id = sqlc.arg(device_id), updated_at = now()
WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(id)
  AND state <> 'closed' AND (device_id IS NULL OR device_id = sqlc.arg(device_id))
RETURNING *;

-- name: FinishWorkSessionJob :exec
UPDATE public.work_sessions s
SET executor_session_id = COALESCE(NULLIF(sqlc.arg(executor_session_id)::text, ''), s.executor_session_id),
    device_id = COALESCE(sqlc.narg(device_id), s.device_id),
    state = CASE WHEN sqlc.arg(mode)::text = 'close' AND sqlc.arg(job_state)::text = 'SUCCEEDED' THEN 'closed' ELSE s.state END,
    closed_at = CASE WHEN sqlc.arg(mode)::text = 'close' AND sqlc.arg(job_state)::text = 'SUCCEEDED' THEN now() ELSE s.closed_at END,
    updated_at = now()
WHERE s.workspace_id = sqlc.arg(workspace_id) AND s.id = sqlc.arg(id);

-- name: CloseExpiredWorkSessions :execrows
UPDATE public.work_sessions SET state = 'closed', current_execution_id = NULL, closed_at = now(), updated_at = now()
WHERE state = 'closing' AND updated_at < sqlc.arg(before_time);

-- name: WorkSessionExecutionActive :one
SELECT EXISTS (
    SELECT 1 FROM public.workflow_executions
    WHERE workspace_id = sqlc.arg(workspace_id) AND id = sqlc.arg(execution_id)
      AND state NOT IN ('COMPLETED', 'FAILED', 'CANCELLED')
);

-- name: ListWorkSessionHistory :many
SELECT text FROM (
    SELECT text, happened_at FROM (
        SELECT wi.text, wi.created_at AS happened_at
        FROM public.workflow_instructions wi
        JOIN public.worker_task_routes r
          ON r.workspace_id = wi.workspace_id AND r.execution_id = wi.execution_id
        WHERE r.workspace_id = sqlc.arg(workspace_id) AND r.session_id = sqlc.arg(session_id)
        UNION ALL
        SELECT COALESCE(j.result->>'summary', ''), j.finished_at
        FROM public.worker_jobs j
        JOIN public.worker_task_routes r
          ON r.workspace_id = j.workspace_id AND r.execution_id = j.execution_id
        WHERE r.workspace_id = sqlc.arg(workspace_id) AND r.session_id = sqlc.arg(session_id)
          AND j.finished_at IS NOT NULL
    ) recent
    WHERE text <> ''
    ORDER BY happened_at DESC
    LIMIT 10
) history
ORDER BY happened_at;

-- name: GetOpenWorkSessionByRepoBranch :one
SELECT * FROM public.work_sessions
WHERE workspace_id = sqlc.arg(workspace_id) AND lower(repo) = lower(sqlc.arg(repo)) AND branch = sqlc.arg(branch)
  AND state = 'open'
ORDER BY updated_at DESC LIMIT 1;
