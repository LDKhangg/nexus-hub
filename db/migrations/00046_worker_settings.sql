-- +goose Up
-- GĐ2 P4a: worker settings the owner sets from the hub, per device. Values are
-- non-secret (model names, numeric limits); the key set is fixed in code.
CREATE TABLE public.worker_device_settings (
    device_id uuid PRIMARY KEY REFERENCES public.worker_devices(id) ON DELETE CASCADE,
    workspace_id uuid NOT NULL,
    settings jsonb NOT NULL DEFAULT '{}'::jsonb CHECK (jsonb_typeof(settings) = 'object' AND octet_length(settings::text) <= 2048),
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by text NOT NULL
);
COMMENT ON TABLE public.worker_device_settings IS 'Hub-set worker settings per active device (fixed key codes, non-secret values); deleted when the device is revoked.';
ALTER TABLE public.worker_device_settings ENABLE ROW LEVEL SECURITY;

CREATE TABLE public.worker_settings_audit (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workspace_id uuid NOT NULL,
    device_id uuid NOT NULL,
    key_code text NOT NULL CHECK (key_code ~ '^[a-z][a-z0-9_]{0,63}$'),
    old_value text CHECK (old_value IS NULL OR length(old_value) <= 128),
    new_value text CHECK (new_value IS NULL OR length(new_value) <= 128),
    actor text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE public.worker_settings_audit IS 'Audit of worker setting changes: key code, old and new value (null on unset), actor.';
ALTER TABLE public.worker_settings_audit ENABLE ROW LEVEL SECURITY;
CREATE INDEX worker_settings_audit_device_idx ON public.worker_settings_audit (workspace_id, device_id, id DESC);

ALTER TABLE public.worker_devices
    ADD COLUMN features jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(features) = 'array' AND octet_length(features::text) <= 1024);
COMMENT ON COLUMN public.worker_devices.features IS 'Poll features the device sent on its last poll (bounded).';

-- +goose Down
ALTER TABLE public.worker_devices DROP COLUMN features;
DROP TABLE public.worker_settings_audit;
DROP TABLE public.worker_device_settings;
