-- Opt-in only. Existing groups and billing rates are unchanged by migration.
SET LOCAL lock_timeout = '5s';
ALTER TABLE groups ADD COLUMN IF NOT EXISTS auto_rate_enabled BOOLEAN NOT NULL DEFAULT FALSE;
