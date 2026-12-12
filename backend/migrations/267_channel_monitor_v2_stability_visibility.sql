-- Keep existing channel cards visible until an administrator hides stability.
ALTER TABLE channel_monitor_v2_config
    ADD COLUMN IF NOT EXISTS show_stability BOOLEAN NOT NULL DEFAULT TRUE;
