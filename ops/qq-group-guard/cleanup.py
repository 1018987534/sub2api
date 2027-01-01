"""Durable, identity-checked cleanup after a confirmed moderation ban.

QQ history can omit messages and return overlapping/short cached pages. Merge
it with our metadata index; an exhausted scan is never proof of full history.
Only reads are retried. Uncertain delete writes retain the recalls dedup key.
"""
from core import PRIVILEGED


class Cleanup:
    def __init__(self, moderator, seed=True):
        self.moderator = moderator
        self.store, self.api = moderator.store, moderator.api
        self.group, self.self_id = moderator.group_id, moderator.self_id
        self.now = moderator.now
        self.db, self.lock = self.store.db, self.store.lock
        with self.lock, self.db:
            self.db.executescript("""
            CREATE TABLE IF NOT EXISTS cleanup_index(
              group_id INTEGER,message_id TEXT,user_id INTEGER,event_time INTEGER,
              attempts INTEGER DEFAULT 0,retry_at INTEGER DEFAULT 0,detail TEXT DEFAULT '',
              PRIMARY KEY(group_id,message_id));
            CREATE INDEX IF NOT EXISTS cleanup_index_member ON cleanup_index(group_id,user_id,event_time);
            CREATE TABLE IF NOT EXISTS cleanup_jobs(
              group_id INTEGER,user_id INTEGER,cutoff INTEGER,state TEXT,
              updated_at INTEGER,next_run INTEGER DEFAULT 0,detail TEXT DEFAULT '',
              PRIMARY KEY(group_id,user_id));
            CREATE TABLE IF NOT EXISTS cleanup_cursors(
              group_id INTEGER,user_id INTEGER,stream TEXT,cursor TEXT,reverse_order INTEGER,
              state TEXT DEFAULT 'pending',attempts INTEGER DEFAULT 0,
              retry_at INTEGER DEFAULT 0,detail TEXT DEFAULT '',
              PRIMARY KEY(group_id,user_id,stream));
            CREATE TABLE IF NOT EXISTS cleanup_seen(
              group_id INTEGER,user_id INTEGER,stream TEXT,message_id TEXT,
              PRIMARY KEY(group_id,user_id,stream,message_id));
            INSERT OR IGNORE INTO cleanup_index(group_id,message_id,user_id,event_time)
              SELECT group_id,message_id,user_id,event_time FROM inbox;
            """)
        if seed:
            # Repair a crash between ban confirmation and scheduling as well as
            # migrate successful old actions. This NEVER sends another ban.
            with self.lock:
                plans = [dict(r) for r in self.db.execute("""
                    SELECT a.*,MAX(a.created_at,COALESCE(s.last_at,a.created_at)) AS cutoff
                    FROM actions a LEFT JOIN strikes s USING(group_id,user_id)
                    WHERE a.group_id=? AND (a.state='applied'
                        OR (a.state='member_absent' AND s.permanent=1))""", (self.group,))]
            for plan in plans:
                self.schedule(plan, plan['cutoff'])

    def valid(self, event, allow_self=False):
        try:
            sender = event.get('sender') or {}
            return (int(event['group_id']) == self.group
                    and (allow_self or int(event['user_id']) != self.self_id)
                    and int(event['user_id']) > 0 and int(event['message_id']) != 0
                    and int(event['time']) > 0
                    and event.get('post_type', 'message') == 'message'
                    and event.get('message_type', 'group') == 'group'
                    and ('user_id' not in sender or int(sender['user_id']) == int(event['user_id'])))
        except (KeyError, TypeError, ValueError):
            return False

    def index(self, event):
        if not self.valid(event):
            return False
        with self.lock, self.db:
            added = self.db.execute("""INSERT OR IGNORE INTO cleanup_index
                (group_id,message_id,user_id,event_time) VALUES(?,?,?,?)""",
                (self.group, str(event['message_id']), int(event['user_id']), int(event['time']))).rowcount
            if added:
                self.db.execute("""UPDATE cleanup_jobs SET state='pending',next_run=0
                    WHERE group_id=? AND user_id=? AND cutoff>=? AND state NOT IN ('privileged','cancelled_false_positive')""",
                    (self.group, int(event['user_id']), int(event['time'])))
            return bool(added)

    def job(self, user):
        with self.lock:
            row = self.db.execute('SELECT * FROM cleanup_jobs WHERE group_id=? AND user_id=?',
                                  (self.group, user)).fetchone()
            return dict(row) if row else None

    def schedule(self, plan, cutoff):
        if plan['group_id'] != self.group or plan['user_id'] == self.self_id:
            return
        anchor, user = str(plan['message_id']), plan['user_id']
        with self.lock, self.db:
            added = 0
            for origin, cursor, reverse in [('latest', '0', 1), ('before', anchor, 1), ('after', anchor, 0)]:
                added += self.db.execute("""INSERT OR IGNORE INTO cleanup_cursors
                    (group_id,user_id,stream,cursor,reverse_order) VALUES(?,?,?,?,?)""",
                    (self.group, user, origin + ':' + anchor, cursor, reverse)).rowcount
            self.db.execute("""INSERT OR IGNORE INTO cleanup_jobs
                (group_id,user_id,cutoff,state,updated_at) VALUES(?,?,?,'pending',?)""",
                (self.group, user, cutoff, int(self.now())))
            if added:
                self.db.execute("""UPDATE cleanup_jobs SET cutoff=MAX(cutoff,?),state='pending',next_run=0
                    WHERE group_id=? AND user_id=?""", (cutoff, self.group, user))

    def for_event(self, event, member=None):
        """Bypass inference/staleness for this punished sender's queued messages.

        Historic cleanup is bounded by the confirmed ban time. After a human
        unmute, later ordinary speech is not swept under the old punishment.
        """
        if not self.valid(event):
            return None
        job = self.job(event['user_id'])
        if not job or job['state'] in ('privileged', 'cancelled_false_positive'):
            return None
        target = member if member is not None else self.moderator.roles(event['user_id'])
        if target['role'] in PRIVILEGED:
            return 'privileged'
        when = int(event['time'])
        if when > job['cutoff']:
            state = self.store.member(self.group, event['user_id'])
            if not state or not state['permanent'] or int(target.get('shut_up_timestamp', 0)) <= int(self.now()):
                return None
            with self.lock, self.db:
                self.db.execute("""UPDATE cleanup_jobs SET cutoff=MAX(cutoff,?),state='pending',next_run=0
                    WHERE group_id=? AND user_id=?""", (when, self.group, event['user_id']))
                self.db.execute("""UPDATE cleanup_cursors SET state='pending'
                    WHERE group_id=? AND user_id=? AND reverse_order=0 AND state='exhausted'""",
                    (self.group, event['user_id']))
        self.index(event)
        return 'member_cleanup_' + self.recall(event)

    def read_error(self, event, detail, terminal=False):
        with self.lock, self.db:
            self.db.execute("""UPDATE cleanup_index SET attempts=CASE WHEN ? THEN 3 ELSE attempts+1 END,
                retry_at=?,detail=? WHERE group_id=? AND message_id=?""",
                (terminal, int(self.now()) + 30, detail, self.group, str(event['message_id'])))

    def notice(self, event):
        if (event.get('post_type') != 'notice' or event.get('notice_type') != 'group_recall'
                or event.get('group_id') != self.group or not event.get('user_id')):
            return
        try:
            user, message = int(event['user_id']), int(event['message_id'])
            when = int(event.get('time', self.now()))
        except (KeyError, TypeError, ValueError):
            return
        if user <= 0 or user == self.self_id or message == 0 or when <= 0:
            return
        with self.lock, self.db:
            # Another administrator can recall the text before our decision.
            # Retain that receipt even without a local claim, so subsequent
            # punishment and picture cleanup never resend the same delete.
            # A recall alone does not confirm a violation or schedule a ban.
            self.db.execute("""INSERT OR IGNORE INTO recalls
                (group_id,message_id,user_id,state,created_at,detail)
                VALUES(?,?,?,'applied',?,'server_recall_notice')""",
                (self.group, str(message), user, when))
            # A matching server event can resolve an uncertain write without
            # resending it. An unrelated recall cannot change our audit row.
            self.db.execute("""UPDATE recalls SET state='applied',detail='server_recall_notice'
                WHERE group_id=? AND message_id=? AND user_id=?""",
                (self.group, str(message), user))

    def recall(self, event):
        if not self.valid(event):
            return 'out_of_scope'
        existing = self.store.recall_state(event)
        if existing:
            return existing
        if self.moderator.roles(event['user_id'])['role'] in PRIVILEGED:
            return 'privileged'
        try:
            actual = self.api('get_msg', {'message_id': int(event['message_id'])})
        except Exception as error:
            self.read_error(event, 'get_msg_' + type(error).__name__)
            return 'read_failed'
        if (not isinstance(actual, dict) or not self.valid(actual)
                or str(actual['message_id']) != str(event['message_id'])
                or int(actual['user_id']) != int(event['user_id'])):
            self.read_error(event, 'message_identity_mismatch', terminal=True)
            return 'identity_mismatch'
        # A promotion during the get_msg read must also stop the write.
        if self.moderator.roles(event['user_id'])['role'] in PRIVILEGED:
            return 'privileged'
        if not self.store.claim_recall(event, int(self.now())):
            return self.store.recall_state(event)
        try:
            self.api('delete_msg', {'message_id': int(event['message_id'])})
            self.store.finish_recall(event, 'applied')
        except RuntimeError as error:
            self.store.finish_recall(event, 'failed', type(error).__name__)
        except Exception as error:
            self.store.finish_recall(event, 'unknown', type(error).__name__)
        return self.store.recall_state(event)

    def page(self, job, cursor):
        key = (self.group, job['user_id'], cursor['stream'])
        try:
            result = self.api('get_group_msg_history', {'group_id': self.group,
                'message_id': int(cursor['cursor']), 'count': 100,
                'reverse_order': bool(cursor['reverse_order'])})
            raw = result['messages']
            if not isinstance(raw, list):
                raise ValueError('history_messages_not_list')
            # Other members may supply a page cursor, never a delete target.
            scoped = [e for e in raw if isinstance(e, dict) and self.valid(e, allow_self=True)]
            with self.lock:
                seen = {r[0] for r in self.db.execute('SELECT message_id FROM cleanup_seen WHERE group_id=? AND user_id=? AND stream=?', key)}
            fresh = {str(e['message_id']): e for e in scoped
                     if str(e['message_id']) != cursor['cursor'] and str(e['message_id']) not in seen}
            for event in scoped:
                if int(event['user_id']) == job['user_id'] and int(event['time']) <= job['cutoff']:
                    self.index(event)
            with self.lock, self.db:
                self.db.executemany('INSERT OR IGNORE INTO cleanup_seen VALUES(?,?,?,?)',
                    [(*key, str(e['message_id'])) for e in scoped])
                if not fresh:
                    state = 'exhausted' if not raw else 'limited'
                    self.db.execute('UPDATE cleanup_cursors SET state=?,detail=? WHERE group_id=? AND user_id=? AND stream=?',
                        (state, '' if not raw else 'repeated_or_unusable_page', *key))
                else:
                    # Use an ACTUAL returned ID, never ID arithmetic or a short
                    # page as an end-of-history signal. Signed IDs are opaque.
                    ordered = sorted(fresh.values(), key=lambda e: (int(e['time']), int(e.get('message_seq') or 0)))
                    edge = ordered[0] if cursor['reverse_order'] else ordered[-1]
                    self.db.execute("""UPDATE cleanup_cursors SET cursor=?,attempts=0,retry_at=0,detail=''
                        WHERE group_id=? AND user_id=? AND stream=?""", (str(edge['message_id']), *key))
        except Exception as error:
            attempts = cursor['attempts'] + 1
            with self.lock, self.db:
                self.db.execute('UPDATE cleanup_cursors SET attempts=?,retry_at=?,state=?,detail=? WHERE group_id=? AND user_id=? AND stream=?',
                    (attempts, int(self.now()) + 30, 'limited' if attempts >= 3 else 'pending', type(error).__name__, *key))

    def tick(self, batch=20):
        now = int(self.now())
        with self.lock:
            job = self.db.execute("""SELECT * FROM cleanup_jobs WHERE group_id=?
                AND state IN ('pending','scanning','partial') AND next_run<=?
                ORDER BY updated_at,user_id LIMIT 1""", (self.group, now)).fetchone()
        if not job:
            return None
        job = dict(job)
        key = (self.group, job['user_id'])
        try:
            if self.moderator.roles(job['user_id'])['role'] in PRIVILEGED:
                with self.lock, self.db:
                    self.db.execute("UPDATE cleanup_jobs SET state='privileged',detail='target_privileged' WHERE group_id=? AND user_id=?", key)
                return 'privileged'
            with self.lock:
                candidates = [dict(r) for r in self.db.execute("""SELECT i.* FROM cleanup_index i
                    WHERE i.group_id=? AND i.user_id=? AND i.event_time<=? AND i.attempts<3 AND i.retry_at<=?
                    AND NOT EXISTS(SELECT 1 FROM recalls r WHERE r.group_id=i.group_id AND r.message_id=i.message_id)
                    ORDER BY i.event_time,i.message_id LIMIT ?""", (*key, job['cutoff'], now, batch))]
            for row in candidates:
                self.recall({**row, 'time': row['event_time']})
            with self.lock:
                cursor = self.db.execute("""SELECT * FROM cleanup_cursors WHERE group_id=? AND user_id=?
                    AND state='pending' AND retry_at<=? ORDER BY rowid LIMIT 1""", (*key, now)).fetchone()
            if cursor:
                self.page(job, dict(cursor))
            with self.lock, self.db:
                # The event worker may have extended the cutoff while this
                # sweep was reading QQ. Account for that newer durable state.
                job = self.job(job['user_id'])
                waiting = self.db.execute("""SELECT COUNT(*) FROM cleanup_index i
                    WHERE i.group_id=? AND i.user_id=? AND i.event_time<=? AND i.attempts<3
                    AND NOT EXISTS(SELECT 1 FROM recalls r WHERE r.group_id=i.group_id AND r.message_id=i.message_id)""", (*key, job['cutoff'])).fetchone()[0]
                blocked = self.db.execute("""SELECT COUNT(*) FROM cleanup_index i LEFT JOIN recalls r USING(group_id,message_id)
                    WHERE i.group_id=? AND i.user_id=? AND i.event_time<=? AND (i.attempts>=3 OR r.state!='applied')""", (*key, job['cutoff'])).fetchone()[0]
                cursors = [r[0] for r in self.db.execute('SELECT state FROM cleanup_cursors WHERE group_id=? AND user_id=?', key)]
                state = 'scanning' if waiting or 'pending' in cursors else ('partial' if blocked or 'limited' in cursors else 'scanned')
                self.db.execute('UPDATE cleanup_jobs SET state=?,updated_at=?,next_run=?,detail=? WHERE group_id=? AND user_id=?',
                    (state, now, now + (1 if state == 'scanning' else 3600), 'available_history_only', *key))
            return state
        except Exception:
            with self.lock, self.db:
                self.db.execute("UPDATE cleanup_jobs SET next_run=?,detail='role_or_cleanup_read_failed' WHERE group_id=? AND user_id=?", (now + 30, *key))
            raise

    def status(self):
        with self.lock:
            jobs = {r[0]: r[1] for r in self.db.execute('SELECT state,COUNT(*) FROM cleanup_jobs WHERE group_id=? GROUP BY state', (self.group,))}
            cursors = self.db.execute('SELECT COUNT(*) FROM cleanup_cursors WHERE group_id=?', (self.group,)).fetchone()[0]
            unreadable = self.db.execute('SELECT COUNT(*) FROM cleanup_index WHERE group_id=? AND attempts>=3', (self.group,)).fetchone()[0]
        return {'cleanup_jobs': jobs, 'cleanup_streams': cursors,
                'cleanup_unreadable': unreadable, 'cleanup_coverage': 'available_history_only'}
