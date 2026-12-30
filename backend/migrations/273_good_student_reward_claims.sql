-- Previously credited rewards stay credited. Only new sends create claims.
CREATE TABLE IF NOT EXISTS lottery_reward_claims (
    id BIGSERIAL PRIMARY KEY,
    request_id VARCHAR(64) NOT NULL REFERENCES lottery_reward_batches(request_id) ON DELETE RESTRICT,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    claimed_at TIMESTAMPTZ,
    winner_id BIGINT UNIQUE REFERENCES lottery_winners(id) ON DELETE RESTRICT,
    UNIQUE (request_id, user_id),
    CHECK ((claimed_at IS NULL) = (winner_id IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_lottery_reward_claims_pending_user
    ON lottery_reward_claims(user_id, id) WHERE claimed_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_redeem_codes_reward_ranking_time
    ON redeem_codes(used_at, used_by)
    WHERE type IN ('balance', 'admin_balance') AND value > 0 AND used_at IS NOT NULL;
