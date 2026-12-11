-- Live model directories are request-local; remove previously generated lists.
-- Explicit aliases/remappings, opt-out accounts and business settings survive.
WITH changed AS (
 UPDATE accounts a SET
  credentials=(COALESCE(a.credentials,'{}'::jsonb)-'model_mapping') ||
   COALESCE((SELECT jsonb_build_object('model_mapping',jsonb_object_agg(key,value))
    FROM jsonb_each(CASE WHEN jsonb_typeof(a.credentials->'model_mapping')='object'
     THEN a.credentials->'model_mapping' ELSE '{}'::jsonb END)
    WHERE jsonb_typeof(value)='string' AND key<>value#>>'{}'
    HAVING count(*)>0),'{}'::jsonb),
  extra=COALESCE(a.extra,'{}'::jsonb)-'upstream_model_sync'-'allowed_models',
  updated_at=NOW()
 WHERE deleted_at IS NULL AND type='apikey'
  AND platform IN ('openai','anthropic','gemini','grok','kimi','zhipu','deepseek','minimax')
  AND CASE WHEN extra ? 'upstream_model_sync_enabled'
   THEN extra->'upstream_model_sync_enabled'='true'::jsonb
   ELSE COALESCE(extra->>'manual_supplier_id','')<>'' END
  AND (extra ? 'upstream_model_sync' OR extra ? 'allowed_models'
   OR EXISTS (SELECT 1 FROM jsonb_each(CASE WHEN jsonb_typeof(credentials->'model_mapping')='object'
     THEN credentials->'model_mapping' ELSE '{}'::jsonb END)
     WHERE jsonb_typeof(value)<>'string' OR key=value#>>'{}')
   OR (credentials ? 'model_mapping' AND jsonb_typeof(credentials->'model_mapping')<>'object'))
 RETURNING id
) INSERT INTO scheduler_outbox(event_type,account_id)
 SELECT 'account_changed',id FROM changed;
