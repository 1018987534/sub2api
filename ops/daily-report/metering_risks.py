"""Input/cache redistribution risks, independent of quantity tolerance.

Only explicit identifier evidence establishes a request join. Conserved-token
multisets are diagnostic candidates; they never settle counts or prove a loss.
"""
from collections import Counter, defaultdict
from datetime import datetime
import json

TOKENS = ('input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens')


def instant(value):
    result = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if result.tzinfo is None:
        raise ValueError('Timezone required for metering risk scope')
    return result


def unique(rows):
    """Do not double count replicated bills or trust conflicting bill IDs."""
    grouped = defaultdict(dict)
    for row in rows:
        if row.get('id') is not None:
            grouped[str(row['id'])][json.dumps(row, sort_keys=True, default=str)] = row
    return [next(iter(versions.values())) for versions in grouped.values() if len(versions) == 1]


def model(row, local=False):
    if local and row.get('upstream_model_mismatch') is True and row.get('upstream_response_model'):
        return row['upstream_response_model']
    return (row.get('upstream_model') if local else None) or row.get('model')


def signature(row, local=False, relaxed=False):
    # Missing classifications are unknown, not zero; image/per-request bills do
    # not participate in this token-only comparison.
    if row.get('billing_mode') not in (None, '', 'token') or row.get('image_count'):
        return None
    try:
        if any(row.get(k) is None or int(row[k]) != float(row[k]) or int(row[k]) < 0 for k in TOKENS):
            return None
        i, o, r, w = (int(row[k]) for k in TOKENS)
    except (ValueError, TypeError, OverflowError):
        return None
    name = model(row, local)
    if not name or i + r == 0:
        return None
    return (name, i + r, o, w) if relaxed else (name, i, o, r, w)


def sample(row):
    fields = ('id', 'request_id', 'created_at', 'account_id', 'model', *TOKENS, 'total_cost', 'actual_cost')
    return {k: row.get(k) for k in fields}


def build(current, bills, proof):
    output = []
    scopes = set()
    for check in proof.get('count_checks', []):
        scope = (check['origin'], check.get('account_ref'), check.get('key_id'))
        if scope in scopes:
            continue
        scopes.add(scope)
        verified = {a['account_id'] for a in proof.get('identity', [])
                    if a.get('match') in ('exact_origin_key', 'registered_gateway_key')
                    and any((k['origin'], k.get('account_ref'), k.get('key_id')) == scope for k in a.get('upstream', []))}
        accounts = set(check.get('production_accounts', [])) & verified
        if not accounts:
            continue
        start = max(instant(current['start']), instant(check.get('alignment_start', current['start'])))
        end = min(instant(current['end']), instant(check.get('alignment_end', current['end'])))
        sources = [p for p in bills.get('providers', []) if (p['origin'], p.get('account_ref')) == scope[:2]]
        supplier_ids = {str(p.get('supplier_id')) for p in sources}
        if len(supplier_ids) != 1:
            continue
        local = unique([r for r in current.get('usage', []) if r.get('account_id') in accounts
                        and start <= instant(r['created_at']) < end])
        upstream = unique([r for p in sources for r in p.get('rows', []) if r.get('api_key_id') == scope[2]
                           and start <= instant(r['created_at']) < end])
        local = [r for r in local if signature(r, True)]
        upstream = [r for r in upstream if signature(r)]
        linked_l, linked_b = set(), set()

        def finding(ls, bs, association):
            return {'code': 'INPUT_CACHE_REDISTRIBUTION', 'supplier_id': next(iter(supplier_ids)),
                    'name': sources[0].get('name'), 'origin': scope[0], 'account_ref': scope[1], 'key_id': scope[2],
                    'model': model(bs[0]), 'association': association, 'financial_risk': True,
                    'exact_request_attribution': association == 'explicit_request_id',
                    'candidate_pair_capacity': min(len(ls), len(bs)), 'ambiguous': len(ls) > 1 or len(bs) > 1,
                    'local_usage_ids': [r['id'] for r in ls], 'supplier_bill_ids': [r['id'] for r in bs],
                    'local_examples': [sample(r) for r in ls[:3]], 'supplier_examples': [sample(r) for r in bs[:3]],
                    'local_currency': 'site_coins', 'supplier_currency': sources[0].get('currency') or 'supplier_credits',
                    'expected_charge': None, 'confirmed_loss': None, 'confirmed_overcharge': False,
                    'quantity_tolerance_applies': False,
                    'warning': '输入加缓存总量守恒、分类不同；候选不等于同一请求，不抵消数量残差，不跨单位算亏损或退款。'}

        li = {str(r['id']): r for r in local}
        bi = {str(r['id']): r for r in upstream}
        edges = [(str(m.get('local_usage_id')), str(m.get('bill_id'))) for m in proof.get('exact_matches', [])
                 if (m.get('origin'), m.get('account_ref'), m.get('key_id')) == scope]
        lc, bc = Counter(a for a, _ in edges), Counter(b for _, b in edges)
        for lid, bid in edges:
            if lid not in li or bid not in bi or lc[lid] != 1 or bc[bid] != 1:
                continue
            l, b = li[lid], bi[bid]
            linked_l.add(lid); linked_b.add(bid)
            if signature(l, True, True) == signature(b, relaxed=True) and signature(l, True) != signature(b):
                output.append(finding([l], [b], 'explicit_request_id'))
        # Consume exact classifications first. Remaining multisets can expose a
        # redistribution even when two quantity residuals are below tolerance.
        local = [r for r in local if str(r['id']) not in linked_l]
        upstream = [r for r in upstream if str(r['id']) not in linked_b]
        ls, bs = Counter(signature(r, True) for r in local), Counter(signature(r) for r in upstream)
        def residual(rows, counts, local=False):
            out = []
            for row in rows:
                sig = signature(row, local)
                if counts[sig] > 0:
                    counts[sig] -= 1; out.append(row)
            return out
        lr, br = defaultdict(list), defaultdict(list)
        for r in residual(local, ls - bs, True):
            lr[signature(r, True, True)].append(r)
        for r in residual(upstream, bs - ls):
            br[signature(r, relaxed=True)].append(r)
        for sig in sorted(lr.keys() & br.keys()):
            output.append(finding(lr[sig], br[sig], 'conserved_token_multiset_candidate_not_request_join'))
    return output
