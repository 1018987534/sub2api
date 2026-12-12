import copy
import unittest
from catalog import evidence, price_diff, validate_alignment


class CatalogTests(unittest.TestCase):
    def test_missing_cache_and_long_context_are_not_blockers(self):
        result = validate_alignment({'input': '4', 'output': '16'}, {'input': '4', 'output': '16'}, '0.5')
        self.assertTrue(result['aligned'])
        self.assertEqual(result['missing_fields'], [])
        self.assertTrue(all(v is None for v in result['site_cache_prices'].values()))
        self.assertEqual(result['long_context_surcharge'], '0')

    def test_input_output_still_require_evidence(self):
        self.assertFalse(validate_alignment({'input': '2'}, {'input': '4', 'output': '16'}, '.5')['aligned'])
        self.assertFalse(validate_alignment({'input': '2', 'output': '9'}, {'input': '4', 'output': '16'}, '.5')['aligned'])

    def test_user_multipliers_never_change_base_alignment(self):
        upstream = {'input': '4', 'output': '16'}
        plaza = {'input': '4.0000', 'output': '16.0'}
        for multiplier in (None, '0', '0.0397', '0.5', '0.7', '2', 'user-managed'):
            with self.subTest(multiplier=multiplier):
                result = validate_alignment(upstream, plaza, multiplier)
                self.assertTrue(result['aligned'])
                self.assertEqual(result['comparison_basis'], 'base_per_million')
                self.assertEqual(result['multipliers'], 'user_managed_not_compared')
        self.assertEqual(upstream, {'input': '4', 'output': '16'})
        self.assertEqual(plaza, {'input': '4.0000', 'output': '16.0'})

    def test_discounted_price_must_not_replace_base_price(self):
        result = validate_alignment({'input': '4', 'output': '16'}, {'input': '2', 'output': '8'}, '2')
        self.assertFalse(result['aligned'])
        self.assertEqual(result['differences'], {'input': '-2', 'output': '-8'})

    def test_cache_read_is_compared_when_quoted_and_not_implicitly_free(self):
        upstream = {'input': '4', 'output': '16', 'cache_read': '0.4', 'cache_write': '0'}
        self.assertFalse(validate_alignment(upstream, {'input': '4', 'output': '16'})['aligned'])
        self.assertFalse(validate_alignment(upstream, {**upstream, 'cache_read': '0'})['aligned'])
        result = validate_alignment(upstream, upstream, '0.0397')
        self.assertTrue(result['aligned'])
        self.assertEqual(result['site_cache_prices']['cache_read'], '0.4')
        self.assertEqual(result['site_cache_prices']['cache_write'], '0')

    def test_decimal_equivalence_is_not_a_price_change(self):
        a = [{'id': 'fixture', 'tiers': [{'input': 2, 'output': 8}]}]
        b = [{'id': 'fixture', 'tiers': [{'input': '2.0000', 'output': '8.0'}]}]
        self.assertEqual(price_diff(a, b)['status'], 'unchanged')

    def test_cache_and_context_quote_changes_require_confirmation(self):
        a = [{'id': 'fixture', 'tiers': [{'input': 2, 'output': 8, 'cache_read': .04}]}]
        b = copy.deepcopy(a)
        b[0]['tiers'][0]['cache_read'] = .08
        b[0]['tiers'].append({'min_tokens': 200000, 'input': 99, 'output': 999})
        self.assertEqual(price_diff(a, b)['status'], 'requires_user_confirmation')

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
        self.assertIsNone(result['acceptance_policy']['cache_price_without_evidence'])
        self.assertEqual(result['observed_base_per_million']['input'], ['4'])
        self.assertEqual(result['observed_base_per_million']['output'], ['16'])
        self.assertEqual(result['actual_total'], '0.000060')


if __name__ == '__main__':
    unittest.main()
