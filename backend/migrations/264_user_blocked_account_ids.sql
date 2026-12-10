-- Per-user scheduling exclusions. Never change accounts.schedulable globally.
-- A constant JSONB default does not rewrite the users table on supported PostgreSQL.
ALTER TABLE users ADD COLUMN IF NOT EXISTS blocked_account_ids JSONB NOT NULL DEFAULT '[]'::jsonb;

-- Preserve existing status/role/delete invalidations, and enqueue every key of
-- the edited user in the same transaction even if the application exits after commit.
CREATE OR REPLACE FUNCTION enqueue_user_auth_cache_invalidation()
RETURNS TRIGGER
LANGUAGE plpgsql
AS $$
DECLARE
    target_user_id BIGINT;
BEGIN
    target_user_id := OLD.id;
    IF TG_OP = 'UPDATE'
       AND OLD.status IS NOT DISTINCT FROM NEW.status
       AND OLD.role IS NOT DISTINCT FROM NEW.role
       AND OLD.deleted_at IS NOT DISTINCT FROM NEW.deleted_at
       AND OLD.blocked_account_ids IS NOT DISTINCT FROM NEW.blocked_account_ids THEN
        RETURN NEW;
    END IF;
    INSERT INTO auth_cache_invalidation_outbox (cache_key)
    SELECT encode(sha256(convert_to(k.key, 'UTF8')), 'hex')
    FROM api_keys AS k
    WHERE k.user_id = target_user_id
      AND k.deleted_at IS NULL
      AND k.key <> '';
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END;
$$;
