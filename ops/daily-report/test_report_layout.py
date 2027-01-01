import copy
from html.parser import HTMLParser
import unittest
from unittest.mock import patch

import pricing_brief as brief
import report_layout as layout
from test_pricing_brief import fixture


class Sections(HTMLParser):
    def __init__(self):
        super().__init__()
        self.ids = []
        self.headings = []
        self.current = None

    def handle_starttag(self, tag, attrs):
        if tag == 'section' or dict(attrs).get('id') == 'overview': self.ids.append(dict(attrs).get('id'))
        if tag == 'h2': self.current = ''

    def handle_data(self, value):
        if self.current is not None: self.current += value

    def handle_endtag(self, tag):
        if tag == 'h2':
            self.headings.append(self.current)
            self.current = None


class TaskReportTests(unittest.TestCase):
    def report(self):
        return brief.build(*fixture(), {}, {})

    def states(self, report):
        return layout.task_states(report, report.get('account_capability_review') or {'window': report['window']})

    def part(self, body, key):
        return body.split('<section id="' + key + '">', 1)[1].split('</section>', 1)[0]

    def test_title_and_fixed_task_directory(self):
        body = brief.render(self.report())
        parsed = Sections(); parsed.feed(body)
        self.assertIn('<h1>稳定性检测</h1>', body)
        self.assertEqual(parsed.ids, ['overview'] + [key for key, _ in brief.TASKS])
        self.assertEqual(parsed.headings, ['检测总览'] + [title for _, title in brief.TASKS])
        for key, _ in brief.TASKS:
            self.assertIn('href="#' + key + '"', body)
            text = self.part(body, key)
            for label in ('正常', '异常／差异', '待核／未完成'):
                self.assertIn('<h3>' + label + '</h3>', text)

    def test_partial_quote_coverage_is_not_all_normal(self):
        report = self.report()
        report['price_differences'] = []
        report['unverified'] = [{'supplier': 'S', 'model': 'pending', 'local_rows': 2}]
        result = self.states(report)[1]
        self.assertEqual(result['status'], '待核')
        self.assertTrue(result['normal']); self.assertTrue(result['pending'])

    def test_zero_coverage_is_pending_not_zero_problems(self):
        report = self.report()
        report.update(price_differences=[], base_fee_differences=[], unverified=[])
        report['coverage']['local_rows_with_unambiguous_quote'] = 0
        for result in self.states(report)[1:3]:
            self.assertEqual(result['status'], '待核'); self.assertFalse(result['normal'])

    def test_actual_units_can_be_normal_while_fee_link_remains_incomplete(self):
        report=self.report()
        report.update(price_differences=[],base_fee_differences=[],unverified=[],
                      unit_only_observations=[{'unit_difference':False}])
        report['coverage']['local_rows_with_unambiguous_quote']=0
        result=self.states(report)
        self.assertEqual(result[1]['status'],'正常')
        self.assertEqual(result[2]['status'],'待核')

    def test_difference_and_gap_can_coexist(self):
        report = self.report()
        report['unverified'] = [{'supplier': 'S', 'model': 'pending', 'local_rows': 1}]
        self.assertEqual(self.states(report)[1]['status'], '差异，另有待核')

    def test_capability_score_is_separate_from_api_update(self):
        report = self.report()
        report['account_capability_review'] = {'window': report['window'], 'coverage': {'complete': True},
            'account_models': [{'account': 'xiaobai', 'actual_model': 'real-model', 'calls': 1,
                'reviewed_replies': 1, 'verdict': '正常', 'assessment': '已读范围正常'}],
            'score_update': {'status': 'read_failed'}}
        result = self.states(report)[0]
        self.assertTrue(result['normal']); self.assertEqual(result['status'], '待核')
        body = self.part(brief.render(report), 'account-capability')
        self.assertIn('xiaobai', body); self.assertIn('本轮未写入', body)
        self.assertNotIn('100.0', body)

    def test_price_watch_and_custom_cards_have_their_own_tasks(self):
        report = self.report()
        rates = dict(input='4', output='20', cache_read=None, cache_write=None)
        report['general_price_watch'] = {'status': 'checked', 'checked_at': '2027-01-01T12:00:00Z',
            'alerts': [{'model': 'only-general-watch', 'group_id': 8, 'general_rates': rates,
                        'local_rates': {**rates, 'input': '2'}, 'config_rows': 1,
                        'differences': [{'component': 'input'}]}]}
        report['general_preference_review'] = {'status': 'checked', 'groups_count': 3,
            'channels_count': 2, 'cards_count': 1, 'writes': 0, 'counts': {'already_inherits_general': 1}}
        body = brief.render(report)
        self.assertNotIn('only-general-watch', self.part(body, 'price'))
        self.assertIn('only-general-watch', self.part(body, 'general-price'))
        self.assertIn('3组 / 2渠道', self.part(body, 'preference'))
        self.assertNotIn('3组 / 2渠道', self.part(body, 'price'))

    def test_directory_evidence_is_not_suppressed_by_plaza_failure(self):
        report = self.report()
        report['model_catalogue'].update(status='unverified', reason='PLAZA_UNAVAILABLE',
            counts={}, catalogue_results=[{'status': 'verified'}], new_models=[])
        body = self.part(brief.render(report), 'catalogue')
        self.assertIn('1个已通过真实调用精确验账', body)
        self.assertIn('仍独立列出', body)
        self.assertTrue(self.states(report)[4]['normal'])
        self.assertEqual(self.states(report)[5]['status'], '待核')

    def test_plaza_write_and_probe_are_in_different_sections(self):
        current, bills, proof = fixture()
        watch = {'plaza': {'status': 'collected', 'models': [
            {'id': 'deepseek-v4.1-flash-1214', 'tiers': [{}]}]},
            'plaza_autofill': {'applied_count': 1, 'before_count': 126, 'after_count': 127,
                              'display_outcomes': {'preserved_hidden_models': ['manual-hidden']}}}
        body = brief.render(brief.build(current, bills, proof, {}, {}, watch=watch))
        self.assertIn('型号126→127', self.part(body, 'plaza'))
        self.assertIn('manual-hidden', self.part(body, 'plaza'))
        self.assertNotIn('型号126→127', self.part(body, 'catalogue'))
        self.assertNotIn('manual-hidden', self.part(body, 'catalogue'))

    def test_redundant_candidates_are_not_deletion_receipts(self):
        report = self.report()
        report['general_preference_review'] = {'status': 'checked_with_evidence_gaps',
            'counts': {'redundant_card_candidate': 1}, 'redundant_card_candidates': [{}], 'writes': 0}
        state = self.states(report)[6]
        self.assertIn('待处理', state['status']); self.assertIn('尚非删除回执', state['abnormal'])
        self.assertIn('本轮价卡写入0次', brief.render(report))

    def test_no_activity_is_not_runtime_normal(self):
        report = self.report()
        report['account_review'] = {'accounts': [{'activity': 'no_activity', 'unconfirmed': 0}]}
        self.assertEqual(self.states(report)[3]['status'], '待核')
        self.assertFalse(self.states(report)[3]['normal'])

    def test_todo_or_unconfirmed_requests_do_not_disappear(self):
        report = self.report()
        report['account_review'] = {'accounts': [{'activity': 'observed', 'unconfirmed': 1}]}
        self.assertEqual(self.states(report)[3]['status'], '待核')

    def test_render_only_does_not_mutate_evidence_or_call_external_commands(self):
        report = self.report(); original = copy.deepcopy(report)
        with patch('subprocess.run', side_effect=AssertionError('no external work during rendering')):
            brief.render(report)
        self.assertEqual(report, original)


if __name__ == '__main__': unittest.main()
