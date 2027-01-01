"""Persistent, scoped moderation. A model cannot call the QQ API."""
import json
import hashlib
import sqlite3
import threading
import time
import unicodedata
from collections import defaultdict
from pathlib import Path
from datetime import datetime, timezone, timedelta
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing

PRIVILEGED = {"admin", "owner"}
LONG_BAN_SECONDS = 30 * 24 * 3600
REPEAT_SECONDS, REPEAT_COUNT, REPEAT_MIN_CHARS = 10, 3, 6


def repetition_digest(event):
    """Compare complete plain text, never a truncated prefix or media URL."""
    segments = event.get('message')
    if not isinstance(segments, list) or not segments:
        return None
    texts = []
    for segment in segments:
        if not isinstance(segment, dict) or segment.get('type') != 'text':
            return None
        data = segment.get('data')
        if not isinstance(data, dict):
            return None
        text = data.get('text')
        if not isinstance(text, str):
            return None
        texts.append(text)
    text = ''.join(texts)
    if len(text) > 8000:
        return None
    normalized = ''.join(c for c in unicodedata.normalize('NFKC', text).casefold()
                         if not c.isspace() and unicodedata.category(c) != 'Cf')
    if len(normalized) < REPEAT_MIN_CHARS:
        return None
    return hashlib.sha256(normalized.encode()).hexdigest()


def requires_action(decision):
    return decision['verdict'] in ('ad', 'uncertain')


class Store:
    def __init__(self, path, activated_at=None):
        self.lock = threading.RLock()
        self.ready = threading.Condition(self.lock)
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.db.row_factory = sqlite3.Row
        self.db.executescript("""
        PRAGMA journal_mode=WAL;
        PRAGMA busy_timeout=5000;
        CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS inbox(
          group_id INTEGER,message_id TEXT,user_id INTEGER,event_time INTEGER,
          payload TEXT,state TEXT DEFAULT 'new',created_at INTEGER,received_at_ms INTEGER,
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
        CREATE TABLE IF NOT EXISTS ban_events(
          id INTEGER PRIMARY KEY AUTOINCREMENT,group_id INTEGER,user_id INTEGER,
          kind TEXT,at INTEGER,previous_until INTEGER,muted_until INTEGER,detail TEXT);
        CREATE INDEX IF NOT EXISTS ban_events_member ON ban_events(group_id,user_id,id);
        CREATE TABLE IF NOT EXISTS repetition_index(
          group_id INTEGER,message_id TEXT,user_id INTEGER,event_time INTEGER,digest TEXT,
          matches INTEGER DEFAULT 0,first_at INTEGER DEFAULT 0,last_at INTEGER DEFAULT 0,
          PRIMARY KEY(group_id,message_id));
        CREATE INDEX IF NOT EXISTS repetition_member ON repetition_index(group_id,user_id,digest,event_time);
        """)
        with self.db:
            if 'received_at_ms' not in {row[1] for row in self.db.execute('PRAGMA table_info(inbox)')}:
                self.db.execute('ALTER TABLE inbox ADD COLUMN received_at_ms INTEGER')
            self.db.execute("INSERT OR IGNORE INTO meta VALUES('activated_at',?)",
                            (str(int(activated_at if activated_at is not None else time.time())),))
            self.db.execute("UPDATE inbox SET state='new_fast' WHERE state='processing_fast'")
            self.db.execute("UPDATE inbox SET state='new' WHERE state IN ('processing','model_pending','model_processing')")
            self.db.execute("UPDATE recalls SET state='unknown' WHERE state='planned'")
        self.activated_at = int(self.db.execute("SELECT value FROM meta WHERE key='activated_at'").fetchone()[0])

    def put(self, event, allowed_group, self_id, fast=False, repetition_since=0):
        if (event.get('post_type') != 'message' or event.get('message_type') != 'group'
                or event.get('group_id') != allowed_group or event.get('user_id') == self_id
                or not event.get('message_id') or not event.get('user_id')
                or int(event.get('time', 0)) < self.activated_at):
            return False
        with self.lock, self.db:
            received = time.time_ns() // 1_000_000
            cursor = self.db.execute("INSERT OR IGNORE INTO inbox(group_id,message_id,user_id,event_time,payload,state,created_at,received_at_ms) VALUES(?,?,?,?,?,?,?,?)",
                (allowed_group, str(event['message_id']), event['user_id'], int(event['time']),
                 json.dumps(event, ensure_ascii=False), 'new_fast' if fast else 'new', received // 1000, received))
            if cursor.rowcount == 1:
                now, when = received // 1000, int(event['time'])
                # Retain queued decisions across a restart; completed fingerprints
                # only need the same freshness horizon as moderation. No raw copy.
                self.db.execute("""DELETE FROM repetition_index WHERE event_time<? AND NOT EXISTS(
                    SELECT 1 FROM inbox i WHERE i.group_id=repetition_index.group_id
                    AND i.message_id=repetition_index.message_id
                    AND i.state IN ('new','new_fast','processing','processing_fast',
                                    'model_pending','model_processing'))""", (now - 600,))
                digest = repetition_digest(event) if when >= repetition_since and -5 <= now - when <= 600 else None
                if digest:
                    key = (allowed_group, event['user_id'], digest)
                    self.db.execute('INSERT INTO repetition_index(group_id,message_id,user_id,event_time,digest) VALUES(?,?,?,?,?)',
                                    (allowed_group, str(event['message_id']), event['user_id'], when, digest))
                    latest = self.db.execute('SELECT MAX(event_time) FROM repetition_index WHERE group_id=? AND user_id=? AND digest=?', key).fetchone()[0]
                    count, first = self.db.execute('SELECT COUNT(*),MIN(event_time) FROM repetition_index WHERE group_id=? AND user_id=? AND digest=? AND event_time BETWEEN ? AND ?',
                                                  (*key, latest - REPEAT_SECONDS, latest)).fetchone()
                    if when >= latest - REPEAT_SECONDS and count >= REPEAT_COUNT:
                        self.db.execute('UPDATE repetition_index SET matches=?,first_at=?,last_at=? WHERE group_id=? AND message_id=?',
                                        (count, first, latest, allowed_group, str(event['message_id'])))
                        self.db.execute("UPDATE inbox SET state='new_fast' WHERE group_id=? AND message_id=?",
                                        (allowed_group, str(event['message_id'])))
                self.ready.notify_all()
            return cursor.rowcount == 1

    def repetition_decision(self, event):
        with self.lock:
            row = self.db.execute('SELECT matches,first_at,last_at FROM repetition_index WHERE group_id=? AND message_id=? AND user_id=?',
                                  (event.get('group_id'), str(event.get('message_id')), event.get('user_id'))).fetchone()
            if row and row['matches'] >= REPEAT_COUNT:
                return {'verdict': 'ad', 'reason': 'repeated_message_burst', 'modality': 'behavior',
                        'repeat_count': row['matches'], 'first_at': row['first_at'], 'last_at': row['last_at'],
                        'window_seconds': REPEAT_SECONDS, 'model_duration_ms': 0}

    def next_event(self, fast=False, model=False):
        with self.lock, self.db:
            row = self.db.execute("SELECT * FROM inbox WHERE state=? ORDER BY created_at,rowid LIMIT 1",
                                  ('model_pending' if model else 'new_fast' if fast else 'new',)).fetchone()
            if not row:
                return None
            self.db.execute("UPDATE inbox SET state=? WHERE group_id=? AND message_id=?",
                            ('model_processing' if model else 'processing_fast' if fast else 'processing', row['group_id'], row['message_id']))
            event = json.loads(row['payload'])
            event['_guard_received_ms'] = row['received_at_ms'] or row['created_at'] * 1000
            return event

    def wait_for_event(self, fast=False, timeout=1, model=False):
        state = 'model_pending' if model else 'new_fast' if fast else 'new'
        with self.ready:
            return self.ready.wait_for(lambda: self.db.execute(
                'SELECT 1 FROM inbox WHERE state=? LIMIT 1', (state,)).fetchone() is not None, timeout)

    def defer_model(self, event):
        with self.lock, self.db:
            self.db.execute("UPDATE inbox SET state='model_pending' WHERE group_id=? AND message_id=?",
                            (event['group_id'], str(event['message_id'])))
            self.ready.notify_all()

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

    def confirm(self, plan, event_time, actual_until, now, *, absent=False):
        # A departed sender is enrolled for re-entry, without a live QQ mute.
        if absent != (actual_until == 0):
            raise ValueError('inconsistent_mute_readback')
        state = 'member_absent' if absent else 'applied'
        kind = 'member_absent' if absent else 'ban_confirmed'
        with self.lock, self.db:
            # The worker and an explicit owner-requested repair can reconcile
            # the same plan through separate connections. Claim it atomically
            # in SQLite, not only with this Store instance's Python lock.
            claimed = self.db.execute("UPDATE actions SET state=? WHERE group_id=? AND message_id=? AND state='planned'",
                                      (state, plan['group_id'], plan['message_id']))
            if claimed.rowcount != 1:
                return False
            previous = self.member(plan['group_id'], plan['user_id'])
            self.db.execute("INSERT INTO strikes VALUES(?,?,?,?,?,?,?) ON CONFLICT(group_id,user_id) DO UPDATE SET count=excluded.count,last_at=excluded.last_at,last_event_time=excluded.last_event_time,muted_until=excluded.muted_until,permanent=excluded.permanent",
                (plan['group_id'], plan['user_id'], plan['strike'], now, event_time, actual_until,
                 int(plan['duration'] >= LONG_BAN_SECONDS)))
            self.db.execute('INSERT INTO ban_events(group_id,user_id,kind,at,previous_until,muted_until,detail) VALUES(?,?,?,?,?,?,?)',
                (plan['group_id'], plan['user_id'], kind, now, previous['muted_until'] if previous else 0,
                 actual_until, 'action:' + str(plan['message_id'])))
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
            self.db.execute("UPDATE actions SET state=? WHERE group_id=? AND message_id=? AND state='planned'",
                            (state, plan['group_id'], plan['message_id']))

    def pending(self):
        with self.lock:
            return [dict(r) for r in self.db.execute("SELECT a.*,i.event_time FROM actions a LEFT JOIN inbox i USING(group_id,message_id) WHERE a.state='planned'")]

    def permanent(self):
        with self.lock:
            return [dict(r) for r in self.db.execute("SELECT * FROM strikes WHERE permanent=1")]

    def suspend(self, group, user, reason='human_unmute', now=None):
        with self.lock, self.db:
            previous = self.member(group, user)
            self.db.execute('DELETE FROM repetition_index WHERE group_id=? AND user_id=?', (group, user))
            self.db.execute("UPDATE strikes SET permanent=0 WHERE group_id=? AND user_id=?", (group, user))
            if previous and previous['permanent']:
                self.ban_event(group, user, 'renewal_stopped', previous['muted_until'],
                               previous['muted_until'], reason, now)

    def await_rejoin(self, group, user, now=None):
        with self.lock, self.db:
            previous = self.member(group, user)
            if not previous or not previous['permanent'] or not previous['muted_until']:
                return
            if now and now < max(previous['last_at'], previous['muted_until'] - LONG_BAN_SECONDS):
                return
            self.db.execute('UPDATE strikes SET muted_until=0 WHERE group_id=? AND user_id=?', (group, user))
            self.ban_event(group, user, 'member_absent', previous['muted_until'], 0, now=now)

    def renewed(self, group, user, until, now=None):
        with self.lock, self.db:
            previous = self.member(group, user)
            self.db.execute("UPDATE strikes SET muted_until=? WHERE group_id=? AND user_id=?", (until, group, user))
            self.ban_event(group, user, 'renewal_confirmed', previous['muted_until'] if previous else 0, until, '', now)

    def ban_event(self, group, user, kind, previous_until, until, detail='', now=None):
        with self.lock, self.db:
            self.db.execute('INSERT INTO ban_events(group_id,user_id,kind,at,previous_until,muted_until,detail) VALUES(?,?,?,?,?,?,?)',
                (group, user, kind, int(time.time() if now is None else now), previous_until, until, detail))

    @staticmethod
    def ban_records(path, group, user=None):
        """Read-only admin view. Never initialize Store or reset live workers."""
        with closing(sqlite3.connect(Path(path).resolve().as_uri() + '?mode=ro', uri=True)) as db:
            db.row_factory = sqlite3.Row
            where, params = 'group_id=?', [group]
            if user is not None:
                where += ' AND user_id=?'
                params.append(user)
            def rows(table, order):
                return [dict(row) for row in db.execute('SELECT * FROM ' + table + ' WHERE ' + where + ' ORDER BY ' + order, params)]
            members = rows('strikes', 'last_at DESC')
            actions = rows('actions', 'created_at DESC')
            for action in actions:
                try:
                    detail = json.loads(action.pop('detail'))
                except (ValueError, TypeError):
                    detail = {}
                action['reason'] = detail.get('reason', '')
                action['source'] = detail.get('source', '')
            tables = {r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table'")}
            events = rows('ban_events', 'id DESC LIMIT 500') if 'ban_events' in tables else []
            bjt = timezone(timedelta(hours=8))
            for row in members + actions + events:
                for key in ('last_at', 'created_at', 'at', 'muted_until', 'previous_until', 'requested_until'):
                    if row.get(key):
                        row[key + '_bjt'] = datetime.fromtimestamp(row[key], bjt).isoformat()
            return {'group_id': group, 'source': 'persisted_records_not_live_qq_readback',
                    'renew_every_seconds': 3600, 'renew_when_remaining_seconds': 86400,
                    'duration_seconds': LONG_BAN_SECONDS, 'members': members,
                    'actions': actions, 'renewal_events': events, 'renewal_events_limit': 500,
                    'history_note': 'Older bans retain action records; renewal events are recorded from this release onward.'}

    def status(self):
        with self.lock:
            return {
                'activatedAt': self.activated_at,
                'queue': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state IN ('new','new_fast','processing','processing_fast','model_pending','model_processing')").fetchone()[0],
                'fast_queue': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state IN ('new_fast','processing_fast')").fetchone()[0],
                'model_queue': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state IN ('model_pending','model_processing')").fetchone()[0],
                'processed': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state NOT IN ('new','new_fast','processing','processing_fast','model_pending','model_processing')").fetchone()[0],
                'uncertain': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state='uncertain'").fetchone()[0],
                'review': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state='review'").fetchone()[0],
                'execution_failed': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state='execution_failed'").fetchone()[0],
                'execution_unconfirmed': self.db.execute("SELECT COUNT(*) FROM inbox WHERE state='execution_unconfirmed'").fetchone()[0],
                'applied': self.db.execute("SELECT COUNT(*) FROM actions WHERE state='applied'").fetchone()[0],
                'unconfirmed': self.db.execute("SELECT COUNT(*) FROM actions WHERE state='planned'").fetchone()[0],
                'permanent': self.db.execute("SELECT COUNT(*) FROM strikes WHERE permanent=1").fetchone()[0],
                'awaiting_rejoin': self.db.execute("SELECT COUNT(*) FROM strikes WHERE permanent=1 AND muted_until=0").fetchone()[0],
                'recalled': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state='applied'").fetchone()[0],
                'recall_failed': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state='failed'").fetchone()[0],
                'recall_unknown': self.db.execute("SELECT COUNT(*) FROM recalls WHERE state IN ('planned','unknown')").fetchone()[0],
            }


class Moderator:
    def __init__(self, store, api, group_id, self_id, now=time.time):
        self.store, self.api = store, api
        self.group_id, self.self_id, self.now = group_id, self_id, now
        self.cleanup = None
        self.member_locks = defaultdict(threading.RLock)
        self.member_locks_lock = threading.Lock()

    def member_lock(self, user):
        with self.member_locks_lock:
            return self.member_locks[user]

    def roles(self, user):
        # Both identities are read afresh, in parallel. Each uncached QQ read
        # can take hundreds of milliseconds; serial reads add no protection.
        with ThreadPoolExecutor(max_workers=2, thread_name_prefix='qq-role') as reads:
            own_read = reads.submit(self.api, 'get_group_member_info',
                {'group_id': self.group_id, 'user_id': self.self_id, 'no_cache': True})
            target_read = reads.submit(self.api, 'get_group_member_info',
                {'group_id': self.group_id, 'user_id': user, 'no_cache': True})
            own, target = own_read.result(), target_read.result()
        if own.get('role') not in PRIVILEGED:
            raise PermissionError('bot_not_group_admin')
        if int(target.get('user_id', user)) != user or int(target.get('group_id', self.group_id)) != self.group_id:
            raise PermissionError('target_identity_mismatch')
        if target.get('role') in PRIVILEGED:
            return target
        # OneBot also returns role=member and a zero timestamp for departed
        # users. Check the roster before interpreting a blank record as an unmute.
        if target.get('join_time') == 0 and not target.get('shut_up_timestamp'):
            roster = self.api('get_group_member_list', {'group_id': self.group_id, 'no_cache': True})
            members = {int(entry['user_id']): entry for entry in roster}
            if members.get(self.self_id, {}).get('role') not in PRIVILEGED:
                raise PermissionError('incomplete_group_roster')
            if user not in members:
                if target.get('role') != 'member':
                    raise PermissionError('target_role_unknown')
                return {**target, 'absent': True}
            target = members[user]
        if target.get('role') not in {'member', 'admin', 'owner'}:
            raise PermissionError('target_role_unknown')
        return target

    def apply(self, event, decision, metrics=None, allow_historical=False):
        if event.get('group_id') != self.group_id or event.get('user_id') == self.self_id:
            return 'out_of_scope'
        now = int(self.now())
        if not allow_historical and (int(event.get('time', 0)) < self.store.activated_at or now - int(event.get('time', 0)) > 600):
            return 'stale'
        # This second fresh lookup runs after OCR/inference, catching promotions.
        target = self.roles(event['user_id'])
        if target['role'] in PRIVILEGED:
            return 'privileged'
        if not requires_action(decision):
            return decision.get('verdict', 'execution_failed')
        # Recall each detected message, including a queued burst from a member
        # already muted. An uncertain recall is never blindly replayed.
        if self.store.claim_recall(event, now):
            try:
                if metrics is not None:
                    metrics['recall_requested_at_ms'] = time.time_ns() // 1_000_000
                self.api('delete_msg', {'message_id': event['message_id']})
                self.store.finish_recall(event, 'applied')
                if metrics is not None:
                    metrics['recall_confirmed_at_ms'] = time.time_ns() // 1_000_000
            except RuntimeError as error:
                self.store.finish_recall(event, 'failed', type(error).__name__)
            except Exception as error:
                self.store.finish_recall(event, 'unknown', type(error).__name__)
        state = self.store.member(self.group_id, event['user_id'])
        if state and state['permanent']:
            if target.get('absent'):
                self.store.await_rejoin(self.group_id, event['user_id'], now)
                return 'same_incident'
            if self.returned(state, target):
                self.renew_member(event['user_id'])
                return 'same_incident'
            if int(event['time']) <= state['last_at'] + 2 or int(target.get('shut_up_timestamp', 0)) > now:
                return 'same_incident'
        duration = LONG_BAN_SECONDS
        target = self.roles(event['user_id'])
        if target['role'] in PRIVILEGED:
            return 'privileged'
        plan, created = self.store.plan(event, duration, decision, now)
        if not created:
            return plan['state']
        # A parallel QQ administrator may already have applied a full mute.
        # Adopt only after another live read. Never send a ban to a non-member.
        if not target.get('absent') and int(target.get('shut_up_timestamp', 0)) < plan['requested_until'] - 120:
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
        absent = target.get('absent', False)
        if absent or until >= plan['requested_until'] - 120:
            self.store.confirm(plan, event_time, until, int(self.now()), absent=absent)
            if self.cleanup:
                self.cleanup.schedule(plan, int(self.now()))
            return 'member_absent' if absent else 'applied'
        if int(self.now()) - plan['created_at'] > 90:
            self.store.mark_action(plan, 'unconfirmed')
            return 'execution_unconfirmed'
        return 'unconfirmed'

    @staticmethod
    def returned(state, target):
        # Reconnect can miss both notices. A new membership after the last
        # confirmed mute also distinguishes a rejoin from an in-group unmute.
        if target.get('absent'):
            return False
        last_mute = max(state['last_at'], state['muted_until'] - LONG_BAN_SECONDS)
        return not state['muted_until'] or int(target.get('join_time', 0)) > last_mute

    def renew(self):
        for state in self.store.permanent():
            if state['group_id'] == self.group_id:
                self.renew_member(state['user_id'])

    def renew_member(self, user):
        if user == self.self_id:
            return
        with self.member_lock(user):
            state = self.store.member(self.group_id, user)
            if not state or not state['permanent']:
                return
            now = int(self.now())
            try:
                self._renew(state, now)
            except Exception as error:
                self.store.ban_event(self.group_id, user, 'renewal_failed',
                                     state['muted_until'], state['muted_until'], type(error).__name__, now)

    def _renew(self, state, now):
        user = state['user_id']
        target = self.roles(user)
        if target['role'] in PRIVILEGED:
            self.store.suspend(self.group_id, user, reason='promoted_to_admin', now=now)
            return
        if target.get('absent'):
            self.store.await_rejoin(self.group_id, user, now)
            return
        actual = int(target.get('shut_up_timestamp', 0))
        rejoined = self.returned(state, target)
        if actual == 0 and state['muted_until'] > now and not rejoined:
            self.store.suspend(self.group_id, user, now=now)
            return
        if actual - now > 86400 and not rejoined:
            return
        if actual >= now + LONG_BAN_SECONDS - 120:
            self.store.renewed(self.group_id, user, actual, now=now)
            return
        request_error = ''
        try:
            self.api('set_group_ban', {'group_id': self.group_id, 'user_id': user, 'duration': LONG_BAN_SECONDS})
        except Exception as error:
            request_error = type(error).__name__
        # A timeout can still mean success. Only an uncached read confirms it.
        checked = self.roles(user)
        if checked['role'] in PRIVILEGED:
            self.store.suspend(self.group_id, user, reason='promoted_to_admin', now=now)
            return
        if checked.get('absent'):
            self.store.await_rejoin(self.group_id, user, now)
            return
        until = int(checked.get('shut_up_timestamp', 0))
        if until >= now + LONG_BAN_SECONDS - 120:
            self.store.renewed(self.group_id, user, until, now=now)
        else:
            self.store.ban_event(self.group_id, user, 'renewal_unconfirmed',
                                 state['muted_until'], until, request_error, now)
