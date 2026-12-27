"""Persistent, scoped moderation. A model cannot call the QQ API."""
import json
import sqlite3
import threading
import time

PRIVILEGED = {"admin", "owner"}
LONG_BAN_SECONDS = 30 * 24 * 3600


class Store:
    def __init__(self, path, activated_at=None):
        self.lock = threading.RLock()
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.db.row_factory = sqlite3.Row
        self.db.executescript("""
        PRAGMA journal_mode=WAL;
        PRAGMA busy_timeout=5000;
        CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS inbox(
          group_id INTEGER,message_id TEXT,user_id INTEGER,event_time INTEGER,
          payload TEXT,state TEXT DEFAULT 'new',created_at INTEGER,
          PRIMARY KEY(group_id,message_id));
        CREATE TABLE IF NOT EXISTS strikes(
          group_id INTEGER,user_id INTEGER,count INTEGER,last_at INTEGER,
          last_event_time INTEGER,muted_until INTEGER,permanent INTEGER DEFAULT 0,
          PRIMARY KEY(group_id,user_id));
        CREATE TABLE IF NOT EXISTS actions(
          group_id INTEGER,message_id TEXT,user_id INTEGER,state TEXT,strike INTEGER,
          duration INTEGER,requested_until INTEGER,created_at INTEGER,detail TEXT,
          PRIMARY KEY(group_id,message_id));
        CREATE TABLE IF NOT EXISTS recalls(
          group_id INTEGER,message_id TEXT,user_id INTEGER,state TEXT,
          created_at INTEGER,detail TEXT,
          PRIMARY KEY(group_id,message_id));
        """)
        with self.db:
            self.db.execute("INSERT OR IGNORE INTO meta VALUES('activated_at',?)",
                            (str(int(activated_at if activated_at is not None else time.time())),))
            self.db.execute("UPDATE inbox SET state='new' WHERE state='processing'")
            self.db.execute("UPDATE recalls SET state='unknown' WHERE state='planned'")
        self.activated_at = int(self.db.execute("SELECT value FROM meta WHERE key='activated_at'").fetchone()[0])

    def put(self, event, allowed_group, self_id):
        if (event.get('post_type') != 'message' or event.get('message_type') != 'group'
                or event.get('group_id') != allowed_group or event.get('user_id') == self_id
                or not event.get('message_id') or not event.get('user_id')
                or int(event.get('time', 0)) < self.activated_at):
            return False
        with self.lock, self.db:
            cursor = self.db.execute("INSERT OR IGNORE INTO inbox(group_id,message_id,user_id,event_time,payload,created_at) VALUES(?,?,?,?,?,?)",
                (allowed_group, str(event['message_id']), event['user_id'], int(event['time']),
                 json.dumps(event, ensure_ascii=False), int(time.time())))
            return cursor.rowcount == 1

    def next_event(self):
        with self.lock, self.db:
            row = self.db.execute("SELECT * FROM inbox WHERE state='new' ORDER BY created_at,rowid LIMIT 1").fetchone()
            if not row:
                return None
            self.db.execute("UPDATE inbox SET state='processing' WHERE group_id=? AND message_id=?", (row['group_id'], row['message_id']))
            return json.loads(row['payload'])

    def finish(self, group, message, state='done'):
        with self.lock, self.db:
            self.db.execute("UPDATE inbox SET state=?,payload='{}' WHERE group_id=? AND message_id=?", (state, group, str(message)))

    def member(self, group, user):
        with self.lock:
            row = self.db.execute("SELECT * FROM strikes WHERE group_id=? AND user_id=?", (group, user)).fetchone()
            return dict(row) if row else None

    def plan(self, event, duration, detail, now):
        group, message, user = event['group_id'], str(event['message_id']), event['user_id']
        with self.lock, self.db:
            previous = self.db.execute("SELECT * FROM actions WHERE group_id=? AND message_id=?", (group, message)).fetchone()
            if previous:
                return dict(previous), False
            current = self.member(group, user)
            strike = (current['count'] if current else 0) + 1
            self.db.execute("INSERT INTO actions VALUES(?,?,?,?,?,?,?,?,?)", (group, message, user, 'planned', strike, duration, now + duration, now, json.dumps(detail, ensure_ascii=False)))
            return dict(self.db.execute("SELECT * FROM actions WHERE group_id=? AND message_id=?", (group, message)).fetchone()), True

    def confirm(self, plan, event_time, actual_until, now):
        with self.lock, self.db:
            row = self.db.execute("SELECT state FROM actions WHERE group_id=? AND message_id=?", (plan['group_id'], plan['message_id'])).fetchone()
            if not row or row['state'] != 'planned':
                return False
            self.db.execute("UPDATE actions SET state='applied' WHERE group_id=? AND message_id=?", (plan['group_id'], plan['message_id']))
            self.db.execute("INSERT INTO strikes VALUES(?,?,?,?,?,?,?) ON CONFLICT(group_id,user_id) DO UPDATE SET count=excluded.count,last_at=excluded.last_at,last_event_time=excluded.last_event_time,muted_until=excluded.muted_until,permanent=excluded.permanent",
                (plan['group_id'], plan['user_id'], plan['strike'], now, event_time, actual_until,
                 int(plan['duration'] >= LONG_BAN_SECONDS)))
            return True

    def claim_recall(self, event, now):
        with self.lock, self.db:
            inserted = self.db.execute("INSERT OR IGNORE INTO recalls VALUES(?,?,?,?,?,?)",
                (event['group_id'], str(event['message_id']), event['user_id'], 'planned', now, ''))
            return inserted.rowcount == 1

    def finish_recall(self, event, state, detail=''):
        with self.lock, self.db:
            self.db.execute("UPDATE recalls SET state=?,detail=? WHERE group_id=? AND message_id=? AND state!='applied'",
                (state, detail, event['group_id'], str(event['message_id'])))

    def recall_state(self, event):
        with self.lock:
            row = self.db.execute("SELECT state FROM recalls WHERE group_id=? AND message_id=?",
                (event['group_id'], str(event['message_id']))).fetchone()
            return row['state'] if row else None

    def mark_action(self, plan, state):
        with self.lock, self.db:
            self.db.execute("UPDATE actions SET state=? WHERE group_id=? AND message_id=?", (state, plan['group_id'], plan['message_id']))

    def pending(self):
        with self.lock:
            return [dict(r) for r in self.db.execute("SELECT a.*,i.event_time FROM actions a LEFT JOIN inbox i USING(group_id,message_id) WHERE a.state='planned'")]

    def permanent(self):
        with self.lock:
            return [dict(r) for r in self.db.execute("SELECT * FROM strikes WHERE permanent=1")]

    def suspend(self, group, user):
        with self.lock, self.db:
            self.db.execute("UPDATE strikes SET permanent=0 WHERE group_id=? AND user_id=?", (group, user))

    def renewed(self, group, user, until):
        with self.lock, self.db:
            self.db.execute("UPDATE strikes SET muted_until=? WHERE group_id=? AND user_id=?", (until, group, user))

    def status(self):
        with self.lock:
            return {
                'activatedAt': self.activated_at,
                'queue': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state IN ('new','processing')").fetchone()[0],
                'processed': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state NOT IN ('new','processing')").fetchone()[0],
                'review': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state='review'").fetchone()[0],
                'applied': self.db.execute("SELECT COUNT(*) FROM actions WHERE state='applied'").fetchone()[0],
                'unconfirmed': self.db.execute("SELECT COUNT(*) FROM actions WHERE state='planned'").fetchone()[0],
                'permanent': self.db.execute("SELECT COUNT(*) FROM strikes WHERE permanent=1").fetchone()[0],
                'recalled': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state='applied'").fetchone()[0],
                'recall_failed': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state='failed'").fetchone()[0],
                'recall_unknown': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state IN ('planned','unknown')").fetchone()[0],
            }


class Moderator:
    def __init__(self, store, api, group_id, self_id, now=time.time):
        self.store, self.api = store, api
        self.group_id, self.self_id, self.now = group_id, self_id, now
        self.cleanup = None

    def roles(self, user):
        own = self.api('get_group_member_info', {'group_id': self.group_id, 'user_id': self.self_id, 'no_cache': True})
        target = self.api('get_group_member_info', {'group_id': self.group_id, 'user_id': user, 'no_cache': True})
        if own.get('role') not in PRIVILEGED:
            raise PermissionError('bot_not_group_admin')
        if target.get('role') not in {'member', 'admin', 'owner'}:
            raise PermissionError('target_role_unknown')
        return target

    def apply(self, event, decision):
        if event.get('group_id') != self.group_id or event.get('user_id') == self.self_id:
            return 'out_of_scope'
        now = int(self.now())
        if int(event.get('time', 0)) < self.store.activated_at or now - int(event.get('time', 0)) > 600:
            return 'stale'
        # This second fresh lookup runs after OCR/inference, catching promotions.
        target = self.roles(event['user_id'])
        if target['role'] in PRIVILEGED:
            return 'privileged'
        if decision.get('verdict') != 'ad':
            return decision.get('verdict', 'review')
        # Recall each detected message, including a queued burst from a member
        # already muted. An uncertain recall is never blindly replayed.
        if self.store.claim_recall(event, now):
            try:
                self.api('delete_msg', {'message_id': event['message_id']})
                self.store.finish_recall(event, 'applied')
            except RuntimeError as error:
                self.store.finish_recall(event, 'failed', type(error).__name__)
            except Exception as error:
                self.store.finish_recall(event, 'unknown', type(error).__name__)
        state = self.store.member(self.group_id, event['user_id'])
        if state and state['permanent'] and (int(event['time']) <= state['last_at'] + 2 or int(target.get('shut_up_timestamp', 0)) > now):
            return 'same_incident'
        duration = LONG_BAN_SECONDS
        target = self.roles(event['user_id'])
        if target['role'] in PRIVILEGED:
            return 'privileged'
        plan, created = self.store.plan(event, duration, decision, now)
        if not created:
            return plan['state']
        # No retries of a mutation: uncertain writes are reconciled by readback.
        try:
            self.api('set_group_ban', {'group_id': self.group_id, 'user_id': event['user_id'], 'duration': duration})
        except Exception:
            pass
        outcome = self.reconcile(plan, int(event['time']))
        recalled = self.store.recall_state(event)
        return 'muted_recall_' + recalled if outcome == 'applied' and recalled != 'applied' else outcome

    def reconcile(self, plan, event_time):
        target = self.roles(plan['user_id'])
        if target['role'] in PRIVILEGED:
            self.store.mark_action(plan, 'privileged')
            return 'privileged'
        until = int(target.get('shut_up_timestamp', 0))
        if until >= plan['requested_until'] - 120:
            self.store.confirm(plan, event_time, until, int(self.now()))
            if self.cleanup:
                self.cleanup.schedule(plan, int(self.now()))
            return 'applied'
        if int(self.now()) - plan['created_at'] > 90:
            self.store.mark_action(plan, 'unconfirmed')
            return 'review'
        return 'unconfirmed'

    def renew(self):
        for state in self.store.permanent():
            if state['group_id'] != self.group_id:
                continue
            now = int(self.now())
            try:
                target = self.roles(state['user_id'])
                if target['role'] in PRIVILEGED:
                    self.store.suspend(self.group_id, state['user_id'])
                    continue
                actual = int(target.get('shut_up_timestamp', 0))
                if actual == 0 and state['muted_until'] > now:
                    # A human lifted the ban early: respect the override.
                    self.store.suspend(self.group_id, state['user_id'])
                    continue
                if actual - now > 86400:
                    continue
                self.api('set_group_ban', {'group_id': self.group_id, 'user_id': state['user_id'], 'duration': LONG_BAN_SECONDS})
                checked = self.roles(state['user_id'])
                until = int(checked.get('shut_up_timestamp', 0))
                if until >= now + LONG_BAN_SECONDS - 120:
                    self.store.renewed(self.group_id, state['user_id'], until)
            except Exception:
                continue
