"""Multiplier-free comparisons and a fixed task-oriented internal report.

Verified origin/account/key scopes precede metering comparisons. Equal metering
is a quote comparison, never a request join or a claim about actual money lost.
"""
from collections import Counter, defaultdict
from datetime import datetime
from decimal import Decimal, InvalidOperation
from html import escape
import json
import model_watch
import pricing_policy
import output_quality
import account_review
import account_capability
import audit_scope
from zoneinfo import ZoneInfo

PARTS = (('输入', 'input_tokens', 'input_cost'), ('输出', 'output_tokens', 'output_cost'),
         ('缓存读', 'cache_read_tokens', 'cache_read_cost'), ('缓存写', 'cache_creation_tokens', 'cache_creation_cost'))
ZERO = Decimal(0)
TOL = Decimal('0.00000002')
NAMES = {'哈基米biu': '哈基米', '小白 API': '小白', 'TNTAPI': 'TNT',
         'CCCX 中转站': 'CCCX', '黄桃': '黄桃（HT）', '聪明 AI': '聪明AI'}
REPORT_TITLE = '稳定性检测'
TASKS = (('account-capability', '账号对话表现评分'), ('price', '模型基础单价检测'),
         ('fee', '基础费用核对'), ('routing', '调度与调用异常巡检'),
         ('catalogue', '新型号发现与验证'), ('plaza', '模型广场展示维护'),
         ('preference', '冗余定制定价检查'), ('general-price', '低于通用价监测'))


def dec(value):
    return Decimal(str(value))


def stamp(value):
    parsed = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if parsed.tzinfo is None:
        raise ValueError('A comparison timestamp must include its timezone')
    return parsed


def number(value):
    if value is None:
        return '—'
    return format(dec(value).normalize(), 'f')


def beijing_time(value):
    return stamp(value).astimezone(ZoneInfo('Asia/Shanghai')).strftime('%Y-%m-%d %H:%M:%S') if value else '未记录'


def signature(row, local=False):
    if row.get('billing_mode') not in (None, '', 'token') or row.get('image_count'):
        return None
    name = (row.get('upstream_model') if local else None) or row.get('model')
    try:
        counts = tuple(int(row[token]) for _, token, _ in PARTS)
        if not name or any(dec(row[token]) != count or count < 0 for count, (_, token, _) in zip(counts, PARTS)):
            return None
    except (KeyError, ValueError, TypeError, InvalidOperation):
        return None
    # Zero-token search/media/per-call fees are not token-price observations.
    return (name, *counts) if sum(counts) else None


def units(row):
    return tuple((dec(row[cost]) / dec(row[token]) * 1000000).quantize(Decimal('.00001'))
                 if row.get(token) and row.get(cost) is not None else None
                 for _, token, cost in PARTS)


def token_base(row):
    if row.get('total_cost') is None or any(row.get(cost) is None for _, _, cost in PARTS):
        return None
    computed = sum((dec(row[cost]) for _, _, cost in PARTS), ZERO)
    return computed if abs(computed - dec(row['total_cost'])) <= TOL else None


def same_units(left, right):
    return all(a is None or b is None or abs(a - b) <= Decimal('.0001') for a, b in zip(left, right))


def actual_unit_reference(local, rows):
    """Uniform actual tariffs can verify units, never an unmatched total fee.

    Stay within one already-verified Key/window/model, one supplier group and
    explicitly recorded context/tier. Every locally used component must have
    one observed rate; no interpolation, catalogue price or request join.
    """
    context = local.get('long_context_billing_applied')
    if not isinstance(context, bool):
        return None
    def tier(row):
        value = row.get('service_tier')
        return 'standard' if value in (None, '', 'default', 'standard') else value
    model = local.get('upstream_model') or local.get('model')
    candidates = [r for r in rows if r.get('model') == model and signature(r)
                  and r.get('long_context_billing_applied') is context and tier(r) == tier(local)]
    if (not candidates or len({r.get('group_id') for r in candidates}) != 1
            or any(token_base(r) is None for r in candidates)):
        return None
    rates = []
    for i, (_, token, _) in enumerate(PARTS):
        if not local.get(token):
            rates.append(None)
            continue
        observed = {units(r)[i] for r in candidates if r.get(token)}
        if None in observed or len(observed) != 1:
            return None
        rates.append(next(iter(observed)))
    return tuple(rates), candidates


def unique(rows):
    grouped = defaultdict(dict)
    for row in rows:
        if row.get('id') is not None:
            grouped[str(row['id'])][json.dumps(row, sort_keys=True, default=str)] = row
    return [next(iter(versions.values())) for versions in grouped.values() if len(versions) == 1]


def sample(row):
    fields = ('id', 'created_at', 'model', 'requested_model', 'upstream_model', 'upstream_response_model',
              'model_mapping_chain', 'service_tier', 'long_context_billing_applied', 'group_id',
              'input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens', 'total_cost')
    return {key: row.get(key) for key in fields}


def reason(local, upstream):
    if local.get('long_context_billing_applied'):
        return '长上下文档位不同：本站采用高档，对方该样本仍为普通档。'
    if local.get('model_mapping_chain'):
        return '存在型号映射：' + local['model_mapping_chain'] + '；本站报价与对方记录不同。'
    tier = upstream.get('service_tier')
    if tier not in (None, '', 'default', 'standard'):
        return '对方实际账单档位为' + str(tier) + '；按实际分项列出单价差，不据此认定错计。'
    if str(local.get('model', '')).startswith('deepseek'):
        if local.get('model', '').endswith('-1214'):
            return '版本型号与同组主型号报价不同，需核对别名漏配与通用回退价。'
        return '两侧基础报价不同，需区分固定价和峰谷价口径。'
    return '两侧实际账单保存的基础单价不同；数值差不等于已确认错计。'


def build(current, bills, proof, components, errors, metering=(), watch=None):
    policies = pricing_policy.load()
    groups = {g['id']: g.get('name', str(g['id'])) for g in current.get('groups', [])}
    usage = [{**row, **components.get(row['id'], {})} for row in current.get('usage', [])]
    by_account = defaultdict(list)
    for row in usage:
        by_account[row.get('account_id')].append(row)
    sources = defaultdict(list)
    supplier_for_origin = {}
    for provider in bills.get('providers', []):
        sources[(provider['origin'], provider.get('account_ref'))].append(provider)
        supplier_for_origin[provider['origin']] = NAMES.get(provider.get('name'), provider.get('name'))
    findings, missing, ambiguous = {}, {}, Counter()
    unit_only = []
    checked, comparable, scopes, upstream_checked = set(), set(), set(), set()
    for check in proof.get('count_checks', []):
        scope = (check['origin'], check.get('account_ref'), check.get('key_id'))
        if scope in scopes:
            continue
        scopes.add(scope)
        verified = {entry['account_id'] for entry in proof.get('identity', [])
                    if entry.get('match') in ('exact_origin_key', 'registered_gateway_key')
                    and any((k['origin'], k.get('account_ref'), k.get('key_id')) == scope for k in entry.get('upstream', []))}
        accounts = verified.intersection(check.get('production_accounts', []))
        providers = sources[scope[:2]]
        if not accounts or not providers:
            continue
        name = supplier_for_origin[scope[0]]
        # Count residuals use the retained-log overlap. Price evidence instead
        # uses the actual bill window: the local ledger can be committed a few
        # milliseconds after the supplier's final row without losing its quote.
        start = max(stamp(current['start']), stamp(bills.get('start', current['start'])))
        end = min(stamp(current['end']), stamp(bills.get('end', current['end'])))
        if start >= end:
            continue
        index = defaultdict(list)
        scope_rows = unique([u for provider in providers for u in provider.get('rows', [])
                             if u.get('api_key_id') == scope[2] and start <= stamp(u['created_at']) < end])
        for row in scope_rows:
            sig = signature(row)
            if sig:
                upstream_checked.add((scope[0], scope[1], str(row['id'])))
                if token_base(row) is not None:
                    index[sig].append(row)
        exact = {str(e['local_usage_id']): str(e['bill_id']) for e in proof.get('exact_matches', [])
                 if (e['origin'], e.get('account_ref'), e.get('key_id')) == scope
                 and e.get('evidence') == 'persisted_exact_request_id'}
        for row in unique([r for aid in accounts for r in by_account[aid]
                           if start <= stamp(r['created_at']) < end and signature(r, True)]):
            identity = (scope, row['id'])
            checked.add(identity)
            model = row.get('model')
            if token_base(row) is None:
                key = (name, model, 'incomplete_or_inconsistent_components')
                missing.setdefault(key, {'supplier': name, 'model': model, 'reason': key[2], 'local_ids': set()})['local_ids'].add(row['id'])
                continue
            candidates = index.get(signature(row, True), [])
            if not candidates:
                reference = actual_unit_reference(row, scope_rows)
                if reference:
                    up, references = reference
                    own = units(row)
                    unit_only.append({'supplier': name, 'model': model, 'local_usage_id': row['id'],
                        'origin': scope[0], 'account_ref': scope[1], 'key_id': scope[2],
                        'local_units': [str(v) if v is not None else None for v in own],
                        'supplier_units': [str(v) if v is not None else None for v in up],
                        'unit_difference': not same_units(own, up),
                        'supplier_reference_ids': sorted(r['id'] for r in references),
                        'local': sample(row), 'base_fee_compared': False,
                        'association': 'same_key_model_tier_actual_units_not_request_join'})
                    continue
            linked = [u for u in candidates if str(u['id']) == exact.get(str(row['id']))]
            if linked:
                candidates = linked
            quote_groups = defaultdict(list)
            for other in candidates:
                quote_groups[(units(other), token_base(other))].append(other)
            if len(quote_groups) != 1:
                code = 'ambiguous_quote' if quote_groups else 'no_same_metering_reference'
                key = (name, model, code)
                missing.setdefault(key, {'supplier': name, 'model': model, 'reason': code, 'local_ids': set()})['local_ids'].add(row['id'])
                ambiguous[code] += 1
                continue
            (up, base), other_rows = next(iter(quote_groups.items()))
            other = other_rows[0]
            own = units(row)
            comparable.add(identity)
            mismatch = not same_units(own, up)
            gap = token_base(row) - base
            if not mismatch and abs(gap) <= TOL:
                continue
            policy = pricing_policy.match(name, model, row, other, own, up, policies)
            why = policy['explanation'] if policy else reason(row, other)
            key = (name, model, row.get('group_id'), why)
            item = findings.setdefault(key, {'supplier': name, 'model': model, 'group_id': row.get('group_id'),
                'group': groups.get(row.get('group_id')), 'reason': why, 'policy': policy, 'unit_difference': False,
                'base_fee_difference': False, 'local_ids': set(), 'supplier_ids': set(), 'exact_local_ids': set(),
                'local_units': [set() for _ in PARTS], 'supplier_units': [set() for _ in PARTS], 'examples': []})
            item['unit_difference'] |= mismatch
            item['base_fee_difference'] |= abs(gap) > TOL
            item['local_ids'].add(row['id'])
            item['supplier_ids'].update((scope[0], scope[1], str(u['id'])) for u in other_rows)
            if linked:
                item['exact_local_ids'].add(row['id'])
            for i, (left, right) in enumerate(zip(own, up)):
                if left is not None: item['local_units'][i].add(left)
                if right is not None: item['supplier_units'][i].add(right)
            item['examples'].append({'local': sample(row), 'supplier': sample(other),
                'local_base': str(token_base(row)), 'supplier_base': str(base), 'base_numeric_difference': str(gap),
                'association': 'exact_request_id' if linked else 'same_metering_quote_not_exact_request'})
    # A failed ownership/count prerequisite is missing evidence, not zero
    # differences. Preserve every in-window token model that was never scoped.
    checked_ids = {identity[1] for identity in checked}
    verified_accounts = {entry['account_id'] for entry in proof.get('identity', [])
                         if entry.get('match') in ('exact_origin_key', 'registered_gateway_key')}
    account_origins = {a['id']: a.get('base_origin') for a in current.get('accounts', [])}
    unscoped = 0
    for row in unique(usage):
        source = account_origins.get(row.get('account_id'))
        if source not in supplier_for_origin or row['id'] in checked_ids or not signature(row, True):
            continue
        if not stamp(current['start']) <= stamp(row['created_at']) < stamp(current['end']):
            continue
        code = 'key_identity_unverified' if row.get('account_id') not in verified_accounts else 'bill_scope_unverified'
        verified_scopes = {(k['origin'], k.get('account_ref')) for entry in proof.get('identity', [])
            if entry['account_id'] == row.get('account_id') and entry.get('match') in ('exact_origin_key', 'registered_gateway_key')
            for k in entry.get('upstream', [])}
        if any((p['origin'], p.get('account_ref')) in verified_scopes and
               p.get('reason') == 'CLOUDFLARE_ACCESS_BLOCKED' for p in bills.get('providers', [])):
            code = 'bill_access_blocked'
        name = supplier_for_origin[source]
        key = (name, row.get('model'), code)
        missing.setdefault(key, {'supplier': name, 'model': row.get('model'), 'reason': code, 'local_ids': set()})['local_ids'].add(row['id'])
        ambiguous[code] += 1
        unscoped += 1
    output = []
    for item in findings.values():
        for side in ('local_units', 'supplier_units'):
            item[side] = [[str(x) for x in sorted(values)] for values in item[side]]
        item['local_record_ids'] = sorted(item['local_ids'])
        item['supplier_record_refs'] = sorted(item['supplier_ids'])
        item.update(local_rows=len(item.pop('local_ids')), supplier_reference_rows=len(item.pop('supplier_ids')),
                    exact_request_rows=len(item.pop('exact_local_ids')))
        item['examples'].sort(key=lambda e: abs(dec(e['base_numeric_difference'])), reverse=True)
        item['sample'] = item['examples'][0]
        output.append(item)
    output.sort(key=lambda i: (not i['model'].endswith('-1214'), -i['local_rows'], i['supplier'], i['model']))
    risk_rows = []
    for risk in metering:
        if not risk.get('local_examples') or not risk.get('supplier_examples'):
            continue
        left, right = risk['local_examples'][0], risk['supplier_examples'][0]
        risk_rows.append({'supplier': NAMES.get(risk.get('name'), risk.get('name')), 'model': risk['model'],
            'local_rows': len(set(risk.get('local_usage_ids', []))),
            'supplier_reference_rows': len(set(risk.get('supplier_bill_ids', []))),
            'sample': {'local': sample(left), 'supplier': sample(right), 'local_base': left['total_cost'],
                'supplier_base': right['total_cost'],
                'base_numeric_difference': str(dec(left['total_cost']) - dec(right['total_cost']))},
            'exact_request_rows': int(bool(risk.get('exact_request_attribution'))),
            'reason': '普通输入被记为缓存；属于分类变化候选，无跨站请求号证明，不认定同笔损失。'})
    accounts = {a['id']: a for a in current.get('accounts', [])}
    suppliers = {str(s['id']): NAMES.get(s.get('name'), s.get('name')) for s in current.get('suppliers', [])}
    routing = {}
    local_failure = Counter()
    for row in errors.get('error_evidence', []):
        if row['outcome'] not in ('final_failure', 'recovered'):
            continue
        account = accounts.get(row.get('account_id'), {})
        if account.get('base_origin') and account.get('base_origin') not in supplier_for_origin:
            continue
        supplier = supplier_for_origin.get(account.get('base_origin'))
        if row.get('owner') in ('local', 'client') or not supplier:
            if row['outcome'] == 'final_failure': local_failure[row.get('model') or '未知型号'] += 1
            continue
        group_id = row.get('group_id')
        group = row.get('group') or groups.get(group_id)
        if group_id is None:
            group_id = next((gid for gid, name in groups.items() if name == group), None)
        key = (supplier, row.get('model') or '未知型号', group_id, group)
        item = routing.setdefault(key, {'supplier': supplier, 'model': key[1], 'final_failure': 0,
            'group_id': group_id, 'group': group, 'recovered': 0, 'causes': Counter(), 'samples': []})
        item[row['outcome']] += 1
        item['causes'][row['code']] += 1
        if len(item['samples']) < 2:
            item['samples'].append({k: row.get(k) for k in ('request_id', 'created_at', 'code', 'status_code', 'upstream_status_code', 'group', 'reason', 'bug_assessment')})
    ranked = sorted(routing.values(), key=lambda r: (-r['final_failure'], -r['recovered'], r['supplier']))
    for row in ranked:
        row['causes'] = dict(row['causes'])
    report = {'version': 2, 'window': {k: current[k] for k in ('date', 'start', 'end')},
        'detection_scope': current.get('detection_scope', {}),
        'billing_followup': proof.get('billing_followup', {}),
        'general_price_watch': (watch or {}).get('general_price_watch', {'status': 'not_recorded', 'alerts': [], 'unverified': []}),
        'expected_pricing_differences': [r for r in output if r.get('policy')],
        'pricing_policy_authority': policies['authority'],
        'output_quality': output_quality.managed_by_system(current),
        'model_catalogue': model_watch.compare(current, audit_scope.watch_view(watch or {}, supplier_for_origin), supplier_for_origin),
        'price_differences': [r for r in output if r['unit_difference'] and not r.get('policy')],
        'unit_only_observations': unit_only,
        'base_fee_differences': [r for r in output if r['base_fee_difference'] and not r.get('policy')], 'classification_risks': risk_rows,
        'routing': ranked, 'routing_high': [r for r in ranked if r['final_failure'] >= 20 or r['recovered'] >= 20],
        'local_failures_not_attributed_to_supplier': dict(local_failure),
        'unverified': [{**{k: v for k, v in x.items() if k != 'local_ids'}, 'local_rows': len(x['local_ids'])} for x in missing.values()],
        'coverage': {'local_token_rows_checked': len(checked), 'local_rows_with_unambiguous_quote': len(comparable),
            'local_rows_with_verified_unit_quote': len(comparable) + len(unit_only),
            'unit_only_rows_without_same_metering_fee_reference': len(unit_only),
            'supplier_token_rows_in_verified_scopes': len(upstream_checked), 'unverified_counts': dict(ambiguous),
            'local_token_rows_without_verified_scope': unscoped},
        'scope_note': '覆盖全部已用型号，不依赖旧异常清单；只用已核实来源/Key和同窗口。对照条数不是精确请求配对或实际损失。'}
    report['account_review'] = account_review.build(current, supplier_for_origin, report['output_quality'], errors, report)
    return report


def table(headers, rows):
    return '<table><thead><tr>' + ''.join('<th>' + escape(str(v)) + '</th>' for v in headers) + '</tr></thead><tbody>' + ''.join(
        '<tr>' + ''.join('<td>' + escape(str(v)).replace('\n', '<br>') + '</td>' for v in row) + '</tr>' for row in rows) + '</tbody></table>'


def price_text(values):
    return ' / '.join('、'.join(number(v) for v in observed) or '—' for observed in values)


def configured_price_text(values):
    return ' / '.join(number(values[k]) if values.get(k) is not None else '—'
                      for k in ('input', 'output', 'cache_read', 'cache_write'))


def totals_text(rows):
    local = {v for r in rows for v in r.get('local_record_ids', [])}
    supplier = {tuple(v) for r in rows for v in r.get('supplier_record_refs', [])}
    return ('共' + str(len({r['supplier'] for r in rows})) + '家、' + str(len({r['model'] for r in rows})) +
            '个型号；本站差异' + str(len(local)) + '条，上游对照' + str(len(supplier)) + '条。')


def plaza_html(catalogue):
    body = ''
    if catalogue['status'] != 'checked':
        return body + '<p>模型广场未完成实时读取，不能认定没有漏展示。原因：' + escape(catalogue.get('reason', '待核实')) + '。</p>'
    c = catalogue['counts']
    if catalogue.get('autofill'):
        filled = catalogue['autofill']
        body += '<p><strong>本次自动新增或补齐' + str(filled['applied_count']) + '个展示项，广场型号' + str(filled['before_count']) + '→' + str(filled['after_count']) + '。</strong>只补展示，实际计费配置保持不变。</p>'
        if filled.get('display_outcomes'):
            labels = [('added_models', '本次新增展示'), ('extended_models', '本次补齐展示'),
                ('preserved_hidden_models', '保留用户隐藏'), ('unknown_price_models', '无明确展示价（显示—）'),
                ('remaining_models', '仍待展示'), ('review_models', '补录失败或待核')]
            body += table(['展示结果', '型号数量', '具体型号'],
                [[label, len(filled['display_outcomes'].get(key, [])), '、'.join(filled['display_outcomes'].get(key, [])) or '—']
                 for key, label in labels])
        if filled.get('issues'):
            body += '<p>另有' + str(len(filled['issues'])) + '项补录需要核实，未当作已补齐。</p>'
    body += '<p>固定窗口成功请求中，<strong>' + str(c['missing_models']) + '个型号未在适用广场价表展示，涉及' + str(c['missing_successful_requests']) + '次成功调用</strong>。</p>'
    body += '<p>广场读取时间：' + escape(beijing_time(catalogue['plaza_checked_at'])) + '（北京时间）。这是当前广场，不是历史广场快照。</p>'
    reasons = {'model_absent': '广场没有此精确型号', 'no_rendered_price_row': '有目录项但没有可展示价行', 'group_offer_missing': '只有其他分组展示价'}
    body += table(['供应商', '未展示型号', '成功次数', '本站分组及次数', '展示差别'],
        [[r['supplier'], r['model'], r['successful_requests'], '、'.join(g + ' ' + str(n) for g, n in r['groups'].items()), reasons[r['reason']]]
         for r in catalogue['missing_successful_models']]) if catalogue['missing_successful_models'] else '<p>本次核查的成功调用型号均已展示，没有剩余漏项。</p>'
    return body + '<p>广场仅为展示，不是计费凭证；保留手工价和显式隐藏，分组简介为空，来源信息仅留内部。</p>'


def catalogue_html(catalogue):
    body = ''
    if catalogue.get('pricing_evidence') == 'actual_bills_only':
        rows = catalogue.get('catalogue_results', [])
        body += '<p>本项只盘点当前可路由账号的型号目录；核价只使用真实业务账单，不为补价发起收费探测。未调用型号、未触发缓存和停用账号不列为价格异常。</p>'
        body += '<p>保留' + str(len(rows)) + '个账号/供应商分组/型号目录组合；其中有历史实际账单证据' + str(sum(bool(r.get('historical_billed') or r.get('bill')) for r in rows)) + '个。目录并不证明当期已调用，当前报告的真实账单核价见“模型基础单价检测”和“基础费用核对”。</p>'
        if catalogue.get('directory_gaps'):
            body += '<p>只读目录读取仍有' + str(len(catalogue['directory_gaps'])) + '项具体缺口，不作为价格待核，也不绕过权限。</p>'
        return body + '<p><a href="model-catalogue.csv">当前范围目录附件</a></p>'
    if catalogue['status'] != 'checked':
        body += '<p>广场读取未完成；目录与已取得的实测结果仍独立列出，不因另一任务受阻而省略。不能认定型号均已核实。</p>'
    results = catalogue.get('catalogue_results', [])
    c = {'supplier_group_catalogue_models': len(results) if results else '未记录',
         'probed_models': sum(bool(r.get('checks')) for r in catalogue.get('new_models', [])),
         'catalogue_result_rows': len(results),
         'exact_bill_verified_models': sum(r.get('status') == 'verified' for r in results),
         'historical_billed_models': sum(r.get('status') == 'historical_billed' for r in results),
         **catalogue.get('counts', {})}
    executed = catalogue.get('executed_requests')
    body += '<p>目录盘点共' + str(c['supplier_group_catalogue_models']) + '个供应商/分组/型号组合；累计' + str(c['probed_models']) + '个队列组合有实测记录，' + ('本期新增真实调用' + str(executed) + '次。' if executed is not None else '本期派发次数未记录。') + '首次发现不等于供应商今天刚上新。</p>'
    if c.get('catalogue_result_rows'):
        body += '<p>完整目录保留' + str(c['catalogue_result_rows']) + '行结果：其中' + str(c['exact_bill_verified_models']) + '个已通过真实调用精确验账，另' + str(c.get('historical_billed_models',0)) + '个已有历史账单、但不冒称四项单价均已实测。<a href="model-catalogue.csv">全型号结果附件</a>保留已验、首次盘点、后续新增和待验状态；缓存未触发仍未知。</p>'
    rows = []; pending = Counter()
    run_start = catalogue.get('catalogue_checked_at')
    def current_check(check):
        return bool(check.get('started_at')) and (not run_start or stamp(check['started_at']) >= stamp(run_start))
    probe_times = [check['started_at'] for r in catalogue['new_models'] for check in r.get('checks', []) if current_check(check)]
    if probe_times:
        body += '<p>真实探测时间：' + beijing_time(min(probe_times)) + '—' + beijing_time(max(probe_times)) + '（北京时间）。实验另计，不混进前述历史核账。</p>'
    labels = {'verified': '调用成功且账单精确关联', 'call_failed_billed': '调用未通过但已查到账单', 'call_failed': '调用失败', 'bill_pending': '账单待确认', 'bill_unverified': '未取得精确账单', 'budget_pending': '达到观察额度，等待后续批次', 'billing_paused': '前次账单未核清，暂停后续测试', 'protocol_adapter_required': '协议尚未实测', 'outcome_unknown_no_retry': '结果未知，不重发'}
    states = catalogue.get('catalogue_status_counts', {})
    if states:
        body += '<p>目录状态：' + escape('；'.join(labels.get(key, {'historical_billed': '已有历史账单'}.get(key, key)) + str(value) + '项' for key, value in sorted(states.items()))) + '。全量逐项结果留附件。</p>'
    novelty = catalogue.get('novelty_counts', {})
    if novelty:
        novelty_labels = {'new_since_previous_catalogue': '后续真正新增', 'initial_inventory_unverified': '首次盘点遗留', 'unverified_backlog': '既有队列', 'unrecorded': '发现类别未记录'}
        body += '<p>本期队列来源：' + escape('；'.join(novelty_labels.get(key, key) + str(value) + '个组合' for key, value in sorted(novelty.items()))) + '。</p>'
    if catalogue.get('observed_probe_costs'):
        body += '<p>本期查实的探测账面费用：' + escape('；'.join(row['supplier'] + ' ' + number(row['amount']) for row in catalogue['observed_probe_costs'])) + '（各供应商原记账单位）。0.05为事后停止线，越线后不再调用该供应商；未取得精确账单的费用未知，不当作0。</p>'
    for r in catalogue['new_models']:
        if not r.get('checks'):
            pending[r['supplier']] += 1
            continue
        fresh = any(current_check(check) for check in r['checks'])
        different = any(q.get('comparison_status') == 'different' for q in r.get('comparisons', []))
        if run_start and not fresh and not different:
            continue
        rate = lambda values: ' / '.join(number((values or {}).get(k)) for k in ('input', 'output', 'cache_read', 'cache_write'))
        combined = {}
        for q in r.get('comparisons') or [{}]:
            key = json.dumps({k:v for k,v in q.items() if k not in ('group', 'group_id')}, sort_keys=True)
            item = combined.setdefault(key, {**q, 'group_names': []})
            if q.get('group'): item['group_names'].append(q['group'])
        comparisons = [{**q, 'group': '、'.join(q['group_names'])} for q in combined.values()]
        for q in comparisons:
            note = '；'.join(d['component'] + '：上游' + number(d['supplier']) + '，本站' + number(d['local']) for d in q.get('differences', []))
            if not note: note = q.get('comparison_note') or ('已触发费项一致，其余未知' if q.get('comparison_status') == 'partially_equal' else '按图片计费，不能按Token反推' if q.get('reason') == 'NATIVE_UNIT_PRICE_NOT_TOKEN_PRICE' else '本站分组或适用价仍待核实')
            error = r['checks'][-1].get('error_code')
            supplier_rate = rate(r.get('measured_rates'))
            local_rate = rate(q.get('rates'))
            bill = r.get('bill') or {}
            if bill.get('billing_mode') == 'image' and bill.get('image_count') and bill.get('total_cost') is not None:
                supplier_rate = number(dec(bill['total_cost']) / dec(bill['image_count'])) + ' / 张'
                local_rate = '图片单价待核'
            when = '本期新调用' if fresh else '既有实测 ' + beijing_time(r['checks'][-1].get('started_at')) + '，对照当前配置'
            discovered = {'new_since_previous_catalogue': '后续真正新增', 'initial_inventory_unverified': '首次盘点遗留', 'unverified_backlog': '既有队列'}.get(r.get('novelty'), '发现类别未记录')
            local_groups = str(q.get('group') or '未核实分组')
            if q.get('group_names'): local_groups += '\n' + str(len(q['group_names'])) + '个适用分组'
            rows.append([r['supplier'], r['model'] + '\n' + str(r.get('group') or r.get('group_id')) + '\n' + discovered, when + '\n' + labels.get(r['status'], r['status']) + (('：' + str(error)) if error else ''), supplier_rate, local_groups + '\n' + local_rate, 1 if bill else 0, note])
    body += table(['供应商', '实测型号 / 对方分组', '真实调用及账单结果', '上游实测基础单价', '本站分组 / 当前配置单价', '精确关联账单数', '具体差别'], rows) if rows else '<p>本轮尚无真实调用完成的新增型号，不能认定价格已对齐。</p>'
    body += '<p>正文只列本期新调用和仍有明确数值差的既有实测；既有实测与当前报价对照不代表本日历史账单错计。其余累计实测留CSV/JSON，不重复展开。</p>'
    if pending:
        body += '<p>尚未实测：' + escape('、'.join(s + str(n) + '个组合' for s, n in sorted(pending.items()))) + '。</p>'
        body += '<p>额度停止、前次账单未核清或协议未适配均留待验，不列正常。完整型号与暂停原因见附件。</p>'
    if catalogue['directory_gaps']:
        gap_names = '、'.join(sorted({g.get('supplier', '未知') for g in catalogue['directory_gaps']}))
        body += '<p>目录或本站取价还有' + str(len(catalogue['directory_gaps'])) + '项缺口，涉及' + escape(gap_names) + '。请求被拒或尚未核实，未算正常，也未绕过权限。</p>'
    body += '<p>新型号最多做有界小请求；超时、出图结果不明不自动重发。没有触发缓存的样本，其缓存价格仍是未知，不填0。广场只作展示检查，不替代本站真实计费配置。</p>'
    return body + '<p><a href="new-models.csv">全部待验型号清单</a> · <a href="model-watch.json">目录与实测证据</a></p>'


def render(report):
    from report_layout import render as render_tasks
    return render_tasks(report)
