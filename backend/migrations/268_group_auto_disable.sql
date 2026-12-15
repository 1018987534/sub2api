-- Opt-in only. Existing groups keep their status and manual behavior.
-- PostgreSQL constant defaults are metadata-only; old binaries ignore this field.
SET LOCAL lock_timeout = '3s';
ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS auto_disable_enabled BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS auto_disable_failure_count INTEGER NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS auto_disable_next_check_at TIMESTAMPTZ;
