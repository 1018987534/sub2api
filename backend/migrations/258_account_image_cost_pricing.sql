-- Upstream image prices live in accounts.extra.image_cost_pricing. They are
-- independent of token probe rates and customer/group image pricing.
SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '30s';

-- Keep payment-fee-adjusted small multipliers (e.g. 0.004072) in snapshots.
-- Historical values are retained, not recalculated from today's settings.
-- Removing the numeric typmod is metadata-only. Changing its scale would
-- rewrite the entire usage table and keep the control application offline.
ALTER TABLE usage_logs
    ALTER COLUMN account_rate_multiplier TYPE NUMERIC;
ALTER TABLE batch_image_jobs
    ALTER COLUMN account_rate_multiplier TYPE NUMERIC;

-- Raw-SQL batch repository owns pricing snapshot columns, as in migration 161.
ALTER TABLE batch_image_jobs
    ADD COLUMN IF NOT EXISTS account_image_cost JSONB;
COMMENT ON COLUMN batch_image_jobs.account_image_cost IS
    'Upstream per-image base price and effective multiplier frozen at submission; NULL keeps legacy cost semantics';
