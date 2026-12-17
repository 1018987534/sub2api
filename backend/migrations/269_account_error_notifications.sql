-- Additive opt-in outbox covering every SQL status writer. No historical replay.
SET LOCAL lock_timeout = '3s';
CREATE TABLE account_error_notifications (
    id BIGSERIAL PRIMARY KEY,
    account_id BIGINT NOT NULL,
    account_name TEXT NOT NULL,
    platform TEXT NOT NULL,
    recipient TEXT NOT NULL,
    occurred_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    attempts INTEGER NOT NULL DEFAULT 0,
    available_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    lease_token TEXT,
    lease_until TIMESTAMPTZ,
    completed_at TIMESTAMPTZ,
    outcome TEXT NOT NULL DEFAULT 'pending' CHECK (outcome IN ('pending', 'sent', 'cancelled'))
);
CREATE INDEX account_error_notifications_pending_idx
    ON account_error_notifications (available_at, id) WHERE outcome = 'pending';
CREATE INDEX account_error_notifications_completed_idx
    ON account_error_notifications (completed_at) WHERE completed_at IS NOT NULL;
CREATE FUNCTION enqueue_account_error_notification() RETURNS TRIGGER LANGUAGE plpgsql AS $$
DECLARE
    config JSONB;
BEGIN
    BEGIN
        SELECT value::jsonb -> 'account_error' INTO config
        FROM settings WHERE key = 'ops_email_notification_config';
    EXCEPTION WHEN invalid_text_representation THEN
        RETURN NEW;
    END;
    IF config ->> 'enabled' IS DISTINCT FROM 'true'
        OR jsonb_typeof(config -> 'recipients') IS DISTINCT FROM 'array' THEN
        RETURN NEW;
    END IF;
    INSERT INTO account_error_notifications (account_id, account_name, platform, recipient)
    SELECT NEW.id, NEW.name, NEW.platform, recipient
    FROM (
        SELECT DISTINCT lower(btrim(value)) AS recipient
        FROM jsonb_array_elements_text(config -> 'recipients')
    ) recipients
    WHERE recipient ~ '^[^[:space:]@]+@[^[:space:]@]+[.][^[:space:]@]+$';
    RETURN NEW;
END;
$$;
CREATE TRIGGER account_error_notification_transition
    AFTER UPDATE OF status ON accounts
    FOR EACH ROW
    WHEN (OLD.status = 'active' AND NEW.status = 'error'
        AND OLD.deleted_at IS NULL AND NEW.deleted_at IS NULL)
    EXECUTE FUNCTION enqueue_account_error_notification();
