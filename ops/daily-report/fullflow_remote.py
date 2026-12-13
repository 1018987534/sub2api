"""Read-only, host-local evidence stage; invoked only by audit.py followthrough."""
import collections
from datetime import datetime
import gzip
import hashlib
import json
from pathlib import Path
import re
import subprocess
import time
from zoneinfo import ZoneInfo


def run(params):
    def command(args, data=None):
        p = subprocess.run(args, input=data, text=True, capture_output=True, timeout=60)
        if p.returncode:
            raise RuntimeError(json.dumps({'stage': args[0], 'exit_code': p.returncode,
                'stderr_bytes': len(p.stderr.encode()),
                'stderr_sha256': hashlib.sha256(p.stderr.encode()).hexdigest()}))
        return p.stdout

    def sql(q):
        return command(['docker', 'exec', '-i', '-e',
            'PGOPTIONS=-c default_transaction_read_only=on -c statement_timeout=30000',
            'sub2api-ovh-postgres', 'sh', '-ec',
            'exec psql -XqAt -v ON_ERROR_STOP=1 --no-password -U "$POSTGRES_USER" -d sub2api'], q)

    start, end = params['start'], params['end']
    datetime.fromisoformat(start); datetime.fromisoformat(end)
    # Values are validated timestamps/integers, never a supplied SQL expression.
    scope = ','.join(str(int(x)) for x in params['account_ids']) or '0'
    q = "SELECT json_build_object('account_id',id,'origin',coalesce(credentials->>'base_url',credentials->>'api_base'),'deleted_at',deleted_at,'request_id_header',extra->>'upstream_request_id_header','key_sha256',CASE WHEN nullif(credentials->>'api_key','') IS NOT NULL THEN encode(sha256(convert_to(credentials->>'api_key','UTF8')),'hex') END) FROM accounts WHERE id IN (" + scope + ') ORDER BY id;'
    accounts = [json.loads(x) for x in sql(q).splitlines() if x.strip()]
    columns = [json.loads(x) for x in sql("SELECT json_build_object('table',table_name,'column',column_name) FROM information_schema.columns WHERE table_schema='public' AND table_name IN ('usage_logs','ops_error_logs') AND (column_name LIKE '%request%' OR column_name LIKE '%response%' OR column_name LIKE '%header%' OR column_name='instance_id');").splitlines()]
    escaped_start, escaped_end = start.replace("'", "''"), end.replace("'", "''")
    summary = sql("SELECT json_build_object('usage_rows',count(*),'upstream_request_ids',count(upstream_request_id),'instances',json_agg(DISTINCT instance_id)) FROM usage_logs WHERE created_at>='" + escaped_start + "' AND created_at<'" + escaped_end + "' AND account_id IN (" + scope + ');').strip()
    if params.get('include_traces') is False:
        return {'status':'collected','accounts':accounts,'schema':columns,'database':json.loads(summary),'traces':[],'log_coverage':{}}
    aliases = set(params.get('request_ids', []))
    def alias(x):
        return re.sub(r'^(?:client:|local:)', '', str(x or ''))
    safe_id = re.compile(r'^(?:client:|local:)?(?:[a-fA-F0-9-]{16,128}|req_[A-Za-z0-9_-]{1,120})$')
    def rid(x):
        return str(x) if x and safe_id.fullmatch(str(x)) else None
    low, high = datetime.fromisoformat(start), datetime.fromisoformat(end)
    files, traces, field_counts = [], [], collections.Counter()
    indexed_rows = 0;trace_truncated=False;indexed_log_error=None;log_input_truncated=False
    scan_started=time.monotonic();scan_bytes=0
    exists = sql("SELECT to_regclass('public.ops_system_logs') IS NOT NULL;").strip() == 't'
    if exists:
        q = "SELECT json_build_object('request_id',request_id,'client_request_id',client_request_id,'upstream_request_id',extra->>'upstream_request_id','account_id',account_id,'at',created_at,'event','indexed_system_log') FROM ops_system_logs WHERE created_at>='"+escaped_start+"' AND created_at<'"+escaped_end+"' AND (account_id IN ("+scope+") OR extra ? 'upstream_request_id') ORDER BY id LIMIT 200001;"
        try:indexed = [json.loads(x) for x in sql(q).splitlines() if x.strip()]
        except RuntimeError as error:
            indexed=[]
            try:indexed_log_error=json.loads(str(error))
            except ValueError:indexed_log_error={'status':'failed','stage':'indexed_system_logs'}
        if len(indexed)>200000:trace_truncated=True;indexed=indexed[:200000]
        indexed_rows=len(indexed)
        for e in indexed:
            ids={k:rid(e.get(k)) for k in ('request_id','client_request_id','upstream_request_id')}
            if not any(alias(v) in aliases for v in ids.values() if v):continue
            traces.append({k:v for k,v in {**e,**ids}.items() if v is not None})
    rejected = lines_seen = outside = 0
    minimum = maximum = None
    # Previous release containers may retain the requested historical log window.
    roots=set();containers=[];docker_log_paths=[]
    for name in command(['docker','ps','-a','--format','{{.Names}}']).splitlines():
        if not re.fullmatch(r'[A-Za-z0-9_.-]+',name):continue
        info=json.loads(command(['docker','inspect','--format','{{json .}}',name]))
        # Current releases need not be named sub2api. Bind by the actual application mount.
        if not any(m.get('Destination') in ('/app/sub2api','/app/data') for m in info.get('Mounts',[])):continue
        if 'sub2api' not in str(info.get('Config',{}).get('Image','')).lower() and not any(m.get('Destination')=='/app/sub2api' for m in info.get('Mounts',[])):continue
        for m in info.get('Mounts',[]):
            if m.get('Destination')=='/app/data':roots.add(str(Path(m['Source'])/'logs'))
        if info.get('LogPath'):docker_log_paths.append(info['LogPath'])
        containers.append({'name':name,'running':info['State']['Running']})
    available=[]
    # Docker JSON stdout is an independent preserved log source for immutable releases.
    for name in sorted(set(docker_log_paths)):
        path=Path(name)
        if not path.is_file():continue
        if path.stat().st_mtime<low.timestamp():continue
        if time.monotonic()-scan_started>55:log_input_truncated=True;break
        files.append({'name':'docker-json-stdout','bytes':path.stat().st_size})
        with path.open(encoding='utf-8',errors='replace') as f:
            if path.stat().st_size>32*1024*1024:
                f.seek(path.stat().st_size-32*1024*1024);f.readline();log_input_truncated=True
            for line in f:
                scan_bytes+=len(line)
                if scan_bytes>128*1024*1024 or time.monotonic()-scan_started>55:log_input_truncated=True;break
                try:
                    wrapper=json.loads(line);at=datetime.fromisoformat(wrapper['time'].replace('Z','+00:00'))
                    if not low<=at<high:continue
                    lines_seen+=1;raw=wrapper.get('log','').strip()
                    if raw.startswith('{'):e=json.loads(raw)
                    else:e=json.loads(raw.split(chr(9))[-1])
                except (ValueError,TypeError,KeyError):rejected+=1;continue
                ids={k:rid(e.get(k)) for k in ('request_id','client_request_id','upstream_request_id')}
                if not any(alias(v) in aliases for v in ids.values() if v):continue
                row={'at':at.isoformat(),'event':'docker_stdout',**{k:v for k,v in ids.items() if v}}
                if isinstance(e.get('account_id'),int):row['account_id']=e['account_id']
                if len(traces)<200000:traces.append(row)
                else:trace_truncated=True
    for logroot in sorted(roots):
        for path in sorted(Path(logroot).glob('*')):
            available.append({'name':path.name,'bytes':path.stat().st_size if path.is_file() else None})
            if not path.is_file() or not re.fullmatch(r'sub2api(?:-.*)?\.log(?:\.gz)?', path.name):
                continue
            if time.monotonic()-scan_started>55:log_input_truncated=True;break
            if path.stat().st_mtime<low.timestamp():continue
            segment_day = re.search(r'(\d{4}-\d{2}-\d{2})', path.name)
            if segment_day and not low.date().isoformat() <= segment_day[1] <= high.date().isoformat():
                continue
            files.append({'name': path.name, 'bytes': path.stat().st_size})
            opener = gzip.open if path.suffix == '.gz' else open
            with opener(path, 'rt', encoding='utf-8', errors='replace') as f:
                if path.suffix!='.gz' and path.stat().st_size>32*1024*1024:
                    f.seek(path.stat().st_size-32*1024*1024);f.readline();log_input_truncated=True
                for line in f:
                    scan_bytes+=len(line)
                    if scan_bytes>128*1024*1024 or time.monotonic()-scan_started>55:log_input_truncated=True;break
                    lines_seen += 1
                    try:
                        if line.lstrip().startswith('{'):
                            e = json.loads(line)
                        else:
                            bits = line.rstrip().split(chr(9)); e = json.loads(bits[-1]); e.setdefault('ts', bits[0])
                        at = datetime.fromisoformat(str(e.get('ts') or e.get('time')).replace('Z', '+00:00'))
                        if at.tzinfo is None:
                            at = at.replace(tzinfo=ZoneInfo('Asia/Shanghai'))
                        minimum=at if minimum is None or at<minimum else minimum
                        maximum=at if maximum is None or at>maximum else maximum
                        if not low <= at < high:
                            outside += 1;continue
                    except (ValueError, TypeError, IndexError):
                        rejected += 1; continue
                    ids = {k: rid(e.get(k)) for k in ('request_id', 'client_request_id', 'upstream_request_id')}
                    for k, v in ids.items():
                        if v: field_counts[k] += 1
                    if not any(alias(v) in aliases for v in ids.values() if v):
                        continue
                    row = {'at': at.isoformat(), **{k: v for k, v in ids.items() if v}}
                    for k in ('account_id', 'status', 'status_code', 'upstream_status_code'):
                        if isinstance(e.get(k), int): row[k] = e[k]
                    # No provider error text, body, email, IP, URL query or arbitrary log message.
                    event = str(e.get('msg') or e.get('message') or '')
                    row['event'] = event if event in {'request completed','request.completed',
                        'http.request','http.request_completed','request_completed',
                        'upstream.service_tier_observed','billing.service_tier_resolution'} else 'other'
                    if len(traces)<200000:traces.append(row)
                    else:trace_truncated=True
    return {'status': 'collected', 'accounts': accounts, 'schema': columns,
        'database': json.loads(summary), 'traces': traces,
        'log_coverage': {'instance': 'ovh-us-01', 'files': files, 'id_field_counts': dict(field_counts),
            'available_files':available,'application_containers':containers,'indexed_system_log_error':indexed_log_error,'indexed_system_log_rows':indexed_rows,'roots_checked':len(roots),'lines_seen':lines_seen,'outside_window_lines':outside,
            'first_log_time':minimum.isoformat() if minimum else None,'last_log_time':maximum.isoformat() if maximum else None,
            'rejected_lines': rejected, 'trace_truncated':trace_truncated,'log_input_truncated':log_input_truncated,
            'scan_bytes':scan_bytes,'exported_events': len(traces)}}
