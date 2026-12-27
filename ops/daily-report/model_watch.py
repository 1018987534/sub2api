"""Exact catalogue/display coverage and bill-derived new-model quotes.

A current catalogue is not historical proof. A successful HTTP status is not a
successful generation. Unknown fee components stay unknown; plaza is display only.
"""
from collections import Counter, defaultdict
from datetime import datetime
import stability


def visible_ids(models, group_id=None):
    visible = set()
    for model in models:
        standard = not model.get('group_only') and bool(model.get('tiers'))
        offers = any((group_id is None or offer.get('group_id') == group_id) and
                     (bool(offer.get('tiers')) if offer.get('unit') == 'tokens' else
                      offer.get('unit') in ('requests', 'pages', 'characters', 'seconds', 'images'))
                     for offer in model.get('group_offers', []))
        if standard or offers:
            visible.add(model['id'].lower())
    return visible


def compare(current, watch, suppliers=None):
    watch = watch or {}
    suppliers = suppliers or {}
    plaza = watch.get('plaza', {})
    result = {'status': 'unverified', 'catalogue_checked_at': watch.get('observed_at'),
        'plaza_checked_at': plaza.get('observed_at'), 'plaza_url': plaza.get('url'),
        'missing_successful_models': [], 'new_models': watch.get('probes', []),
        'directory_gaps': watch.get('gaps', []), 'catalogue_results': watch.get('catalogue_results', []), 'counts': {}}
    result['executed_requests'] = watch.get('executed_requests')
    result['catalogue_status_counts'] = dict(Counter(r.get('status') for r in watch.get('catalogue_results', [])))
    result['novelty_counts'] = dict(Counter(r.get('novelty') or 'unrecorded' for r in watch.get('probes', [])))
    suppliers_by_origin = {r.get('origin'): r.get('supplier') for r in watch.get('directories', [])}
    result['observed_probe_costs'] = [{'supplier': suppliers_by_origin.get(key, '供应商待核'), 'amount': value}
        for key, value in watch.get('observed_cost_by_origin', {}).items()]
    if watch.get('plaza_autofill'):
        result['autofill'] = watch['plaza_autofill']
    if plaza.get('status') != 'collected':
        result['reason'] = plaza.get('reason', 'MODEL_PLAZA_SNAPSHOT_MISSING')
        return result
    models = plaza.get('models', [])
    if not isinstance(models, list) or any(not isinstance(m.get('id'), str) for m in models):
        result['reason'] = 'MODEL_PLAZA_SCHEMA_INVALID'
        return result
    # The display service keys IDs case-insensitively. Historical/billing SKUs
    # and reported names remain exact; only display membership uses this key.
    by_group = {}; present = {m['id'].lower() for m in models}; all_visible = visible_ids(models)
    groups = {g['id']: g.get('name', str(g['id'])) for g in current.get('groups', [])}
    accounts = {a['id']: a for a in current.get('accounts', [])}
    grouped = {}; success = 0; excluded = 0
    start = datetime.fromisoformat(current['start'].replace('Z', '+00:00'))
    end = datetime.fromisoformat(current['end'].replace('Z', '+00:00'))
    for request in stability.request_groups(current):
        if not request['usage'] or any(stability.terminal(e) for e in request['errors']):
            excluded += bool(request['usage']); continue
        rows = sorted(request['usage'], key=lambda x: (x.get('created_at', ''), x['id']))
        row = rows[-1]
        if not start <= datetime.fromisoformat(row['created_at'].replace('Z', '+00:00')) < end:
            continue
        if int(row.get('status_code') or 200) >= 400:
            excluded += 1; continue
        name = row.get('requested_model') or row.get('model')
        if not name:
            continue
        success += 1; gid = row.get('group_id')
        shown = by_group.setdefault(gid, visible_ids(models, gid))
        if name.lower() in shown:
            continue
        account = accounts.get(row.get('account_id'), {})
        supplier = suppliers.get(account.get('base_origin'), '归属未核实')
        key = (name, supplier)
        item = grouped.setdefault(key, {'model': name, 'supplier': supplier,
            'successful_requests': 0, 'groups': Counter(), 'sample_usage_ids': [],
            'reason': 'model_absent' if name.lower() not in present else
                'no_rendered_price_row' if name.lower() not in all_visible else 'group_offer_missing'})
        item['successful_requests'] += 1; item['groups'][groups.get(gid, str(gid))] += 1
        if len(item['sample_usage_ids']) < 2:
            item['sample_usage_ids'].append(row['id'])
    for row in grouped.values(): row['groups'] = dict(row['groups'])
    result.update(status='checked', missing_successful_models=sorted(grouped.values(),
        key=lambda x: (-x['successful_requests'], x['model'], x['supplier'])))
    probes = result['new_models']
    catalogue = {(d['origin'], str(d.get('group_id')), m['id'])
        for d in watch.get('directories', []) for m in d.get('models', [])}
    result['counts'] = {'successful_requests_checked': success, 'excluded_terminal_requests': excluded,
        'displayed_models': len(all_visible), 'missing_models': len({r['model'] for r in grouped.values()}),
        'missing_successful_requests': sum(r['successful_requests'] for r in grouped.values()),
        'supplier_group_catalogue_models': len(catalogue), 'new_supplier_group_models': len(probes),
        'probed_models': sum(bool(r.get('checks')) for r in probes),
        'exact_bill_verified_models': sum(r.get('status') == 'verified' for r in watch.get('catalogue_results', probes)),
        'historical_billed_models': sum(r.get('status') == 'historical_billed' for r in watch.get('catalogue_results', [])),
        'catalogue_result_rows': len(watch.get('catalogue_results', [])),
        'pending_or_unverified_models': sum(not r.get('comparisons') or any(q.get('comparison_status') != 'equal' for q in r['comparisons']) for r in probes)}
    return result
