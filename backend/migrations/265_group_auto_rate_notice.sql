-- Durable automatic-rate notices; pending prices never change billing.
CREATE TABLE IF NOT EXISTS group_auto_rate_changes (
    group_id BIGINT PRIMARY KEY REFERENCES groups(id) ON DELETE CASCADE,
    previous_multiplier NUMERIC(10,4) NOT NULL,
    multiplier NUMERIC(10,4) NOT NULL,
    effective_at TIMESTAMPTZ NOT NULL,
    applied_at TIMESTAMPTZ,
    immediate BOOLEAN NOT NULL DEFAULT FALSE,
    CHECK (previous_multiplier >= 0 AND multiplier >= 0)
);

-- Disabling and re-enabling between scheduler ticks must not revive an old plan.
CREATE OR REPLACE FUNCTION cancel_group_auto_rate_notice() RETURNS TRIGGER AS $$
BEGIN
    DELETE FROM group_auto_rate_changes WHERE group_id=NEW.id AND applied_at IS NULL;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE TRIGGER groups_cancel_auto_rate_notice
AFTER UPDATE OF auto_rate_enabled,deleted_at,platform ON groups
FOR EACH ROW
WHEN (NOT NEW.auto_rate_enabled OR NEW.deleted_at IS NOT NULL OR NEW.platform='composite')
EXECUTE FUNCTION cancel_group_auto_rate_notice();
