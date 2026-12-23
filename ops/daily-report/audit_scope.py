"""Read-only diagnostic views; retired sources never re-enter through caches."""
from urllib.parse import urlsplit


def origin(value):
    p = urlsplit(value or '')
    return p.scheme + '://' + p.netloc if p.scheme in ('http', 'https') and p.netloc else None


def view(current, config):
    excluded = {origin(x) for x in config.get('excluded_origins', [])}
    retired = {a['id'] for a in current.get('accounts', []) if origin(a.get('base_origin')) in excluded}
    return {**current, 'accounts': [a for a in current.get('accounts', []) if a['id'] not in retired],
        'usage': [r for r in current.get('usage', []) if r.get('account_id') not in retired],
        'errors': [{**r, 'attempts': [a for a in r.get('attempts') or [] if a.get('account_id') not in retired]}
            for r in current.get('errors', []) if r.get('account_id') not in retired]}


def watch_view(watch, active_origins):
    active = {origin(x) for x in active_origins}
    result = dict(watch)
    for key in ('directories', 'probes', 'gaps', 'catalogue_results'):
        result[key] = [r for r in watch.get(key, []) if not r.get('origin') or origin(r['origin']) in active]
    result['observed_cost_by_origin'] = {k: v for k, v in watch.get('observed_cost_by_origin', {}).items() if origin(k) in active}
    # Never reset the historical dispatch/budget counters when retiring a source.
    result['scope_note'] = '目录与探测展示仅保留现行核查来源；历史派发额度不重置，未知请求不重发。'
    return result
