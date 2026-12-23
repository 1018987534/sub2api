"""Automatic followthrough for audit.py: ownership, differences, traces and ledgers.

No model, paid probe, configuration write or browser state extraction is used.
Unrecoverable evidence is reported explicitly, never silently marked verified.
"""
from collections import Counter, defaultdict
import base64
import gzip
from datetime import datetime, timedelta, timezone
from decimal import Decimal
import hashlib
import json
import os
import signal
import shlex
from pathlib import Path
import subprocess
import sys
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
VERSION = 1
TOKENS = ('input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens')


def alias(value):
    value = str(value or '')
    return value.split(':', 1)[1] if value.startswith(('client:', 'local:')) else value


def origin(value):
    u = urlsplit(value or '')
    return u.scheme + '://' + u.netloc if u.scheme == 'https' and u.hostname else None


def instant(value):
    d = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if d.tzinfo is None: raise ValueError('Timezone required')
    return d


def dump(value):
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(',', ':'))


def save(path, value):
    temp = path.with_name('.' + path.name + '.next')
    temp.write_text(dump(value) + chr(10), encoding='utf-8')
    temp.replace(path)


def request_filter(values):
    """Source-side candidate selection only; exact_links still compares full IDs."""
    values=set(filter(None,values));size=min(32768,max(256,len(values)))
    bits=bytearray(size)
    for value in values:
        digest=hashlib.sha256(value.encode()).digest()
        for i in range(5):
            position=int.from_bytes(digest[i*4:i*4+4],'big')%(size*8)
            bits[position//8]|=1<<(position%8)
    return {'bits':base64.b64encode(bits).decode(),'hashes':5,'count':len(values)}


def run_json(command, payload, timeout=900):
    p = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        text=True, start_new_session=True,
        env={**os.environ, 'VAULT_DIRECT_NETWORK': os.environ.get('VAULT_DIRECT_NETWORK', 'inherit')})
    try:
        stdout,stderr=p.communicate(payload,timeout=timeout)
    except subprocess.TimeoutExpired:
        # Killing node alone leaves its ssh child holding stdout open forever.
        # Every stage owns a process group, so time limits include all its descendants.
        try:os.killpg(p.pid,signal.SIGTERM)
        except ProcessLookupError:pass
        try:stdout,stderr=p.communicate(timeout=2)
        except subprocess.TimeoutExpired:
            try:os.killpg(p.pid,signal.SIGKILL)
            except ProcessLookupError:pass
            stdout,stderr=p.communicate()
        progress=[]
        for line in stderr.splitlines():
            try: item=json.loads(line)
            except ValueError: continue
            if isinstance(item,dict) and item.get('audit_trace_progress'):
                progress.append({k:item[k] for k in ('audit_trace_progress','name','bytes','bytes_read','events','seconds') if k in item})
        raise RuntimeError(dump({'stage':Path(command[0]).name,'error_code':'STAGE_TIMEOUT',
            'seconds_limit':timeout,'exit_code':p.returncode,'stderr_bytes':len(stderr.encode()),
            'stderr_sha256':hashlib.sha256(stderr.encode()).hexdigest(),'safe_progress':progress[-8:]}))
    if p.returncode:
        safe_stdout=None
        try:
            parsed=json.loads(stdout)
            safe_stdout={k:parsed[k] for k in ('status','stage','error_type','error_code','error_line','exit_code') if isinstance(parsed,dict) and k in parsed}
        except ValueError:pass
        raise RuntimeError(dump({'stage': Path(command[0]).name, 'exit_code': p.returncode,
            'safe_stdout':safe_stdout,'stderr_bytes': len(stderr.encode()), 'stderr_sha256': hashlib.sha256(stderr.encode()).hexdigest()}))
    data=json.loads(stdout)
    if not isinstance(data,dict):raise RuntimeError('STAGE_JSON_OBJECT_REQUIRED')
    return data


def collect_host(current, bills, skills, ssh, *, focus_request_ids=(), metadata=None, focus_only=False, quality_only=False):
    # Scope on the host by production accounts, not tens of thousands of UUIDs.
    # Code delivery must not depend on the credential helper's stdin handling.
    params = {'start': current['start'], 'end': current['end'],
        'account_ids': [a['id'] for a in current['accounts'] if a.get('type') == 'apikey'],
        'request_ids': []}
    params['request_filter']=request_filter(alias(r.get('request_id')) for p in bills['providers'] for r in p.get('rows',[]))
    remaining=Counter(signature(r) for p in bills['providers'] for r in p.get('rows',[]))-Counter(signature(r, local=True) for r in current['usage'])
    for provider in bills['providers']:
        for row in provider.get('rows',[]):
            sig=signature(row)
            if remaining[sig]>0:
                remaining[sig]-=1
                if alias(row.get('request_id')):params['request_ids'].append(alias(row['request_id']))
    params['request_ids']=sorted(set(focus_request_ids) | (set() if focus_only else set(params['request_ids'])))
    params['focus_only']=focus_only
    def stage(parameters, timeout):
        source = (HERE / 'fullflow_remote.py').read_text() + chr(10)
        source += 'try:' + chr(10) + ' import base64; print(json.dumps({"encoding":"gzip-base64","payload":base64.b64encode(gzip.compress(json.dumps(run(' + repr(parameters) + '),separators=(",",":")).encode(),compresslevel=1)).decode()}))' + chr(10)
        source += 'except Exception as e:' + chr(10) + " import traceback; tb=traceback.extract_tb(e.__traceback__);print(json.dumps({'status':'failed','stage':'host_evidence','error_type':type(e).__name__,'error_code':str(e) if str(e).isupper() and len(str(e))<80 else None,'error_line':tb[-1].lineno if tb else None}));raise SystemExit(2)" + chr(10)
        encoded=base64.b64encode(gzip.compress(source.encode())).decode()
        remote='sudo -n python3 -c '+shlex.quote("import base64,gzip;exec(gzip.decompress(base64.b64decode('"+encoded+"')))")
        payload=''
        # Linux execve limits a single argument to 128 KiB. Large UUID filters
        # go through the same inherited stdin transport used by collect_remote;
        # never truncate the fixed-window identifiers to fit a shell argument.
        if len(remote.encode())>60000:
            remote='sudo -n python3 -c '+shlex.quote('import base64,gzip,sys;exec(gzip.decompress(base64.b64decode(sys.stdin.buffer.read())))')
            payload=encoded
        data=run_json(['node', str(skills / 'pwd-xiaofanqie-login/scripts/ssh-login.mjs'),
            'run', ssh, remote], payload, timeout=timeout)
        if data.get('encoding') == 'gzip-base64':
            return json.loads(gzip.decompress(base64.b64decode(data['payload'])))
        return data
    # A slow/unavailable historical log source must not erase verified key ownership.
    metadata_params={k:v for k,v in params.items() if k not in ('request_filter','request_ids','focus_only')}
    if quality_only:
        return stage({**metadata_params, 'date': current['date'], 'output_quality_only': True}, 600)
    # This also transfers fixed-window causal evidence; slow transport must have
    # the same finite budget as the snapshot, not the historical trace budget.
    metadata=dict(metadata) if metadata is not None else stage({**metadata_params,'request_ids':[],'include_traces':False},1800)
    try:
        traced=stage({**params,'log_only':True},300)
        metadata.update({k:traced[k] for k in ('traces','log_coverage','non_usage_activities') if k in traced})
    except (RuntimeError,subprocess.TimeoutExpired,ValueError) as error:
        metadata['log_coverage']={'status':'unavailable','error_type':type(error).__name__,
            'reason':'bounded_historical_log_read_failed','trace_read_seconds_limit':300,'exported_events':0,
            'safe_error':str(error) if isinstance(error,RuntimeError) else None}
    return metadata


def metering_model(row):
    """Use recorded per-request model evidence, never a global alias exception.

    Sent model and observed response model are distinct. A confirmed response
    mismatch can explain a supplier-side conversion but is not model identity
    proof, exact bill attribution, or permission to skip the bill's price check.
    """
    if row.get('upstream_model_mismatch') is True and row.get('upstream_response_model'):
        return row['upstream_response_model']
    return row.get('upstream_model') or row.get('model')


def signature(row, *, local=False):
    # A multiset calculation is diagnostic only. It NEVER establishes a request link.
    return (metering_model(row) if local else row.get('model'), *(int(row.get(k) or 0) for k in TOKENS), int(row.get('image_count') or 0))


def align_model_signatures(local, supplier):
    """Keep exact billed-model matches first, then per-request sent/response evidence.

    Suppliers may bill by the received alias even when their response names a
    different model. Do not destroy an existing strict match by forcing the
    response name. Every supplier signature is consumed at most once, per Key.
    """
    remaining=Counter(signature(r) for r in supplier)
    selected={}
    for stage in range(3):
        for i,row in enumerate(local):
            if i in selected:continue
            model=row.get('model') if stage==0 else row.get('upstream_model') if stage==1 else row.get('upstream_response_model') if row.get('upstream_model_mismatch') is True else None
            if not model:continue
            candidate=(model,*signature(row)[1:])
            if remaining[candidate]>0:
                selected[i]=candidate;remaining[candidate]-=1
    return {id(row):selected.get(i,signature(row,local=True)) for i,row in enumerate(local)}


def zero_free(row):
    return not any(int(row.get(k) or 0) for k in TOKENS) and Decimal(str(row.get('actual_cost') or 0)) == 0 and not row.get('image_count')


def safe_row(row):
    fields = ('id', 'account_id', 'request_id', 'upstream_request_id', 'created_at', 'model', 'requested_model', 'upstream_model',
        'upstream_response_model', 'upstream_model_mismatch', 'model_mapping_chain',
        *TOKENS, 'image_count', 'actual_cost', 'total_cost', 'duration_ms', 'status_code')
    return {k: row[k] for k in fields if k in row}


def ownership(current, host, upstream):
    current_map = {a['id']: a for a in current['accounts']}
    gateways = defaultdict(set)
    for s in current.get('suppliers', []):
        for url in [s.get('base_url'), *(s.get('gateway_urls') or [])]:
            if origin(url): gateways[str(s['id'])].add(origin(url))
    used = Counter(r['account_id'] for r in current['usage'])
    rows = []
    for a in host.get('accounts', []):
        local = current_map.get(a['account_id'], {})
        o = origin(a.get('origin')); allowed = gateways[str(local.get('supplier_id'))] | {o}
        all_matches = [k for k in upstream.get('keys', []) if a.get('key_sha256') and k.get('key_sha256') == a['key_sha256'] and k['origin'] in allowed]
        same = [k for k in all_matches if k['origin'] == o]
        best = same or all_matches
        identities = {(k['origin'], k['account_ref'], k['key_id']) for k in best}
        match = 'exact_origin_key' if len(identities) == 1 and same else 'registered_gateway_key' if len(identities) == 1 else 'ambiguous' if identities else 'unverified'
        rows.append({'account_id': a['account_id'], 'origin': o, 'usage_rows': used[a['account_id']],
            'request_id_header': a.get('request_id_header'), 'match': match,
            'upstream': [{k: v for k, v in krow.items() if k != 'key_sha256'} for krow in best]})
    present = {x['account_id'] for x in rows}
    for aid, count in used.items():
        if aid not in present and current_map.get(aid, {}).get('type') == 'apikey':
            rows.append({'account_id': aid, 'origin': origin(current_map[aid].get('base_origin')),
                'usage_rows': count, 'match': 'unverified', 'upstream': []})
    return rows


def exact_links(local, bills, traces):
    # Join only explicit identifiers. A native log may expose local+client IDs
    # in one event and local+upstream IDs in another (or a retry summary).
    parents={}
    def find(x):
        parents.setdefault(x,x)
        while parents[x]!=x:parents[x]=parents[parents[x]];x=parents[x]
        return x
    def unite(a,b):
        if a and b:parents[find(a)]=find(b)
    direct=defaultdict(dict)
    for row in local:
        for field in ('request_id','client_request_id','upstream_request_id'):
            value=alias(row.get(field))
            if value:direct[value][row['id']]=row;find(value)
    accounts={r.get('account_id') for r in local}
    for trace in traces:
        if trace.get('account_id') is not None and trace['account_id'] not in accounts:continue
        ids=[alias(trace.get(k)) for k in ('request_id','client_request_id','upstream_request_id','supplier_bill_reference')]
        ids=[x for x in ids if x]
        for value in ids[1:]:unite(ids[0],value)
    by_component=defaultdict(dict)
    for value,rows in direct.items():by_component[find(value)].update(rows)
    out,unresolved=[],[]
    for bill in bills:
        rid=alias(bill.get('request_id'))
        candidates=by_component.get(find(rid),{}) if rid else {}
        if len(candidates)==1:
            row=next(iter(candidates.values()))
            out.append({'bill_id':bill['id'],'local_usage_id':row['id'],
                'local_request_id':row.get('request_id'),'supplier_request_id':bill.get('request_id'),
                'evidence':'persisted_exact_request_id' if row['id'] in direct.get(rid,{}) else 'explicit_log_upstream_request_id'})
        else:unresolved.append({'bill_id':bill['id'],'status':'ambiguous' if candidates else 'request_identifier_missing'})
    return out,unresolved


def analyze_counts(current, bills, identities, traces):
    groups = defaultdict(list)
    billed={(p['origin'],p.get('account_ref'),r.get('api_key_id')) for p in bills['providers'] for r in p.get('rows',[])}
    for a in identities:
        if a['match'] not in ('exact_origin_key', 'registered_gateway_key'): continue
        k = a['upstream'][0]
        if a['usage_rows'] or (k['origin'],k['account_ref'],k['key_id']) in billed:
            groups[(k['origin'], k['account_ref'], k['key_id'])].append(a['account_id'])
    result, all_exact = [], []
    for (o, ref, key), accounts in sorted(groups.items()):
        available=[r for p in bills['providers'] if p['origin']==o and p.get('account_ref')==ref for r in p.get('rows',[])]
        if not available:continue  # No retained logs is a skip, never zero consumption.
        first=max(instant(current['start']),min(instant(r['created_at']) for r in available))
        last=min(instant(current['end']),max(instant(r['created_at']) for r in available)+timedelta(microseconds=1))
        local = [r for r in current['usage'] if r['account_id'] in accounts and first<=instant(r['created_at'])<last]
        supplier = [r for p in bills['providers'] if p['origin'] == o and p.get('account_ref') == ref for r in p.get('rows', []) if r.get('api_key_id') == key]
        zeros = [r for r in local if zero_free(r)]
        raw_lc = Counter(map(signature, local))
        model_signatures=align_model_signatures(local,supplier)
        lc, bc = Counter(model_signatures[id(r)] for r in local), Counter(map(signature, supplier))
        left_l, left_b = lc-bc, bc-lc
        def residual(rows, counts, *, local=False):
            remaining = counts.copy(); out = []
            for r in rows:
                s = model_signatures[id(r)] if local else signature(r)
                if remaining[s] > 0: out.append(safe_row(r)); remaining[s] -= 1
            return out
        extra_local, extra_bills = residual(local, left_l, local=True), residual(supplier, left_b)
        exact, unknown = exact_links(local, supplier, traces)
        all_exact.extend({**m, 'origin': o, 'account_ref': ref, 'key_id': key} for m in exact)
        nonzero_local = [r for r in local if not zero_free(r)]
        zero_explains = bool(zeros) and len(local)-len(supplier) == len(zeros) and Counter(model_signatures[id(r)] for r in nonzero_local) == bc
        status = 'zero_cost_zero_metering_records' if zero_explains else 'counts_equal' if not extra_local and not extra_bills else 'requires_causal_evidence'
        terminal_errors = [e for e in current.get('errors', []) if e.get('account_id') in accounts]
        error_candidates=[]
        for error in current.get('errors',[]):
            if error.get('account_id') not in accounts and not any(a.get('account_id') in accounts for a in error.get('attempts',[])):continue
            error_candidates.append({**error,'account_id':accounts[0]})
        error_links,_=exact_links(error_candidates,extra_bills,traces)
        row = {'origin': o, 'account_ref': ref, 'key_id': key, 'production_accounts': accounts,
            'alignment_start':first.isoformat(),'alignment_end':last.isoformat(),
            'local_rows': len(local), 'bill_rows': len(supplier), 'difference': len(supplier)-len(local),
            'status': status, 'zero_cost_zero_metering_rows': len(zeros),
            'zero_cost_records': [safe_row(r) for r in zeros] if zero_explains else [],
            'exactly_linked_bills': len(exact), 'unlinked_bills': len(unknown),
            'aggregate_signature_common_rows': sum((lc & bc).values()),
            'raw_model_signature_common_rows': sum((raw_lc & bc).values()),
            'model_alignment_additional_common_rows': sum((lc & bc).values())-sum((raw_lc & bc).values()),
            'model_transformations': [{'requested_model': req, 'sent_model': sent,
                'response_model': response, 'comparison_model': compared, 'rows': n,
                'recorded_response_mismatch':mismatch,
                'conversion_type':'upstream_response_model_change' if mismatch and response and response!=sent else 'local_model_mapping',
                'evidence': 'persisted_per_request_model_fields', 'exact_bill_attribution': False}
                for (req,sent,response,compared,mismatch),n in sorted(Counter(
                    (r.get('requested_model') or r.get('model'), r.get('upstream_model') or r.get('model'),
                     r.get('upstream_response_model') or '', model_signatures[id(r)][0],r.get('upstream_model_mismatch') is True)
                    for r in local if metering_model(r)!=r.get('model') or r.get('upstream_model_mismatch') is True).items())],
            'residual_local': extra_local, 'residual_upstream': extra_bills,
            'residual_error_links':[{**{k:v for k,v in link.items() if k!='local_usage_id'},'local_error_id':link['local_usage_id']} for link in error_links],
            'error_distribution': dict(Counter(str((e.get('error_type'), e.get('upstream_status_code'))) for e in terminal_errors)),
            'interpretation': 'Token/model/image multisets explain count differences only; not exact request attribution, actual balance debit or proof of overcharge.'}
        result.append(row)
    return result, all_exact


def residual_causes(count, current, host):
    """Explain error/background clusters without promoting proximity to a join."""
    accounts = set(count['production_accounts'])
    tagged = {r['id']: r for r in host.get('causal_errors', [])}
    errors = []
    for row in current.get('errors', []):
        if row.get('account_id') in accounts or any(a.get('account_id') in accounts for a in row.get('attempts', [])):
            errors.append({**row, **tagged.get(row['id'], {})})
    activities = [r for source in host.get('non_usage_activities', []) for r in source.get('rows', []) if r.get('account_id') in accounts]
    exact = {r['bill_id']: r['local_error_id'] for r in count.get('residual_error_links', [])}
    rows = []
    for bill in count['residual_upstream']:
        finished = instant(bill['created_at']); duration = int(bill.get('duration_ms') or 0) / 1000
        candidates = []
        for error in errors:
            if (error.get('upstream_model') or error.get('model')) != bill.get('model'): continue
            delta = (finished - instant(error['created_at'])).total_seconds()
            # This bounded interval is explicitly contextual, never an exact match.
            if -max(5, duration) <= delta <= max(5, duration):
                candidates.append({'error_id': error['id'], 'request_id': error.get('request_id'),
                    'created_at': error['created_at'], 'status_code': error.get('status_code'),
                    'upstream_status_code': error.get('upstream_status_code'),
                    'cause_tags': error.get('cause_tags', error.get('diagnostic_tags', [])),
                    'attempts': [{k:a[k] for k in ('account_id','kind','upstream_status_code','at_unix_ms') if k in a}
                        for a in error.get('attempts', []) if a.get('account_id') in accounts]})
        activity = []
        for item in activities:
            if item.get('model') != bill.get('model') or not item.get('started_at'): continue
            low = instant(item['started_at']); high = instant(item.get('finished_at') or item['started_at'])
            if low.timestamp()-2 <= finished.timestamp() <= high.timestamp()+2:
                activity.append({k:item[k] for k in ('source','id','account_id','model','started_at','finished_at','status','outcome') if k in item})
        category = 'exact_failed_attempt' if bill['id'] in exact else 'background_activity_candidate' if activity else 'error_or_retry_candidate' if candidates else 'unexplained'
        rows.append({'bill_id':bill['id'], 'model':bill.get('model'), 'charged':bill.get('actual_cost'),
            'category':category,'exact_error_id':exact.get(bill['id']),
            'error_candidates':candidates,'background_candidates':activity,
            'attribution':'exact_request_identifier' if bill['id'] in exact else 'context_only_not_exact_bill_attribution',
            'overcharge_confirmed':False,'expected':None,'difference':None})
    selected={e['error_id'] for r in rows for e in r['error_candidates']}
    selected_errors=sorted((e for e in errors if e['id'] in selected),key=lambda e:instant(e['created_at']))
    clusters=[]
    for error in selected_errors:
        if not clusters or (instant(error['created_at'])-instant(clusters[-1][-1]['created_at'])).total_seconds()>60:
            clusters.append([])
        clusters[-1].append(error)
    cluster_rows=[]
    for cluster in clusters:
        ids={e['id'] for e in cluster}
        bills_in_cluster=[b for b in rows if any(e['error_id'] in ids for e in b['error_candidates'])]
        local_models=Counter(e.get('upstream_model') or e.get('model') for e in cluster)
        bill_models=Counter(b['model'] for b in bills_in_cluster)
        cluster_rows.append({'start':cluster[0]['created_at'],'end':cluster[-1]['created_at'],
            'error_ids':sorted(ids),'error_models':dict(local_models),'contextual_bill_models':dict(bill_models),
            'error_rows':len(cluster),'contextual_bill_rows':len(bills_in_cluster),
            'cause_tags':dict(Counter(t for e in cluster for t in e.get('cause_tags',e.get('diagnostic_tags',[])))),
            'aggregate_model_counts_equal':local_models==bill_models,
            'exact_bill_attribution':False})
    return {'rows':rows,'categories':dict(Counter(r['category'] for r in rows)), 'error_clusters':cluster_rows,
        'local_residual_rows':len(count['residual_local']),
        'boundary_crossing_candidates':sum(instant(r['created_at']).timestamp()-int(r.get('duration_ms') or 0)/1000 < instant(current['start']).timestamp() for r in count['residual_upstream']),
        'interpretation':'Error/background candidates use account, model and a bounded request interval only; they do not prove an exact request join, duplicate debit or refundable overcharge.'}


def verify_ledger(check, start, end):
    assessments=[]
    for ledger in check.get('ledgers', []):
        rows=ledger.get('rows', [])
        # A real balance chain requires both before and after on every transaction,
        # complete pagination and endpoint boundary balances. Recharge history is not a debit ledger.
        complete = bool(rows) and ledger.get('complete') and all('balance_before' in r and 'balance_after' in r and 'amount' in r for r in rows)
        arithmetic = complete and all(Decimal(str(r['balance_before']))+Decimal(str(r['amount'])) == Decimal(str(r['balance_after'])) for r in rows)
        window_ok = False
        if arithmetic and ledger.get('coverage_start') == start and ledger.get('coverage_end') == end and ledger.get('opening_balance') is not None and ledger.get('closing_balance') is not None:
            ordered = sorted(rows, key=lambda r: instant(r['created_at']))
            chain = all(Decimal(str(a['balance_after'])) == Decimal(str(b['balance_before'])) for a,b in zip(ordered,ordered[1:]))
            window_ok = chain and all(instant(start) <= instant(r['created_at']) < instant(end) for r in ordered) and Decimal(str(ordered[0]['balance_before'])) == Decimal(str(ledger['opening_balance'])) and Decimal(str(ordered[-1]['balance_after'])) == Decimal(str(ledger['closing_balance']))
        assessments.append({'endpoint':ledger['endpoint'], 'rows':len(rows), 'arithmetic_verified':bool(arithmetic),
            'fixed_window_balance_verified':bool(window_ok), 'reason':'Independent transaction chain and exact boundary balances verified.' if window_ok else 'No complete independent transaction chain with exact boundary balances.'})
    capability=check.get('capability',{})
    reason=check.get('reason') or ('historical_boundary_balances_not_observed' if assessments else
        'historical_ledger_is_admin_only_not_exposed_to_user_account' if capability.get('asset_scan_complete') and capability.get('admin_only_ledger_endpoints') else
        'no_independent_debit_ledger_exposed_in_discovered_user_api')
    return {'origin':check['origin'], 'account_ref':check['account_ref'], 'status':check.get('status'),
        'session_action':check.get('session_action'), 'observed_at':check.get('observed_at'),
        'current_balance':check.get('current_balance'), 'source_reads':check.get('reads', []),
        'credit_history_rows':sum(len(x.get('rows', [])) for x in check.get('credits', [])),
        'independent_debit_ledger_exposed':check.get('independent_debit_ledger_exposed', False),
        'fixed_window_balance_verified':any(a['fixed_window_balance_verified'] for a in assessments), 'ledger_assessments':assessments,
        'reason':reason,'documented_admin_only_endpoints':capability.get('admin_only_ledger_endpoints',[]),
        'user_api_asset_scan_complete':capability.get('asset_scan_complete',False)}


def host_cache_fingerprint(current, bills):
    # New providers/bills must invalidate a trace whose source-side ID filter
    # predates them, even when the immutable local usage snapshot is identical.
    bill_ids=sorted({alias(r.get('request_id')) for p in bills['providers'] for r in p.get('rows',[]) if alias(r.get('request_id'))})
    return hashlib.sha256((dump({'start':current['start'],'end':current['end'],
        'ids':[a['id'] for a in current['accounts']],
        'requests':[(r.get('id'),r.get('request_id')) for r in current['usage']],
        'supplier_request_ids_sha256':hashlib.sha256(dump(bill_ids).encode()).hexdigest()})+
        (HERE/'fullflow_remote.py').read_text()).encode()).hexdigest()


def complete_followthrough(*, project, current, bills, result, skills, ssh, output, live=True, evidence_input=None):
    output.mkdir(parents=True, exist_ok=True)
    provider_origins={p['origin'] for p in bills['providers']}
    scoped_accounts=[a for a in current['accounts'] if a.get('type')=='apikey' and origin(a.get('base_origin')) in provider_origins]
    scoped_ids={a['id'] for a in scoped_accounts}
    current={**current,'accounts':scoped_accounts,
        'usage':[r for r in current['usage'] if r.get('account_id') in scoped_ids],
        'errors':[r for r in current.get('errors',[]) if r.get('account_id') in scoped_ids or any(a.get('account_id') in scoped_ids for a in r.get('attempts',[]))]}
    fingerprint = hashlib.sha256((dump({'version':VERSION,'current':current,'bills':bills}) +
        ''.join((HERE/p).read_text() for p in ('fullflow.py','fullflow_remote.py','fullflow_upstream.mjs'))).encode()).hexdigest()
    cache = output/'followthrough.json'
    if live and not evidence_input and cache.is_file():
        saved=json.loads(cache.read_text())
        if saved.get('fingerprint')==fingerprint and (datetime.now(timezone.utc)-instant(saved['checked_at'])).total_seconds()<300:
            saved['reused_checkpoint']=True
            updated=output/'followthrough-bills.json'
            if updated.is_file():saved['_updated_bills']=json.loads(updated.read_text())
            return saved
    stages, host, upstream = [], {}, {}
    host_key=host_cache_fingerprint(current,bills)
    upstream_key=hashlib.sha256((dump({'start':current['start'],'end':current['end'],
        'providers':[(p['origin'],p.get('account_ref'),p['status']) for p in bills['providers']]})+
        (HERE/'fullflow_upstream.mjs').read_text()).encode()).hexdigest()
    # Private caches contain key hashes. Keep them device-local, never the shared report directory.
    private_root=Path(os.environ.get('SUB2API_BILLING_PRIVATE_ROOT',str(Path.home()/'.local/share/sub2api-billing-audit')))
    private_root.mkdir(mode=0o700,parents=True,exist_ok=True)
    if private_root.stat().st_mode&0o077 or private_root.stat().st_uid!=os.getuid():raise RuntimeError('PRIVATE_STAGE_DIRECTORY_PERMISSIONS')
    host_cache=private_root/(host_key+'-host-stage.json')
    upstream_cache=private_root/(upstream_key+'-upstream-stage.json')
    def stage_cached(path):
        if not path.is_file() or datetime.now().timestamp()-path.stat().st_mtime>300:return None
        if path.stat().st_mode&0o077:raise RuntimeError('PRIVATE_STAGE_CACHE_PERMISSIONS')
        return json.loads(path.read_text())
    def stage_save(path,data):
        import tempfile
        fd,name=tempfile.mkstemp(prefix='.stage-',dir=private_root)
        with os.fdopen(fd,'w') as stream:stream.write(dump(data))
        Path(name).replace(path);path.chmod(0o600)
    if evidence_input:
        fixture=json.loads(Path(evidence_input).read_text());host=fixture['host'];upstream=fixture['upstream']
        stages.append({'phase':'evidence_input','status':'replayed'})
    elif live:
        try:
            host=stage_cached(host_cache)
            if host is None:host=collect_host(current,bills,skills,ssh);stage_save(host_cache,host)
            stages.append({'phase':'host_trace_and_identity','status':'collected'})
            if host.get('log_coverage',{}).get('status')=='unavailable':
                stages.append({'phase':'historical_request_trace','status':'failed','reason':host['log_coverage']['reason']})
            elif host.get('log_coverage',{}).get('status')=='partial':
                stages.append({'phase':'historical_request_trace','status':'failed','reason':'historical_trace_source_incomplete'})
            else:
                stages.append({'phase':'historical_request_trace','status':'collected'})
        except (RuntimeError,subprocess.TimeoutExpired,ValueError) as e:
            host=host or {}
            stages.append({'phase':'host_trace_and_identity','status':'failed','error_type':type(e).__name__,'safe_error':str(e) if isinstance(e,RuntimeError) else None})
        sources=[]
        # Existing inventory evidence may scope expensive detail reads, never prove identity by itself.
        previous=output/'identity-coverage.json'
        if previous.is_file():
            old=json.loads(previous.read_text())
            sources=[{'origin':r['billing_origin'],'key_id':r['upstream_key_id']} for r in old.get('count_differences',[])]
        known_origins={x['origin'] for x in sources}
        sources.extend({'origin':p['origin'],'key_id':r['api_key_id']} for p in bills['providers'] if p['origin'] not in known_origins for r in p.get('rows',[]) if r.get('api_key_id'))
        sources=list({(s['origin'],s['key_id']):s for s in sources}.values())
        if not sources:
            sources=[{'origin':p['origin'],'key_id':r.get('api_key_id')} for p in bills['providers'] for r in p.get('rows',[]) if r.get('api_key_id')]
            sources=list({(s['origin'],s['key_id']):s for s in sources}.values())
        try:
            upstream=stage_cached(upstream_cache)
            if upstream is None:
                request={'skills':str(skills),
                    'providers':[{k:p.get(k) for k in ('origin','account_ref','status','adapter')} for p in bills['providers']],
                    'start':current['start'],'end':current['end'],'discrepancy_sources':sources}
                identity_cache=private_root/(upstream_key+'-upstream-identity-stage.json')
                upstream=stage_cached(identity_cache)
                if upstream is None:
                    upstream=run_json(['node',str(HERE/'fullflow_upstream.mjs')],
                        dump({**request,'identity_only':True}))
                    stage_save(identity_cache,upstream)
                stages.append({'phase':'upstream_key_identity','status':'collected'})
                # Assignment happens only after the optional detail call succeeds.
                # On error the independently verified identity remains available.
                details=run_json(['node',str(HERE/'fullflow_upstream.mjs')],dump(request))
                upstream=details
                stage_save(upstream_cache,upstream)
            stages.append({'phase':'upstream_keys_balances_and_bill_details','status':'collected'})
        except (RuntimeError,subprocess.TimeoutExpired,ValueError) as e:
            upstream=upstream or {}
            stages.append({'phase':'upstream_keys_balances_and_bill_details','status':'failed','error_type':type(e).__name__,'safe_error':str(e) if isinstance(e,RuntimeError) else None})
    else:stages.append({'phase':'external_evidence','status':'not_requested_in_offline_replay'})
    # Cached evidence cannot restore a retired supplier into follow-up balances.
    upstream={**upstream, **{k:[r for r in upstream.get(k,[]) if r.get('origin') in provider_origins] for k in ('checks','refreshed')}}
    identities=ownership(current,host,upstream)
    updated={**bills,'providers':[dict(p) for p in bills['providers']]}
    refreshed=[]
    for fresh in upstream.get('refreshed', []):
        provider=next((p for p in updated['providers'] if (p['origin'],p.get('account_ref'))==(fresh['origin'],fresh['account_ref'])),None)
        if provider is None:continue
        ids={r.get('api_key_id') for r in fresh['rows']}
        selected=[r for r in fresh['rows'] if instant(current['start'])<=instant(r['created_at'])<instant(current['end'])]
        prior=[r for r in provider.get('rows',[]) if r.get('api_key_id') in ids]
        # Merge only known safe fields; the standard formula reconciliation runs again in audit.py.
        provider['rows']=[r for r in provider['rows'] if r.get('api_key_id') not in ids]+selected
        refreshed.append({'origin':fresh['origin'],'account_ref':fresh['account_ref'],'before_rows':len(prior),'after_rows':len(selected)})
    counts,exact=analyze_counts(current,updated,identities,host.get('traces',[]))
    # A global multiset can select the wrong member of a repeated token/image
    # signature. Once exact key ownership is known, trace the actual per-key
    # residual IDs, never treat the earlier diagnostic scope as complete.
    residual_ids={alias(r.get('request_id')) for c in counts if c['difference']>0 for r in c['residual_upstream']} - {''}
    queried=set(host.get('log_coverage',{}).get('literal_supplier_query_ids',[]))
    if live and not evidence_input and residual_ids-queried and host.get('log_coverage',{}).get('status')=='collected':
        focused=collect_host(current,updated,skills,ssh,focus_request_ids=residual_ids,metadata=host,focus_only=True)
        if focused.get('log_coverage',{}).get('status')=='collected':
            merged={dump(r):r for r in host.get('traces',[])+focused.get('traces',[])}
            primary_coverage=host['log_coverage']
            focused_coverage=focused['log_coverage']
            host={**host,**focused,'traces':list(merged.values())}
            host['log_coverage']={**primary_coverage,'focused_residual_query':focused_coverage,
                'literal_supplier_query_ids':sorted(queried|set(focused_coverage.get('literal_supplier_query_ids',[])))}
            host['log_coverage']['exported_events']=len(host['traces'])
            host['log_coverage']['focused_residual_query_complete']=residual_ids.issubset(set(host['log_coverage'].get('literal_supplier_query_ids',[])))
            stages.append({'phase':'focused_residual_trace','status':'collected','supplier_request_ids':len(residual_ids)})
            stage_save(host_cache,host)
            counts,exact=analyze_counts(current,updated,identities,host.get('traces',[]))
        else:
            stages.append({'phase':'focused_residual_trace','status':'failed','reason':focused.get('log_coverage',{}).get('reason','focused_trace_failed')})
    for count in counts:count['root_cause_analysis']=residual_causes(count,current,host)
    trace_complete=host.get('log_coverage',{}).get('status')=='collected'
    quantity_reviews=[]
    brands={p['origin']:p.get('name') for p in bills['providers']}
    for count in counts:
        if count['status']!='requires_causal_evidence':continue
        if len(count.get('residual_error_links',[]))==len(count['residual_upstream']) and count['residual_upstream']:
            count['status']='billed_failed_local_attempts'
        elif trace_complete:count['status']='unattributable_from_retained_identifiers'
        models=defaultdict(list)
        for row in count['residual_upstream']:models[row.get('model')].append(row)
        for model,rows in models.items():
            quantity_reviews.append({'origin':count['origin'],'name':brands.get(count['origin']),
                'key_id':count['key_id'],'model':model,'rows':len(rows),'direction':'supplier_only',
                'net_key_count_difference':count['difference'],
                'charged':str(sum((Decimal(str(r.get('actual_cost') or 0)) for r in rows),Decimal(0))),
                'currency':'supplier_credits','expected':None,'difference':None,
                'status':count['status'],'bills':rows,
                'residual_selection':'multiset_representatives_not_exact_unmatched_bills',
                'error_links':count.get('residual_error_links',[]),
                'root_cause_analysis':{**count['root_cause_analysis'],
                    'rows':[r for r in count['root_cause_analysis']['rows'] if r['model']==model],
                    'categories':dict(Counter(r['category'] for r in count['root_cause_analysis']['rows'] if r['model']==model))},
                'conclusion':'上游账单算式未发现异常；本站缺对应计量，已查保留日志及错误链但没有精确跨站请求号。不能证明属于多扣，也不能判为已对平。'})
        local_models=defaultdict(list)
        for row in count['residual_local']:local_models[row.get('model')].append(row)
        for model,rows in local_models.items():
            quantity_reviews.append({'origin':count['origin'],'name':brands.get(count['origin']),
                'key_id':count['key_id'],'model':model,'rows':len(rows),'direction':'local_only',
                'net_key_count_difference':count['difference'],'charged':None,
                'currency':'supplier_credits','expected':None,'difference':None,
                'status':count['status'],'bills':[],'local_usage':rows,
                'residual_selection':'multiset_representatives_not_exact_unmatched_requests',
                'conclusion':'本站有计量但上游缺对应计量；不以净差抵消另一方向，也不推定未收费、少扣或应补款。无精确跨站标识，仍属数量待核。'})
    balances=[verify_ledger(c,current['start'],current['end']) for c in upstream.get('checks',[])]
    active=[a for a in identities if a['usage_rows']]
    discrepancies=[c for c in counts if c['difference']]
    gaps=[]
    if not active or any(a['match'] not in ('exact_origin_key','registered_gateway_key') for a in active):gaps.append('production_key_identity_not_fully_verified')
    if any(q['status']!='billed_failed_local_attempts' for q in quantity_reviews):gaps.append('count_residuals_not_attributable_from_retained_identifiers' if trace_complete else 'count_residuals_need_exact_request_evidence')
    if sum(c['unlinked_bills'] for c in counts):gaps.append('historical_upstream_request_identifiers_missing')
    if not counts:gaps.extend(['request_matching_not_executed_without_verified_key_identity','count_analysis_not_executed_without_verified_key_identity'])
    if not balances or any(not b['fixed_window_balance_verified'] for b in balances):gaps.append('independent_balance_window_not_verified')
    evidence={'version':VERSION,'window':{k:current[k] for k in ('start','end','date')},
        'stages':stages,'identity':identities,'count_checks':counts,'exact_matches':exact,
        'balance_checks':balances,'balance_source_evidence':upstream.get('checks',[]),
        'trace_coverage':host.get('log_coverage',{}),'database_request_evidence':host.get('database',{}),
        'trace_schema':host.get('schema',[]),'bill_refresh':refreshed,
        'causal_error_evidence':host.get('causal_errors',[]),
        'non_usage_activities':host.get('non_usage_activities',[]),'quantity_reviews':quantity_reviews,
        'limits':['No token/time heuristic is used as a request match.','An absent ledger or boundary balance is not treated as successful balance verification.']}
    save(output/'followthrough-evidence.json',evidence)
    save(output/'trace-evidence.json',{'coverage':host.get('log_coverage',{}),'events':host.get('traces',[])})
    save(output/'followthrough-bills.json',updated)
    summary={'version':VERSION,'fingerprint':fingerprint,'checked_at':datetime.now(timezone.utc).isoformat(),
        'execution_status':'completed_with_stage_errors' if any(s['status']=='failed' for s in stages) else 'completed',
        'coverage_status':'evidence_gaps' if gaps else 'verified','stages':stages,
        'identity':{'used_production_records':len(active),'verified_used_records':sum(a['match'] in ('exact_origin_key','registered_gateway_key') for a in active)},
        'counts':{'keys_checked':len(counts),'different_keys':len(discrepancies),
            'zero_metering_explained_keys':sum(c['status']=='zero_cost_zero_metering_records' for c in discrepancies),
            'model_aligned_additional_common_rows':sum(c['model_alignment_additional_common_rows'] for c in counts),
            'discrepancies':[{k:c[k] for k in ('origin','key_id','production_accounts','local_rows','bill_rows','difference','status','zero_cost_zero_metering_rows','aggregate_signature_common_rows')} for c in discrepancies]},
        'quantity_reviews':quantity_reviews,
        'root_cause_summary':dict(sum((Counter(c['root_cause_analysis']['categories']) for c in counts),Counter())),
        'model_transformations':[{**t, 'origin':c['origin'],'key_id':c['key_id'],
            'production_accounts':c['production_accounts'],
            'key_additional_common_rows':c['model_alignment_additional_common_rows']}
            for c in counts for t in c.get('model_transformations',[])],
        'request_matching':{'exact_bill_links':len(exact),'unlinked_bills':sum(c['unlinked_bills'] for c in counts),
            'stored_upstream_request_ids':host.get('database',{}).get('upstream_request_ids'),
            'log_events_checked':host.get('log_coverage',{}).get('exported_events',0)},
        'balances':{'sources_attempted':len(balances),'sources_checked':sum(b['status']=='checked' for b in balances),'independent_debit_ledgers':sum(b['independent_debit_ledger_exposed'] for b in balances),
            'fixed_windows_verified':sum(b['fixed_window_balance_verified'] for b in balances)},
        'remaining_evidence_gaps':gaps,'evidence':str(output/'followthrough-evidence.json'),
        'reused_checkpoint':False,'production_writes':0,'paid_probe_requests':0}
    save(cache,summary)
    summary['_updated_bills']=updated
    return summary
