-- Direct rewards share the prize ledger and unread cursor, without creating a
-- synthetic lottery round or changing participation / recharge eligibility.
CREATE TABLE IF NOT EXISTS lottery_reward_batches (
    request_id VARCHAR(64) PRIMARY KEY,
    created_by BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    user_ids JSONB NOT NULL,
    prize_amount DECIMAL(20,8) NOT NULL CHECK (prize_amount > 0),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE lottery_winners ALTER COLUMN round_id DROP NOT NULL;
ALTER TABLE lottery_winners ALTER COLUMN participant_id DROP NOT NULL;
ALTER TABLE lottery_winners ADD COLUMN IF NOT EXISTS reward_type VARCHAR(32) NOT NULL DEFAULT 'lottery';
ALTER TABLE lottery_winners ADD COLUMN IF NOT EXISTS reward_batch_id VARCHAR(64) REFERENCES lottery_reward_batches(request_id) ON DELETE RESTRICT;
ALTER TABLE lottery_winners DROP CONSTRAINT IF EXISTS lottery_winners_reward_source_check;
ALTER TABLE lottery_winners ADD CONSTRAINT lottery_winners_reward_source_check CHECK (
    (reward_type = 'lottery' AND round_id IS NOT NULL AND participant_id IS NOT NULL AND reward_batch_id IS NULL)
    OR (reward_type = 'good_student' AND round_id IS NULL AND participant_id IS NULL AND reward_batch_id IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_lottery_winners_reward_batch_user ON lottery_winners (reward_batch_id, user_id) WHERE reward_batch_id IS NOT NULL;
ALTER TABLE lottery_balance_ledger ALTER COLUMN round_id DROP NOT NULL;
