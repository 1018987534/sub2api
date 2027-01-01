-- Welfare is a gift, never a paid recharge. Keep codes and claim entitlements
-- separate from redeem_codes so recharge/affiliate queries cannot count gifts.
INSERT INTO settings (key, value) VALUES ('hidden_user_menu_items', '[]') ON CONFLICT (key) DO NOTHING;

CREATE TABLE IF NOT EXISTS welfare_batches (
    id BIGSERIAL PRIMARY KEY,
    request_id VARCHAR(64) NOT NULL UNIQUE,
    request_hash CHAR(64) NOT NULL,
    name VARCHAR(100) NOT NULL,
    amount NUMERIC(20,8) NOT NULL CHECK (amount > 0 AND amount <= 1000000),
    status VARCHAR(16) NOT NULL DEFAULT 'open' CHECK (status IN ('open','paused','closed')),
    starts_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL CHECK (expires_at > starts_at),
    issued_count INTEGER NOT NULL DEFAULT 0 CHECK (issued_count BETWEEN 0 AND 10000),
    claimed_count INTEGER NOT NULL DEFAULT 0 CHECK (claimed_count BETWEEN 0 AND issued_count),
    min_account_age_hours INTEGER NOT NULL DEFAULT 24 CHECK (min_account_age_hours BETWEEN 0 AND 8760),
    require_verified_email BOOLEAN NOT NULL DEFAULT TRUE,
    require_captcha BOOLEAN NOT NULL DEFAULT TRUE,
    device_limit BOOLEAN NOT NULL DEFAULT TRUE,
    dedup_salt VARCHAR(64) NOT NULL,
    key_fingerprint CHAR(64) NOT NULL,
    created_by BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS welfare_generations (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT NOT NULL REFERENCES welfare_batches(id) ON DELETE RESTRICT,
    request_id VARCHAR(64) NOT NULL,
    code_count INTEGER NOT NULL CHECK (code_count BETWEEN 1 AND 1000),
    created_by BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(batch_id, request_id)
);
CREATE TABLE IF NOT EXISTS welfare_codes (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT NOT NULL REFERENCES welfare_batches(id) ON DELETE RESTRICT,
    generation_id BIGINT NOT NULL REFERENCES welfare_generations(id) ON DELETE RESTRICT,
    code VARCHAR(40) NOT NULL UNIQUE,
    used_by BIGINT REFERENCES users(id) ON DELETE RESTRICT,
    used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((used_by IS NULL) = (used_at IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_welfare_codes_batch ON welfare_codes(batch_id,id);
CREATE TABLE IF NOT EXISTS welfare_claims (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT NOT NULL REFERENCES welfare_batches(id) ON DELETE RESTRICT,
    code_id BIGINT NOT NULL UNIQUE REFERENCES welfare_codes(id) ON DELETE RESTRICT,
    user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
    challenge_id VARCHAR(64) NOT NULL UNIQUE,
    amount NUMERIC(20,8) NOT NULL CHECK (amount > 0),
    balance_before NUMERIC(20,8) NOT NULL,
    balance_after NUMERIC(20,8) NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE(batch_id,user_id)
);
CREATE INDEX IF NOT EXISTS idx_welfare_claims_batch ON welfare_claims(batch_id,id DESC);
CREATE TABLE IF NOT EXISTS welfare_claim_keys (
    batch_id BIGINT NOT NULL REFERENCES welfare_batches(id) ON DELETE RESTRICT,
    kind VARCHAR(16) NOT NULL CHECK (kind IN ('ip','email','oauth','device')),
    key_hash CHAR(64) NOT NULL,
    claim_id BIGINT NOT NULL REFERENCES welfare_claims(id) ON DELETE RESTRICT,
    PRIMARY KEY(batch_id,kind,key_hash)
);
CREATE TABLE IF NOT EXISTS welfare_attempt_windows (
    key_hash CHAR(64) NOT NULL,
    window_at TIMESTAMPTZ NOT NULL,
    attempts INTEGER NOT NULL CHECK (attempts > 0),
    PRIMARY KEY(key_hash,window_at)
);
CREATE INDEX IF NOT EXISTS idx_welfare_attempt_windows_expiry ON welfare_attempt_windows(window_at);

-- Reuse the existing gift-balance ledger and its stable history IDs, without
-- inventing lottery winners, rounds, recharge rows or affiliate rebates.
ALTER TABLE lottery_balance_ledger ALTER COLUMN winner_id DROP NOT NULL;
ALTER TABLE lottery_balance_ledger ADD COLUMN IF NOT EXISTS welfare_claim_id BIGINT UNIQUE REFERENCES welfare_claims(id) ON DELETE RESTRICT;
ALTER TABLE lottery_balance_ledger DROP CONSTRAINT IF EXISTS lottery_balance_ledger_source_check;
ALTER TABLE lottery_balance_ledger ADD CONSTRAINT lottery_balance_ledger_source_check CHECK (
    (winner_id IS NOT NULL AND welfare_claim_id IS NULL) OR
    (winner_id IS NULL AND welfare_claim_id IS NOT NULL AND round_id IS NULL)
);
