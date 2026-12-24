"""Exact, user-confirmed tariff explanations; never a supplier/model blanket waiver."""
from datetime import datetime
from decimal import Decimal
import json
from pathlib import Path
from zoneinfo import ZoneInfo


def load():
    return json.loads(Path(__file__).with_name('pricing_policies.json').read_text())


def match(supplier, model, local, upstream, local_rates, supplier_rates, policies=None):
    at = datetime.fromisoformat(local['created_at'].replace('Z', '+00:00'))
    if at.tzinfo is None:
        return None
    day = at.astimezone(ZoneInfo('Asia/Shanghai')).date().isoformat()
    for rule in (policies if policies is not None else load())['rules']:
        if supplier != rule['supplier'] or model not in rule['models']:
            continue
        if day < rule['effective_from'] or day > rule.get('effective_until', '9999-12-31'):
            continue
        if 'group_id' in rule and local.get('group_id') != rule['group_id']:
            continue
        if 'mapping_chain' in rule and local.get('model_mapping_chain') != rule['mapping_chain']:
            continue
        if any(field in rule and row.get('long_context_billing_applied') is not rule[field]
               for field, row in (('local_long_context', local), ('supplier_long_context', upstream))):
            continue
        # Missing observed components remain unknown. A newly triggered unknown
        # policy component must be reviewed, not treated as free or waived.
        valid = True
        observed = 0
        for rates, expected in ((local_rates, rule['local_rates']), (supplier_rates, rule['supplier_rates'])):
            for value, allowed in zip(rates, expected):
                if value is None:
                    continue
                observed += 1
                if allowed is None or abs(value - Decimal(allowed)) > Decimal('.0001'):
                    valid = False
        if valid and observed:
            confirmed_at = rule.get('confirmed_at', '2026-12-23')
            return {key: rule[key] for key in ('id', 'kind', 'explanation')} | {
                'authority': 'user_confirmed_' + confirmed_at, 'effective_from': rule['effective_from']}
    return None
