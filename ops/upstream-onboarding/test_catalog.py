import copy
import unittest
from catalog import evidence, price_diff, validate_alignment


class CatalogTests(unittest.TestCase):
    def test_missing_cache_and_long_context_are_not_blockers(self):
        result = validate_alignment({'input': '2', 'output': '8'}, {'input': '4', 'output': '16'}, '0.5')
        self.assertTrue(result['aligned'])
        self.assertEqual(result['missing_fields'], [])
        self.assertTrue(all(v == '0' for v in result['site_cache_prices'].values()))
        self.assertEqual(result['long_context_surcharge'], '0')

    def test_input_output_still_require_evidence(self):
        self.assertFalse(validate_alignment({'input': '2'}, {'input': '4', 'output': '16'}, '.5')['aligned'])
        self.assertFalse(validate_alignment({'input': '2', 'output': '9'}, {'input': '4', 'output': '16'}, '.5')['aligned'])

    def test_decimal_equivalence_is_not_a_price_change(self):
        a = [{'id': 'fixture', 'tiers': [{'input': 2, 'output': 8}]}]
        b = [{'id': 'fixture', 'tiers': [{'input': '2.0000', 'output': '8.0'}]}]
        self.assertEqual(price_diff(a, b)['status'], 'unchanged')

    def test_ignore_reference_cache_and_high_context_prices(self):
        a = [{'id': 'fixture', 'tiers': [{'input': 2, 'output': 8, 'cache_read': .04}]}]
        b = copy.deepcopy(a)
        b[0]['tiers'][0]['cache_read'] = .08
        b[0]['tiers'].append({'min_tokens': 200000, 'input': 99, 'output': 999})
        self.assertEqual(price_diff(a, b)['status'], 'unchanged')

    def test_upgrade_billable_change_requires_confirmation_never_overwrites(self):
        a = [{'id': 'fixture', 'tiers': [{'input': 2, 'output': 8}]}]
        b = [{'id': 'fixture', 'tiers': [{'input': 4, 'output': 8}]}]
        result = price_diff(a, b)
        self.assertEqual(result['status'], 'requires_user_confirmation')
        self.assertFalse(result['overwrite_performed'])
        self.assertEqual(a[0]['tiers'][0]['input'], 2)

    def test_stage1_is_reviewable_without_cache_or_long_context(self):
        probe = {'inventory': {'models': [{'id': 'fixture'}]},
                 'results': [{'status': 'passed', 'checks': [{'status': 'passed', 'usage': {}}]}],
                 'new_bills': [{'id': 1, 'input_tokens': 10, 'output_tokens': 5,
                                'input_cost': '.000040', 'output_cost': '.000080',
                                'total_cost': '.000120', 'actual_cost': '.000060', 'rate_multiplier': '.5'}]}
        result = evidence(probe)
        self.assertTrue(result['complete_required_price_matrix'])
        self.assertTrue(result['ready_for_user_review'])
        self.assertFalse(result['ready_for_stage2'])
        self.assertIsNone(result['observed_base_per_million']['cache_read'])
        self.assertEqual(result['acceptance_policy']['cache_usage_without_evidence'], 0)


if __name__ == '__main__':
    unittest.main()
