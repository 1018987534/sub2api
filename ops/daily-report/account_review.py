"""Every retained account, not just threshold hits. No raw-error/terminal conflation."""
from collections import Counter, defaultdict
import stability


def build(current, supplier_names, quality, errors, pricing):
    daily_quality_enabled = quality.get('status') != 'managed_by_system'
    accounts = {a['id']: a for a in current.get('accounts', [])
        if a.get('type') == 'apikey' and not a.get('deleted_at') and a.get('base_origin') in supplier_names}
    uses, raw_errors, quality_rows, outcomes, requests = (defaultdict(list) for _ in range(5))
    for row in current.get('usage', []): uses[row.get('account_id')].append(row)
    for row in current.get('errors', []): raw_errors[row.get('account_id')].append(row)
    if daily_quality_enabled:
        for row in quality.get('rows', []): quality_rows[row['account_id']].append(row)
    for row in errors.get('error_evidence', []): outcomes[row.get('account_id')].append(row)
    for request in stability.request_groups(current):
        ids = {r.get('account_id') for r in request['usage'] + request['errors']}
        ids.update(a.get('account_id') for r in request['errors'] for a in r.get('attempts') or [])
        for aid in ids & accounts.keys(): requests[aid].append(request)
    local_by_id = {r['id']: r for r in current.get('usage', [])}
    price_ids, policy_ids = defaultdict(set), defaultdict(set)
    for key, target in (('price_differences', price_ids), ('base_fee_differences', price_ids),
                        ('expected_pricing_differences', policy_ids)):
        for row in pricing.get(key, []):
            for uid in row.get('local_record_ids', []): target[local_by_id.get(uid, {}).get('account_id')].add(uid)
    result, model_rows = [], []
    for row in pricing.get('unit_only_observations', []):
        if row.get('unit_difference'):
            uid = row['local_usage_id']
            price_ids[local_by_id.get(uid, {}).get('account_id')].add(uid)
    for aid, account in accounts.items():
        usage, error_rows, qrows, erows = uses[aid], raw_errors[aid], quality_rows[aid], outcomes[aid]
        counts = Counter(r['outcome'] for r in erows)
        models = {}
        def model(name):
            return models.setdefault(name or '未知型号', {'account_id': aid, 'account': account.get('name') or '账号#' + str(aid),
                'supplier': supplier_names[account['base_origin']], 'model': name or '未知型号',
                'usage_rows': 0, 'final_failure': 0, 'recovered': 0, 'client_cancelled': 0,
                'expected_rejection': 0, 'unconfirmed': 0, 'quality_samples': 0, 'quality_candidates': 0,
                'confirmed_whitespace': 0, 'quality_review': False, 'causes': Counter(),
                'upstream_models': Counter(), 'samples': []})
        for row in usage:
            item = model(row.get('requested_model') or row.get('model')); item['usage_rows'] += 1
            item['upstream_models'][row.get('upstream_model') or row.get('model') or '未知'] += 1
        for row in erows:
            item = model(row.get('requested_model') or row.get('model')); item[row['outcome']] += 1
            item['causes'][row['code']] += 1
            if len(item['samples']) < 2:
                item['samples'].append({k: row.get(k) for k in ('request_id', 'client_request_id', 'created_at',
                    'group_id', 'outcome', 'code', 'owner', 'reason', 'status_code', 'upstream_status_code')})
        for row in qrows:
            item = model(row['model']); item.update(quality_samples=row['samples'],
                quality_candidates=row['candidate_requests'], confirmed_whitespace=row['confirmed_whitespace_requests'],
                quality_review=row['candidate_requests'] > quality['threshold'])
        for item in models.values():
            item['causes'] = dict(item['causes']); item['upstream_models'] = dict(item['upstream_models'])
        samples = sum(r['samples'] for r in qrows); candidates = sum(r['candidate_requests'] for r in qrows)
        active = bool(usage or error_rows or requests[aid])
        review_models = [r['model'] for r in qrows if r['candidate_requests'] > quality['threshold']]
        quality_status = ('managed_by_system' if not daily_quality_enabled else 'no_activity' if not active else 'unavailable' if quality.get('status') not in ('collected', 'partial')
            else 'no_telemetry' if not samples else 'sampled_partial')
        item = {'account_id': aid, 'account': account.get('name') or '账号#' + str(aid), 'supplier': supplier_names[account['base_origin']],
            'usage_rows': len(usage), 'observed_requests': len(requests[aid]), 'raw_error_rows': len(error_rows),
            **{k: counts[k] for k in ('final_failure', 'recovered', 'client_cancelled', 'expected_rejection', 'unconfirmed')},
            'quality_samples': samples, 'quality_candidates': candidates,
            'confirmed_whitespace': sum(r['confirmed_whitespace_requests'] for r in qrows),
            'quality_review_models': review_models, 'quality_status': quality_status,
            'unexplained_price_usage_rows': len(price_ids[aid]), 'expected_policy_usage_rows': len(policy_ids[aid]),
            'models': sorted(models.values(), key=lambda r: (-r['final_failure'], -r['quality_candidates'], r['model'])),
            'state_at_snapshot': {k: account.get(k) for k in ('status', 'schedulable')},
            'activity': 'observed' if active else 'no_activity',
            'conclusion': '；'.join(filter(None, [
                '终态失败' + str(counts['final_failure']) + '次' if counts['final_failure'] else '',
                '重试恢复' + str(counts['recovered']) + '次' if counts['recovered'] else '',
                '空白特征待核：' + '、'.join(review_models) if review_models else '',
                '有请求但无本专项遥测，不判正常' if daily_quality_enabled and active and not samples else '',
                '空白仅覆盖采样请求，不代表全量正常' if samples else '',
                '无调用/错误样本，不推定正常或无消费' if not active else '']))}
        if not daily_quality_enabled:
            for key in ('quality_samples', 'quality_candidates', 'confirmed_whitespace', 'quality_review_models'):
                item[key] = None
            for row in item['models']:
                for key in ('quality_samples', 'quality_candidates', 'confirmed_whitespace', 'quality_review'):
                    row[key] = None
        result.append(item); model_rows.extend(item['models'])
    result.sort(key=lambda r: (r['activity'] == 'no_activity', -r['final_failure'], -(r['quality_candidates'] or 0), r['account_id']))
    summary = {'accounts': len(result), 'used_accounts': sum(bool(r['usage_rows']) for r in result),
        'observed_accounts': sum(r['activity'] == 'observed' for r in result),
        'idle_accounts': sum(r['activity'] == 'no_activity' for r in result),
        'accounts_with_final_failure': sum(r['final_failure'] > 0 for r in result),
        'accounts_with_recovered': sum(r['recovered'] > 0 for r in result),
        'quality_review_accounts': sum(bool(r['quality_review_models']) for r in result) if daily_quality_enabled else None,
        'used_accounts_without_quality_telemetry': sum(bool(r['usage_rows']) and not r['quality_samples'] for r in result) if daily_quality_enabled else None}
    return {'version': 1, 'window': {k: current[k] for k in ('date', 'start', 'end')},
        'summary': summary, 'accounts': result, 'account_models': model_rows,
        'note': '账号全量盘点不受展示阈值裁剪。终态失败/恢复按原请求链的终态归属账号，跨号失败尝试不另冒充终态；原始错误行不等于失败请求。一个请求经过多个账号时，observed_requests按参与账号分别覆盖，不跨账号相加。' +
            ('每日空格检测已取消，交由系统内置检测；相关计数为null表示本任务未检测，不表示0个问题，也不记为采集失败或新增证据缺口。' if not daily_quality_enabled else
             '空白候选、调度终态与价费差是不同维度，不相加。没有候选、没有遥测或没有调用都不是全量正常证明。')}
