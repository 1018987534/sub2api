-- Existing rows intentionally keep NULL; instance_id continues to identify the writer.
ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS ingress_node_id VARCHAR(64);
