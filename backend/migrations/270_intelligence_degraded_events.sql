-- Permanent administrator audit of transitions into the intelligence standby state.
-- The regular probe history is retained for only seven days; this table keeps
-- the first triggering check of every account isolation episode.
CREATE TABLE IF NOT EXISTS intelligence_degraded_events (
 id BIGSERIAL PRIMARY KEY,
 run_id BIGINT,
 account_id BIGINT NOT NULL,
 account_name TEXT NOT NULL DEFAULT '',
 group_id BIGINT NOT NULL,
 group_name TEXT NOT NULL DEFAULT '',
 checked_at TIMESTAMPTZ NOT NULL,
 recovered_at TIMESTAMPTZ,
 duration_ms BIGINT NOT NULL,
 status TEXT NOT NULL DEFAULT 'degraded' CHECK (status='degraded'),
 answer TEXT NOT NULL DEFAULT '',
 error TEXT NOT NULL DEFAULT '',
 config_snapshot JSONB NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_intelligence_degraded_events_time
 ON intelligence_degraded_events(checked_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_intelligence_degraded_events_account
 ON intelligence_degraded_events(account_id, checked_at DESC, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_intelligence_degraded_events_run
 ON intelligence_degraded_events(run_id) WHERE run_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_intelligence_runs_paused_account
 ON intelligence_check_runs(account_id, id) WHERE paused AND status='degraded';

-- Database triggers also observe completions from the still-running old
-- application during a smooth handover. This prevents a transition or recovery
-- that races deployment from disappearing between two application versions.
CREATE OR REPLACE FUNCTION capture_intelligence_degraded_transition() RETURNS TRIGGER AS $$
BEGIN
 IF NEW.account_id IS NULL THEN
  RETURN NEW;
 END IF;
 IF NEW.paused AND NEW.status='degraded' THEN
  -- A manual reset may end an episode without a recovery-run row. Close it
  -- before capturing a later transition when the shared protection marker is gone.
  IF NOT EXISTS (SELECT 1 FROM accounts a WHERE a.id=NEW.account_id
   AND a.extra->'intelligence_recovery_required'='true'::jsonb) THEN
   UPDATE intelligence_degraded_events SET recovered_at=NEW.checked_at
   WHERE account_id=NEW.account_id AND recovered_at IS NULL AND checked_at<=NEW.checked_at;
  END IF;
  INSERT INTO intelligence_degraded_events(run_id,account_id,account_name,group_id,group_name,checked_at,duration_ms,status,answer,error,config_snapshot)
  SELECT NEW.id,NEW.account_id,COALESCE((SELECT a.name FROM accounts a WHERE a.id=NEW.account_id),''),
         NEW.group_id,COALESCE((SELECT g.name FROM groups g WHERE g.id=NEW.group_id),''),
         NEW.checked_at,NEW.duration_ms,NEW.status,NEW.answer,NEW.error,NEW.config_snapshot
  WHERE NOT EXISTS (
   SELECT 1 FROM intelligence_degraded_events e
   WHERE e.account_id=NEW.account_id AND e.recovered_at IS NULL
  );
 ELSIF NEW.status='normal' AND NOT EXISTS (
  SELECT 1 FROM accounts a WHERE a.id=NEW.account_id
   AND a.extra->'intelligence_recovery_required'='true'::jsonb
 ) THEN
  UPDATE intelligence_degraded_events SET recovered_at=NEW.checked_at
  WHERE account_id=NEW.account_id AND recovered_at IS NULL AND checked_at<=NEW.checked_at;
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS intelligence_degraded_transition_audit ON intelligence_check_runs;
CREATE TRIGGER intelligence_degraded_transition_audit
 AFTER INSERT ON intelligence_check_runs
 FOR EACH ROW EXECUTE FUNCTION capture_intelligence_degraded_transition();

CREATE OR REPLACE FUNCTION close_intelligence_degraded_transition() RETURNS TRIGGER AS $$
BEGIN
 IF NEW.outcome='recovered' AND NEW.finished_at IS NOT NULL THEN
  UPDATE intelligence_degraded_events SET recovered_at=NEW.finished_at
  WHERE account_id=NEW.account_id AND recovered_at IS NULL AND checked_at<=NEW.finished_at;
 END IF;
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS intelligence_recovery_transition_audit ON intelligence_recovery_runs;
CREATE TRIGGER intelligence_recovery_transition_audit
 AFTER UPDATE OF outcome ON intelligence_recovery_runs
 FOR EACH ROW EXECUTE FUNCTION close_intelligence_degraded_transition();

-- Install the check-run trigger before backfill. CREATE TRIGGER takes a table
-- lock held through this transaction: writers already in flight finish before
-- it is installed, then the backfill sees them; later writers wait and are
-- captured by the trigger after commit. This closes a handover gap between a
-- backfill snapshot and trigger installation.
-- Backfill retained probe rows once. The run_id guard makes this safe when a
-- migration is retried after the table has already been created.
INSERT INTO intelligence_degraded_events(run_id,account_id,account_name,group_id,group_name,checked_at,duration_ms,status,answer,error,config_snapshot)
SELECT r.id,r.account_id,COALESCE(a.name,''),r.group_id,COALESCE(g.name,''),r.checked_at,r.duration_ms,r.status,r.answer,r.error,r.config_snapshot
FROM intelligence_check_runs r
LEFT JOIN accounts a ON a.id=r.account_id
LEFT JOIN groups g ON g.id=r.group_id
WHERE r.account_id IS NOT NULL AND r.paused AND r.status='degraded'
  AND NOT EXISTS (SELECT 1 FROM intelligence_degraded_events e WHERE e.run_id=r.id)
  AND NOT EXISTS (
    SELECT 1 FROM intelligence_check_runs p
    WHERE p.account_id=r.account_id AND p.paused AND p.status='degraded' AND p.id<r.id
      AND p.checked_at > COALESCE((
        SELECT MAX(rr.finished_at) FROM intelligence_recovery_runs rr
        WHERE rr.account_id=r.account_id AND rr.outcome='recovered'
          AND rr.finished_at IS NOT NULL AND rr.finished_at<=r.checked_at
      ), 'epoch'::timestamptz)
  ) ORDER BY r.checked_at ASC,r.id ASC ON CONFLICT DO NOTHING;
UPDATE intelligence_degraded_events e
SET recovered_at=(SELECT MAX(rr.finished_at) FROM intelligence_recovery_runs rr
 WHERE rr.account_id=e.account_id AND rr.outcome='recovered'
   AND rr.finished_at IS NOT NULL AND rr.finished_at>=e.checked_at)
WHERE e.recovered_at IS NULL AND EXISTS (
 SELECT 1 FROM intelligence_recovery_runs rr
 WHERE rr.account_id=e.account_id AND rr.outcome='recovered'
   AND rr.finished_at IS NOT NULL AND rr.finished_at>=e.checked_at
);

-- At most one unresolved isolation episode per account. Build this only after
-- backfill has marked historically recovered episodes as closed.
CREATE UNIQUE INDEX IF NOT EXISTS idx_intelligence_degraded_events_open_account
 ON intelligence_degraded_events(account_id) WHERE recovered_at IS NULL;
