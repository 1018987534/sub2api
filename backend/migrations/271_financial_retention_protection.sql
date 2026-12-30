SET LOCAL lock_timeout='5s';
-- Financial evidence is independent of disposable operational logs. No FK in
-- these tables can cascade from users, API keys, accounts or usage_logs.
-- The normal migration transaction serializes trigger installation and baseline
-- capture against writes to users. Existing balances are never modified.
CREATE TABLE IF NOT EXISTS financial_balance_openings (
 user_id BIGINT PRIMARY KEY,
 balance NUMERIC(20,8) NOT NULL,
 frozen_balance NUMERIC(20,8) NOT NULL,
 captured_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE IF NOT EXISTS balance_transactions (
 id BIGSERIAL PRIMARY KEY,
 user_id BIGINT NOT NULL,
 transaction_id BIGINT NOT NULL,
 balance_before NUMERIC(20,8) NOT NULL,
 balance_after NUMERIC(20,8) NOT NULL,
 frozen_before NUMERIC(20,8) NOT NULL,
 frozen_after NUMERIC(20,8) NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS balance_transactions_user_time
 ON balance_transactions(user_id,created_at,id);

CREATE OR REPLACE FUNCTION preserve_balance_transaction() RETURNS TRIGGER AS $$
BEGIN
 IF TG_OP = 'INSERT' THEN
  INSERT INTO financial_balance_openings(user_id,balance,frozen_balance)
  VALUES(NEW.id,NEW.balance,COALESCE(NEW.frozen_balance,0)) ON CONFLICT DO NOTHING;
 ELSIF OLD.balance IS DISTINCT FROM NEW.balance OR OLD.frozen_balance IS DISTINCT FROM NEW.frozen_balance THEN
  INSERT INTO financial_balance_openings(user_id,balance,frozen_balance)
  VALUES(OLD.id,OLD.balance,COALESCE(OLD.frozen_balance,0)) ON CONFLICT DO NOTHING;
  INSERT INTO balance_transactions(user_id,transaction_id,balance_before,balance_after,frozen_before,frozen_after)
  VALUES(NEW.id,txid_current(),OLD.balance,NEW.balance,COALESCE(OLD.frozen_balance,0),COALESCE(NEW.frozen_balance,0));
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS preserve_balance_transaction ON users;
CREATE TRIGGER preserve_balance_transaction
 AFTER INSERT OR UPDATE OF balance,frozen_balance ON users
 FOR EACH ROW EXECUTE FUNCTION preserve_balance_transaction();
INSERT INTO financial_balance_openings(user_id,balance,frozen_balance)
 SELECT id,balance,COALESCE(frozen_balance,0) FROM users ON CONFLICT DO NOTHING;

-- Historical usage amounts are stored as recorded, not recalculated from prices.
-- No prompts, tokens, IP addresses, model names or routing data are archived.
CREATE TABLE IF NOT EXISTS financial_usage_entries (
 source_usage_id BIGINT NOT NULL,
 source_created_at TIMESTAMPTZ NOT NULL,
 user_id BIGINT NOT NULL,
 api_key_id BIGINT NOT NULL,
 account_id BIGINT NOT NULL,
 request_id TEXT,
 subscription_id BIGINT,
 billing_type SMALLINT NOT NULL,
 actual_cost NUMERIC(20,10) NOT NULL,
 total_cost NUMERIC(20,10) NOT NULL,
 account_stats_cost NUMERIC(20,10),
 account_rate_multiplier NUMERIC,
 archived_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY(source_usage_id,source_created_at)
);
CREATE INDEX IF NOT EXISTS financial_usage_entries_user_time
 ON financial_usage_entries(user_id,source_created_at);
CREATE OR REPLACE FUNCTION preserve_usage_financial_entry() RETURNS TRIGGER AS $$
BEGIN
 INSERT INTO financial_usage_entries(source_usage_id,source_created_at,user_id,api_key_id,account_id,
 request_id,subscription_id,billing_type,actual_cost,total_cost,account_stats_cost,account_rate_multiplier)
 VALUES(OLD.id,OLD.created_at,OLD.user_id,OLD.api_key_id,OLD.account_id,OLD.request_id,
 OLD.subscription_id,OLD.billing_type,OLD.actual_cost,OLD.total_cost,OLD.account_stats_cost,OLD.account_rate_multiplier)
 ON CONFLICT DO NOTHING;
 IF NOT EXISTS (
 SELECT 1 FROM financial_usage_entries f WHERE f.source_usage_id=OLD.id AND f.source_created_at=OLD.created_at
 AND (f.user_id,f.api_key_id,f.account_id,f.request_id,f.subscription_id,f.billing_type,
      f.actual_cost,f.total_cost,f.account_stats_cost,f.account_rate_multiplier)
 IS NOT DISTINCT FROM
     (OLD.user_id,OLD.api_key_id,OLD.account_id,OLD.request_id,OLD.subscription_id,OLD.billing_type,
      OLD.actual_cost,OLD.total_cost,OLD.account_stats_cost,OLD.account_rate_multiplier)
 ) THEN RAISE EXCEPTION 'financial usage snapshot conflict'; END IF;
 RETURN OLD;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS preserve_usage_financial_entry ON usage_logs;
CREATE TRIGGER preserve_usage_financial_entry BEFORE DELETE ON usage_logs
 FOR EACH ROW EXECUTE FUNCTION preserve_usage_financial_entry();

-- Legacy ledger rows also survive removal of their source row/owner.
DO $$ DECLARE c RECORD; BEGIN
 FOR c IN SELECT conname FROM pg_constraint
 WHERE conrelid='billing_usage_entries'::regclass AND contype='f'
 LOOP EXECUTE format('ALTER TABLE billing_usage_entries DROP CONSTRAINT %I',c.conname); END LOOP;
END $$;

-- Link small business-source facts to the same PostgreSQL transaction as the
-- balance change. Only explicitly named monetary/status keys are retained;
-- no credentials, payment URLs, source domains or free-form notes are copied.
CREATE TABLE IF NOT EXISTS financial_source_events (
 id BIGSERIAL PRIMARY KEY,
 source_type TEXT NOT NULL,
 source_id TEXT NOT NULL,
 user_id BIGINT,
 transaction_id BIGINT NOT NULL,
 operation TEXT NOT NULL,
 facts JSONB NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS financial_source_events_transaction ON financial_source_events(transaction_id,user_id);
CREATE INDEX IF NOT EXISTS financial_source_events_source ON financial_source_events(source_type,source_id,id);
CREATE OR REPLACE FUNCTION preserve_financial_source_event() RETURNS TRIGGER AS $$
DECLARE v JSONB; BEGIN
 v := to_jsonb(NEW);
 INSERT INTO financial_source_events(source_type,source_id,user_id,transaction_id,operation,facts)
 VALUES(TG_TABLE_NAME,COALESCE(v->>'id',v->>'request_id',''),
 COALESCE(NULLIF(v->>'user_id','')::BIGINT,NULLIF(v->>'used_by','')::BIGINT),txid_current(),TG_OP,
 jsonb_strip_nulls(jsonb_build_object(
 'order_id',v->'order_id','source_order_id',v->'source_order_id',
 'amount',v->'amount','pay_amount',v->'pay_amount','bonus_amount',v->'bonus_amount',
 'refund_amount',v->'refund_amount','value',v->'value','type',v->'type',
 'status',v->'status','action',v->'action','currency',v->'currency',
 'balance_before',v->'balance_before','balance_after',v->'balance_after',
 'used_at',v->'used_at','paid_at',v->'paid_at','refund_at',v->'refund_at')));
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DO $$ DECLARE t TEXT; BEGIN
 FOREACH t IN ARRAY ARRAY['payment_orders','payment_audit_logs','redeem_codes','user_affiliate_ledger','lottery_balance_ledger','qq_activity_rewards']
 LOOP
  IF to_regclass(t) IS NOT NULL THEN
   EXECUTE format('DROP TRIGGER IF EXISTS preserve_financial_source_event ON %I',t);
   EXECUTE format('CREATE TRIGGER preserve_financial_source_event AFTER INSERT OR UPDATE ON %I FOR EACH ROW EXECUTE FUNCTION preserve_financial_source_event()',t);
  END IF;
 END LOOP;
END $$;

-- A restored source row takes precedence over an overlapping archive snapshot.
CREATE INDEX IF NOT EXISTS financial_usage_entries_time ON financial_usage_entries(source_created_at);
CREATE INDEX IF NOT EXISTS financial_usage_entries_key_time ON financial_usage_entries(api_key_id,source_created_at);
CREATE VIEW financial_usage_totals AS
 SELECT id AS source_usage_id,created_at,user_id,api_key_id,account_id,
        actual_cost,total_cost,account_stats_cost,account_rate_multiplier
 FROM usage_logs
 UNION ALL
 SELECT f.source_usage_id,f.source_created_at,f.user_id,f.api_key_id,f.account_id,
        f.actual_cost,f.total_cost,f.account_stats_cost,f.account_rate_multiplier
 FROM financial_usage_entries f
 WHERE NOT EXISTS (SELECT 1 FROM usage_logs u WHERE u.id=f.source_usage_id AND u.created_at=f.source_created_at);
