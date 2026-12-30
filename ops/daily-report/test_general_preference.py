import copy
import unittest

import general_preference as review


class GeneralPreferenceTests(unittest.TestCase):
    def setUp(self):
        self.window = {'date': '2026-12-30', 'start': '2026-12-30T00:00:00+08:00', 'end': '2026-12-30T20:00:00+08:00'}
        self.current = {**self.window, 'usage': [{'id': 1, 'account_id': 10, 'group_id': 5, 'model': 'exact',
            'created_at': '2026-12-30T10:00:00+08:00'}]}
        self.card = {'target': 'group', 'target_id': 5, 'target_name': 'group', 'group_ids': [5], 'slot': 0,
            'card': {'models': ['exact'], 'billing_mode': 'token', 'input_price': '0.000002'},
            'models': [{'model': 'exact', 'general_token_rates': dict.fromkeys(review.PARTS, '1'),
                        'general_exact_model': True}]}
        self.inventory = {'checked_at': '2026-12-30T12:00:00Z', 'groups_count': 2, 'channels_count': 1, 'cards': [self.card]}
        self.proof = {'identity': [{'account_id': 10, 'match': 'exact_origin_key',
            'upstream': [{'origin': 'https://supplier.invalid', 'account_ref': 'a', 'key_id': 20, 'group_id': 30}]}]}
        self.bill = {'id': 100, 'api_key_id': 20, 'group_id': 30, 'model': 'exact',
            'created_at': '2026-12-30T10:00:00+08:00', 'billing_mode': 'token', 'long_context_billing_applied': False,
            'input_tokens': 100, 'output_tokens': 100, 'cache_read_tokens': 100, 'cache_creation_tokens': 100,
            'input_cost': '.0001', 'output_cost': '.0001', 'cache_read_cost': '.0001',
            'cache_creation_cost': '.0001', 'total_cost': '.0004'}
        self.bills = {'providers': [{'origin': 'https://supplier.invalid', 'account_ref': 'a',
            'name': 'supplier', 'rows': [self.bill]}]}

    def build(self):
        return review.build(self.inventory, self.current, self.bills, self.proof)

    def test_complete_comparable_evidence_is_candidate_not_implicit_write(self):
        result = self.build()
        self.assertEqual(result['counts'], {'redundant_card_candidate': 1})
        self.assertEqual(result['writes'], 0)
        self.assertEqual(len(result['redundant_card_candidates']), 1)

    def test_missing_cache_is_unknown_not_free_or_safe_delete(self):
        self.bill.update(cache_creation_tokens=0, cache_creation_cost='0', total_cost='.0003')
        result = self.build()
        self.assertFalse(result['redundant_card_candidates'])
        point = result['cards'][0]['models'][0]['observed_supplier_base_quotes'][0]
        self.assertIsNone(point['rates']['cache_write'])

    def test_higher_observed_component_retains_card(self):
        self.bill.update(input_cost='.0002', total_cost='.0005')
        self.assertEqual(self.build()['counts'], {'retained_higher_base_quote_evidence': 1})

    def test_native_tool_cannot_use_token_family_fallback(self):
        self.card['card'].update(billing_mode='per_request', per_request_price='.01')
        result = self.build()
        self.assertEqual(result['counts'], {'retained_no_comparable_native_general_price': 1})
        self.assertFalse(result['redundant_card_candidates'])
        self.assertIsNone(result['review_rows'][0]['general_input'])

    def test_native_bill_diagnostic_tokens_never_establish_free_token_cost(self):
        self.bill.update(billing_mode='per_request', image_count=1)
        self.assertFalse(self.build()['cards'][0]['models'][0]['observed_supplier_base_quotes'])

    def test_extra_ttl_or_service_price_blocks_deletion(self):
        self.card['card']['cache_write_1h_price'] = 0
        self.assertFalse(self.build()['redundant_card_candidates'])

    def test_conflicting_versions_of_a_bill_are_not_chosen_or_averaged(self):
        self.bills['providers'][0]['rows'].append({**self.bill, 'total_cost': '.0005'})
        self.assertFalse(self.build()['cards'][0]['models'][0]['observed_supplier_base_quotes'])

    def test_one_good_bill_cannot_clear_a_conflicting_bill_or_uncovered_key(self):
        conflict = {**self.bill, 'id': 101}
        self.bills['providers'][0]['rows'].extend([conflict, {**conflict, 'total_cost': '.0005'}])
        self.assertFalse(self.build()['redundant_card_candidates'])
        self.bills['providers'][0]['rows'] = [self.bill]
        self.proof['identity'][0]['upstream'].append({**self.proof['identity'][0]['upstream'][0], 'key_id': 21})
        self.assertFalse(self.build()['redundant_card_candidates'])

    def test_null_catalogue_card_preserves_availability(self):
        self.card['card']['input_price'] = None
        self.assertEqual(self.build()['counts'], {'already_inherits_general': 1})

    def test_other_group_key_model_or_window_cannot_supply_cost(self):
        variants = [('group', None), ('key', None), ('model', None), ('cutoff', None), ('identity', None)]
        for variant, _ in variants:
            with self.subTest(variant=variant):
                original = copy.deepcopy((self.current, self.bills, self.proof))
                if variant == 'group':
                    self.current['usage'][0]['group_id'] = 6
                elif variant == 'key':
                    self.bill['api_key_id'] = 21
                elif variant == 'model':
                    self.bill['model'] = 'another'
                elif variant == 'cutoff':
                    self.bill['created_at'] = self.window['end']
                else:
                    self.proof['identity'][0]['match'] = 'unverified'
                self.assertFalse(self.build()['cards'][0]['models'][0]['observed_supplier_base_quotes'])
                self.current, self.bills, self.proof = original
                self.bill = self.bills['providers'][0]['rows'][0]

    def test_mapping_long_context_and_unknown_general_identity_block_deletion(self):
        self.current['usage'][0]['upstream_model_mismatch'] = True
        self.assertFalse(self.build()['redundant_card_candidates'])
        self.current['usage'][0].pop('upstream_model_mismatch')
        self.bill['long_context_billing_applied'] = True
        self.assertFalse(self.build()['redundant_card_candidates'])
        self.bill['long_context_billing_applied'] = False
        self.card['models'][0]['general_exact_model'] = False
        self.assertFalse(self.build()['redundant_card_candidates'])

    def test_persisted_long_context_flag_precedes_legacy_alias(self):
        self.bill['long_context'] = True
        self.assertTrue(self.build()['redundant_card_candidates'])
        self.bill['long_context_billing_applied'] = None
        self.bill['long_context'] = False
        self.assertFalse(self.build()['redundant_card_candidates'])

    def test_all_current_cards_and_model_rows_survive(self):
        card = copy.deepcopy(self.card)
        card.update(target='channel', target_id=9, group_ids=[6], slot=2)
        card['card']['models'].append('other')
        card['models'].append({'model': 'other', 'general_token_rates': {}})
        self.inventory['cards'].append(card)
        result = self.build()
        self.assertEqual(result['groups_count'], 2)
        self.assertEqual(result['channels_count'], 1)
        self.assertEqual(result['cards_count'], 2)
        self.assertEqual(len(result['review_rows']), 3)


if __name__ == '__main__':
    unittest.main()
