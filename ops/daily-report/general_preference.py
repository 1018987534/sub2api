"""Current all-card inventory, with fixed-window, exact-Key cost evidence.

This module never writes production. A candidate is not a deletion receipt.
Unobserved caches, native units, tiers, aliases and unproven scopes block removal.
"""
from collections import Counter, defaultdict
from copy import deepcopy
from decimal import Decimal

from pricing_brief import PARTS as BILL_PARTS, signature, stamp, token_base, unique

PARTS = ('input', 'output', 'cache_read', 'cache_write')
PRICE_FIELDS = ('input_price', 'output_price', 'cache_read_price', 'cache_write_price',
                'cache_write_1h_price', 'cache_write_12h_price', 'image_input_price',
                'image_output_price', 'per_request_price', 'fast_multiplier',
                'flex_multiplier', 'ultrafast_multiplier')
MILLION = Decimal(1000000)


def build(inventory, current, bills, proof):
    start, end = stamp(current['start']), stamp(current['end'])
    identities = defaultdict(set)
    for row in proof.get('identity', []):
        if row.get('match') not in ('exact_origin_key', 'registered_gateway_key'):
            continue
        for key in row.get('upstream', []):
            identities[row['account_id']].add((key['origin'], key.get('account_ref'), key.get('key_id')))
    used = defaultdict(set)
    blocked = set()
    for row in current.get('usage', []):
        if not start <= stamp(row['created_at']) < end:
            continue
        key = (row.get('group_id'), row.get('model'))
        if (row.get('upstream_model_mismatch') is True or
                any(row.get(k) and row[k] != row.get('model') for k in ('upstream_model', 'upstream_response_model')) or
                not identities.get(row.get('account_id'))):
            blocked.add(key)
            continue
        used[key].update(identities[row['account_id']])
    source_rows = defaultdict(list)
    source_names = {}
    source_units = {}
    for provider in bills.get('providers', []):
        origin, account = provider['origin'], provider.get('account_ref')
        source_names[origin] = provider.get('name', origin)
        source_units[(origin, account)] = provider.get('currency') or 'upstream_ledger_unit'
        for row in provider.get('rows', []):
            if not start <= stamp(row['created_at']) < end:
                continue
            key = (origin, account, row.get('api_key_id'), row.get('model'))
            source_rows[key].append(row)
    cards, rows, candidates, attention = [], [], [], []
    for original in inventory.get('cards', []):
        card = deepcopy(original)
        prices = card['card']
        mode = prices.get('billing_mode') or 'token'
        policy = bool(prices.get('time_pricing') or prices.get('intervals') or prices.get('reasoning_effort_multipliers'))
        inherited = (not any(prices.get(k) is not None for k in PRICE_FIELDS) and not policy)
        card['inherits_general'] = inherited
        card_statuses = []
        for model in card.get('models', []):
            name, groups = model['model'], card.get('group_ids', [])
            scopes = set().union(*(used.get((g, name), set()) for g in groups)) if groups else set()
            complete_scope = bool(groups) and all(used.get((g, name)) and (g, name) not in blocked for g in groups)
            points = {}
            excluded = 0
            for scope in sorted(scopes, key=str):
                original_bills = source_rows.get((*scope, name), [])
                safe_bills = unique(original_bills)
                excluded += len({str(b['id']) for b in original_bills}) - len(safe_bills)
                for bill in safe_bills:
                    # Long-context or unknown flags cannot establish a flat-price
                    # cost exception, nor justify deleting a current price card.
                    long_context = bill.get('long_context_billing_applied', bill.get('long_context'))
                    if (long_context is not False or signature(bill) is None or
                            token_base(bill) is None):
                        excluded += 1
                        continue
                    rates = {part: str(Decimal(str(bill[cost])) * MILLION / Decimal(str(bill[tokens])))
                             if bill.get(tokens) else None
                             for part, (_, tokens, cost) in zip(PARTS, BILL_PARTS)}
                    key = (scope, bill.get('group_id'), tuple(rates.values()))
                    point = points.setdefault(key, {'supplier': source_names[scope[0]], 'origin': scope[0],
                        'account_ref': scope[1], 'key_id': scope[2], 'group_id': bill.get('group_id'),
                        'supplier_currency': bill.get('currency') or source_units[scope[:2]],
                        'unit': 'per_million_tokens', 'rates': rates,
                        'bill_ids': [], 'count': 0, 'first_at': bill['created_at'], 'last_at': bill['created_at'],
                        'long_context': False, 'exact_cross_site_request_claimed': False})
                    point['count'] += 1
                    if len(point['bill_ids']) < 3:
                        point['bill_ids'].append(bill['id'])
                    point['first_at'] = min(point['first_at'], bill['created_at'])
                    point['last_at'] = max(point['last_at'], bill['created_at'])
            observed = list(points.values())
            complete_scope = complete_scope and scopes.issubset({key[0] for key in points})
            general = model.get('general_token_rates', {})
            higher = any(p['rates'].get(k) is not None and general.get(k) is not None and
                         Decimal(p['rates'][k]) > Decimal(general[k]) for p in observed for k in PARTS)
            complete = (bool(observed) and all(general.get(k) is not None for k in PARTS) and
                        all(p['rates'].get(k) is not None for p in observed for k in PARTS))
            # A candidate still requires concurrent API recheck, explicit write
            # before-values and independent admin/public/page readback.
            extended = any(prices.get(k) is not None for k in PRICE_FIELDS if k not in
                ('input_price', 'output_price', 'cache_read_price', 'cache_write_price'))
            deletable = (mode == 'token' and not inherited and not policy and not extended and complete_scope and
                         not excluded and complete and not higher and model.get('general_exact_model') is True)
            if inherited:
                status = 'already_inherits_general'
            elif mode != 'token':
                status = 'retained_no_comparable_native_general_price'
            elif higher and not policy:
                status = 'retained_higher_base_quote_evidence'
            elif deletable:
                status = 'redundant_card_candidate'
            else:
                status = 'retained_cost_evidence_pending'
            model.update(observed_supplier_base_quotes=observed, exact_scope_count=len(scopes),
                excluded_tier_or_inconsistent_rows=excluded, cost_evidence_status=status,
                native_unit='million_tokens' if mode == 'token' else mode,
                temporal_policy_present=policy, complete_scope=complete_scope,
                local_literal_token_rates={k: None if prices.get(f) is None else str(Decimal(str(prices[f])) * MILLION)
                    for k, f in zip(PARTS, ('input_price', 'output_price', 'cache_read_price', 'cache_write_price'))})
            card_statuses.append(status)
            row = {k: card.get(k) for k in ('target', 'target_id', 'target_name', 'slot', 'group_ids')}
            row.update(checked_at=inventory.get('checked_at'), model=name, status=status, unit=model['native_unit'],
                cost_evidence_status=status, supplier_price_points=observed,
                time_pricing=prices.get('time_pricing'), local_per_request_storage_price=prices.get('per_request_price'),
                note='当前配置与固定窗口分开；精确Key/型号/本站历史分组范围，不称精确跨站请求关联。未触发缓存仍未知；Token家族fallback不能替代原生单位通用价。')
            for k in PARTS:
                row['local_' + k] = model['local_literal_token_rates'][k]
                row['general_' + k] = general.get(k) if mode == 'token' else None
                row['supplier_' + k] = None
            rows.append(row)
        states = set(card_statuses)
        if len(states) == 1:
            card['review_status'] = next(iter(states))
        elif 'retained_higher_base_quote_evidence' in states:
            card['review_status'] = 'retained_partial_cost_evidence'
        else:
            card['review_status'] = 'retained_cost_evidence_pending'
        if card['review_status'] == 'redundant_card_candidate':
            candidates.append({k: card[k] for k in ('target', 'target_id', 'slot', 'group_ids', 'card')})
        cards.append(card)
    return {'version': 2, 'checked_at': inventory.get('checked_at'),
        'historical_window': {k: current[k] for k in ('date', 'start', 'end')},
        'scope': '全部分组及渠道价卡，包含停用及纯null目录卡；只读自动续核，不扩大六家账单采集范围。',
        'groups_count': inventory['groups_count'], 'channels_count': inventory['channels_count'],
        'cards_count': len(cards), 'distinct_models': len({r['model'] for r in rows}),
        'enterprise_118_cards': sum(c['target'] == 'group' and c['target_id'] == 118 for c in cards),
        'writes': 0, 'status': 'checked_with_evidence_gaps' if candidates or any('pending' in c['review_status'] or
            'no_comparable' in c['review_status'] for c in cards) or inventory.get('gaps') else 'checked',
        'note': '同入口自动生成全量现价卡及精确Key/型号/历史分组成本证据。缺四项可比价、映射、档位或原生单位证据则保留；候选不等于已删除，不改可用性或其它计费参数。',
        'cards': cards, 'review_rows': rows, 'counts': dict(Counter(c['review_status'] for c in cards)),
        'redundant_card_candidates': candidates, 'inherited_quote_attention': attention,
        'gaps': inventory.get('gaps', [])}
