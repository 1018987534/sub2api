-- Supplier records contain only administrator-maintained metadata. Authentication
-- and Key lifecycle remain with the existing local account implementation.
CREATE TABLE IF NOT EXISTS manual_upstream_suppliers (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,
    base_url VARCHAR(2048) NOT NULL,
    recharge_url VARCHAR(2048) NOT NULL DEFAULT '',
    balance NUMERIC(20,6),
    notes TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS accounts_manual_supplier_id_idx
    ON accounts ((extra->>'manual_supplier_id'))
    WHERE deleted_at IS NULL AND extra ? 'manual_supplier_id';
