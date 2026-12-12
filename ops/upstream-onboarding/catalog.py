#!/usr/bin/env python3
"""Decimal price evidence and non-mutating upgrade-conflict checks."""
import argparse
from decimal import Decimal
import json
from pathlib import Path

RATE_KEYS = ('input', 'output', 'cache_read', 'cache_write', 'cache_write_1h', 'cache_write_12h')
BILLABLE_KEYS = ('input', 'output')


def load(path):
    return json.loads(Path(path).read_text(encoding='utf-8'), parse_float=str)


def decimal(value):
    number = Decimal(str(value))
    if not number.is_finite():
        raise ValueError('non-finite price')
    return number


def evidence(probe):
    rates = {key: set() for key in RATE_KEYS}
    rows = []
    for bill in probe.get('new_bills', []):
        for kind, token_field, cost_field in (
            ('input', 'input_tokens', 'input_cost'), ('output', 'output_tokens', 'output_cost'),
            ('cache_read', 'cache_read_tokens', 'cache_read_cost'),
            ('cache_write', 'cache_creation_tokens', 'cache_creation_cost'),
        ):
            tokens = int(bill.get(token_field) or 0)
            if tokens > 0:
                rates[kind].add(format((decimal(bill[cost_field]) / tokens * 1_000_000).normalize(), 'f'))
        total = sum((decimal(bill.get(k) or 0) for k in ('input_cost', 'output_cost', 'cache_read_cost', 'cache_creation_cost')), Decimal(0))
        actual = total * decimal(bill['rate_multiplier'])
        rows.append({'bill_id': bill['id'], 'request_id': bill.get('request_id'),
                     'expected_base': str(total), 'billed_base': str(bill['total_cost']),
                     'expected_actual': str(actual), 'billed_actual': str(bill['actual_cost']),
                     'difference': str(decimal(bill['actual_cost']) - actual)})
    checks = [check for model in probe['results'] for check in model.get('checks', [])]
    exact = sum(check.get('billing', {}).get('status') == 'exact_request_id' for check in checks)
    total_actual = sum((decimal(row['billed_actual']) for row in rows), Decimal(0))
    before, after = probe.get('balance_before'), probe.get('balance_after')
    balance_difference = decimal(before) - decimal(after) if before is not None and after is not None else None
    source_names = sorted({c.get('usage', {}).get('usage_source') for c in checks if c.get('usage', {}).get('usage_source')})
    return {'model_count': len(probe['inventory']['models']), 'model_results': len(probe['results']),
            'passed_models': sum(r.get('status') == 'passed' for r in probe['results']),
            'probe_calls': len(checks), 'passed_calls': sum(c['status'] == 'passed' for c in checks),
            'exact_bill_matches': exact, 'bill_count': len(rows), 'bills': rows,
            'observed_base_per_million': {key: sorted(value) or None for key, value in rates.items()},
            'actual_total': str(total_actual), 'currency': 'supplier_credits',
            'balance_change': None if balance_difference is None else str(balance_difference),
            'balance_ledger_verified': False,
            'balance_change_minus_test_bills': None if balance_difference is None else str(balance_difference - total_actual),
            'usage_sources': source_names, 'underlying_model_identity_verified': False,
            'complete_required_price_matrix': all(rates[key] for key in BILLABLE_KEYS),
            'acceptance_policy': {'comparison_basis': 'base_per_million', 'multipliers': 'user_managed_not_compared',
                                  'long_context': 'ignored_no_surcharge', 'cache': 'official_quote', 'cache_price_without_evidence': None},
            'ready_for_user_review': (len(probe['results']) == len(probe['inventory']['models'])
                                      and all(r.get('status') == 'passed' for r in probe['results'])
                                      and all(rates[key] for key in BILLABLE_KEYS)
                                      and bool(checks) and all(c['status'] == 'passed' for c in checks)),
            'ready_for_stage2': False,
            'reason': 'Await user review and target-group approval. Long-context and missing cache evidence are not blockers; exact end-to-end billing remains a stage-2 verification.'}


def normalized_catalog(data):
    if isinstance(data, dict):
        data = data.get('data', data.get('models', []))
    if not isinstance(data, list):
        raise ValueError('expected a model-plaza list')
    return {row['id']: row for row in data}


def price_diff(before, after):
    old, new = normalized_catalog(before), normalized_catalog(after)
    changes = []
    for model in sorted(old.keys() | new.keys()):
        a, b = old.get(model), new.get(model)
        if a is None or b is None:
            changes.append({'model': model, 'kind': 'added' if a is None else 'removed'})
            continue
        def tiers(row):
            values = row.get('tiers', row.get('default_tiers', []))
            return [{**{k: tier.get(k, 0) for k in ('min_tokens', 'max_tokens')},
                     **{k: format(decimal(tier[k]).normalize(), 'f') if tier.get(k) is not None else None for k in RATE_KEYS}}
                    for tier in values]
        if tiers(a) != tiers(b):
            changes.append({'model': model, 'kind': 'billable_price_changed', 'before': tiers(a), 'after': tiers(b)})
    return {'status': 'requires_user_confirmation' if changes else 'unchanged',
            'overwrite_performed': False, 'changes': changes}


def validate_alignment(upstream_rates, plaza_rates, multiplier=None):
    """Compare base prices only; legacy multiplier input is intentionally unused."""
    compared = (*BILLABLE_KEYS, *(key for key in RATE_KEYS if key not in BILLABLE_KEYS and upstream_rates.get(key) is not None))
    missing = [key for key in compared if upstream_rates.get(key) is None or plaza_rates.get(key) is None]
    differences = {} if missing else {
        key: str(decimal(plaza_rates[key]) - decimal(upstream_rates[key])) for key in compared
    }
    return {'aligned': not missing and all(decimal(v) == 0 for v in differences.values()),
            'missing_fields': missing, 'differences': differences,
            'comparison_basis': 'base_per_million', 'multipliers': 'user_managed_not_compared',
            'site_cache_prices': {key: None if plaza_rates.get(key) is None else str(decimal(plaza_rates[key]))
                                  for key in RATE_KEYS if key not in BILLABLE_KEYS},
            'cache_price_source': 'official_quote_or_user_confirmed', 'long_context_surcharge': '0'}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest='command', required=True)
    report = sub.add_parser('evidence'); report.add_argument('probe')
    diff = sub.add_parser('diff'); diff.add_argument('before'); diff.add_argument('after')
    align = sub.add_parser('align'); align.add_argument('input', help='JSON with upstream/plaza base prices; optional legacy multiplier is ignored')
    parser.add_argument('--output')
    args = parser.parse_args()
    if args.command == 'evidence': result = evidence(load(args.probe))
    elif args.command == 'diff': result = price_diff(load(args.before), load(args.after))
    else:
        data = load(args.input); result = validate_alignment(data['upstream'], data['plaza'], data.get('multiplier'))
    output = json.dumps(result, ensure_ascii=False, indent=2) + '\n'
    if args.output: Path(args.output).write_text(output, encoding='utf-8')
    print(output, end='')
    if args.command == 'diff' and result['changes']: return 3
    if args.command == 'align' and not result['aligned']: return 4
    return 0


if __name__ == '__main__':
    raise SystemExit(main())
