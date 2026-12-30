SET LOCAL lock_timeout='5s';
-- Track per-message unread state so retention can subtract only deleted unread
-- messages, without guessing read watermarks or racing sends/reads.
ALTER TABLE support_messages ADD COLUMN IF NOT EXISTS unread_by_user BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE support_messages ADD COLUMN IF NOT EXISTS unread_by_admin BOOLEAN NOT NULL DEFAULT FALSE;
WITH ranked AS (
 SELECT m.id,m.sender_type,c.unread_by_user,c.unread_by_admin,
 ROW_NUMBER() OVER(PARTITION BY m.conversation_id,m.sender_type ORDER BY m.created_at DESC,m.id DESC) AS rn
 FROM support_messages m JOIN support_conversations c ON c.id=m.conversation_id
)
UPDATE support_messages m SET
 unread_by_user=(r.sender_type='admin' AND r.rn<=r.unread_by_user),
 unread_by_admin=(r.sender_type='user' AND r.rn<=r.unread_by_admin)
FROM ranked r WHERE r.id=m.id;
CREATE INDEX IF NOT EXISTS support_messages_retention_time ON support_messages(created_at,id);

-- All writers, reads and cleanup serialize on the same conversation row. A new
-- insert increments unread and metadata atomically with the message/attachment.
CREATE OR REPLACE FUNCTION support_message_state_before_insert() RETURNS TRIGGER AS $$
BEGIN
 PERFORM 1 FROM support_conversations WHERE id=NEW.conversation_id FOR UPDATE;
 NEW.unread_by_user := NEW.sender_type='admin';
 NEW.unread_by_admin := NEW.sender_type='user';
 RETURN NEW;
END;
$$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS support_message_state_before_insert ON support_messages;
CREATE TRIGGER support_message_state_before_insert BEFORE INSERT ON support_messages
 FOR EACH ROW EXECUTE FUNCTION support_message_state_before_insert();

CREATE OR REPLACE FUNCTION mark_support_conversation_read(cid BIGINT,for_admin BOOLEAN) RETURNS VOID AS $$
BEGIN
 PERFORM 1 FROM support_conversations WHERE id=cid FOR UPDATE;
 IF for_admin THEN
  UPDATE support_messages SET unread_by_admin=FALSE WHERE conversation_id=cid AND unread_by_admin;
  UPDATE support_conversations SET unread_by_admin=0,manually_unread_by_admin=FALSE,updated_at=NOW() WHERE id=cid;
 ELSE
  UPDATE support_messages SET unread_by_user=FALSE WHERE conversation_id=cid AND unread_by_user;
  UPDATE support_conversations SET unread_by_user=0,updated_at=NOW() WHERE id=cid;
 END IF;
END;
$$ LANGUAGE plpgsql;
