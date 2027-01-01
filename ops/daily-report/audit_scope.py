"""Read-only diagnostic views; retired sources never re-enter through caches."""
from urllib.parse import urlsplit
from collections import Counter


def apply_account_metadata(current, metadata):
    if metadata.get('source') != 'production_admin_api' or not metadata.get('observed_at'):
        raise ValueError('Current account scope requires verified production metadata')
    accounts = {a['id']: a for a in metadata.get('accounts', [])}
    fields = ('status', 'schedulable', 'deleted_at', 'group_ids', 'updated_at',
              'auto_pause_on_expired', 'expires_at', 'rate_limit_reset_at',
              'overload_until', 'temp_unschedulable_until')
    old_groups = {g['id']: g for g in current.get('groups', [])}
    return {**current, 'groups': [{**old_groups.get(g['id'], {}), **g} for g in metadata['groups']], 'account_scope_observed_at': metadata['observed_at'],
        'accounts': [{**a, **{k: accounts[a['id']].get(k) for k in fields}} if a['id'] in accounts else
                     {**a, 'status': 'missing_from_current_runtime', 'schedulable': False, 'group_ids': []}
                     for a in current.get('accounts', [])]}


def account_exclusion(account, groups):
    if account.get('deleted_at'):
        return 'deleted'
    if account.get('status') != 'active' or account.get('schedulable') is not True:
        return 'not_enabled_for_scheduling'
    if 'group_ids' not in account:
        return 'group_binding_not_read'
    if not set(account.get('group_ids') or []).intersection(groups):
        return 'no_active_customer_group'
    return None


def origin(value):
    p = urlsplit(value or '')
    return p.scheme + '://' + p.netloc if p.scheme in ('http', 'https') and p.netloc else None


def view(current, config):
    excluded = {origin(x) for x in config.get('excluded_origins', [])}
    retired = {a['id'] for a in current.get('accounts', []) if origin(a.get('base_origin')) in excluded}
    if config.get('account_scope') == 'enabled_customer_routable':
        active_groups = {g['id'] for g in current.get('groups', []) if g.get('status') == 'active' and not g.get('deleted_at')}
        reasons = {a['id']: account_exclusion(a, active_groups) for a in current.get('accounts', [])}
        eligible = {a['id'] for a in current.get('accounts', []) if not reasons[a['id']] and a['id'] not in retired}
        selected = [a for a in current.get('accounts', []) if a['id'] in eligible]
        group_ids = set().union(*(set(a.get('group_ids') or []) for a in selected)) & active_groups if selected else set()
        account_groups = {a['id']: set(a.get('group_ids') or []) & active_groups for a in selected}
        usage = [r for r in current.get('usage', []) if r.get('group_id') in account_groups.get(r.get('account_id'), set())]
        errors = [{**r, 'attempts': [a for a in r.get('attempts') or [] if a.get('account_id') in eligible]}
            for r in current.get('errors', []) if r.get('group_id') in group_ids and
            (r.get('account_id') in eligible or any(a.get('account_id') in eligible for a in r.get('attempts') or []))]
        scope = current.get('detection_scope') or {'policy': 'enabled_customer_routable',
            'observed_at': current.get('account_scope_observed_at') or current.get('collected_at'),
            'accounts_before': len(current.get('accounts', [])), 'eligible_accounts': sorted(eligible),
            'excluded_accounts': [{'account_id': aid, 'reason': reason} for aid, reason in reasons.items() if reason],
            'exclusion_counts': dict(Counter(reason for reason in reasons.values() if reason)),
            'usage_before': len(current.get('usage', [])), 'usage_in_scope': len(usage),
            'note': '只检测启用、允许调度且关联启用分组的账号。临时限流/冷却仍是已启用账号的运行状态，不把故障账号从巡检静默抹掉；停用、关闭调度和无启用分组不列价格待核。核价只用实际账单，未发生费项不猜价。'}
        return {**current, 'accounts': selected, 'usage': usage, 'errors': errors,
            'groups': [g for g in current.get('groups', []) if g['id'] in group_ids], 'detection_scope': scope}
    return {**current, 'accounts': [a for a in current.get('accounts', []) if a['id'] not in retired],
        'usage': [r for r in current.get('usage', []) if r.get('account_id') not in retired],
        'errors': [{**r, 'attempts': [a for a in r.get('attempts') or [] if a.get('account_id') not in retired]}
            for r in current.get('errors', []) if r.get('account_id') not in retired]}


def watch_view(watch, active_origins, account_ids=None, group_ids=None):
    active = {origin(x) for x in active_origins}
    result = dict(watch)
    for key in ('directories', 'probes', 'gaps', 'catalogue_results'):
        result[key] = [r for r in watch.get(key, []) if not r.get('origin') or origin(r['origin']) in active]
        if account_ids is not None and key != 'gaps':
            result[key] = [{**r, 'local_accounts': sorted(set(r.get('local_accounts') or []).intersection(account_ids))}
                for r in result[key] if set(r.get('local_accounts') or []).intersection(account_ids)]
    result['observed_cost_by_origin'] = {k: v for k, v in watch.get('observed_cost_by_origin', {}).items() if origin(k) in active}
    # Never reset the historical dispatch/budget counters when retiring a source.
    result['scope_note'] = '目录与探测展示仅保留现行核查来源；历史派发额度不重置，未知请求不重发。'
    if group_ids is not None:
        general = watch.get('general_price_watch')
        if general and 'results' in general:
            rows = [r for r in general['results'] if r.get('group_id') in group_ids]
            alerts = [r for r in rows if r.get('status') == 'high_attention']
            pending = [r for r in rows if r.get('status') == 'unverified' or r.get('unknown_components')]
            result['general_price_watch'] = {**general, 'results': rows, 'alerts': alerts, 'unverified': pending,
                'total_configurations': len(rows), 'high_attention_count': len(alerts), 'unverified_count': len(pending),
                'status': 'checked_with_gaps' if pending else 'checked'}
        inventory = watch.get('general_preference_inventory')
        if inventory:
            result['general_preference_inventory'] = {**inventory, 'cards': [r for r in inventory.get('cards', [])
                if set(r.get('group_ids') or []).intersection(group_ids)],
                'gaps': [r for r in inventory.get('gaps', []) if r.get('target') != 'group' or r.get('target_id') in group_ids]}
    return result


def bill_only_watch(watch):
    fields = {'local_quotes', 'model_quotes', 'comparisons', 'effective_quotes', 'effective_billing_model'}
    result = {**watch, 'pricing_evidence': 'actual_bills_only'}
    for name in ('probes', 'catalogue_results'):
        result[name] = [{k: v for k, v in r.items() if k not in fields} for r in watch.get(name, [])]
    return result


def bills_view(bills, current, proof):
    eligible = {a['id'] for a in current.get('accounts', [])}
    origins = {origin(a.get('base_origin')) for a in current.get('accounts', [])}
    scopes = {}
    for identity in proof.get('identity', []):
        if identity.get('account_id') not in eligible or identity.get('match') not in ('exact_origin_key', 'registered_gateway_key'):
            continue
        for up in identity.get('upstream', []):
            scopes.setdefault((up['origin'], up.get('account_ref')), set()).add(up['key_id'])
    verified_origins = {key[0] for key in scopes}
    origins.update(verified_origins)
    providers = []
    for provider in bills.get('providers', []):
        key = (provider['origin'], provider.get('account_ref'))
        if provider['origin'] not in origins or (key not in scopes and provider['origin'] in verified_origins):
            continue
        providers.append({**provider, 'rows': [b for b in provider.get('rows', []) if b.get('api_key_id') in scopes.get(key, set())]})
    return {**bills, 'providers': providers}
