"""Three-part, multiplier-free pricing and routing comparison for every used model.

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
import audit_scope
from zoneinfo import ZoneInfo

PARTS = (('输入', 'input_tokens', 'input_cost'), ('输出', 'output_tokens', 'output_cost'),
         ('缓存读', 'cache_read_tokens', 'cache_read_cost'), ('缓存写', 'cache_creation_tokens', 'cache_creation_cost'))
ZERO = Decimal(0)
TOL = Decimal('0.00000002')
NAMES = {'哈基米biu': '哈基米', '小白 API': '小白', 'TNTAPI': 'TNT',
         'CCCX 中转站': 'CCCX', '黄桃': '黄桃（HT）', '聪明 AI': '聪明AI'}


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
        return '服务档位不同：对方记录为' + str(tier) + '；是否符合免费加速约定仍待核实。'
    if str(local.get('model', '')).startswith('deepseek'):
        if local.get('model', '').endswith('-1214'):
            return '版本型号与同组主型号报价不同，需核对别名漏配与通用回退价。'
        return '两侧基础报价不同，需区分固定价和峰谷价口径。'
    return '两侧保存的基础报价不同；更深配置原因未核实。'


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
        start = max(stamp(current['start']), stamp(check.get('alignment_start', current['start'])))
        end = min(stamp(current['end']), stamp(check.get('alignment_end', current['end'])))
        if start >= end:
            continue
        index = defaultdict(list)
        for row in unique([u for provider in providers for u in provider.get('rows', [])
                           if u.get('api_key_id') == scope[2] and start <= stamp(u['created_at']) < end]):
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
        'expected_pricing_differences': [r for r in output if r.get('policy')],
        'pricing_policy_authority': policies['authority'],
        'output_quality': output_quality.build({**current, 'accounts': [a for a in current.get('accounts', [])
            if a.get('base_origin') in supplier_for_origin]}, proof.get('output_quality')),
        'model_catalogue': model_watch.compare(current, audit_scope.watch_view(watch or {}, supplier_for_origin), supplier_for_origin),
        'price_differences': [r for r in output if r['unit_difference'] and not r.get('policy')],
        'base_fee_differences': [r for r in output if r['base_fee_difference'] and not r.get('policy')], 'classification_risks': risk_rows,
        'routing': ranked, 'routing_high': [r for r in ranked if r['final_failure'] >= 20 or r['recovered'] >= 20],
        'local_failures_not_attributed_to_supplier': dict(local_failure),
        'unverified': [{**{k: v for k, v in x.items() if k != 'local_ids'}, 'local_rows': len(x['local_ids'])} for x in missing.values()],
        'coverage': {'local_token_rows_checked': len(checked), 'local_rows_with_unambiguous_quote': len(comparable),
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


def totals_text(rows):
    local = {v for r in rows for v in r.get('local_record_ids', [])}
    supplier = {tuple(v) for r in rows for v in r.get('supplier_record_refs', [])}
    return ('共' + str(len({r['supplier'] for r in rows})) + '家、' + str(len({r['model'] for r in rows})) +
            '个型号；本站差异' + str(len(local)) + '条，上游对照' + str(len(supplier)) + '条。')


def catalogue_html(catalogue):
    body = '<section id="catalogue"><h2>4. 广场漏展示与新型号实测</h2>'
    if catalogue['status'] != 'checked':
        return body + '<p>模型广场未完成实时读取，不能认定没有漏展示。原因：' + escape(catalogue.get('reason', '待核实')) + '。</p></section>'
    c = catalogue['counts']
    if catalogue.get('autofill'):
        filled = catalogue['autofill']
        body += '<p><strong>本次自动新增或补齐' + str(filled['applied_count']) + '个展示项，广场由' + str(filled['before_count']) + '个增至' + str(filled['after_count']) + '个型号。</strong>只补展示，实际计费配置保持不变。</p>'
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
    body += '<p>目录盘点共' + str(c['supplier_group_catalogue_models']) + '个供应商/分组/型号组合。首次盘点无已验账记录或后续新增的待验组合' + str(c['new_supplier_group_models']) + '个，已发起真实测试' + str(c['probed_models']) + '个。首次发现不等于供应商今天刚上新。</p>'
    if c.get('catalogue_result_rows'):
        body += '<p>完整目录保留' + str(c['catalogue_result_rows']) + '行结果：其中' + str(c['exact_bill_verified_models']) + '个已通过真实调用精确验账，另' + str(c.get('historical_billed_models',0)) + '个已有历史账单、但不冒称四项单价均已实测。<a href="model-catalogue.csv">全型号结果附件</a>保留已验、首次盘点、后续新增和待验状态；缓存未触发仍未知。</p>'
    rows = []; pending = Counter()
    probe_times = [check['started_at'] for r in catalogue['new_models'] for check in r.get('checks', []) if check.get('started_at')]
    if probe_times:
        body += '<p>真实探测时间：' + beijing_time(min(probe_times)) + '—' + beijing_time(max(probe_times)) + '（北京时间）。实验另计，不混进前述历史核账。</p>'
    labels = {'verified': '调用成功且账单精确关联', 'call_failed_billed': '调用未通过但已查到账单', 'call_failed': '调用失败', 'bill_pending': '账单待确认', 'bill_unverified': '未取得精确账单', 'budget_pending': '达到观察额度，等待后续批次', 'billing_paused': '前次账单未核清，暂停后续测试', 'protocol_adapter_required': '协议尚未实测', 'outcome_unknown_no_retry': '结果未知，不重发'}
    for r in catalogue['new_models']:
        if not r.get('checks'):
            pending[r['supplier']] += 1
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
            if not note: note = '已触发费项一致，其余未知' if q.get('comparison_status') == 'partially_equal' else '按图片计费，不能按Token反推' if q.get('reason') == 'NATIVE_UNIT_PRICE_NOT_TOKEN_PRICE' else '本站分组或适用价仍待核实'
            error = r['checks'][-1].get('error_code')
            supplier_rate = rate(r.get('measured_rates'))
            local_rate = rate(q.get('rates'))
            bill = r.get('bill') or {}
            if bill.get('billing_mode') == 'image' and bill.get('image_count') and bill.get('total_cost') is not None:
                supplier_rate = number(dec(bill['total_cost']) / dec(bill['image_count'])) + ' / 张'
                local_rate = '图片单价待核'
            rows.append([r['supplier'], r['model'] + '\n' + str(r.get('group') or r.get('group_id')), labels.get(r['status'], r['status']) + (('：' + str(error)) if error else ''), supplier_rate, str(q.get('group') or '未核实分组') + '\n' + local_rate, note])
    body += table(['供应商', '实测型号 / 对方分组', '真实调用及账单结果', '上游实测基础单价', '本站分组 / 当前配置单价', '具体差别'], rows) if rows else '<p>本轮尚无真实调用完成的新增型号，不能认定价格已对齐。</p>'
    if pending:
        body += '<p>尚未实测：' + escape('、'.join(s + str(n) + '个组合' for s, n in sorted(pending.items()))) + '。</p>'
        body += '<p>额度停止、前次账单未核清或协议未适配均留待验，不列正常。完整型号与暂停原因见附件。</p>'
    if catalogue['directory_gaps']:
        gap_names = '、'.join(sorted({g.get('supplier', '未知') for g in catalogue['directory_gaps']}))
        body += '<p>目录或本站取价还有' + str(len(catalogue['directory_gaps'])) + '项缺口，涉及' + escape(gap_names) + '。请求被拒或尚未核实，未算正常，也未绕过权限。</p>'
    body += '<p>新型号最多做有界小请求；超时、出图结果不明不自动重发。没有触发缓存的样本，其缓存价格仍是未知，不填0。广场只作展示检查，不替代本站真实计费配置。</p>'
    return body + '<p><a href="new-models.csv">全部待验型号清单</a> · <a href="model-watch.json">目录与实测证据</a></p></section>'


def render(report):
    w = report['window']
    body = '<header class="masthead"><h1>定价、费用、调度与模型目录</h1></header><main class="report-content">'
    period = '—'.join(stamp(w[k]).astimezone(ZoneInfo('Asia/Shanghai')).strftime('%Y-%m-%d %H:%M') for k in ('start', 'end'))
    body += '<p>' + escape(period) + '（北京时间）。只比较基础报价和费用，不乘倍率。含自用与测试。</p>'
    body += '<p>单价顺序：<strong>输入 / 输出 / 缓存读 / 缓存写</strong>，每百万Token；“—”表示没有非零用量证据，不代表免费。</p>'
    body += '<section id="price"><h2>1. 哪些模型单价不同</h2>'
    body += '<p>' + totals_text(report['price_differences']) + '</p>'
    rows = [[r['supplier'], r['model'] + '\n' + str(r.get('group') or ''), price_text(r['supplier_units']),
             price_text(r['local_units']), str(r['local_rows']) + ' / ' + str(r['supplier_reference_rows']), r['reason']]
            for r in report['price_differences']]
    incomplete = report['coverage'].get('local_token_rows_without_verified_scope', 0)
    gap_notice = '<p>价格核验未完成：' + str(incomplete) + '条本站记录缺已验证Key身份或可查账单范围；未知不当作正常。</p>' if incomplete else ''
    body += gap_notice
    body += table(['供应商', '模型 / 本站分组', '上游单价', '本站单价', '差异本站条数 / 上游对照条数', '差别原因'], rows) if rows else '<p>尚无足够证据判断单价是否一致。</p>' if incomplete else '<p>可对照样本未发现单价差异。</p>'
    expected = report.get('expected_pricing_differences', [])
    if expected:
        body += '<p>另有' + str(len(expected)) + '组已确认的定价政策或历史特例，保留数值但不列价费问题；不扩展为整家供应商或所有型号豁免。</p>'
        body += table(['非问题的政策差', '模型 / 本站分组', '上游单价', '本站单价', '本站 / 上游条数', '确认口径'],
            [[r['supplier'], r['model'] + '\n' + str(r.get('group') or ''), price_text(r['supplier_units']),
              price_text(r['local_units']), str(r['local_rows']) + ' / ' + str(r['supplier_reference_rows']), r['reason']]
             for r in expected])
    for notice in report.get('notices', []):
        body += '<p>' + escape(notice) + '</p>'
    body += '</section><section id="fee"><h2>2. 哪些模型基础费用不同</h2>'
    body += '<p>' + totals_text(report['base_fee_differences']) + '另有输入/缓存分类变化候选' + str(len(report['classification_risks'])) + '组，分开列出。</p>'
    body += '<p>用输入、输出、缓存读写分别乘各自单价再加总，不乘倍率。仅比较相同用量的基础费用，不拿两站消费总额相减。</p>'
    rows = []
    for r in report['base_fee_differences'] + report['classification_risks']:
        s = r['sample']; local = s['local']
        counts = ' / '.join(str(local.get(token) if local.get(token) is not None else '—') for _, token, _ in PARTS)
        if r in report['classification_risks']:
            other_counts = ' / '.join(str(s['supplier'].get(token) if s['supplier'].get(token) is not None else '—') for _, token, _ in PARTS)
            counts = '本站：' + counts + '\n上游：' + other_counts
        note = '候选，输入/缓存分类不同' if r in report['classification_risks'] else '同计量，未精确关联' if not r['exact_request_rows'] else '含精确请求关联'
        rows.append([r['supplier'], r['model'], str(r['local_rows']) + ' / ' + str(r['supplier_reference_rows']),
            counts, number(s['supplier_base']), number(s['local_base']), number(s['base_numeric_difference']), note])
    body += gap_notice
    body += table(['供应商', '模型', '差异本站条数 / 上游对照条数', '代表用量：入 / 出 / 缓读 / 缓写',
                   '上游基础费', '本站基础费', '本站－上游', '关联程度'], rows) if rows else '<p>尚无足够证据判断基础费用是否一致。</p>' if incomplete else '<p>可对照样本未发现基础费用差异。</p>'
    body += '<p>数量已按两侧记录分别去重。多数只证明相同计量下报价不同，不能说已逐笔对应；上游积分与本站coins不自动换汇。</p></section>'
    body += '<section id="routing"><h2>3. 哪些供应商调度错误多</h2>'
    body += '<p>达到门槛的供应商/型号组合' + str(len(report['routing_high'])) + '个；最终失败' + str(sum(r['final_failure'] for r in report['routing_high'])) + '次，重试恢复' + str(sum(r['recovered'] for r in report['routing_high'])) + '次。</p>'
    cause_names = {'STREAM_INCOMPLETE': '断流/响应不完整', 'UPSTREAM_HTTP_FAILURE': '上游服务错误',
        'EMPTY_IMAGE_OUTPUT': '空图片', 'MODEL_UNSUPPORTED': '型号不支持', 'UPSTREAM_REQUEST_REJECTED': '上游拒绝',
        'RATE_LIMIT': '限流', 'TIMEOUT': '超时'}
    rows = []
    for r in report['routing_high']:
        top = sorted(r['causes'].items(), key=lambda x: -x[1])[:2]
        summary = '；'.join(cause_names.get(k, k) + str(v) + '次' for k, v in top)
        codes = set(r['causes'])
        why = ('主要是终态不完整；需区分源端断开和转发链路问题，尚未证实本站程序缺陷。' if 'STREAM_INCOMPLETE' in codes else
               '收到空图/拒绝；需核对原始终态，不能仅凭标签判断是供图还是解析问题。' if 'EMPTY_IMAGE_OUTPUT' in codes else
               '型号能力不匹配；换号后恢复的不算最终失败。' if 'MODEL_UNSUPPORTED' in codes else
               '对方服务错误或拒绝；更深原因须按原请求链核验。')
        group = str(r.get('group') or '分组未核实') + ((' #' + str(r['group_id'])) if r.get('group_id') is not None else '')
        rows.append([r['supplier'], r['model'] + '\n' + group, r['final_failure'], r['recovered'], summary, why])
    body += table(['供应商', '模型 / 本站分组', '最终失败请求', '重试恢复请求', '主要错误及次数', '原因判断'], rows) if rows else '<p>没有最终失败或重试恢复达到20次的供应商型号。</p>'
    body += '<p>按请求去重，失败与恢复分开；只列任一项达到20次的供应商/型号。生图包含在内，不重复相加。权限、余额不足与客户端取消不算供应商故障。</p>'
    if report['local_failures_not_attributed_to_supplier']:
        body += '<p>本站或归属未明的最终失败另计：' + escape('、'.join(k + str(v) + '次' for k, v in sorted(report['local_failures_not_attributed_to_supplier'].items(), key=lambda x: -x[1])[:3])) + '，不强行归给供应商。</p>'
    quality = report.get('output_quality', {})
    body += '<p><strong>本节统计窗口：</strong>' + escape(beijing_time(report['window']['start'])) + '（含）至' + escape(beijing_time(report['window']['end'])) + '（不含），均为北京时间；补读时间不是发生时间。</p>'
    body += '<p><strong>空格/空白前缀专项：</strong>每账号/精确型号跨组合计≤5条仅观察，不列问题；超过5条才列待核特征。该门槛不影响实际终态失败、价格或费用检查。</p>'
    if quality.get('status') in ('collected', 'partial'):
        body += '<p>首刷遥测样本' + str(quality['sampled_requests']) + '个，单字节前缀候选' + str(quality['candidate_requests']) + '个，明确空白内容证据' + str(quality['confirmed_whitespace_requests']) + '个；后者为0不代表已证明没有空格。</p>'
        if quality.get('checked_at'):
            body += '<p>账号字段与遥测读取开始时间：' + escape(beijing_time(quality['checked_at'])) + '（北京时间）；schedulable字段不等于完整有效调度资格或已发生实际调度，不据此操作已停账号。</p>'
        if quality.get('issues'):
            body += table(['账号', '精确型号 / 分组命中', '特征命中 / 遥测样本', '已确认空白', '判断'],
                [[r.get('account') or r['account_id'], r['model'] + '\n' + '、'.join(g + ' ' + str(n) for g,n in r['groups'].items()),
                  str(r['candidate_requests']) + ' / ' + str(r['samples']), r['confirmed_whitespace_requests'],
                  ('读取时已停用/不可调度，仅列窗口内历史命中；' if (r.get('state_at_read') or {}).get('schedulable') is False else
                   '当前调度状态未核实；' if not r.get('state_at_read') else '读取时调度标志true，不证明实际调度；') +
                  '内容证据不足时仅为候选，不等于实际拆组率'] for r in quality['issues']])
        else:
            body += '<p>已取得的遥测样本中，没有单账号/型号超过5条的空白前缀候选；不是全请求正常证明。</p>'
        if quality.get('status') == 'partial':
            body += '<p>首刷遥测有缺口或无法精确关联的行，不能称完整核查。</p>'
    else:
        body += '<p>该固定窗口的首刷遥测尚未取得或读取失败，不能称未发现空格问题。</p>'
    body += '<p>首段1字节不自动等于空格；候选须同时命中首语义为输出项/内容部分且前置行数≥25。慢流日志分母不代表所有请求，不重复计入失败。<a href="output-quality.csv">已取得遥测的账号型号明细（含≤5观察，非全账号）</a> · <a href="output-quality.json">原始脱敏遥测证据</a> · <a href="expected-pricing.csv">政策差的基础费及数量附件</a></p>'
    review = report.get('account_review', {})
    summary = review.get('summary', {})
    if review:
        body += '<h3>全账号复核（不只列阈值命中）</h3><p>现行范围' + str(summary['accounts']) + '个账号，' + str(summary['used_accounts']) + '个有用量，' + str(summary['idle_accounts']) + '个无活动样本；' + str(summary['accounts_with_final_failure']) + '个存在终态失败，' + str(summary['accounts_with_recovered']) + '个存在重试恢复，空白特征超过5条的账号' + str(summary['quality_review_accounts']) + '个（各维度可重叠，不相加）。有用量但缺本专项遥测' + str(summary['used_accounts_without_quality_telemetry']) + '个，不判正常。</p>'
        active = [r for r in review['accounts'] if r['activity'] == 'observed']
        body += table(['账号 / ID', '用量记录', '终态失败', '重试恢复', '空白候选 / 遥测样本', '具体型号（失败/恢复）', '检查覆盖与结论'],
            [[r['account'] + ' #' + str(r['account_id']), r['usage_rows'], r['final_failure'], r['recovered'],
              str(r['quality_candidates']) + ' / ' + str(r['quality_samples']),
              '\n'.join(m['model'] + ' ' + str(m['final_failure']) + '/' + str(m['recovered']) for m in r['models']),
              r['conclusion']] for r in active])
        idle = [r for r in review['accounts'] if r['activity'] == 'no_activity']
        body += '<details><summary>无活动样本账号' + str(len(idle)) + '个（不是已证明正常）</summary>' + table(['账号', 'ID', '结论'], [[r['account'], r['account_id'], r['conclusion']] for r in idle]) + '</details>'
        body += '<p>终态归属不等于所有失败尝试；原始错误行、取消、预期拒绝、未确认及逐型号原因见完整附件。<a href="account-review.csv">全账号复核 CSV</a> · <a href="account-model-review.csv">逐账号/型号明细</a> · <a href="account-review.json">完整证据 JSON</a></p>'
    missing = defaultdict(int)
    for row in report['unverified']:
        missing[(row['supplier'], row['model'])] += row['local_rows']
    body += '</section>' + catalogue_html(report['model_catalogue']) + '<details data-report-evidence><summary>核对范围与未核实项目</summary><p>' + escape(report['scope_note']) + '</p>'
    body += '<p>已检查本站Token记录' + str(report['coverage']['local_token_rows_checked']) + '条，可唯一确定对照报价' + str(report['coverage']['local_rows_with_unambiguous_quote']) + '条；其余没有同计量账单或存在多价候选，未算正常。</p>'
    if missing:
        body += table(['供应商', '未核实型号', '本站记录数'], [[s, m, n] for (s, m), n in sorted(missing.items())])
    body += '<p><a href="pricing-brief.json">完整计算与代表记录</a></p></details></main>'
    return body
