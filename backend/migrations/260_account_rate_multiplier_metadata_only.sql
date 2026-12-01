-- Normalize environments that already applied the original migration 258.
-- Dropping a numeric precision/scale constraint does not rewrite stored rows.
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

ALTER TABLE usage_logs
    ALTER COLUMN account_rate_multiplier TYPE NUMERIC;
ALTER TABLE batch_image_jobs
    ALTER COLUMN account_rate_multiplier TYPE NUMERIC;
