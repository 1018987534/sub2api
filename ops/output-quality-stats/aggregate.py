#!/usr/bin/env python3
"""GPT-group output quality snapshots. Business data is strictly read-only.

The local state database is unrelated to billing and scheduling. No model or
account-management endpoint is called. Every external query is bounded.
"""
import argparse
from datetime import datetime, timedelta, timezone
import fcntl
import json
import os
from pathlib import Path
import sqlite3
import subprocess
import tempfile
from zoneinfo import ZoneInfo

MAX_LOG_BYTES = 8 * 1024 * 1024
MAX_LINE_BYTES = 16384
PAGE_SIZE = 2000
MAX_PAGES = 5


def instant(s):
    t = datetime.fromisoformat(s.replace('Z', '+00:00'))
    if t.tzinfo is None:
        raise ValueError('timezone required')
    return t


def iso(t):
    return t.astimezone(timezone.utc).isoformat()


def private_dir(path):
    path = Path(path).absolute()
    for p in (path, *path.parents):
        if p.is_symlink():
            raise ValueError('symlink directory rejected')
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    return path


def connect(path):
    if path.is_symlink():
        raise ValueError('symlink state rejected')
    db = sqlite3.connect(path)
    db.row_factory = sqlite3.Row
    db.executescript('''
        CREATE TABLE IF NOT EXISTS meta(k TEXT PRIMARY KEY,v TEXT NOT NULL);
        CREATE TABLE IF NOT EXISTS files(path TEXT PRIMARY KEY,dev INTEGER,ino INTEGER,offset INTEGER);
        CREATE TABLE IF NOT EXISTS usage(id INTEGER PRIMARY KEY,request_id TEXT,api_key_id INTEGER,
          account_id INTEGER,group_id INTEGER,model TEXT,created_at TEXT);
        CREATE INDEX IF NOT EXISTS usage_identity ON usage(request_id,api_key_id,account_id,group_id);
        CREATE TABLE IF NOT EXISTS observations(event_id TEXT PRIMARY KEY,request_id TEXT,api_key_id INTEGER,
          account_id INTEGER,group_id INTEGER,at TEXT,observed INTEGER,blank_messages INTEGER,blank_items TEXT);
        CREATE INDEX IF NOT EXISTS obs_identity ON observations(request_id,api_key_id,account_id,group_id);
        CREATE INDEX IF NOT EXISTS obs_at ON observations(at);
        CREATE TABLE IF NOT EXISTS observation_details(event_id TEXT PRIMARY KEY,
          non_text INTEGER NOT NULL,reason TEXT NOT NULL,protocol TEXT NOT NULL,detector_version INTEGER NOT NULL);
        CREATE INDEX IF NOT EXISTS details_version ON observation_details(detector_version);
    ''')
    os.chmod(path, 0o600)
    return db


def get_meta(db, key, default=None):
    row = db.execute('SELECT v FROM meta WHERE k=?', (key,)).fetchone()
    return row[0] if row else default


def set_meta(db, key, value):
    db.execute('INSERT INTO meta VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v', (key, str(value)))


def add_record(db, r, now):
    if r.get('version') != 1 or r.get('group_platform') != 'openai':
        return False
    strings = ('event_id', 'client_request_id', 'local_request_id', 'upstream_request_id')
    if any(not isinstance(r.get(k, ''), str) or len(r.get(k, '')) > 256 for k in strings):
        return False
    if not r.get('event_id') or any(type(r.get(k)) is not int or r[k] <= 0 for k in ('account_id', 'group_id', 'api_key_id')):
        return False
    if type(r.get('blank_messages')) is not int or not 0 <= r['blank_messages'] <= 64 or type(r.get('observed')) is not bool:
        return False
    items = r.get('blank_items', [])
    if not isinstance(items, list) or len(items) != r['blank_messages'] or any(not isinstance(k, str) or not k or len(k) > 192 for k in items) or len(set(items)) != len(items):
        return False
    reason = r.get('gap_reason', '')
    allowed_reasons = {'', 'observer_busy', 'unknown_item', 'incomplete_message', 'message_identity',
                       'unknown_content', 'empty_text', 'conflicting_message', 'item_limit',
                       'blank_item_limit', 'response_incomplete', 'stream_failed', 'invalid_json',
                       'choice_limit', 'unknown_role', 'missing_terminal', 'missing_text_terminal', 'no_output'}
    protocol = r.get('protocol', '')
    version = r.get('detector_version', 1)
    if reason not in allowed_reasons or protocol not in ('', 'responses', 'responses_json', 'responses_ws', 'chat'):
        return False
    if type(r.get('non_text', False)) is not bool or type(version) is not int or version not in (1, 2, 3):
        return False
    if r.get('non_text') and (not r['observed'] or r['blank_messages']):
        return False
    at = instant(r['at'])
    if at > now + timedelta(minutes=1) or at < now - timedelta(days=8):
        return False
    request_id = ('client:' + r['client_request_id']) if r.get('client_request_id') else (
        'local:' + r['local_request_id'] if r.get('local_request_id') else r.get('upstream_request_id'))
    if not request_id:
        return False
    db.execute('''INSERT INTO observations VALUES(?,?,?,?,?,?,?,?,?)
      ON CONFLICT(event_id) DO UPDATE SET observed=MAX(observed,excluded.observed),
      blank_messages=MAX(blank_messages,excluded.blank_messages),blank_items=excluded.blank_items''',
      (r['event_id'], request_id, r['api_key_id'], r['account_id'], r['group_id'], iso(at),
       int(r['observed'] or r['blank_messages'] > 0), r['blank_messages'], json.dumps(items)))
    db.execute('INSERT INTO observation_details VALUES(?,?,?,?,?) ON CONFLICT(event_id) DO UPDATE SET '
               'non_text=excluded.non_text,reason=excluded.reason,protocol=excluded.protocol,detector_version=excluded.detector_version',
               (r['event_id'], int(r.get('non_text', False)), reason, protocol, version))
    return True


def ingest(db, root, now, budget=MAX_LOG_BYTES):
    bad = 0
    backlog = False
    paths = sorted((root / 'instances').glob('*.jsonl*'))[:200]
    for path in paths:
        if path.is_symlink() or not path.is_file():
            bad += 1
            continue
        st = path.stat()
        old = db.execute('SELECT dev,ino,offset FROM files WHERE path=?', (str(path),)).fetchone()
        offset = old['offset'] if old and old['dev'] == st.st_dev and old['ino'] == st.st_ino and st.st_size >= old['offset'] else 0
        with os.fdopen(os.open(path, os.O_RDONLY | os.O_NOFOLLOW), 'rb') as f:
            f.seek(offset)
            while budget > 0:
                start = f.tell()
                line = f.readline(MAX_LINE_BYTES + 1)
                if not line:
                    break
                if not line.endswith(b'\n'):
                    # An append may not yet have completed. Oversize input is skipped
                    # in bounded chunks and reported, never parsed as a valid event.
                    if len(line) > MAX_LINE_BYTES:
                        bad += 1
                        while line and not line.endswith(b'\n') and budget > 0:
                            budget -= len(line)
                            line = f.readline(MAX_LINE_BYTES + 1)
                        offset = f.tell()
                        continue
                    f.seek(start)
                    break
                budget -= len(line)
                try:
                    if not add_record(db, json.loads(line), now):
                        bad += 1
                except (ValueError, TypeError, KeyError, UnicodeError):
                    bad += 1
                offset = f.tell()
            if f.tell() < st.st_size:
                backlog = True
        db.execute('INSERT INTO files VALUES(?,?,?,?) ON CONFLICT(path) DO UPDATE SET dev=excluded.dev,ino=excluded.ino,offset=excluded.offset',
                   (str(path), st.st_dev, st.st_ino, offset))
        if budget <= 0:
            backlog = True
            break
    return bad, backlog


class Postgres:
    def __init__(self, container, database):
        if not all(c.isalnum() or c in '_-' for c in container + database):
            raise ValueError('invalid database target')
        self.container, self.database = container, database

    def query(self, sql):
        command = ['docker', 'exec', '-i', '-u', 'postgres', '-e',
                   'PGOPTIONS=-c default_transaction_read_only=on -c statement_timeout=750 -c lock_timeout=100',
                   self.container, 'sh', '-c',
                   'exec psql -XqAt -v ON_ERROR_STOP=1 --no-password -U "$POSTGRES_USER" -d "$1"', 'quality', self.database]
        result = subprocess.run(command, input='SELECT row_to_json(q) FROM (' + sql + ') q;',
                                text=True, capture_output=True, timeout=4)
        if result.returncode:
            # SQL stderr can contain operational details; do not export it.
            raise RuntimeError('read-only query failed (exit %d)' % result.returncode)
        if len(result.stdout) > 4 * 1024 * 1024:
            raise RuntimeError('query result budget exceeded')
        return [json.loads(s) for s in result.stdout.splitlines() if s]


def usage_select(where):
    return '''SELECT ul.id,ul.request_id,ul.api_key_id,ul.account_id,ul.group_id,
      left(ul.model,160) AS model,ul.created_at,g.platform AS group_platform,a.name AS account
      FROM usage_logs ul LEFT JOIN groups g ON g.id=ul.group_id LEFT JOIN accounts a ON a.id=ul.account_id
      WHERE %s''' % where


def add_usage(db, rows):
    for row in rows:
        if row.get('group_platform') != 'openai':
            db.execute('DELETE FROM usage WHERE id=?', (row['id'],))
            continue
        db.execute('''INSERT INTO usage VALUES(?,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET
          request_id=excluded.request_id,api_key_id=excluded.api_key_id,account_id=excluded.account_id,
          group_id=excluded.group_id,model=excluded.model,created_at=excluded.created_at''',
          (row['id'], row['request_id'], row['api_key_id'], row['account_id'], row['group_id'], row['model'], iso(instant(row['created_at']))))
        set_meta(db, 'account:' + str(row['account_id']), row.get('account') or '#' + str(row['account_id']))


def collect_usage(db, pg, start, now):
    day = start.date().isoformat()
    lower = iso(start)
    if get_meta(db, 'day') != day:
        first = pg.query("SELECT id FROM usage_logs WHERE created_at>='%s'::timestamptz ORDER BY created_at,id LIMIT 1" % lower)
        set_meta(db, 'cursor', int(first[0]['id']) - 1 if first else 0)
        set_meta(db, 'day', day)
        db.execute('DELETE FROM usage')
    upper = int(pg.query('SELECT coalesce(max(id),0) AS id FROM usage_logs')[0]['id'])
    cursor = int(get_meta(db, 'cursor', '0'))
    for _ in range(MAX_PAGES):
        rows = pg.query(usage_select("ul.id>%d AND ul.id<=%d AND ul.created_at>='%s'::timestamptz" % (cursor, upper, lower)) + ' ORDER BY ul.id LIMIT %d' % PAGE_SIZE)
        add_usage(db, rows)
        if not rows:
            cursor = upper
            break
        cursor = int(rows[-1]['id'])
        if len(rows) < PAGE_SIZE:
            cursor = upper
            break
    # A bounded overlap catches asynchronous/out-of-order commits. Its saturation
    # remains a coverage gap; it is never labelled a fully current snapshot.
    overlap_start = iso(max(start, now - timedelta(minutes=10)))
    overlap = pg.query(usage_select("ul.created_at>='%s'::timestamptz AND ul.id<=%d" % (overlap_start, cursor)) + ' ORDER BY ul.id DESC LIMIT 5000')
    add_usage(db, overlap)
    set_meta(db, 'cursor', cursor)
    return cursor < upper or len(overlap) == 5000


def build_snapshot(db, now, tz, groups, enabled_since='', dropped=0, errors=0, active=0, backlog=False):
    start = now.astimezone(tz).replace(hour=0, minute=0, second=0, microsecond=0)
    lower, upper = iso(start), iso(now)
    # SQLite has its own private, small, indexed cache. No production query is
    # made by this aggregation or by the administrator page.
    db.execute('DROP TABLE IF EXISTS temp.allowed_groups')
    db.execute('CREATE TEMP TABLE allowed_groups(id INTEGER PRIMARY KEY)')
    db.executemany('INSERT OR IGNORE INTO allowed_groups VALUES(?)', ((int(g['id']),) for g in groups if g.get('platform', 'openai') == 'openai'))
    scope = "u.created_at>=? AND u.created_at<? AND u.group_id IN (SELECT id FROM allowed_groups)"
    # An aggregate CTE joined directly to every usage row can become a nested
    # scan in SQLite (60k usages x thousands of observations). Materialize its
    # small result with an explicit primary key, so the final join always uses
    # one indexed lookup per usage. This is only the private local cache.
    db.execute('DROP TABLE IF EXISTS temp.output_quality_scores')
    db.execute('''CREATE TEMP TABLE output_quality_scores(
      usage_id INTEGER PRIMARY KEY,observed INTEGER,blank INTEGER,messages INTEGER,last_blank TEXT,
      non_text INTEGER,text_gap INTEGER,reason TEXT,detector_version INTEGER)''')
    score_sql = '''WITH matches AS (
      SELECT o.event_id,min(u.id) AS usage_id FROM observations o JOIN usage u
       ON u.request_id=o.request_id AND u.api_key_id=o.api_key_id AND u.account_id=o.account_id AND u.group_id=o.group_id
       WHERE %s GROUP BY o.event_id HAVING count(u.id)=1
    ), messages AS (
      SELECT m.usage_id,count(DISTINCT j.value) AS messages FROM matches m
      JOIN observations o ON o.event_id=m.event_id JOIN json_each(o.blank_items) j GROUP BY m.usage_id
    ) SELECT m.usage_id,max(o.observed) AS observed,max(o.blank_messages>0) AS blank,
       coalesce(max(messages.messages),0) AS messages,max(CASE WHEN o.blank_messages>0 THEN o.at END) AS last_blank,
       max(coalesce(d.non_text,0)) AS non_text,
       max(CASE WHEN d.reason IN ('empty_text','incomplete_message','missing_text_terminal') THEN 1 ELSE 0 END) AS text_gap,
       max(CASE WHEN o.observed=0 THEN coalesce(nullif(d.reason,''),'legacy_partial') END) AS reason,
       max(coalesce(d.detector_version,1)) AS detector_version
       FROM matches m JOIN observations o ON o.event_id=m.event_id
       LEFT JOIN observation_details d ON d.event_id=o.event_id
       LEFT JOIN messages ON messages.usage_id=m.usage_id GROUP BY m.usage_id''' % scope
    db.execute('INSERT INTO output_quality_scores ' + score_sql, (lower, upper))
    sql = '''SELECT u.account_id,count(*) AS total_calls,coalesce(sum(s.observed),0) AS observed_calls,
      coalesce(sum(s.blank),0) AS blank_calls,coalesce(sum(s.messages),0) AS blank_messages,max(s.last_blank) AS last_blank_at,
      coalesce(sum(s.non_text),0) AS non_text_calls,
      coalesce(sum(s.text_gap),0) AS text_gap_calls,
      count(s.usage_id) AS telemetry_calls
      FROM usage u LEFT JOIN output_quality_scores s ON s.usage_id=u.id WHERE %s GROUP BY u.account_id''' % scope
    rows = [dict(r) for r in db.execute(sql, (lower, upper))]
    unmatched_sql = '''SELECT account_id,count(*) AS n FROM (
      SELECT o.account_id,o.api_key_id,o.group_id,o.request_id FROM observations o
      WHERE o.blank_messages>0 AND o.at>=? AND o.at<? AND o.group_id IN (SELECT id FROM allowed_groups)
       AND (SELECT count(*) FROM usage u WHERE u.request_id=o.request_id AND u.api_key_id=o.api_key_id
           AND u.account_id=o.account_id AND u.group_id=o.group_id AND u.created_at>=? AND u.created_at<?)!=1
      GROUP BY o.account_id,o.api_key_id,o.group_id,o.request_id) GROUP BY account_id'''
    unmatched = {r['account_id']: r['n'] for r in db.execute(unmatched_sql, (lower, upper, lower, upper))}
    found = {r['account_id']: r for r in rows}
    for account_id in unmatched:
        if account_id not in found:
            row = dict(account_id=account_id, total_calls=0, observed_calls=0, blank_calls=0, blank_messages=0, last_blank_at=None,
                       non_text_calls=0, text_gap_calls=0, telemetry_calls=0)
            rows.append(row)
    for row in rows:
        row['account'] = get_meta(db, 'account:' + str(row['account_id']), '#' + str(row['account_id']))
        row['unmatched_blank_calls'] = unmatched.get(row['account_id'], 0)
    rows.sort(key=lambda r: (-r['blank_calls'], -r['text_gap_calls'], -r['unmatched_blank_calls'], -r['total_calls'], r['account_id']))
    totals = {k: sum(r[k] for r in rows) for k in ('total_calls', 'observed_calls', 'blank_calls', 'blank_messages', 'non_text_calls', 'text_gap_calls', 'telemetry_calls')}
    gaps_sql = "SELECT CASE WHEN s.usage_id IS NULL THEN 'no_telemetry' ELSE coalesce(s.reason,'incomplete') END AS reason,count(*) AS n FROM usage u LEFT JOIN output_quality_scores s ON s.usage_id=u.id WHERE " + scope + " AND coalesce(s.observed,0)=0 GROUP BY 1"
    gaps = {r['reason']: r['n'] for r in db.execute(gaps_sql, (lower, upper))}
    since_row = db.execute('SELECT o.at FROM observations o INDEXED BY obs_at CROSS JOIN observation_details d ON o.event_id=d.event_id WHERE d.detector_version=3 AND o.at>=? AND o.at<? ORDER BY o.at LIMIT 1', (lower, upper)).fetchone()
    since = since_row[0] if since_row else None
    recent = None
    if since:
        recent_sql = 'SELECT count(*) AS total_calls,coalesce(sum(s.observed),0) AS observed_calls FROM usage u LEFT JOIN output_quality_scores s ON s.usage_id=u.id WHERE ' + scope
        recent = dict(db.execute(recent_sql, (since, upper)).fetchone())
        recent['since'] = since
    status = 'ready'
    if totals['observed_calls'] < totals['total_calls'] or totals['text_gap_calls'] or dropped or errors or unmatched:
        status = 'partial'
    if backlog:
        status = 'catching_up'
    if not active:
        status = 'partial' if totals['observed_calls'] else 'unavailable'
    return dict(version=1, totals_available=True, scope='gpt_groups', group_platform='openai', status=status,
                date=start.date().isoformat(), timezone=str(tz), updated_at=iso(now), window_start=iso(start),
                window_end=iso(now), enabled_since=enabled_since, **totals, unmatched_blank_calls=sum(unmatched.values()),
                telemetry_dropped=dropped, telemetry_write_errors=errors, accounts=rows, coverage_gaps=gaps, current_detector=recent)


def atomic_snapshot(root, data):
    st = root.stat()
    fd, name = tempfile.mkstemp(prefix='.snapshot-', dir=root)
    try:
        os.fchmod(fd, 0o600)
        if os.geteuid() == 0:
            os.fchown(fd, st.st_uid, st.st_gid)
        with os.fdopen(fd, 'w') as f:
            json.dump(data, f, ensure_ascii=False, separators=(',', ':'))
            f.write('\n')
        os.replace(name, root / 'snapshot.json')
    finally:
        if os.path.exists(name):
            os.unlink(name)


def prune_private_history(root, now):
    """Remove only this feature's inactive private telemetry history."""
    live = set()
    health_paths = sorted((root / 'health').glob('*.json'))
    for path in health_paths:
        if path.is_symlink() or path.stat().st_size > 4096:
            continue
        try:
            health = json.loads(path.read_text())
            if instant(health['at']) > now - timedelta(minutes=10):
                live.add(str(health.get('run_id', '')))
        except (ValueError, KeyError, TypeError):
            continue
    files = [p for p in (root / 'instances').glob('*.jsonl*') if not p.is_symlink() and p.is_file()]
    files.sort(key=lambda p: p.stat().st_mtime)
    total = sum(p.stat().st_size for p in files)
    for path in files:
        st = path.stat()
        run_id = path.name.split('.jsonl')[0].rsplit('-', 1)[-1]
        if len(run_id) != 24 or any(c not in '0123456789abcdef' for c in run_id) or run_id in live:
            continue
        age = now.timestamp() - st.st_mtime
        if age > 7 * 86400 or (total > 128 * 1024 * 1024 and age > 3600):
            path.unlink()
            total -= st.st_size
    for path in health_paths:
        if not path.is_symlink() and len(path.stem) == 24 and path.stem not in live and now.timestamp() - path.stat().st_mtime > 7 * 86400:
            path.unlink()


def run(args):
    root, state = private_dir(args.root), private_dir(args.state_dir)
    lock = (state / 'aggregate.lock').open('a')
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        return dict(status='already_running')
    now = datetime.now(timezone.utc)
    tz = ZoneInfo(args.timezone)
    start = now.astimezone(tz).replace(hour=0, minute=0, second=0, microsecond=0)
    db = connect(state / 'state.sqlite3')
    control = json.loads((root / 'control.json').read_text())
    if control.get('enabled') is not True:
        return dict(status='disabled')
    bad, backlog = ingest(db, root, now)
    pg = Postgres(args.db_container, args.database)
    backlog = collect_usage(db, pg, start, now) or backlog
    groups = pg.query("SELECT id,platform FROM groups WHERE platform='openai'")
    dropped = errors = active = 0
    for path in sorted((root / 'health').glob('*.json'))[:200]:
        if path.is_symlink() or path.stat().st_size > 4096:
            continue
        try:
            health = json.loads(path.read_text())
            if instant(health['at']) > now - timedelta(minutes=3) and health.get('enabled'):
                active += 1
            if instant(health['at']) >= start:
                dropped += max(0, int(health.get('dropped', 0)))
                errors += max(0, int(health.get('write_errors', 0)))
        except (ValueError, KeyError, TypeError):
            errors += 1
    snapshot = build_snapshot(db, now, tz, groups, control.get('enabled_since', ''), dropped, errors + bad, active, backlog)
    # Age-bounded local cache, never a mutation of production usage/account rows.
    db.execute('DELETE FROM observation_details WHERE event_id IN (SELECT event_id FROM observations WHERE at<?)', (iso(now - timedelta(days=8)),))
    db.execute('DELETE FROM observations WHERE at<?', (iso(now - timedelta(days=8)),))
    db.commit()
    atomic_snapshot(root, snapshot)
    prune_private_history(root, now)
    db.close()
    lock.close()
    return {k: snapshot[k] for k in ('status', 'total_calls', 'blank_calls', 'observed_calls')}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--root', type=Path, required=True)
    parser.add_argument('--state-dir', type=Path, default=Path('/var/lib/sub2api-output-quality-stats'))
    parser.add_argument('--db-container', default='sub2api-ovh-postgres')
    parser.add_argument('--database', default='sub2api')
    parser.add_argument('--timezone', default='Asia/Shanghai')
    args = parser.parse_args()
    try:
        print(json.dumps(run(args), ensure_ascii=False))
    except (OSError, ValueError, RuntimeError, sqlite3.Error, subprocess.SubprocessError) as exc:
        # Keep the previous snapshot on failure. The API marks it stale later.
        print(json.dumps(dict(status='failed', error_type=type(exc).__name__)))
        raise SystemExit(1)


if __name__ == '__main__':
    main()
