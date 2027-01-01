"""Fixed task-oriented internal report. Presentation only; no collection or writes."""
from html import escape
import account_capability


def state(normal, abnormal, pending, *, label='异常'):
    return {'normal': normal, 'abnormal': abnormal, 'pending': pending,
            'status': (label + ('，另有待核' if pending else '') if abnormal else
                       '待核' if pending else '正常' if normal else '未执行')}


def task_states(report, review):
    """Evidence gaps stay visible even when the checked subset has no findings."""
    results = []
    rows = review.get('account_models', [])
    coverage = review.get('coverage', {})
    update = review.get('score_update') or {}
    normal = sum(r.get('verdict') == '正常' for r in rows)
    bad = sum(r.get('verdict') == '有明确问题' for r in rows)
    observe = sum(r.get('verdict') in ('需观察', '证据不足') for r in rows)
    scored = account_capability.daily_score_rows(review)
    pending = (not rows or observe or review.get('gaps') or review.get('status') == 'evidence_insufficient'
               or not coverage.get('complete') or not scored
               or update.get('status') not in ('updated', 'already_current', 'readback_confirmed'))
    results.append(state(f'{normal}个账号/实际型号组合在已阅范围内正常。' if normal else '',
                         f'{bad}个账号/实际型号组合有明确问题。' if bad else '',
                         '覆盖、待观察账号或首页评分更新仍待核；阶段分不代表完整日。' if pending else ''))
    price_coverage = report.get('coverage', {})
    comparable = price_coverage.get('local_rows_with_unambiguous_quote', 0)
    for key in ('price_differences', 'base_fee_differences'):
        differences = len(report.get(key, []))
        risks = len(report.get('classification_risks', [])) if key == 'base_fee_differences' else 0
        unit_only = report.get('unit_only_observations', [])
        observed = comparable + (len(unit_only) if key == 'price_differences' else 0)
        if key == 'price_differences':
            differences += sum(bool(r.get('unit_difference')) for r in unit_only)
        incomplete = report.get('unverified') or price_coverage.get('local_token_rows_without_verified_scope') or not observed
        if key == 'base_fee_differences':
            incomplete = incomplete or unit_only
        results.append(state('已核实的可对照样本未发现差异。' if observed and not differences else '',
            f'{differences}组存在待解释数值差异；不等于已确认错计。' if differences else '',
            '账单读取、同计量费用或分类证据未齐，具体原因见本项目。' if incomplete or risks else '', label='差异'))
    accounts = report.get('account_review', {}).get('accounts', [])
    observed = [r for r in accounts if r.get('activity') == 'observed']
    failures = sum(r.get('final_failure', 0) for r in report.get('routing', []))
    failures += sum(report.get('local_failures_not_attributed_to_supplier', {}).values())
    unknown = sum(r.get('unconfirmed', 0) for r in accounts)
    results.append(state('已观察请求未发现已确认终态失败。' if observed and not failures else '',
                         f'已识别终态失败{failures}次；重试恢复另列，不与失败相加。' if failures else '',
                         '缺少运行覆盖证据或仍有未确认请求，不能判断全量正常。' if not observed or unknown else ''))
    cat = report.get('model_catalogue', {})
    counts = cat.get('counts', {})
    catalogue_rows = cat.get('catalogue_results', [])
    verified = counts.get('exact_bill_verified_models', sum(r.get('status') == 'verified' for r in catalogue_rows))
    bad_probes = [r for r in cat.get('new_models', [])
                  if r.get('status') in ('call_failed', 'call_failed_billed') or
                  any(q.get('comparison_status') == 'different' for q in r.get('comparisons', []))]
    pending = (cat.get('directory_gaps') or counts.get('pending_or_unverified_models') or not catalogue_rows or
               not verified or any(r.get('status') not in ('verified', 'historical_billed') for r in catalogue_rows) or
               any(q.get('unknown_components') for r in cat.get('new_models', []) for q in r.get('comparisons', [])))
    if cat.get('pricing_evidence') == 'actual_bills_only':
        results.append(state(f'已只读盘点{len(catalogue_rows)}个当前范围目录组合，不发补价探测。' if catalogue_rows else '', '',
                             '当前可路由账号的目录仍有读取缺口。' if cat.get('directory_gaps') or not catalogue_rows else ''))
    else:
        results.append(state(f'{verified}个目录组合已精确验账，仅覆盖实际触发费项。' if verified else '',
                             f'{len(bad_probes)}个队列组合调用失败或有报价差异。' if bad_probes else '',
                             '仍有目录、协议、预算、账单或未触发费项待验。' if pending else ''))
    missing = counts.get('missing_models', 0)
    fill = cat.get('autofill') or {}
    display = fill.get('display_outcomes') or {}
    pending = (cat.get('status') != 'checked' or not counts.get('successful_requests_checked') or
               fill.get('issues') or display.get('review_models'))
    results.append(state('已核查成功调用型号无剩余漏展示。' if cat.get('status') == 'checked' and not missing else '',
                         f'{missing}个成功调用型号仍漏展示。' if missing else '',
                         '广场读取或展示写入结果仍待核。' if pending else ''))
    preference = report.get('general_preference_review') or {}
    states = preference.get('counts') or {}
    candidates = len(preference.get('redundant_card_candidates', []))
    pending = (preference.get('status') != 'checked' or preference.get('gaps') or
               any(n and ('pending' in k or 'partial' in k or 'no_comparable' in k)
                   for k, n in states.items()))
    safe = states.get('already_inherits_general', 0) + states.get('retained_higher_base_quote_evidence', 0)
    results.append(state(f'{safe}张价卡已继承或有明确保留依据。' if safe else '',
                         f'{candidates}张冗余价卡候选待按已有授权处理，尚非删除回执。' if candidates else '',
                         '尚缺精确成本或同单位通用价证据；缺证据保留，不盲删。' if pending else '', label='待处理'))
    general = report.get('general_price_watch') or {}
    alerts = general.get('alerts', [])
    pending = general.get('status') != 'checked' or general.get('unverified_count')
    results.append(state('已检查配置未发现低于通用价。' if general.get('status') == 'checked' and not alerts else '',
                         f'{len(alerts)}个配置组合低于通用价，优先提醒。' if alerts else '',
                         '配置、原生单位或精确报价仍有未核实项。' if pending else '', label='提醒'))
    scope = report.get('detection_scope') or {}
    if scope and not scope.get('eligible_accounts'):
        for index in range(1, len(results)):
            results[index] = {'normal': '', 'abnormal': '', 'pending': '', 'status': '无可检测账号，跳过'}
    elif scope and not scope.get('usage_in_scope'):
        for index in (1, 2):
            results[index] = {'normal': '', 'abnormal': '', 'pending': '', 'status': '本期无实际账单，跳过'}
    return results


def status_html(result):
    body = '<p><strong>结论：' + escape(result['status']) + '</strong></p>'
    for label, key, empty in (('正常', 'normal', '尚无可单独确认正常的结果。'),
                              ('异常／差异', 'abnormal', '已核查范围内暂无已确认异常或未解释差异；不代表覆盖完整。'),
                              ('待核／未完成', 'pending', '本项当前未记录新增待核项；未触发费项仍不冒称已实测。')):
        body += '<h3>' + label + '</h3><p>' + escape(result[key] or empty) + '</p>'
    return body


def gap_html(report):
    coverage = report.get('coverage', {})
    count = coverage.get('local_token_rows_without_verified_scope', 0)
    body = ('<p>价格核验未完成：' + str(count) + '条本站记录缺已验证Key身份或可查账单范围；未知不当作正常。</p>') if count else ''
    rows = report.get('unverified', [])
    blocked = sum(r.get('local_rows', 0) for r in rows if r.get('reason') == 'bill_access_blocked')
    if blocked and blocked == count:
        body = '<p>账单读取异常：' + str(blocked) + '条记录的Key归属已确认，但账单站明确返回403封禁，未取得当日真实账单。不能认定价格正常或填入历史单价。</p>'
    if rows:
        reasons = {'bill_access_blocked': '账单站明确返回403封禁，真实账单未取得',
                   'key_identity_unverified': 'Key身份未确认', 'bill_scope_unverified': '实际账单范围未取得',
                   'no_same_metering_reference': '没有同计量真实账单参照', 'ambiguous_quote': '实际账单存在多个单价'}
        body += '<p>具体缺口：' + escape('；'.join(str(r.get('supplier', '归属待核')) + ' ' +
            str(r.get('model', '未知型号')) + ' ' + str(r.get('local_rows', 0)) + '条：' +
            reasons.get(r.get('reason'), str(r.get('reason') or '证据未齐')) for r in rows)) + '。未用旧账单或公开报价填补。</p>'
    return body


def score_html(review):
    import pricing_brief as b
    body = ''
    for verdict, label in (('正常', '正常账号'), ('有明确问题', '有明确问题的账号'),
                           ('需观察', '需观察的账号'), ('证据不足', '证据不足的账号')):
        rows = [r for r in review.get('account_models', []) if r.get('verdict') == verdict]
        if rows:
            body += '<h4>' + label + '</h4>' + b.table(['账号 / ID · 实际型号', '可关联调用 / 已阅回复', '依据'], [
                [str(r.get('account') or '账号名待核') + ' #' + str(r.get('account_id') or '—') + ' · ' + r['actual_model'],
                 str(r.get('calls', 0)) + ' / ' + str(r.get('reviewed_replies', 0)), r.get('assessment', '')] for r in rows])
    return body + account_capability.render(review, embedded=True, account_rows=False)


def price_html(report):
    import pricing_brief as b
    rows = report.get('price_differences', [])
    body = '<p>单价顺序：输入 / 输出 / 缓存读 / 缓存写，每百万Token；“—”表示未观测，不代表免费。不乘倍率。</p>'
    if report.get('detection_scope'):
        body += '<p>核价依据仅为真实账单：各费项基础费用 ÷ 对应用量 × 1,000,000；先核对账号与Key归属，再对照同型号、同计量记录。当前报价、公开价目和模型目录不替代实扣。没产生账单或没触发的费项不猜价、不列缺价异常。</p>'
    body += '<p>' + b.totals_text(rows) + '</p>' + gap_html(report)
    if rows:
        body += b.table(['供应商', '模型 / 本站分组', '上游单价', '本站单价', '差异本站条数 / 上游对照条数', '差别原因'], [
            [r['supplier'], r['model'] + '\n' + str(r.get('group') or ''), b.price_text(r['supplier_units']),
             b.price_text(r['local_units']), str(r['local_rows']) + ' / ' + str(r['supplier_reference_rows']), r['reason']] for r in rows])
    observations = report.get('unit_only_observations', [])
    if observations:
        body += '<h4>用量不同，已核明实际单价</h4><p>仅采用同Key、同型号、同服务档与长上下文标志的同窗真实账单；每个已发生费项只有一个实际单价时才作此结论。不据此配对请求或比较总费用。</p>'
        body += b.table(['供应商 / 型号', '本站记录', '对方实际单价：入 / 出 / 缓读 / 缓写', '本站实际单价', '结论'], [
            [r['supplier'] + ' / ' + r['model'], r['local_usage_id'],
             ' / '.join(b.number(v) for v in r['supplier_units']), ' / '.join(b.number(v) for v in r['local_units']),
             '单价不同，费用未作跨请求比较' if r['unit_difference'] else '已发生费项单价一致；未发生项不猜价'] for r in observations])
    followup = report.get('billing_followup') or {}
    if followup:
        body += '<h4>本轮追查结果</h4><p>' + escape(followup.get('summary', '')) + '</p>'
        for block in followup.get('blocked_sources', []):
            body += '<p>' + escape(block['supplier'] + '：' + block['finding'] + ' 恢复条件：' + block['recovery']) + '</p>'
    for notice in report.get('notices', []):
        body += '<p>' + escape(notice) + '</p>'
    return body + '<p>已解释的政策差只留<a href="expected-pricing.csv">政策差附件</a>，不再作为异常重复列出。</p>'


def fee_html(report):
    import pricing_brief as b
    body = '<p>' + b.totals_text(report.get('base_fee_differences', [])) + '</p>'
    body += '<p>四项用量分别乘基础单价后加总，不乘倍率，不比较两站消费总额。没有精确请求号不认定同一请求、多扣或实际亏损。</p>'
    rows = []
    for r in report.get('base_fee_differences', []) + report.get('classification_risks', []):
        sample = r['sample']
        counts = ' / '.join(str(sample['local'].get(token, '—')) for _, token, _ in b.PARTS)
        risk = r in report.get('classification_risks', [])
        if risk:
            counts = '本站：' + counts + '\n上游：' + ' / '.join(str(sample['supplier'].get(token, '—')) for _, token, _ in b.PARTS)
        rows.append([r['supplier'], r['model'], str(r['local_rows']) + ' / ' + str(r['supplier_reference_rows']), counts,
                     b.number(sample['supplier_base']), b.number(sample['local_base']), b.number(sample['base_numeric_difference']),
                     '候选，输入/缓存分类不同' if risk else '含精确请求关联' if r['exact_request_rows'] else '同计量，未精确关联'])
    if rows:
        body += b.table(['供应商', '模型', '差异本站条数 / 上游对照条数', '代表用量：入 / 出 / 缓读 / 缓写',
                         '上游基础费', '本站基础费', '本站－上游', '关联程度'], rows)
    observations = report.get('unit_only_observations', [])
    if observations:
        body += '<p>' + str(len(observations)) + '条记录已核实各项实际单价，但两侧用量不同且无唯一跨站请求号；未将邻近时间的账单硬配，也未认定多扣或核平。</p>'
    return body + gap_html(report) + '<p>两侧记录分别去重，计量分类候选独立待核，不套数量容差；币种不同不自动换汇。</p>'


def routing_html(report):
    import pricing_brief as b
    rows = report.get('routing', [])
    body = '<p>终态失败' + str(sum(r.get('final_failure', 0) for r in rows)) + '次，重试恢复' + str(sum(r.get('recovered', 0) for r in rows)) + '次；这是不同终态，不相加成失败率。原始错误行不等于失败请求。</p>'
    if rows:
        body += b.table(['供应商', '型号 / 分组', '最终失败', '重试恢复', '原因标签'], [
            [r['supplier'], r['model'] + ' / ' + str(r.get('group') or r.get('group_id') or '待核'),
             r['final_failure'], r['recovered'], '；'.join(str(k) + ' ' + str(v) for k, v in r.get('causes', {}).items())] for r in rows])
    local = report.get('local_failures_not_attributed_to_supplier', {})
    if local:
        body += '<p>本站、客户端或来源未归属的终态失败另列，不归罪于供应商：</p>' + b.table(['型号', '终态失败'], list(local.items()))
    accounts = report.get('account_review', {}).get('accounts', [])
    good = [str(r.get('account') or '账号名待核') for r in accounts if r.get('activity') == 'observed'
            and not r.get('final_failure') and not r.get('unconfirmed')]
    body += '<p>有活动且未记录终态失败／待确认请求的账号：' + escape('、'.join(good) or '暂无可列结果') + '。只说明已有运行样本，不代表对话能力正常。</p>'
    body += '<p>空格/空白前缀已由系统内置检测处理；每日任务不再重复采集、检测或生成空格账号名单。系统原有检测、保护和恢复规则保持不变，不据此宣布无空格问题。</p>'
    return body + '<p><a href="account-review.csv">账号运行记录</a> · <a href="core-errors.csv">核心错误</a> · <a href="image-errors.csv">生图错误</a> · <a href="stability.json">完整运行结论</a></p>'


def preference_html(report):
    import pricing_brief as b
    review = report.get('general_preference_review') or {}
    if not review:
        return '<p>未取得当期全量价卡检查，不能认定无冗余。</p>'
    body = '<p>已盘点' + str(review.get('groups_count', 0)) + '组 / ' + str(review.get('channels_count', 0)) + '渠道，共' + str(review.get('cards_count', 0)) + '张价卡。本轮价卡写入' + str(review.get('writes', 0)) + '次，候选不等于已删除。</p>'
    labels = {'already_inherits_general': '已继承通用价', 'retained_higher_base_quote_evidence': '有明确较高成本依据，保留',
              'redundant_card_candidate': '冗余价卡候选，待处理', 'retained_cost_evidence_pending': '精确成本证据不足，保留待核',
              'retained_partial_cost_evidence': '仅部分型号证据充分，保留待核',
              'retained_no_comparable_native_general_price': '缺同单位通用价，保留待核'}
    body += b.table(['处置分类', '价卡数'], [[labels.get(k, k), v] for k, v in review.get('counts', {}).items()])
    return body + '<p>只有精确成本、型号及原生单位可比时才判断；不为报告排版执行删价或扩大原授权。<a href="general-preference-review.json">逐卡证据</a> · <a href="general-preference-review.csv">全量复核</a></p>'


def general_html(report):
    import pricing_brief as b
    general = report.get('general_price_watch') or {}
    alerts = general.get('alerts', [])
    body = '<p>独立检查当前配置，不依赖调用量，不用当前价改写历史账单。</p>'
    if alerts:
        body += '<p><strong>高关注：本站配置价低于通用价，' + str(len(alerts)) + '个分组/型号组合。</strong>仅提醒，不自动改其他价格。</p>'
        body += b.table(['精确型号 / 本站分组', '本站通用基础价', '本站当前配置基础价', '低价费项', '配置条数'], [
            [r['model'] + '\n' + str(r.get('group') or r.get('group_id')), b.configured_price_text(r['general_rates']),
             b.configured_price_text(r['local_rates']), ' / '.join(d['component'] for d in r['differences']), r['config_rows']] for r in alerts])
    elif general.get('status') == 'checked':
        body += '<p>本次' + str(general.get('total_configurations', 0)) + '个覆盖配置组合未发现低于通用价。</p>'
    if general.get('checked_at'):
        body += '<p>配置读取：' + escape(b.beijing_time(general['checked_at'])) + '（北京时间）；不代表缓存实测、媒体原生价或历史实扣。</p>'
    if general.get('status') != 'checked' or general.get('unverified_count'):
        body += '<p>通用价预警尚有未核实项：' + escape(str(general.get('unverified_count', general.get('status') or 'not_recorded'))) + '；缺数据不能判正常。</p>'
    return body + '<p><a href="general-price-watch.json">通用价预警全量结果与缺口</a> · <a href="general-price-watch.csv">逐项配置</a></p>'


def render(report):
    import pricing_brief as b
    review = report.get('account_capability_review') or account_capability.load_current('', report['window'])
    results = task_states(report, review)
    period = '—'.join(b.beijing_time(report['window'][k]) for k in ('start', 'end'))
    body = '<header class="masthead"><h1>' + b.REPORT_TITLE + '</h1><p>' + escape(period) + '（北京时间，截止不含）</p></header><main class="report-content">'
    body += '<div id="overview"><h2>检测总览</h2><p>一个每日20点任务，一份报告；按实际任务固定目录。正常只限已核实范围，异常、数值差异和证据不足分开，混合状态不算全部正常。</p>'
    scope = report.get('detection_scope') or {}
    if scope:
        body += '<p><strong>当前检测范围：</strong>启用、允许调度且绑定启用分组的账号，共' + str(len(scope.get('eligible_accounts', []))) + '个；原' + str(scope.get('accounts_before', 0)) + '个报告账号中，其余停用、关闭调度或无启用分组的账号不参与检测，也不列待核。状态核对时间：' + escape(b.beijing_time(scope.get('observed_at'))) + '（北京时间）。</p>'
        body += '<p>本报告仍使用上述固定窗口的真实业务账单，不把状态补读时间当成新的账单日期；未调用不等于异常，不为补价发付费请求。</p>'
    body += '<table><thead><tr><th>任务目录</th><th>结论</th><th>结果与限制</th></tr></thead><tbody>'
    for n, ((key, title), result) in enumerate(zip(b.TASKS, results), 1):
        body += '<tr><td><a href="#' + key + '">' + str(n) + '. ' + title + '</a></td><td>' + escape(result['status']) + '</td><td>' + escape(' '.join(filter(None, (result['abnormal'], result['pending'], result['normal'])))) + '</td></tr>'
    body += '</tbody></table><p>含自用与测试。配置读取和真实探测标实际时间，不混入历史核账；评分覆盖与更新状态分别列明。内部报告不向客户公开来源信息。</p></div>'
    contents = (lambda: score_html(review), lambda: price_html(report), lambda: fee_html(report),
                lambda: routing_html(report), lambda: b.catalogue_html(report['model_catalogue']),
                lambda: b.plaza_html(report['model_catalogue']), lambda: preference_html(report), lambda: general_html(report))
    for n, ((key, title), result, content) in enumerate(zip(b.TASKS, results, contents), 1):
        body += '<section id="' + key + '"><h2>' + title + '</h2>' + status_html(result) + content() + '</section>'
    body += '<details data-report-evidence><summary>核对范围与完整附件</summary><p>' + escape(report.get('scope_note', '覆盖不足不等于正常。')) + '</p>'
    body += '<p>已检查本站Token记录' + str(report.get('coverage', {}).get('local_token_rows_checked', 0)) + '条，可唯一确定对照报价' + str(report.get('coverage', {}).get('local_rows_with_unambiguous_quote', 0)) + '条。<a href="pricing-brief.json">完整计算与代表记录</a></p></details></main>'
    return body
