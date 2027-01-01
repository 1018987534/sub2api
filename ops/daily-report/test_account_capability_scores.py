import math
import unittest
import account_capability as cap

WINDOW = {'start': '2026-12-29T00:00:00+08:00', 'end': '2026-12-29T20:00:00+08:00'}


class PerformanceScoreTests(unittest.TestCase):
    def review(self):
        return {'window': WINDOW, 'daily_scores': {
            'rubric': 't3-task-performance-v1', 'date': '2026-12-29',
            'window_start': WINDOW['start'], 'window_end': WINDOW['end'],
            'accounts': [{'account_id': 42, 'assessment': '已查执行证据，非IQ', 'samples': [
                {'dimensions': dict(cap.SCORE_WEIGHTS)}]}]}}

    def test_explicit_scores_and_unknown_are_distinct(self):
        r = self.review()
        self.assertEqual(cap.daily_score_rows(r)[0][1:3], ['100.0', 1])
        r['daily_scores']['accounts'][0]['samples'] = []
        self.assertEqual(cap.daily_score_rows(r)[0][1:3], ['未评分', 0])
        self.assertEqual(cap.daily_score_rows({'window': WINDOW, 'account_models': [{'verdict': '正常'}]}), [])

    def test_not_applicable_is_normalized_and_zero_is_real(self):
        r = self.review(); d = r['daily_scores']['accounts'][0]['samples'][0]['dimensions']
        d['tools'] = None
        self.assertEqual(cap.daily_score_rows(r)[0][1], '100.0')
        for key in d: d[key] = 0
        self.assertEqual(cap.daily_score_rows(r)[0][1], '0.0')

    def test_score_table_shows_exact_account_name_across_models(self):
        r = self.review()
        r['daily_scores']['accounts'][0]['account_id'] = 12457
        r['account_models'] = [
            {'account_id': 12457, 'account': 'xiaobai', 'actual_model': model,
             'verdict': '需观察', 'assessment': '已查执行证据'}
            for model in ('gpt-6.1-sol', 'gpt-6.3-astra')]
        self.assertEqual(cap.daily_score_rows(r)[0][0], 'xiaobai（#12457）')
        self.assertIn('<th>账号</th>', cap.render(r))
        self.assertIn('<td>xiaobai（#12457）</td>', cap.render(r))
        self.assertNotIn('account_name', r['daily_scores']['accounts'][0])

    def test_missing_or_conflicting_names_are_not_invented(self):
        for rows in ([], [{'account_id': 99, 'account': 'xiaobai'}],
                     [{'account_id': 42, 'account': '  '}],
                     [{'account_id': 42, 'account': 'xiaobai'},
                      {'account_id': 42, 'account': 'other'}]):
            with self.subTest(rows=rows):
                r = self.review(); r['account_models'] = rows
                self.assertEqual(cap.daily_score_rows(r)[0][0], '账号名待核（#42）')

    def test_score_table_escapes_account_name(self):
        r = self.review()
        r['account_models'] = [{'account_id': 42, 'account': '<b>xiaobai</b>',
            'actual_model': 'exact-model', 'verdict': '需观察', 'assessment': '证据'}]
        rendered = cap.render(r)
        self.assertIn('&lt;b&gt;xiaobai&lt;/b&gt;（#42）', rendered)
        self.assertNotIn('<b>xiaobai</b>', rendered)

    def test_rejects_bad_dimensions_and_wrong_windows(self):
        for value in (True, math.nan, math.inf, -1, 11):
            r = self.review(); r['daily_scores']['accounts'][0]['samples'][0]['dimensions']['understanding'] = value
            with self.assertRaises(ValueError): cap.daily_score_rows(r)
        r = self.review(); r['daily_scores']['window_end'] = '2026-12-29T21:00:00+08:00'
        with self.assertRaises(ValueError): cap.daily_score_rows(r)
        r = self.review(); r['daily_scores']['accounts'][0]['samples'][0]['dimensions']['extra'] = 1
        with self.assertRaises(ValueError): cap.daily_score_rows(r)

    def test_only_fifth_section_renders_scores_and_pending_updates(self):
        r = self.review(); r['score_update'] = {'status': 'read_failed', 'reason': '接口未启用'}
        result = cap.render(r)
        self.assertIn('5. 账号能力判断', result)
        self.assertIn('100.0', result)
        self.assertIn('接口未启用', result)
        self.assertNotIn('<h2>6.', result)


if __name__ == '__main__':
    unittest.main()
