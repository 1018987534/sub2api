"""Whitespace-prefix telemetry: exact request joins, candidate != confirmed content."""
from collections import Counter, defaultdict
from datetime import datetime

SEMANTIC_PREAMBLE = {'response.output_item.added', 'response.content_part.added'}
THRESHOLD = 5


def managed_by_system(current):
    """Daily checks are retired; keep an explicit non-measurement marker."""
    return {'version': 1, 'window': {k: current[k] for k in ('date', 'start', 'end')},
        'status': 'managed_by_system', 'daily_check_enabled': False,
        'note': '2027-01-01起按用户要求取消每日空格/空白前缀专项，交由系统内置检测；不重复采集、判定或生成名单，不更改系统检测。'}


def at(value):
    result = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if result.tzinfo is None:
        raise ValueError('Output-quality evidence requires timezone-aware timestamps')
    return result


def bare(value):
    return str(value).removeprefix('client:').removeprefix('local:') if value else None


def build(current, evidence=None):
    evidence = evidence or {}
    result = {'version': 1, 'window': {k: current[k] for k in ('date', 'start', 'end')},
        'status': evidence.get('status', 'unavailable'), 'threshold': THRESHOLD,
        'rows': [], 'issues': [], 'account_issues': [], 'observations': [], 'request_evidence': [],
        'note': '按账号和精确型号合计、跨组去重；≤5条仅观察。首段1字节特征不等于已证实空格或界面拆组，不作为供应商失败再加一次。'}
    if evidence.get('window') != result['window']:
        result.update(status='unavailable', reason='missing_or_wrong_fixed_window_evidence')
        return result
    if result['status'] not in ('collected', 'partial'):
        result['reason'] = evidence.get('reason', 'telemetry_read_failed')
        return result
    index = defaultdict(list)
    for usage in current.get('usage', []):
        if not at(current['start']) <= at(usage['created_at']) < at(current['end']):
            continue
        for field in ('request_id', 'client_request_id'):
            if usage.get(field):
                index[bare(usage[field])].append(usage)
    error_index = defaultdict(list)
    for error in current.get('errors', []):
        if not at(current['start']) <= at(error['created_at']) < at(current['end']):
            continue
        for field in ('request_id', 'client_request_id'):
            if error.get(field):
                error_index[bare(error[field])].append(error)
    account_states = {a['id']: a for a in evidence.get('account_states', [])}
    accounts = {a['id']: a for a in current.get('accounts', [])}
    groups = {g['id']: g.get('name', str(g['id'])) for g in current.get('groups', [])}
    scoped = set(accounts)
    found = {}
    unmatched = invalid = 0
    for raw in evidence.get('rows', []):
        try:
            if not at(current['start']) <= at(raw['at']) < at(current['end']):
                continue
            if raw.get('stage') not in (None, '', 'first_text_delta_flush'):
                continue
            if raw.get('account_id') not in scoped:
                continue
            # An ambiguous cross-key alias cannot be guessed into a usage row.
            uses = {u['id']: u for field in ('request_id', 'client_request_id')
                    for u in index.get(bare(raw.get(field)), [])
                    if u.get('account_id') == raw['account_id']}
            source = 'usage'
            if not uses:
                failures = [u for field in ('request_id', 'client_request_id')
                    for u in error_index.get(bare(raw.get(field)), [])
                    if u.get('account_id') == raw['account_id']]
                # Repeated error stages may describe one request, but conflicting
                # key/model/group identities must not be resolved by timestamp.
                scopes={(u.get('api_key_id'),u.get('requested_model') or u.get('model'),u.get('group_id')) for u in failures}
                if len(scopes)==1:
                    usage=sorted(failures,key=lambda u:(u['created_at'],str(u['id'])))[-1]
                    uses={'error:'+str(usage['id']):usage}
                    source='error'
            if len(uses) != 1:
                unmatched += 1
                continue
            usage = next(iter(uses.values()))
            text_bytes = int(raw['first_text_delta_bytes'])
            lines = int(raw.get('preamble_pending_lines') or 0)
            confirmed = raw.get('first_text_delta_is_whitespace') is True
            candidate = confirmed or (text_bytes == 1 and lines >= 25 and
                raw.get('first_semantic_event_type') in SEMANTIC_PREAMBLE)
            request_id = usage.get('client_request_id') if source=='error' and usage.get('client_request_id') else usage.get('request_id')
            key = (usage.get('api_key_id'), bare(request_id) or (source,usage['id']))
            row = {'account_id': raw['account_id'], 'model': usage.get('requested_model') or usage['model'],
                'group_id': usage.get('group_id'), 'group': groups.get(usage.get('group_id')),
                'request_id': request_id, 'usage_id': usage['id'] if source=='usage' else None,
                'error_id': usage['id'] if source=='error' else None, 'at': raw['at'],
                'candidate': candidate, 'confirmed_whitespace': confirmed,
                'first_text_delta_bytes': text_bytes, 'preamble_pending_lines': lines,
                'first_semantic_event_type': raw.get('first_semantic_event_type')}
            # Repeated logger stages/files must never increase the numerator or denominator.
            if key not in found or (confirmed, candidate) > (found[key]['confirmed_whitespace'], found[key]['candidate']):
                found[key] = row
        except (KeyError, TypeError, ValueError):
            invalid += 1
    aggregates = {}
    for row in found.values():
        key = (row['account_id'], row['model'])
        account = accounts[key[0]]
        item = aggregates.setdefault(key, {'account_id': key[0], 'account': account.get('name'),
            'model': key[1], 'samples': 0, 'candidate_requests': 0, 'confirmed_whitespace_requests': 0,
            'groups': Counter(), 'state_at_read': account_states.get(key[0]), 'samples_evidence': []})
        item['samples'] += 1
        if row['candidate']:
            item['candidate_requests'] += 1
            item['groups'][row['group'] or str(row['group_id'])] += 1
            item['confirmed_whitespace_requests'] += int(row['confirmed_whitespace'])
            result['request_evidence'].append(row)
            if len(item['samples_evidence']) < 3:
                item['samples_evidence'].append(row)
    for item in aggregates.values():
        item['groups'] = dict(item['groups'])
        item['status'] = 'review_candidate' if item['candidate_requests'] > THRESHOLD else 'observation'
        item['confirmed_content_available'] = bool(item['confirmed_whitespace_requests'])
    result['rows'] = sorted(aggregates.values(), key=lambda r: (-r['candidate_requests'], r['account_id'], r['model']))
    result['issues'] = [r for r in result['rows'] if r['candidate_requests'] > THRESHOLD]
    result['account_issues'] = account_issues(result['rows'])
    result['observations'] = [r for r in result['rows'] if 0 < r['candidate_requests'] <= THRESHOLD]
    result.update(sampled_requests=len(found), candidate_requests=sum(r['candidate_requests'] for r in result['rows']),
        confirmed_whitespace_requests=sum(r['confirmed_whitespace_requests'] for r in result['rows']),
        unmatched_telemetry_rows=unmatched, invalid_telemetry_rows=invalid,
        checked_at=evidence.get('checked_at'), telemetry_errors=evidence.get('errors', []),
        coverage_note='分母仅为可按请求号关联的首刷遥测样本；慢流采样日志不代表所有请求或实际拆组率。')
    if unmatched or invalid or evidence.get('errors'):
        result['status'] = 'partial'
    return result


def account_issues(rows):
    """One visible row per account; <=5 per-model observations never inflate issues."""
    grouped = {}
    for row in rows:
        item = grouped.setdefault(row['account_id'], {'account_id': row['account_id'],
            'account': row.get('account') or '账号#' + str(row['account_id']),
            'review_candidate_requests': 0, 'all_candidate_requests': 0,
            'observation_candidate_requests': 0, 'samples': 0,
            'confirmed_whitespace_requests': 0, 'models': [], 'state_at_read': row.get('state_at_read')})
        item['all_candidate_requests'] += row['candidate_requests']; item['samples'] += row['samples']
        if row['candidate_requests'] > THRESHOLD:
            item['review_candidate_requests'] += row['candidate_requests']
            item['confirmed_whitespace_requests'] += row.get('confirmed_whitespace_requests',0)
            item['models'].append({k: row[k] for k in ('model','candidate_requests','samples','groups')})
        else:
            item['observation_candidate_requests'] += row['candidate_requests']
    for item in grouped.values():
        item['models'].sort(key=lambda r: (-r['candidate_requests'],r['model']))
    return sorted((r for r in grouped.values() if r['review_candidate_requests']),
        key=lambda r: (-r['review_candidate_requests'],r['account_id']))
