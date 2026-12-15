import copy
import unittest
from catalog import compare_bill_pair, evidence, price_diff, validate_alignment


class CatalogTests(unittest.TestCase):
    def billing_pair(self):
        base = {'id': 1, 'request_id': 'client:local-id', 'model': 'fixture',
                'input_tokens': 20, 'output_tokens': 5, 'cache_read_tokens': 10, 'cache_creation_tokens': 0,
                'input_cost': '.000080', 'output_cost': '.000080', 'cache_read_cost': '.000004',
                'cache_creation_cost': '0', 'total_cost': '.000164'}
        return {'local': {**base, 'account_id': 11, 'group_id': 12, 'api_key_id': 13,
                          'upstream_request_id': 'remote-id', 'actual_cost': '.0001148', 'rate_multiplier': '.7'},
                'upstream': {**base, 'id': 2, 'request_id': 'client:remote-id', 'api_key_id': 14, 'group_id': 15,
                             'actual_cost': '.000082', 'rate_multiplier': '.5'},
                'expected': {'account_id': 11, 'group_id': 12, 'api_key_id': 13, 'upstream_api_key_id': 14,
                             'upstream_group_id': 15, 'model': 'fixture'},
                'upstream_id_scheme': 'sub2api-client',
                'prices': {'input': '4', 'output': '16', 'cache_read': '.4', 'cache_write': '0'}}

    def test_bill_pair_requires_link_and_scope_despite_identical_costs(self):
        pair = self.billing_pair()
        self.assertTrue(compare_bill_pair(pair)['aligned'])
        for side, field, value in [('local', 'upstream_request_id', 'wrong-id'),
                                   ('local', 'account_id', 99), ('upstream', 'api_key_id', 99),
                                   ('upstream', 'group_id', 99), ('upstream', 'model', 'different')]:
            with self.subTest(side=side, field=field):
                changed = copy.deepcopy(pair); changed[side][field] = value
                self.assertFalse(compare_bill_pair(changed)['aligned'])

    def test_bill_pair_recomputes_base_price_and_ignores_actual_discounts(self):
        pair = self.billing_pair()
        self.assertTrue(compare_bill_pair(pair)['aligned'])
        pair['prices']['input'] = '2'
        self.assertFalse(compare_bill_pair(pair)['aligned'])

    def test_bill_pair_detects_missing_cache_price_tokens_and_component_errors(self):
        for mutate in ('missing_quote', 'missing_field', 'token_difference', 'bad_sum'):
            with self.subTest(mutate=mutate):
                pair = self.billing_pair()
                if mutate == 'missing_quote': del pair['prices']['cache_read']
                elif mutate == 'missing_field': del pair['upstream']['cache_read_cost']
                elif mutate == 'token_difference': pair['upstream']['cache_read_tokens'] = 0
                else:
                    pair['local']['total_cost'] = '.000160'
                    pair['upstream']['total_cost'] = '.000160'
                self.assertFalse(compare_bill_pair(pair)['aligned'])

    def test_bill_pair_accepts_only_observed_alias_chain(self):
        pair = self.billing_pair()
        pair['local'].update(requested_model='fixture', upstream_model='canonical', upstream_response_model='canonical')
        pair['upstream']['model'] = 'canonical'
        self.assertFalse(compare_bill_pair(pair)['aligned'])
        pair['model_relation'] = {'requested': 'fixture', 'sent': 'canonical', 'response': 'canonical', 'billed': 'canonical'}
        result = compare_bill_pair(pair)
        self.assertTrue(result['aligned'])
        self.assertFalse(result['exact_model_name_match'])
        self.assertTrue(result['observed_alias_chain'])
        del pair['local']['requested_model']  # Admin DTO exposes RequestedModel as model.
        self.assertTrue(compare_bill_pair(pair)['aligned'])
        # A provider may expose an alias unchanged on the wire and bill its
        # canonical response model; do not rewrite either original bill.
        pair['local']['upstream_model'] = 'fixture'
        pair['model_relation']['sent'] = 'fixture'
        self.assertTrue(compare_bill_pair(pair)['aligned'])
        pair['local']['upstream_response_model'] = 'different'
        self.assertFalse(compare_bill_pair(pair)['aligned'])

    def test_bill_pair_unit_total_is_not_token_component_sum(self):
        pair = self.billing_pair()
        for row in (pair['local'], pair['upstream']):
            for field in ('input_tokens', 'output_tokens', 'cache_read_tokens', 'cache_creation_tokens',
                          'input_cost', 'output_cost', 'cache_read_cost', 'cache_creation_cost'):
                row[field] = 0
            row['total_cost'] = '.00165'
        pair['local']['billing_tier'] = 'characters:11'
        pair['unit_billing'] = {'unit': 'characters', 'units': 11, 'price': '.00015'}
        self.assertTrue(compare_bill_pair(pair)['aligned'])
        pair['unit_billing']['units'] = 1
        self.assertFalse(compare_bill_pair(pair)['aligned'])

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
