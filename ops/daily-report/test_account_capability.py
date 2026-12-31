import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import account_capability as cap


WINDOW = {'start': '2026-12-31T00:00:00+08:00', 'end': '2026-12-31T20:00:00+08:00'}


class CapabilityTests(unittest.TestCase):
    def review(self):
        return {'window': WINDOW, 'status': 'completed_with_coverage_gaps',
                'overview': '有限样本，缺口不判正常', 'coverage_notes': ['20点后未覆盖'],
                'account_models': [{'account': 'A', 'account_id': 1,
                                    'actual_model': 'exact-model', 'calls': 3,
                                    'reviewed_replies': 1, 'verdict': '需观察',
                                    'assessment': '有纠正，不推断持续性问题'}], 'comparisons': []}

    def test_equivalent_timezone_window(self):
        self.assertTrue(cap.same_window(WINDOW, {'start': '2026-12-30T16:00:00Z', 'end': '2026-12-31T12:00:00Z'}))

    def test_late_run_cannot_extend_window(self):
        with self.assertRaises(ValueError):
            cap.validate(self.review(), {**WINDOW, 'end': '2026-12-31T21:00:00+08:00'})

    def test_naive_timestamp_rejected(self):
        with self.assertRaises(ValueError): cap.instant('2026-12-31T00:00:00')

    def test_unreviewed_cannot_be_normal(self):
        r = self.review(); r['account_models'][0].update(verdict='正常', reviewed_replies=0)
        with self.assertRaises(ValueError): cap.validate(r, WINDOW)

    def test_no_invented_scores(self):
        r = self.review(); r['account_models'][0]['verdict'] = 'IQ 140'
        with self.assertRaises(ValueError): cap.validate(r, WINDOW)

    def test_missing_current_evidence_explicitly_insufficient(self):
        r = cap.load_current('/not-present/capability.json', WINDOW)
        self.assertEqual(r['status'], 'evidence_insufficient')
        self.assertIn('不能判', cap.render(r))

    def test_stale_evidence_not_reused(self):
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'review.json'; r = self.review()
            r['window'] = {**WINDOW, 'start': '2026-12-30T00:00:00+08:00'}
            path.write_text(json.dumps(r))
            self.assertEqual(cap.load_current(path, WINDOW)['status'], 'evidence_insufficient')

    def test_report_escapes_text(self):
        r = self.review(); r['overview'] = '<script>bad</script>'
        body = cap.render(r)
        self.assertIn('5. 账号能力判断', body)
        self.assertIn('&lt;script&gt;', body); self.assertNotIn('<script>', body)

    def test_only_native_thread_links(self):
        self.assertNotIn('href=', cap.native_link('[bad](javascript:bad)'))
        self.assertIn('t3-thread://', cap.native_link('[任务](t3-thread://v2/env/thread)'))

    def test_financial_lexemes_unchanged(self):
        raw = '{"fee":0.123456789012345678901,"nullable":null,"n":9007199254740993}'
        result = cap.upsert_json_field(raw, 'review', '{"status":"gap"}')
        self.assertTrue(result.startswith(raw[:-1] + ','))
        self.assertIn('0.123456789012345678901', result)
        self.assertIn('9007199254740993', result)

    def test_repeat_merge_does_not_duplicate_field(self):
        raw = '{ "x":1, "review" : {"nested":[1,{"k":"}"}]}, "last":2 }'
        result = cap.upsert_json_field(raw, 'review', '{"new":true}')
        self.assertEqual(json.loads(result), {'x': 1, 'review': {'new': True}, 'last': 2})
        self.assertIn('"last":2', result)

    def test_empty_json(self):
        self.assertEqual(json.loads(cap.upsert_json_field('{ }', 'x', 'null')), {'x': None})

    def test_raw_chats_and_long_quotes_rejected(self):
        r = self.review(); r['raw_chat'] = 'body'
        with self.assertRaises(ValueError): cap.validate(r, WINDOW)
        del r['raw_chat']; r['comparisons'] = [{'left': {'quote': 'x' * 241}, 'right': {}}]
        with self.assertRaises(ValueError): cap.validate(r, WINDOW)

    def test_merge_uses_only_existing_data_and_report_renderer(self):
        with tempfile.TemporaryDirectory() as root:
            root = Path(root); r = self.review(); rp = root / 'account-capability-review.json'
            rp.write_text(json.dumps(r, ensure_ascii=False))
            original = '{"window":' + json.dumps(WINDOW) + ',"fee":0.123456789012345678901}'
            for name in ('pricing-brief.json', 'analysis.json'): (root / name).write_text(original)
            (root / 'manifest.json').write_text('{}')
            def rendered(command, **kwargs):
                Path(command[command.index('--output') + 1]).write_text('rendered')
            with patch('pricing_brief.render', return_value='five sections'), patch.object(cap.subprocess, 'run', side_effect=rendered) as run:
                result = cap.merge_existing(root, rp, '/skills')
            self.assertEqual(run.call_count, 1)
            self.assertEqual(result['report'], str((root / 'index.html').resolve()))
            self.assertTrue((root / 'analysis.json').read_text().startswith(original[:-1] + ','))
            self.assertIn('account-capability-review.json', json.loads((root / 'manifest.json').read_text()))


if __name__ == '__main__': unittest.main()
