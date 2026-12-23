"""Read-only, host-local evidence stage; invoked only by audit.py followthrough."""
import collections
import base64
from datetime import datetime, timedelta
import gzip
import hashlib
import json
from pathlib import Path
import re
import subprocess
import sys
import time
from zoneinfo import ZoneInfo


CAUSE_PATTERNS = {
    'EOF': r'\beof\b',
    'CONNECTION_RESET': r'connection reset|broken pipe',
    'CONTEXT_CANCELLED': r'context cancel|context canceled',
    'SHUTDOWN': r'shut.?down|sigterm|drain',
    'TIMEOUT': r'timeout|timed out|deadline',
    'STREAM_AFTER_OUTPUT': r'stream_failed_after_output|after.output',
    'STREAM_INCOMPLETE': r'stream.{0,30}(incomplete|failed|closed)',
    'CLIENT_DISCONNECT': r'client.{0,20}(disconnect|cancel)',
    'NO_DONE': r'without.{0,20}(done|completed)|missing.{0,20}(done|completed)',
}


def causal_error_rows(sql, start, end, scope):
    # Provider text stays host-local. Emit only stable classes and a digest.
    query = "SELECT json_build_object('id',id,'account_id',account_id,'request_id',request_id,'client_request_id',client_request_id,'created_at',created_at,'model',model,'status_code',status_code,'upstream_status_code',upstream_status_code,'_body',concat_ws(' ',error_message,upstream_error_message,upstream_error_detail,error_body,upstream_errors::text)) FROM ops_error_logs WHERE created_at>='" + start + "' AND created_at<'" + end + "' AND account_id IN (" + scope + ");"
    out = []
    for line in sql(query).splitlines():
        if not line.strip(): continue
        row = json.loads(line); body = row.pop('_body', '')
        row['cause_tags'] = sorted(k for k, pattern in CAUSE_PATTERNS.items() if re.search(pattern, body, re.I))
        row['message_sha256'] = hashlib.sha256(body.encode()).hexdigest()
        out.append(row)
    return out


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
    if params.get('output_quality_only'):
        return collect_output_quality(sql, params, scope)
    q = "SELECT json_build_object('account_id',id,'origin',coalesce(credentials->>'base_url',credentials->>'api_base'),'deleted_at',deleted_at,'request_id_header',extra->>'upstream_request_id_header','key_sha256',CASE WHEN nullif(credentials->>'api_key','') IS NOT NULL THEN encode(sha256(convert_to(credentials->>'api_key','UTF8')),'hex') END) FROM accounts WHERE id IN (" + scope + ') ORDER BY id;'
    accounts = [] if params.get('log_only') else [json.loads(x) for x in sql(q).splitlines() if x.strip()]
    columns = [] if params.get('log_only') else [json.loads(x) for x in sql("SELECT json_build_object('table',table_name,'column',column_name) FROM information_schema.columns WHERE table_schema='public' AND table_name IN ('usage_logs','ops_error_logs') AND (column_name LIKE '%request%' OR column_name LIKE '%response%' OR column_name LIKE '%header%' OR column_name='instance_id');").splitlines()]
    escaped_start, escaped_end = start.replace("'", "''"), end.replace("'", "''")
    summary = sql("SELECT json_build_object('usage_rows',count(*),'upstream_request_ids',count(upstream_request_id),'instances',json_agg(DISTINCT instance_id)) FROM usage_logs WHERE created_at>='" + escaped_start + "' AND created_at<'" + escaped_end + "' AND account_id IN (" + scope + ');').strip()
    if params.get('include_traces') is False:
        metadata={'status':'collected','accounts':accounts,'schema':columns,'database':json.loads(summary),'traces':[],'log_coverage':{}}
        try:
            metadata['causal_errors']=causal_error_rows(sql,escaped_start,escaped_end,scope)
            metadata['causal_error_status']='collected'
        except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
            metadata['causal_errors']=[];metadata['causal_error_status']='unavailable'
        return metadata
    return collect_traces(params, sql, command, accounts, columns, summary)


def collect_output_quality(sql, params, scope):
    """Read only bounded indexed scalar telemetry, never customer response text."""
    result = {'version': 1, 'status': 'collected',
        'window': {key: params[key] for key in ('date', 'start', 'end')},
        'checked_at': datetime.now(ZoneInfo('UTC')).isoformat(), 'rows': [], 'errors': []}
    began=time.monotonic()
    print(json.dumps({'audit_trace_progress':'output_quality_start'}),file=sys.stderr,flush=True)
    result['account_states'] = [json.loads(x) for x in sql(
        "SELECT json_build_object('id',id,'status',status,'schedulable',schedulable) FROM accounts WHERE id IN (" + scope + ');').splitlines() if x.strip()]
    if sql("SELECT to_regclass('public.ops_system_logs') IS NOT NULL;").strip() != 't':
        return {**result, 'status': 'unavailable', 'reason': 'indexed_telemetry_not_present'}
    cursor, stop = datetime.fromisoformat(params['start']), datetime.fromisoformat(params['end'])
    count = 0
    while cursor < stop:
        if time.monotonic()-began>240:
            result['status']='partial'
            result['errors'].append({'reason':'OUTPUT_QUALITY_SCAN_TIME_LIMIT','seconds_limit':240})
            break
        # This exact logger and its (component, created_at) index were verified
        # read-only on production. Scan its fixed window once, rather than
        # repeating broad JSON/OR scans over every other component forty times.
        boundary = stop
        print(json.dumps({'audit_trace_progress':'output_quality_chunk','name':cursor.isoformat(),
            'events':len(result['rows']),'seconds':round(time.monotonic()-began,2)}),file=sys.stderr,flush=True)
        fields = ("'first_text_delta_bytes',extra->'first_text_delta_bytes',"
            "'first_semantic_event_type',extra->>'first_semantic_event_type',"
            "'preamble_pending_lines',extra->'preamble_pending_lines',"
            "'first_text_delta_is_whitespace',extra->'first_text_delta_is_whitespace',"
            "'stage',extra->>'stage'")
        query = ("SELECT json_build_object('request_id',request_id,'client_request_id',client_request_id,"
            "'account_id',coalesce(account_id,CASE WHEN extra->>'account_id_from_attempt' ~ '^[0-9]+$' "
            "THEN (extra->>'account_id_from_attempt')::bigint END),'at',created_at," + fields +
            ") FROM ops_system_logs WHERE component='service.openai_gateway.latency_trace' AND created_at>='" + cursor.isoformat() + "' AND created_at<'" +
            boundary.isoformat() + "' AND extra ? 'first_text_delta_bytes' AND extra->>'stage'='first_text_delta_flush' AND "
            "(account_id IN (" + scope + ") OR extra->>'account_id_from_attempt' IN (" +
            ','.join("'" + value + "'" for value in scope.split(',')) + ")) LIMIT " + str(250001-count) + ';')
        try:
            rows = [json.loads(x) for x in sql(query).splitlines() if x.strip()]
            count += len(rows)
            if count > 250000:
                raise ValueError('OUTPUT_QUALITY_ROW_LIMIT')
            for row in rows:
                # The query emits only field names declared above; validate IDs
                # before they leave the host, and never export extra wholesale.
                for key in ('request_id', 'client_request_id'):
                    if row.get(key) and not SAFE_ID.fullmatch(str(row[key])):
                        row[key] = None
                result['rows'].append(row)
        except (RuntimeError, subprocess.TimeoutExpired, ValueError) as error:
            result['status'] = 'partial'
            result['errors'].append({'start': cursor.isoformat(), 'end': boundary.isoformat(),
                'error_type': type(error).__name__})
            break
        cursor = boundary
    result['covered_until']=cursor.isoformat()
    result['indexed_rows'] = len(result['rows'])
    result['collection_seconds']=round(time.monotonic()-began,2)
    if not result['rows'] and result['status'] == 'collected':
        result.update(status='unavailable', reason='no_matching_first_flush_telemetry')
    return result


SAFE_ID = re.compile(r'^(?:client:|local:)?(?:[a-fA-F0-9-]{16,128}|req_[A-Za-z0-9_-]{1,120})$')
def literal_id_matcher(values):
    """Scan host-local text once and retain only complete approved request IDs."""
    wanted={re.sub(r'^(?:client:|local:)', '', str(v)).encode():
            re.sub(r'^(?:client:|local:)', '', str(v)) for v in values if SAFE_ID.fullmatch(str(v))}
    pattern=re.compile(rb'(?<![A-Za-z0-9_-])(?:client:|local:)?([a-fA-F0-9-]{16,128}|req_[A-Za-z0-9_-]{1,120})(?![A-Za-z0-9_-])')
    def matches(text):
        if isinstance(text,str):text=text.encode()
        return {wanted[m[1]] for m in pattern.finditer(text) if m[1] in wanted}
    return matches


EVENTS = {'request completed', 'request.completed', 'http.request', 'http.request_completed',
    'request_completed', 'upstream.service_tier_observed', 'billing.service_tier_resolution',
    'openai.slow_stream_latency', 'openai.upstream_sse_error', 'openai.upstream_failover',
    'openai.stream_incomplete', 'openai.stream_empty', 'account.test', 'account_test',
    'image.upstream_request', 'image.upstream_response', 'image.request_completed'}


def log_record(line, docker=False):
    """Decode JSON or console-Zap records. Never return the raw body to the client."""
    if isinstance(line, bytes): line = line.decode('utf-8', errors='replace')
    wrapper = json.loads(line) if line.lstrip().startswith('{') else None
    at = None
    if docker:
        at = datetime.fromisoformat(wrapper['time'].replace('Z', '+00:00'))
        line = wrapper.get('log', '').strip()
        try: wrapper = json.loads(line) if line.startswith('{') else None
        except ValueError:wrapper=None
    if wrapper is not None:
        e = wrapper
        stamp = e.get('ts') or e.get('time')
    else:
        bits = line.rstrip().split(chr(9))
        try:e = json.loads(bits[-1])
        except ValueError:
            e={'msg':line,'legacy_text_record':True}
            aid=re.search(r'\baccount_id[=:]\s*(\d+)',line)
            if aid:e['account_id']=int(aid[1])
        stamp = bits[0]
        if len(bits) > 2: e.setdefault('msg', bits[-2])
    if at is None:
        at = datetime.fromisoformat(str(stamp).replace('Z', '+00:00'))
        if at.tzinfo is None: at = at.replace(tzinfo=ZoneInfo('Asia/Shanghai'))
    return at, e


def safe_traces(e, at, source, scope, aliases):
    def rid(v): return str(v) if v and SAFE_ID.fullmatch(str(v)) else None
    def alias(v): return re.sub(r'^(?:client:|local:)', '', str(v or ''))
    fields = ('request_id', 'client_request_id', 'upstream_request_id')
    flat = {**(e.get('fields') if isinstance(e.get('fields'), dict) else {}), **e}
    # Some native adapters put explicit key=value IDs in their message instead
    # of Zap fields. This is still an identifier, not a time/token guess.
    message = str(flat.get('msg') or flat.get('message') or '')
    for key in fields:
        if not flat.get(key):
            match = re.search(r'\b' + key + r'[^A-Za-z0-9_]{1,5}([A-Za-z0-9_:-]+)', message)
            if match: flat[key] = match[1]
    ids = {k: rid(flat.get(k)) for k in fields}
    aid = flat.get('account_id', flat.get('account_id_from_attempt'))
    relevant = any(alias(v) in aliases for v in ids.values() if v) if aliases else True
    if isinstance(aid, int) and aid not in scope and not (aliases and relevant): return []
    if not any(ids.values()) or not relevant: return []
    row = {'at': at.isoformat(), 'source': source,
        'event': message if message in EVENTS else 'other', **{k:v for k,v in ids.items() if v}}
    for key in ('account_id', 'account_id_from_attempt', 'status', 'status_code', 'upstream_status_code'):
        if isinstance(flat.get(key), int): row[key] = flat[key]
    if 'account_id' not in row and isinstance(aid, int): row['account_id'] = aid
    rows = [row]
    for attempt in flat.get('attempt_summaries', []) if isinstance(flat.get('attempt_summaries'), list) else []:
        if not isinstance(attempt, dict) or not rid(attempt.get('upstream_request_id')): continue
        if attempt.get('account_id') not in scope: continue
        rows.append({**row, 'account_id':attempt['account_id'],
            'upstream_request_id':rid(attempt['upstream_request_id']), 'event':'explicit_attempt_summary',
            **{k:attempt[k] for k in ('attempt','status_code','failed') if k in attempt}})
    return rows


def manual_test_activity(e, at, scope):
    """Project only a recorded administrator test route, never its body/query."""
    flat={**(e.get('fields') if isinstance(e.get('fields'),dict) else {}),**e}
    path=str(flat.get('path') or '').split('?',1)[0]
    match=re.fullmatch(r'/api/v1/admin/accounts/(\d+)/test',path)
    if not match or int(match[1]) not in scope or flat.get('method')!='POST':return None
    ms=flat.get('latency_ms');ms=ms if isinstance(ms,(int,float)) and 0<=ms<86400000 else 0
    rid=str(flat.get('request_id') or '')
    return {'source':'manual_account_test_access','id':rid if SAFE_ID.fullmatch(rid) else None,
        'account_id':int(match[1]),'model':flat.get('model') or flat.get('requested_model'),
        'started_at':(at-timedelta(milliseconds=ms)).isoformat(),'finished_at':at.isoformat(),
        'status':flat.get('status') or flat.get('status_code'),
        'request_identifier_available':False,'not_used_as_exact_bill_attribution':True}


def file_boundary(path, docker=False):
    """Observe first/last timestamps to skip obsolete containers, not truncate tails."""
    if path.suffix == '.gz': return None, None
    values = []
    with path.open('rb') as f:
        first = f.readline()
        f.seek(max(0, path.stat().st_size-262144))
        if f.tell(): f.readline()
        last_lines = f.readlines()
    for lines in ([first], list(reversed(last_lines))):
        found = None
        for line in lines[:30]:
            try:
                if docker: found=datetime.fromisoformat(json.loads(line)['time'].replace('Z','+00:00'))
                else: found=log_record(line)[0]
                break
            except (ValueError, TypeError, KeyError, IndexError): pass
        values.append(found)
    return tuple(values)


def docker_window_offset(path, low):
    """Seek daemon-ordered JSON stdout by timestamp, never by a fixed tail size."""
    left,right=0,path.stat().st_size
    with path.open('rb') as f:
        while right-left>1024*1024:
            middle=(left+right)//2;f.seek(middle);f.readline();position=f.tell()
            line=f.readline()
            if not line: right=middle;continue
            try: at=datetime.fromisoformat(json.loads(line)['time'].replace('Z','+00:00'))
            except (ValueError,TypeError,KeyError): return 0
            if at<low:left=f.tell()
            else:right=min(middle,position)
    return max(0,left-1024*1024)


def collect_traces(params, sql, command, accounts, columns, summary):
    low, high = datetime.fromisoformat(params['start']), datetime.fromisoformat(params['end'])
    scope = {int(i) for i in params['account_ids']}
    scope_sql = ','.join(map(str, sorted(scope))) or '0'
    focus_ids = set(params.get('request_ids', []))
    aliases = focus_ids if params.get('focus_only',True) else set()
    start, end = params['start'].replace("'", "''"), params['end'].replace("'", "''")
    traces, files, available, containers, errors = [], [], [], [], []
    fields, events = collections.Counter(), collections.Counter()
    seen = set(); scan_bytes=lines_seen=rejected=outside=0
    began = time.monotonic(); minimum=maximum=None
    selection=params.get('request_filter',{})
    selection_bits=base64.b64decode(selection['bits']) if selection.get('bits') else None
    def may_be_supplier_id(value):
        if selection_bits is None:return True
        value=re.sub(r'^(?:client:|local:)','',str(value or ''))
        if not value:return False
        digest=hashlib.sha256(value.encode()).digest()
        for i in range(5):
            bit=int.from_bytes(digest[i*4:i*4+4],'big')%(len(selection_bits)*8)
            if not selection_bits[bit//8]&(1<<(bit%8)):return False
        return True
    def progress(stage, **fields):
        print(json.dumps({'audit_trace_progress':stage,**fields}),file=sys.stderr,flush=True)
    progress('start')
    def add(rows):
        for row in rows:
            ids=tuple(row.get(k) for k in ('request_id','client_request_id','upstream_request_id'))
            focus=any(re.sub(r'^(?:client:|local:)','',str(v or '')) in focus_ids for v in ids if v)
            # Ordinary API/admin access logs are not an upstream request edge.
            # Local/client pairs already exist in the immutable error snapshot.
            if not row.get('upstream_request_id') and not focus: continue
            if not focus and not may_be_supplier_id(row.get('upstream_request_id')):continue
            if sum(bool(v) for v in ids)<2 and not focus: continue
            # A repeated ID edge is not new evidence just because its timestamp,
            # logger or storage source differs. Export each edge only once.
            key=(ids,row.get('account_id'),row.get('attempt'))
            if key in seen: continue
            seen.add(key); traces.append(row)
            for k in ('request_id','client_request_id','upstream_request_id'):
                if row.get(k): fields[k]+=1
    # Indexed rows are queried by the existing time index, without ORDER BY id
    # forcing a whole-history scan. Export identifiers only, including retry IDs.
    exists=sql("SELECT to_regclass('public.ops_system_logs') IS NOT NULL;").strip()=='t'
    indexed_count=0
    if exists:
        progress('indexed_system_log')
        # Bound each indexed read as well as the enclosing stage. A busy day's
        # whole-window scan can exceed the database's 30s statement limit.
        cursor=datetime.fromisoformat(start)
        stop=datetime.fromisoformat(end)
        while cursor<stop:
            boundary=min(cursor+timedelta(minutes=30),stop)
            q="SELECT json_build_object('request_id',request_id,'client_request_id',client_request_id,'upstream_request_id',extra->>'upstream_request_id','account_id',account_id,'at',created_at) FROM ops_system_logs WHERE created_at>='"+cursor.isoformat()+"' AND created_at<'"+boundary.isoformat()+"' AND (account_id IN ("+scope_sql+") OR extra ? 'upstream_request_id') AND nullif(extra->>'upstream_request_id','') IS NOT NULL LIMIT "+str(500001-indexed_count)+";"
            try:
                indexed=[json.loads(x) for x in sql(q).splitlines() if x.strip()]
                indexed_count+=len(indexed)
                if indexed_count>500000:
                    errors.append({'source':'indexed_system_log','reason':'ROW_LIMIT_EXCEEDED'})
                    break
                for e in indexed:
                    at=datetime.fromisoformat(e.pop('at').replace('Z','+00:00'))
                    add(safe_traces(e,at,'indexed_system_log',scope,aliases))
            except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
                detail={'source':'indexed_system_log','error_type':type(error).__name__,
                    'window_start':cursor.isoformat(),'window_end':boundary.isoformat()}
                if isinstance(error,RuntimeError):
                    try:
                        safe=json.loads(str(error))
                        detail.update({k:safe[k] for k in ('stage','exit_code','stderr_bytes','stderr_sha256') if k in safe})
                    except (ValueError,TypeError):pass
                errors.append(detail)
                break
            cursor=boundary
    q="SELECT json_build_object('request_id',e.request_id,'client_request_id',e.client_request_id,'account_id',(a->>'account_id')::bigint,'upstream_request_id',a->>'upstream_request_id','status_code',e.status_code,'upstream_status_code',a->'upstream_status_code','at',e.created_at) FROM ops_error_logs e CROSS JOIN LATERAL jsonb_array_elements(coalesce(e.upstream_errors,'[]'::jsonb)) a WHERE e.created_at>='"+start+"' AND e.created_at<'"+end+"' AND (a->>'account_id')::bigint IN ("+scope_sql+") AND nullif(a->>'upstream_request_id','') IS NOT NULL;"
    error_ids=0
    progress('persisted_error_attempt')
    try:
        for line in sql(q).splitlines():
            e=json.loads(line);at=datetime.fromisoformat(e.pop('at').replace('Z','+00:00'))
            rows=safe_traces(e,at,'persisted_error_attempt',scope,aliases);add(rows);error_ids+=len(rows)
    except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
        errors.append({'source':'persisted_error_attempt','error_type':type(error).__name__})
    literal_error_refs=0
    safe_focus=[v for v in focus_ids if SAFE_ID.fullmatch(v)]
    literal_hits=literal_id_matcher(safe_focus)
    if safe_focus:
        # Read the fixed window once. Error bodies stay in host memory and are
        # discarded before exporting identifier-only evidence; never N x M LIKE.
        query="SELECT json_build_object('error_id',e.id,'request_id',e.request_id,'client_request_id',e.client_request_id,'account_id',e.account_id,'at',e.created_at,'_literal_text',concat_ws(' ',e.error_message,e.error_body,e.upstream_error_message,e.upstream_error_detail,e.upstream_errors::text)) FROM ops_error_logs e WHERE e.created_at>='"+start+"' AND e.created_at<'"+end+"' LIMIT 500001;"
        try:
            raw_rows=sql(query).splitlines()
            if len(raw_rows)>500000:raise RuntimeError('LITERAL_WINDOW_ROW_LIMIT')
            for line in raw_rows:
                row=json.loads(line);text=row.pop('_literal_text','')
                for value in sorted(literal_hits(text)):
                    traces.append({**row,'supplier_bill_reference':value,
                        'source':'literal_supplier_reference_in_persisted_error','event':'literal_supplier_reference'})
                    literal_error_refs+=1
        except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
            errors.append({'source':'literal_supplier_reference_in_persisted_error','error_type':type(error).__name__})
    activities=[]
    progress('non_usage_activity')
    for table,query in (
        ('intelligence_recovery_runs',"SELECT json_build_object('source','intelligence_recovery_runs','id',id,'account_id',account_id,'model',model,'started_at',started_at,'finished_at',finished_at,'status',status,'outcome',outcome,'duration_ms',duration_ms) FROM intelligence_recovery_runs WHERE started_at>='"+start+"' AND started_at<'"+end+"' AND account_id IN ("+scope_sql+");"),
        ('scheduled_test_results',"SELECT json_build_object('source','scheduled_test_results','id',r.id,'account_id',p.account_id,'model',p.model_id,'started_at',r.started_at,'finished_at',r.finished_at,'status',r.status,'duration_ms',r.latency_ms) FROM scheduled_test_results r JOIN scheduled_test_plans p ON p.id=r.plan_id WHERE r.started_at>='"+start+"' AND r.started_at<'"+end+"' AND p.account_id IN ("+scope_sql+");"),
        ('batch_image_jobs',"SELECT json_build_object('source','batch_image_jobs','id',id,'account_id',account_id,'model',model,'started_at',created_at,'status',status,'actual_cost',actual_cost) FROM batch_image_jobs WHERE created_at>='"+start+"' AND created_at<'"+end+"' AND account_id IN ("+scope_sql+");")
    ):
        try:
            if sql("SELECT to_regclass('public."+table+"') IS NOT NULL;").strip()=='t':
                rows=[json.loads(x) for x in sql(query).splitlines() if x.strip()]
                activities.append({'source':table,'status':'collected','rows':rows,
                    'request_identifier_available':False,'not_used_as_exact_bill_attribution':True})
            else:activities.append({'source':table,'status':'not_present','rows':[]})
        except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
            activities.append({'source':table,'status':'failed','error_type':type(error).__name__,'rows':[]})
    ids=command(['docker','ps','-aq']).split()
    progress('container_inventory')
    infos=json.loads(command(['docker','inspect',*ids])) if ids else []
    roots=set(); paths={}
    for info in infos:
        mounts=info.get('Mounts',[])
        if not any(m.get('Destination')=='/app/sub2api' for m in mounts): continue
        name=info.get('Name','').lstrip('/')
        containers.append({'name':name,'running':info['State']['Running'],
            **{k:info['State'][k] for k in ('StartedAt','FinishedAt','Restarting','OOMKilled','ExitCode') if k in info['State']}})
        for mount in mounts:
            if mount.get('Destination')=='/app/data': roots.add(str(Path(mount['Source'])/'logs'))
        if info.get('LogPath'): paths[info['LogPath']]=(True,name)
    for root in sorted(roots):
        for path in sorted(Path(root).glob('*')):
            if not path.is_file(): continue
            available.append({'name':path.name,'bytes':path.stat().st_size})
            if re.fullmatch(r'sub2api(?:-.*)?\.log(?:\.gz)?',path.name): paths[str(path)]=(False,path.name)
    manual_tests=[];manual_test_seen=set()
    native_literal_refs=0
    for name,(docker,label) in sorted(paths.items()):
        path=Path(name)
        if not path.is_file():continue
        first,last=file_boundary(path,docker)
        rec={'name':label,'source':'docker_json_stdout' if docker else 'application_file',
            'bytes':path.stat().st_size,'first_time':first.isoformat() if first else None,
            'last_time':last.isoformat() if last else None,'bytes_read':0}
        files.append(rec)
        progress('source_boundary',name=label,bytes=rec['bytes'],first=rec['first_time'],last=rec['last_time'])
        if (last and last<low) or (first and first>=high): rec['status']='outside_window';continue
        day=re.search(r'(\d{4}-\d{2}-\d{2})',path.name)
        if day and day[1]>high.date().isoformat():rec['status']='outside_window';continue
        if path.stat().st_mtime<low.timestamp():rec['status']='outside_window';continue
        opener=gzip.open if path.suffix=='.gz' else open
        rec['status']='read_complete'
        with opener(path,'rb') as f:
            if docker:
                offset=docker_window_offset(path,low);f.seek(offset)
                if offset:f.readline()
                rec['window_start_offset']=f.tell()
            for line in f:
                scan_bytes+=len(line);rec['bytes_read']+=len(line)
                if time.monotonic()-began>180:
                    rec['status']='read_incomplete';errors.append({'source':label,'reason':'SCAN_TIME_LIMIT'});break
                if docker:
                    try:wrapper_at=datetime.fromisoformat(json.loads(line)['time'].replace('Z','+00:00'))
                    except (ValueError,TypeError,KeyError):rejected+=1;continue
                    if wrapper_at>=high:
                        rec['window_end_offset']=f.tell();break
                # Skip decoding non-identifier rows, but not any early-window bytes.
                if b'request_id' not in line:continue
                try:at,e=log_record(line,docker)
                except (ValueError,TypeError,KeyError,IndexError):rejected+=1;continue
                if not low<=at<high:outside+=1;continue
                test=manual_test_activity(e,at,scope)
                if test and (test['id'],test['account_id'],test['finished_at']) not in manual_test_seen:
                    manual_test_seen.add((test['id'],test['account_id'],test['finished_at']));manual_tests.append(test)
                lines_seen+=1
                minimum=at if minimum is None or at<minimum else minimum
                maximum=at if maximum is None or at>maximum else maximum
                event=str(e.get('msg') or e.get('message') or '')
                if event in EVENTS:events[event]+=1
                add(safe_traces(e,at,rec['source'],scope,aliases))
                hits=literal_hits(line)
                if hits:
                    context_rows=safe_traces(e,at,rec['source'],scope,set())
                    for value in hits:
                        for context in context_rows[:1]:
                            traces.append({**context,'supplier_bill_reference':value,
                                'event':'literal_supplier_reference_in_native_log'});native_literal_refs+=1
        if rec['status']=='read_incomplete':break
        progress('source_complete',name=label,bytes_read=rec['bytes_read'],events=len(traces))
    activities.append({'source':'manual_account_test_access','status':'collected' if not errors else 'partial',
        'rows':manual_tests,'request_identifier_available':False,'not_used_as_exact_bill_attribution':True})
    progress('complete',scan_bytes=scan_bytes,events=len(traces),seconds=round(time.monotonic()-began,3))
    return {'status':'collected','accounts':accounts,'schema':columns,'database':json.loads(summary),
        'traces':traces,'non_usage_activities':activities,'log_coverage':{'status':'collected' if not errors else 'partial',
            'instance':'ovh-us-01','files':files,'available_files':available,'application_containers':containers,
            'indexed_system_log_rows':indexed_count,'persisted_error_attempt_ids':error_ids,'source_errors':errors,
            'literal_error_references':literal_error_refs,'literal_native_references':native_literal_refs,
            'literal_supplier_query_ids':safe_focus,
            'id_field_counts':dict(fields),'event_counts':dict(events),'roots_checked':len(roots),
            'lines_seen':lines_seen,'outside_window_lines':outside,'rejected_lines':rejected,
            'first_log_time':minimum.isoformat() if minimum else None,'last_log_time':maximum.isoformat() if maximum else None,
            'trace_truncated':False,'log_input_truncated':any(x['status']=='read_incomplete' for x in files),
            'supplier_identifier_selection':{'kind':'no_false_negative_bloom_candidates_exactly_verified_locally',
                'identifiers':selection.get('count'),'bytes':len(selection_bits) if selection_bits is not None else 0},
            'scan_bytes':scan_bytes,'scan_seconds':round(time.monotonic()-began,3),'exported_events':len(traces)}}
