"""Exact catalogue/display coverage and bill-derived new-model quotes.

A current catalogue is not historical proof. A successful HTTP status is not a
successful generation. Unknown fee components stay unknown; plaza is display only.
"""
from collections import Counter, defaultdict
from copy import deepcopy
from datetime import datetime
from decimal import Decimal
import stability


def reconcile_inherited_quotes(preference, watch, current, components):
    """Replace stale alias-only attention with scoped, observed mapping quotes.

    Current quotes never rewrite historical fees or assert a cross-site join.
    Historical local price points come only from the saved per-usage components.
    """
    result = deepcopy(preference)
    remaining = []
    explained = result.setdefault('explained_inherited_mappings', [])
    accounts = {a['id']: a for a in current.get('accounts', [])}
    token_fields = (('input', 'input_tokens', 'input_cost'), ('output', 'output_tokens', 'output_cost'),
                    ('cache_read', 'cache_read_tokens', 'cache_read_cost'), ('cache_write', 'cache_creation_tokens', 'cache_creation_cost'))
    for attention in result.get('inherited_quote_attention', []):
        origins = {p.get('origin') for p in attention.get('supplier_base_quote_points', [])}
        quotes = [q for row in watch.get('probes', []) if row.get('model') == attention.get('model')
                  and row.get('origin') in origins for q in row.get('comparisons', [])
                  if q.get('comparison_status') in ('expected_upstream_mapping', 'expected_upstream_mapping_high_price')
                  and q.get('model_chain', {}).get('status') == 'exact']
        group_ids = set(attention.get('group_ids', []))
        if not group_ids or not group_ids.issubset({q.get('group_id') for q in quotes}):
            remaining.append(attention)
            continue
        quotes = [q for q in quotes if q.get('group_id') in group_ids]
        matched = [r for r in current.get('usage', []) if r.get('model') == attention['model']
                   and r.get('group_id') in group_ids and accounts.get(r.get('account_id'), {}).get('base_origin') in origins
                   and r.get('upstream_model_mismatch') is True
                   and any(q.get('group_id') == r.get('group_id') and q.get('effective_billing_model') == r.get('upstream_response_model') for q in quotes)]
        actual = []
        for row in {r['id']: r for r in matched}.values():
            saved = {**row, **components.get(row['id'], {})}
            if any(saved.get(c) is None for _, _, c in token_fields):
                continue
            actual.append({'usage_id': row['id'], 'group_id': row['group_id'], 'account_id': row['account_id'],
                'requested_model': row.get('requested_model') or row['model'], 'sent_model': row.get('upstream_model'),
                'response_model': row.get('upstream_response_model'), 'created_at': row['created_at'],
                'rates': {key: str(Decimal(str(saved[cost])) * 1000000 / Decimal(str(saved[tokens])))
                    if saved.get(tokens) else None for key, tokens, cost in token_fields},
                'base_cost': saved.get('total_cost'), 'evidence': 'persisted_local_usage_components',
                'exact_cross_site_request_attribution': False})
        explained.append({**attention, 'classification': 'current_quote_explained_by_observed_model_mapping',
            'current_effective_quotes': quotes, 'local_historical_rows': len(actual), 'local_historical_evidence': actual,
            'note': '按已精确关联的探测响应/账单及当前模型链取高报价排除请求别名静态价误报；历史分项独立保存，不把当前配置写回历史、不声称跨站逐笔关联。'})
        for row in result.get('review_rows', []):
            if row.get('model') == attention['model'] and row.get('inherited_quote_attention'):
                row['inherited_quote_attention'] = False
                row['mapping_quote_status'] = 'explained_by_observed_model_mapping'
    result['inherited_quote_attention'] = remaining
    return result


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
    result['pricing_evidence'] = watch.get('pricing_evidence')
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
        'pending_or_unverified_models': sum(not r.get('comparisons') or any(q.get('comparison_status') not in
            ('equal', 'expected_upstream_mapping', 'expected_upstream_mapping_high_price') or q.get('unknown_components') for q in r['comparisons']) for r in probes),
        'expected_mapped_quote_models': sum(any(q.get('comparison_status') in
            ('expected_upstream_mapping', 'expected_upstream_mapping_high_price') for q in r.get('comparisons', [])) for r in probes)}
    return result
