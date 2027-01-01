"""Capability evidence and report merge, with optional admin score-data upload. Never invokes a model."""
import argparse
from datetime import datetime
import hashlib
from html import escape
import json
import re
from pathlib import Path
import subprocess
import sys

VERDICTS = {'正常', '需观察', '有明确问题', '证据不足'}
SCORE_WEIGHTS = {'understanding': 10, 'constraints': 15, 'reasoning': 15,
                 'tools': 15, 'verification': 15, 'correction': 10,
                 'continuity': 10, 'truthfulness': 10}


def daily_score_rows(review):
    """Display explicitly assessed episodes only; never convert verdicts to IQ."""
    day = review.get('daily_scores')
    if day is None:
        return []
    if day.get('rubric') != 't3-task-performance-v1':
        raise ValueError('Unsupported performance scoring rubric')
    same = {'start': day['window_start'], 'end': day['window_end']}
    if not same_window(same, review['window']):
        raise ValueError('Daily scores belong to a different evidence window')
    account_names = {}
    for row in review.get('account_models', []):
        name = row.get('account')
        if row.get('account_id') is not None and isinstance(name, str) and name.strip():
            account_names.setdefault(row['account_id'], set()).add(name.strip())
    result = []
    for account in day['accounts']:
        values = []
        for sample in account['samples']:
            dims = sample['dimensions']
            if set(dims) != set(SCORE_WEIGHTS):
                raise ValueError('All eight dimensions must be explicit')
            earned = maximum = 0
            for name, weight in SCORE_WEIGHTS.items():
                value = dims[name]
                if value is None:
                    continue
                if isinstance(value, bool) or not isinstance(value, (int, float)) or not 0 <= value <= weight:
                    raise ValueError('Invalid performance dimension')
                earned += value
                maximum += weight
            if not maximum:
                raise ValueError('No applicable performance evidence')
            values.append(earned * 100 / maximum)
        names = account_names.get(account['account_id'], set())
        name = next(iter(names)) if len(names) == 1 else '账号名待核'
        label = f"{name}（#{account['account_id']}）"
        result.append([label, f'{sum(values) / len(values):.1f}' if values else '未评分',
                       len(values), account.get('assessment', '')])
    return result


def instant(value):
    result = datetime.fromisoformat(value.replace('Z', '+00:00'))
    if result.tzinfo is None:
        raise ValueError('Capability timestamps must include a timezone')
    return result


def same_window(left, right):
    return all(instant(left[k]) == instant(right[k]) for k in ('start', 'end'))


def validate(review, window):
    if not same_window(review['window'], window):
        raise ValueError('Capability evidence belongs to a different fixed window')
    for row in review.get('account_models', []):
        if row.get('verdict') not in VERDICTS:
            raise ValueError('Unsupported capability verdict')
        if row.get('verdict') == '正常' and not row.get('reviewed_replies'):
            raise ValueError('Unreviewed accounts cannot be declared normal')
    if any(key in review for key in ('raw_chat', 'messages', 'conversation')):
        raise ValueError('Raw conversation content must not enter report attachments')
    for comparison in review.get('comparisons', []):
        for side in ('left', 'right'):
            if len(comparison[side].get('quote') or '') > 240:
                raise ValueError('Only short redacted quotations are allowed')
    daily_score_rows(review)
    return review


def load_current(path, window):
    path = Path(path)
    if path.is_file():
        try:
            return validate(json.loads(path.read_text(encoding='utf-8')), window)
        except (ValueError, KeyError, TypeError) as error:
            reason = '当期能力证据文件未通过窗口或格式核对：' + type(error).__name__
    else:
        reason = '当期T3内容阅读及逐轮账号关联尚未完成；不能判账号能力正常。'
    return {'window': window, 'status': 'evidence_insufficient',
            'overview': reason, 'coverage_notes': ['20点后调用不在本期范围。'],
            'account_models': [], 'comparisons': [], 'gaps': [reason]}


def text(value):
    return escape(str(value if value is not None else '—'))


def table(headers, rows):
    return ('<table><thead><tr>' + ''.join('<th>' + text(x) + '</th>' for x in headers)
            + '</tr></thead><tbody>' + ''.join('<tr>' + ''.join('<td>' + text(x) + '</td>'
            for x in row) + '</tr>' for row in rows) + '</tbody></table>')


def native_link(value):
    # Native T3 links come verbatim from t3_thread_read; no arbitrary HTML/URL.
    value = value or ''
    if value.startswith('[') and '](t3-thread://' in value and value.endswith(')'):
        label, href = value[1:-1].split('](', 1)
        return '<a href="' + escape(href, quote=True) + '">' + text(label) + '</a>'
    return '原生会话链接未取得'


def side_html(side):
    result = '<p><strong>' + text(side.get('account')) + ' / ' + text(side.get('actual_model')) + '</strong> · '
    result += native_link(side.get('thread_link')) + ' · 北京时间' + text(side.get('beijing_time')) + '</p>'
    for label, key in [('承接阶段', 'stage'), ('用户目标', 'goal'), ('动作与工具', 'actions'),
                       ('执行及交付证据', 'result'), ('精确关联', 'identity'), ('短原句', 'quote')]:
        if side.get(key):
            result += '<p>' + label + '：' + text(side[key]) + '</p>'
    return result


def render(review, *, embedded=False, account_rows=True):
    body = '' if embedded else '<section id="account-capability"><h2>账号对话表现评分</h2>'
    body += '<p><strong>' + text(review.get('overview', '当期证据不足，不能判断正常。')) + '</strong></p>'
    for note in review.get('coverage_notes', []):
        body += '<p>' + text(note) + '</p>'
    scores = daily_score_rows(review)
    if scores:
        body += '<p>以下为100分制任务表现阶段分，不是真实IQ；未评分不计0分。首页按已评分日期等权平均，同日重算替换，不重复累计。覆盖截止仍为本节明确的时间窗。</p>'
        body += table(['账号', '当日表现分 / 100', '已评业务片段', '依据与限制'], scores)
    update = review.get('score_update')
    if update:
        labels = {'updated': '已更新', 'already_current': '已是最新', 'readback_confirmed': '已独立读回',
                  'evidence_insufficient': '证据不足，未更新', 'requires_initial_release': '待首次发布',
                  'read_failed': '评分接口尚不可用，本轮未写入', 'api_unavailable': '评分接口尚不可用，本轮未写入',
                  'write_unconfirmed': '写入结果不明，需先只读核对', 'result_unknown': '结果待核'}
        body += '<p><strong>首页评分更新：</strong>' + text(labels.get(update.get('status'), '尚未确认')) + '。'
        reason = update.get('reason', '')
        if reason and not re.fullmatch(r'[A-Z0-9_:]+', reason):
            body += text(reason)
        if review.get('score_feature_delivery', {}).get('initial_release_required'):
            body += '评分接口、首页均分列及每日更新链路已交付；首次启用仍需一次应用发布，以后每天只更新数据。本次未发布、不改调度。'
        body += '</p>'
    rows = review.get('account_models', [])
    if rows and account_rows:
        body += table(['账号 / ID · 实际型号', '可关联调用 / 实际阅读回复', '结论', '任务适配与依据'], [
            [r.get('account', '承接账号待关联') + ' #' + str(r.get('account_id') or '—') + ' · ' + r['actual_model'],
             str(r.get('calls', 0)) + ' / ' + str(r.get('reviewed_replies', 0)), r['verdict'], r['assessment']]
            for r in rows])
    for n, comparison in enumerate(review.get('comparisons', []), 1):
        body += '<details><summary>对照' + str(n) + '：' + text(comparison['title']) + '</summary>'
        body += side_html(comparison['left']) + side_html(comparison['right'])
        for label, key in [('执行区别与判断', 'judgment'), ('可比条件与混杂因素', 'conditions'), ('证据缺口', 'gaps')]:
            body += '<p><strong>' + label + '：</strong>' + text(comparison.get(key)) + '</p>'
        body += '</details>'
    if review.get('gaps'):
        body += '<p><strong>不能据此判正常：</strong>' + text('；'.join(review['gaps'])) + '</p>'
    body += ('<p>本节只读评价，不停号、恢复、降权或改变调度；用户可见结果缺陷不等于已查明供应方内部根因。'
             '<a href="account-capability-review.json">当期覆盖、逐轮关联与脱敏对照</a></p>')
    return body if embedded else body + '</section>'


def upsert_json_field(raw, key, value):
    """Change one top-level field without reserializing financial numbers."""
    decoder = json.JSONDecoder()
    pos = raw.index('{') + 1
    while True:
        while raw[pos].isspace(): pos += 1
        if raw[pos] == '}':
            prefix = '' if not raw[raw.index('{') + 1:pos].strip() else ','
            return raw[:pos] + prefix + json.dumps(key) + ':' + value + raw[pos:]
        name, end = decoder.raw_decode(raw, pos)
        colon = end
        while raw[colon].isspace(): colon += 1
        if raw[colon] != ':': raise ValueError('Invalid JSON object')
        start = colon + 1
        while raw[start].isspace(): start += 1
        _, end = decoder.raw_decode(raw, start)
        if name == key:
            return raw[:start] + value + raw[end:]
        pos = end
        while raw[pos].isspace(): pos += 1
        if raw[pos] == ',': pos += 1


def atomic(path, content):
    path = Path(path)
    pending = path.with_name('.' + path.name + '.capability-next')
    pending.write_text(content, encoding='utf-8')
    pending.replace(path)


def merge_existing(report_dir, review_path, skills_root, publish_scores=False):
    # Report-only by default. Optional uploads touch score data only, never
    # audit.execute, collection, business tests, browser or model probes.
    import run as daily
    import pricing_brief
    report_dir = Path(report_dir).resolve()
    review_path = Path(review_path).resolve()
    review_raw = review_path.read_text(encoding='utf-8')
    review = json.loads(review_raw)
    brief_path, analysis_path = report_dir / 'pricing-brief.json', report_dir / 'analysis.json'
    brief = daily.load(brief_path)
    validate(review, brief['window'])
    analysis = daily.load(analysis_path)
    validate(review, analysis['window'])
    if publish_scores:
        if review.get('daily_scores') is None:
            review['score_update'] = {'status': 'evidence_insufficient', 'reason': '未提供逐片段评分，不默认打分或调用写接口。'}
        else:
            try:
                response = subprocess.run(['node', str(Path(__file__).with_name('capability_scores.mjs')),
                    '--review', str(review_path), '--execute'], capture_output=True, text=True, timeout=180)
                line = (response.stdout or response.stderr).strip().splitlines()[-1]
                review['score_update'] = json.loads(line)
                review['score_update']['exit_status'] = response.returncode
            except (subprocess.TimeoutExpired, ValueError, IndexError):
                review['score_update'] = {'status': 'result_unknown', 'reason': '评分写入结果不明，下一轮先GET核对，不自动重发。'}
        review_raw = json.dumps(review, ensure_ascii=False, separators=(',', ':'))
        atomic(review_path, review_raw)
    brief['account_capability_review'] = review
    body = report_dir / 'body.html'
    atomic(body, pricing_brief.render(brief))
    candidate = report_dir / '.index-capability-next.html'
    candidate.unlink(missing_ok=True)
    subprocess.run([sys.executable, str(Path(skills_root) / 'html-report/scripts/report.py'),
                    'render', '--title', pricing_brief.REPORT_TITLE, '--body', str(body),
                    '--output', str(candidate), '--kind', 'current'], check=True)
    candidate.replace(report_dir / 'index.html')
    target = report_dir / 'account-capability-review.json'
    if target != review_path: atomic(target, review_raw)
    compact = {key: value for key, value in review.items()
               if key not in ('call_inventory', 'task_inventory', 'message_inventory')}
    compact['evidence_file'] = 'account-capability-review.json'
    compact_raw = json.dumps(compact, ensure_ascii=False, separators=(',', ':'))
    for path in (brief_path, analysis_path):
        raw = path.read_text(encoding='utf-8')
        # Analysis retains its original pricing_brief; add the account section independently.
        atomic(path, upsert_json_field(raw, 'account_capability_review', compact_raw))
    manifest_path = report_dir / 'manifest.json'
    manifest = json.loads(manifest_path.read_text(encoding='utf-8'))
    for name in ('body.html', 'index.html', 'account-capability-review.json', 'pricing-brief.json', 'analysis.json'):
        manifest[name] = hashlib.sha256((report_dir / name).read_bytes()).hexdigest()
    if (report_dir / 'account-score-update.json').is_file():
        manifest['account-score-update.json'] = hashlib.sha256((report_dir / 'account-score-update.json').read_bytes()).hexdigest()
    atomic(manifest_path, json.dumps(manifest, ensure_ascii=False, separators=(',', ':')))
    return {'status': review.get('status', 'completed_with_coverage_gaps'),
            'report': str(report_dir / 'index.html'), 'account_capability': str(target)}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--report-dir', required=True)
    parser.add_argument('--review-json', required=True)
    parser.add_argument('--skills-root', required=True)
    parser.add_argument('--publish-scores', action='store_true', help='Publish only explicit evidence-backed daily scores through the administrator API; never runs billing or probes')
    args = parser.parse_args()
    print(json.dumps(merge_existing(args.report_dir, args.review_json, args.skills_root, args.publish_scores), ensure_ascii=False))
