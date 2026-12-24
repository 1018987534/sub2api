-- Admin evidence survives pruning of the seven-day histories. Use the original
-- check ID as the stable cursor, including during passive candidate reads.
CREATE TABLE IF NOT EXISTS intelligence_degraded_events (
 run_id BIGINT PRIMARY KEY,
 account_id BIGINT NOT NULL,
 account_name TEXT NOT NULL,
 group_id BIGINT NOT NULL,
 group_name TEXT NOT NULL,
 checked_at TIMESTAMPTZ NOT NULL,
 entered_at TIMESTAMPTZ NOT NULL DEFAULT statement_timestamp(),
 backfilled BOOLEAN NOT NULL DEFAULT FALSE,
 generation TEXT NOT NULL,
 recovered_at TIMESTAMPTZ,
 duration_ms BIGINT NOT NULL,
 answer TEXT NOT NULL,
 error TEXT NOT NULL,
 config_snapshot JSONB NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_intelligence_degraded_events_open_account
 ON intelligence_degraded_events(account_id,generation) WHERE recovered_at IS NULL;

-- Both writers are serialized by the existing account-protection lock. A
-- repeated pause preserves the generation, even for a different model. After
-- a manual reset the new marker is already set when the check is inserted.
CREATE OR REPLACE FUNCTION capture_intelligence_degraded_transition() RETURNS TRIGGER AS $$
DECLARE
 current_generation TEXT;
 needs_recovery BOOLEAN;
 saved_name TEXT;
BEGIN
 SELECT name,COALESCE(extra->>'intelligence_pause_until',CASE WHEN extra->>'intelligence_recovery_required'='true' THEN 'legacy-active' END),extra->>'intelligence_recovery_required'='true'
 INTO saved_name,current_generation,needs_recovery FROM accounts WHERE id=NEW.account_id;
 IF NEW.status='normal' THEN
  IF needs_recovery IS NOT TRUE THEN
   UPDATE intelligence_degraded_events SET recovered_at=statement_timestamp()
   WHERE account_id=NEW.account_id AND recovered_at IS NULL AND checked_at<=NEW.checked_at;
  END IF;
  RETURN NEW;
 END IF;
 UPDATE intelligence_degraded_events SET recovered_at=statement_timestamp()
 WHERE account_id=NEW.account_id AND recovered_at IS NULL AND current_generation IS NOT NULL
   AND generation IS DISTINCT FROM current_generation;
 INSERT INTO intelligence_degraded_events(run_id,account_id,account_name,group_id,group_name,
   checked_at,generation,duration_ms,answer,error,config_snapshot)
 VALUES (NEW.id,NEW.account_id,COALESCE(saved_name,''),NEW.group_id,
   COALESCE((SELECT name FROM groups WHERE id=NEW.group_id),''),NEW.checked_at,
   COALESCE(current_generation,NEW.checked_at::text),NEW.duration_ms,NEW.answer,NEW.error,NEW.config_snapshot)
 ON CONFLICT DO NOTHING;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS intelligence_degraded_transition_audit ON intelligence_check_runs;
CREATE TRIGGER intelligence_degraded_transition_audit AFTER INSERT ON intelligence_check_runs
 FOR EACH ROW WHEN (NEW.account_id IS NOT NULL AND ((NEW.paused AND NEW.status='degraded')
   OR (NEW.protection_eligible AND NEW.status='normal')))
 EXECUTE FUNCTION capture_intelligence_degraded_transition();

CREATE OR REPLACE FUNCTION close_intelligence_degraded_transition() RETURNS TRIGGER AS $$
BEGIN
 UPDATE intelligence_degraded_events SET recovered_at=NEW.finished_at
 WHERE account_id=NEW.account_id AND recovered_at IS NULL AND checked_at<=NEW.finished_at;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS intelligence_recovery_transition_audit ON intelligence_recovery_runs;
DROP TRIGGER IF EXISTS intelligence_recovery_transition_audit_insert ON intelligence_recovery_runs;
DROP TRIGGER IF EXISTS intelligence_recovery_transition_audit_update ON intelligence_recovery_runs;
CREATE TRIGGER intelligence_recovery_transition_audit_insert
 AFTER INSERT ON intelligence_recovery_runs
 FOR EACH ROW WHEN (NEW.outcome='recovered' AND NEW.finished_at IS NOT NULL)
 EXECUTE FUNCTION close_intelligence_degraded_transition();
CREATE TRIGGER intelligence_recovery_transition_audit_update
 AFTER UPDATE OF outcome,finished_at ON intelligence_recovery_runs
 FOR EACH ROW WHEN (NEW.outcome='recovered' AND NEW.finished_at IS NOT NULL)
 EXECUTE FUNCTION close_intelligence_degraded_transition();

-- Install both triggers before the snapshot, in the migration transaction.
-- Group by the FIRST subsequent confirmed recovery, not the last one. Never
-- reconstruct a second copy from an incomplete window after source pruning.
WITH marked AS (
 SELECT r.id,r.account_id,(SELECT min(rr.finished_at) FROM intelligence_recovery_runs rr
  WHERE rr.account_id=r.account_id AND rr.outcome='recovered' AND rr.finished_at>=r.checked_at) AS recovery
 FROM intelligence_check_runs r
 WHERE r.account_id IS NOT NULL AND r.paused AND r.status='degraded'
), episodes AS (
 SELECT min(id) AS run_id,recovery FROM marked GROUP BY account_id,recovery
)
INSERT INTO intelligence_degraded_events(run_id,account_id,account_name,group_id,group_name,
 checked_at,entered_at,backfilled,generation,recovered_at,duration_ms,answer,error,config_snapshot)
SELECT r.id,r.account_id,COALESCE(a.name,''),r.group_id,COALESCE(g.name,''),r.checked_at,
 r.checked_at + r.duration_ms * INTERVAL '1 millisecond',TRUE,
 CASE WHEN e.recovery IS NOT NULL THEN 'closed:'||r.id::text
      WHEN a.extra->>'intelligence_recovery_required'='true' THEN COALESCE(a.extra->>'intelligence_pause_until','legacy-active')
      ELSE 'closed:'||r.id::text END,
 COALESCE(e.recovery,CASE WHEN a.extra->>'intelligence_recovery_required'='true' THEN NULL ELSE statement_timestamp() END),
 r.duration_ms,r.answer,r.error,r.config_snapshot
FROM episodes e JOIN intelligence_check_runs r ON r.id=e.run_id
LEFT JOIN accounts a ON a.id=r.account_id LEFT JOIN groups g ON g.id=r.group_id
WHERE NOT EXISTS (SELECT 1 FROM intelligence_degraded_events)
ON CONFLICT DO NOTHING;
