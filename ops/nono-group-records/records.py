"""Private single-group archive. No QQ write operations."""
from contextlib import closing
import hashlib
import json
import re
import sqlite3
import threading
import time
from datetime import datetime
from pathlib import Path
from zoneinfo import ZoneInfo


def number(value, default=0):
    try:
        return int(value)
    except (ValueError, TypeError, OverflowError):
        return default


def message_content(message):
    if isinstance(message, str):
        return message, 'text'
    parts, kinds = [], []
    for segment in message if isinstance(message, list) else []:
        if not isinstance(segment, dict):
            continue
        kind, data = segment.get('type', 'unknown'), segment.get('data', {})
        if not isinstance(data, dict):
            data = {}
        kinds.append(str(kind))
        if kind == 'text':
            parts.append(str(data.get('text', '')))
        elif kind in {'json', 'xml', 'markdown'}:
            parts.append('[卡片] ' + str(data.get('data', data.get('content', ''))))
        elif kind == 'at':
            parts.append('@' + str(data.get('qq', '未知')))
        else:
            label = {'image': '图片', 'video': '视频', 'record': '语音', 'file': '文件',
                     'reply': '回复', 'forward': '合并转发', 'json': '卡片', 'xml': '卡片'}.get(kind, str(kind))
            # Never fetch or render untrusted media/advertising links.
            parts.append('[' + label + ('：媒体原件未留存' if kind in {'image', 'video', 'record', 'file', 'forward'} else '') + ']')
    return ''.join(parts), ','.join(dict.fromkeys(kinds))


class Archive:
    def __init__(self, path, group):
        self.group, self.lock = int(group), threading.RLock()
        self.db = sqlite3.connect(path, check_same_thread=False)
        self.db.row_factory = sqlite3.Row
        self.db.executescript('''
          PRAGMA journal_mode=WAL;
          CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT);
          CREATE TABLE IF NOT EXISTS members(user_id INTEGER PRIMARY KEY,name TEXT,
            join_at INTEGER,present INTEGER,observed_at INTEGER);
          CREATE TABLE IF NOT EXISTS messages(message_id TEXT PRIMARY KEY,user_id INTEGER,
            name TEXT,sent_at INTEGER,content TEXT,segment_types TEXT,content_status TEXT,source TEXT);
          CREATE TABLE IF NOT EXISTS events(event_key TEXT PRIMARY KEY,kind TEXT,user_id INTEGER,
            name TEXT,at INTEGER,operator_id INTEGER,message_id TEXT,sub_type TEXT,source TEXT);
          CREATE TABLE IF NOT EXISTS identities(user_id INTEGER PRIMARY KEY,
            group_card TEXT DEFAULT '',nickname TEXT DEFAULT '',historical_name TEXT DEFAULT '',
            card_at INTEGER DEFAULT 0,nickname_at INTEGER DEFAULT 0,historical_at INTEGER DEFAULT 0);
          CREATE INDEX IF NOT EXISTS event_member_time ON events(user_id,at);
          CREATE INDEX IF NOT EXISTS event_kind_time ON events(kind,at);
        ''')
        prior = self.db.execute("SELECT value FROM meta WHERE key='group_id'").fetchone()
        if prior and number(prior[0]) != self.group:
            self.db.close()
            raise ValueError('archive_group_mismatch')
        with self.db:
            self.db.execute('INSERT OR IGNORE INTO meta VALUES(?,?)', ('group_id', str(self.group)))
            self.db.execute('INSERT OR IGNORE INTO meta VALUES(?,?)', ('started_at', str(int(time.time()))))

        # Existing names have mixed native sources; migrate as historical, not invented group cards.
        if not self.meta('identity_cache_v1'):
            with self.lock:
                rows = list(self.db.execute("SELECT user_id,name,observed_at FROM members UNION ALL SELECT user_id,name,sent_at FROM messages UNION ALL SELECT user_id,name,at FROM events"))
            for uid, name, at in rows:
                self.remember_name(uid, historical=name, at=at)
            with self.lock, self.db:
                self.db.execute("DELETE FROM meta WHERE key LIKE 'log:%'")
            self.meta('identity_cache_v1', 1)

    def remember_name(self, user, card='', nickname='', historical='', at=None, authoritative=False):
        user = number(user)
        if user <= 0:
            return
        card, nickname, historical = (str(value or '').strip()[:512] for value in (card, nickname, historical))
        at = number(at) or int(time.time())
        with self.lock, self.db:
            self.db.execute('INSERT OR IGNORE INTO identities(user_id) VALUES(?)', (user,))
            for column, clock, value, replace_empty in [('group_card','card_at',card,authoritative),
                    ('nickname','nickname_at',nickname,False), ('historical_name','historical_at',historical,False)]:
                if value or replace_empty:
                    self.db.execute(f'UPDATE identities SET {column}=?,{clock}=? WHERE user_id=? AND {clock}<=?',
                                    (value, at, user, at))

    def identity(self, user, fallback=''):
        with self.lock:
            row = self.db.execute('SELECT group_card,nickname,historical_name FROM identities WHERE user_id=?', (number(user),)).fetchone()
        if row:
            for value, kind in zip(row, ['group_card','qq_nickname','historical']):
                if value:
                    return {'name':value, 'name_type':kind}
        return {'name':fallback or '', 'name_type':'historical' if fallback else 'unknown'}

    def decorate_identity(self, row):
        row.update(self.identity(row['user_id'], row.get('name', '')))
        if row.get('operator_id'):
            operator = self.identity(row['operator_id'])
            row.update(operator_name=operator['name'], operator_name_type=operator['name_type'])
        return row

    def name_candidates(self, extra=()):
        with self.lock:
            users = {number(row[0]) for row in self.db.execute('SELECT user_id FROM events UNION SELECT operator_id FROM events UNION SELECT user_id FROM messages UNION SELECT user_id FROM members')}
            present = {row[0] for row in self.db.execute('SELECT user_id FROM members WHERE present=1')}
        users.update(number(uid) for uid in extra)
        return [uid for uid in sorted(users) if uid>0 and self.identity(uid)['name_type']!='group_card'
                and not (uid in present and self.identity(uid)['name_type']=='qq_nickname')]

    def close(self):
        with self.lock:
            self.db.close()

    def meta(self, key, value=None):
        with self.lock, self.db:
            if value is not None:
                self.db.execute('INSERT OR REPLACE INTO meta VALUES(?,?)', (key, str(value)))
            row = self.db.execute('SELECT value FROM meta WHERE key=?', (key,)).fetchone()
            return row[0] if row else None

    def add_event(self, kind, user, at, name='', operator=0, message_id=None, sub_type='', source='onebot', key=None):
        if not user or not at:
            return
        self.remember_name(user, historical=name, at=at)
        key = key or (f'{kind}:{message_id}' if message_id is not None else f'{kind}:{user}:{at}')
        with self.lock, self.db:
            self.db.execute('''INSERT INTO events VALUES(?,?,?,?,?,?,?,?,?)
              ON CONFLICT(event_key) DO UPDATE SET
              name=CASE WHEN excluded.name<>'' THEN excluded.name ELSE events.name END,
              operator_id=CASE WHEN excluded.operator_id>0 THEN excluded.operator_id ELSE events.operator_id END,
              sub_type=CASE WHEN excluded.sub_type<>'' THEN excluded.sub_type ELSE events.sub_type END''',
              (key, kind, user, name, at, operator, message_id, sub_type, source))

    def ingest(self, event, source='onebot'):
        if number(event.get('group_id')) != self.group:
            return False
        at, user = number(event.get('time')), number(event.get('user_id'))
        sender = event.get('sender') or {}
        name = str(sender.get('card') or sender.get('nickname') or '')
        if event.get('post_type') == 'message' and event.get('message_type') == 'group':
            mid = event.get('message_id')
            if mid is None or not user or not at:
                return False
            self.remember_name(user, sender.get('card'), sender.get('nickname'), at=at)
            content, kinds = message_content(event.get('message', event.get('raw_message', '')))
            status = 'truncated' if len(content) > 262144 else 'captured'
            with self.lock, self.db:
                self.db.execute('''INSERT INTO messages VALUES(?,?,?,?,?,?,?,?)
                  ON CONFLICT(message_id) DO UPDATE SET
                  name=CASE WHEN excluded.name<>'' THEN excluded.name ELSE messages.name END''',
                  (str(mid), user, name, at, content[:262144], kinds, status, source))
            return True
        notice = event.get('notice_type')
        if event.get('post_type') != 'notice' or notice not in {'group_increase', 'group_decrease', 'group_recall'}:
            return False
        kind = {'group_increase': 'join', 'group_decrease': 'leave', 'group_recall': 'recall'}[notice]
        mid = event.get('message_id') if kind == 'recall' else None
        if kind == 'recall' and mid is None:
            return False
        self.remember_name(user, sender.get('card'), sender.get('nickname'), at=at)
        self.add_event(kind, user, at, name, number(event.get('operator_id')),
                       str(mid) if mid is not None else None, str(event.get('sub_type', '')), source)
        if kind in {'join', 'leave'} and user and at:
            with self.lock, self.db:
                self.db.execute('''INSERT INTO members VALUES(?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET
                  name=CASE WHEN excluded.name<>'' THEN excluded.name ELSE members.name END,
                  join_at=CASE WHEN excluded.present=1 THEN excluded.join_at ELSE members.join_at END,
                  present=excluded.present,observed_at=excluded.observed_at
                  WHERE excluded.observed_at>=members.observed_at''',
                  (user, name, at if kind == 'join' else None, int(kind == 'join'), at))
        return True

    def roster(self, members, observed_at=None):
        observed_at = observed_at or int(time.time())
        with self.lock, self.db:
            # Only a completed fresh roster decides presence; never an empty member-info fallback.
            self.db.execute('UPDATE members SET present=0,observed_at=? WHERE observed_at<=?', (observed_at, observed_at))
            for member in members:
                uid, joined = number(member.get('user_id')), number(member.get('join_time'))
                if not uid:
                    continue
                self.remember_name(uid, member.get('card'), member.get('nickname'), at=observed_at, authoritative=True)
                name = str(member.get('card') or member.get('nickname') or '')
                self.db.execute('''INSERT INTO members VALUES(?,?,?,?,?) ON CONFLICT(user_id) DO UPDATE SET
                  name=excluded.name,join_at=excluded.join_at,present=1,observed_at=excluded.observed_at
                  WHERE excluded.observed_at>=members.observed_at''', (uid, name, joined or None, 1, observed_at))
                if joined and joined <= observed_at:
                    self.add_event('join', uid, joined, name=name, source='qq_join_time')
            self.meta('roster_at', observed_at)

    def import_logs(self, root):
        pattern = re.compile(r'^(\d\d:\d\d:\d\d)\s+\w+\s+\[\d+\]\s+\[Event\]\s+(入群|退群|群撤回)\s+(.+)$')
        entity = r'(?:\[([^\]]*)\((\d+)\)\]|(\d+))'
        target = r'(?:\[[^\]]*\(' + str(self.group) + r'\)\]|' + str(self.group) + r')'
        for path in sorted(p for p in Path(root).iterdir() if re.fullmatch(r'notrainmeow-\d{4}-\d{2}-\d{2}\.log', p.name)):
            try:
                date = path.name[12:22]
                datetime.strptime(date, '%Y-%m-%d')
                marker = f'log:{path.name}'
                prior = self.meta(marker)
                prior = json.loads(prior) if prior else {}
                stat = path.stat()
                offset = prior.get('offset', 0)
                if offset > stat.st_size or prior.get('inode') != stat.st_ino:
                    offset = 0
                with path.open('rb') as stream:
                    stream.seek(offset)
                    while True:
                        start = stream.tell()
                        line = stream.readline()
                        if not line:
                            break
                        if not line.endswith(b'\n'):
                            stream.seek(start)
                            break
                        match = pattern.match(line.decode('utf8', errors='replace').strip())
                        if not match:
                            continue
                        clock, label, text = match.groups()
                        at = int(datetime.fromisoformat(date + 'T' + clock).replace(tzinfo=ZoneInfo('Asia/Shanghai')).timestamp())
                        if label in {'入群', '退群'}:
                            who = re.fullmatch(entity + r'\s+(加入|退出|被踢出|随群解散)\s+' + target, text)
                            if not who:
                                continue
                            name, uid, raw, action = who.groups()
                            self.add_event('join' if label == '入群' else 'leave', number(uid or raw), at,
                                           name=name or '', sub_type=action, source='native_log')
                        else:
                            who = re.fullmatch(target + r'\s*\|\s*' + entity + r'\s+被\s+' + entity + r'\s+撤回', text)
                            if not who:
                                continue
                            name, uid, raw, operator_name, operator, op_raw = who.groups()
                            self.remember_name(number(operator or op_raw), historical=operator_name, at=at)
                            # No ID in native notices. Preserve separately; never guess original text.
                            key = 'log-recall:' + hashlib.sha256((path.name + ':' + str(start)).encode()).hexdigest()
                            self.add_event('recall_unlinked', number(uid or raw), at, name=name or '',
                                           operator=number(operator or op_raw), source='native_log_no_message_id', key=key)
                    offset = stream.tell()
                self.meta(marker, json.dumps({'offset': offset, 'inode': stat.st_ino}))
            except (OSError, ValueError, json.JSONDecodeError):
                self.meta('log_import_error', path.name)

    def import_guard(self, path):
        if not Path(path).exists():
            return []
        with closing(sqlite3.connect(Path(path).resolve().as_uri() + '?mode=ro', uri=True, timeout=3)) as db:
            rows = db.execute('SELECT message_id,user_id,created_at,state FROM recalls WHERE group_id=?', (self.group,)).fetchall()
        missing = []
        for mid, user, at, state in rows:
            if state != 'applied':
                continue
            self.add_event('recall', user, at, message_id=str(mid), sub_type='guard_confirmed', source='guard_receipt')
            with self.lock:
                if not self.db.execute('SELECT 1 FROM messages WHERE message_id=?', (str(mid),)).fetchone():
                    missing.append(str(mid))
        return missing

    def bans(self, path):
        if not Path(path).exists():
            return {'list': [], 'history': [], 'available': False}
        with closing(sqlite3.connect(Path(path).resolve().as_uri() + '?mode=ro', uri=True, timeout=3)) as db:
            db.row_factory = sqlite3.Row
            rows = [dict(row) for row in db.execute('SELECT user_id,count,muted_until,permanent,last_at FROM strikes WHERE group_id=? ORDER BY last_at DESC', (self.group,))]
            history = [dict(row) for row in db.execute('SELECT user_id,kind,at,previous_until,muted_until FROM ban_events WHERE group_id=? ORDER BY id DESC LIMIT 200', (self.group,))]
        for row in [*rows, *history]:
            self.decorate_identity(row)
        return {'list': rows, 'history': history, 'available': True}

    def events(self, kind='', user=0, limit=50, offset=0):
        if kind not in {'', 'join', 'leave', 'recall', 'recall_unlinked'}:
            raise ValueError('kind')
        where, args = [], []
        if kind:
            where.append('e.kind=?'); args.append(kind)
        if user:
            where.append('e.user_id=?'); args.append(user)
        clause = 'WHERE ' + ' AND '.join(where) if where else ''
        with self.lock:
            total = self.db.execute(f'SELECT count(*) FROM events e {clause}', args).fetchone()[0]
            rows = [dict(r) for r in self.db.execute(f'''SELECT e.*,m.sent_at,m.content,m.segment_types,m.content_status,
                m.name AS message_name,p.name AS member_name
                FROM events e LEFT JOIN messages m ON m.message_id=e.message_id
                LEFT JOIN members p ON p.user_id=e.user_id {clause}
                ORDER BY e.at DESC,e.event_key DESC LIMIT ? OFFSET ?''', [*args, limit, offset])]
            timelines = {}
            for row in rows:
                uid = row['user_id']
                if uid not in timelines:
                    joined, pairs = None, {}
                    for event in self.db.execute("SELECT event_key,kind,at FROM events WHERE user_id=? AND kind IN ('join','leave') ORDER BY at,CASE kind WHEN 'join' THEN 0 ELSE 1 END", (uid,)):
                        if event['kind'] == 'join':
                            joined = event['at']
                        else:
                            pairs[event['event_key']] = joined
                            joined = None
                    timelines[uid] = pairs
                joined = row['at'] if row['kind'] == 'join' else timelines[uid].get(row['event_key'])
                row['join_at'] = joined
                row['duration_seconds'] = row['at'] - joined if row['kind'] == 'leave' and joined is not None else None
                row['name'] = row['name'] or row.pop('message_name') or row.pop('member_name') or ''
                row.pop('message_name', None); row.pop('member_name', None)
                self.decorate_identity(row)
                if row['kind'].startswith('recall') and row['content_status'] is None:
                    row['content_status'] = 'no_message_id' if row['message_id'] is None else 'not_retained'
            return {'list': rows, 'total': total, 'limit': limit, 'offset': offset}

    def members(self, user=0, limit=50, offset=0):
        where = 'WHERE present=1' + (' AND user_id=?' if user else '')
        args = [user] if user else []
        with self.lock:
            total = self.db.execute(f'SELECT count(*) FROM members {where}', args).fetchone()[0]
            rows = [dict(r) for r in self.db.execute(f'SELECT * FROM members {where} ORDER BY join_at DESC,user_id LIMIT ? OFFSET ?', [*args, limit, offset])]
        for row in rows:
            self.decorate_identity(row)
        return {'list': rows, 'total': total, 'limit': limit, 'offset': offset}

    def summary(self):
        with self.lock:
            counts = {r[0]: r[1] for r in self.db.execute('SELECT kind,count(*) FROM events GROUP BY kind')}
            return {'group_id': self.group, 'started_at': number(self.meta('started_at')),
                    'roster_at': number(self.meta('roster_at')),
                    'members': self.db.execute('SELECT count(*) FROM members WHERE present=1').fetchone()[0],
                    'messages': self.db.execute('SELECT count(*) FROM messages').fetchone()[0],
                    'earliest_event_at': self.db.execute('SELECT min(at) FROM events').fetchone()[0], 'counts': counts}
