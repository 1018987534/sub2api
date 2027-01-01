import copy
import unittest
import audit_scope
import audit
import report_layout


class RoutableScopeTests(unittest.TestCase):
    def test_no_routable_account_is_skipped_instead_of_a_price_gap(self):
        results = report_layout.task_states({'detection_scope': {'eligible_accounts': [], 'usage_in_scope': 0}}, {})
        self.assertTrue(all(r['status'] == '无可检测账号，跳过' for r in results[1:]))

    def test_enabled_but_unused_account_does_not_create_missing_price_alerts(self):
        results = report_layout.task_states({'detection_scope': {'eligible_accounts': [1], 'usage_in_scope': 0}}, {})
        self.assertEqual(results[1]['status'], '本期无实际账单，跳过')
        self.assertEqual(results[2]['status'], '本期无实际账单，跳过')

    def fixture(self):
        accounts = [dict(id=i, type='apikey', status='active', schedulable=True,
                         group_ids=[10], base_origin='https://active.test', supplier_id=1) for i in range(1, 7)]
        accounts[1]['schedulable'] = False
        accounts[2]['status'] = 'error'
        accounts[3]['group_ids'] = []
        accounts[4]['group_ids'] = [11]
        accounts[5]['deleted_at'] = '2027-01-01T00:00:00Z'
        data = dict(accounts=accounts, groups=[dict(id=10, status='active'), dict(id=11, status='inactive')],
                    suppliers=[dict(id=1, name='active', base_url='https://active.test')],
                    usage=[dict(id=i, account_id=i, group_id=10) for i in range(1, 7)], errors=[], collected_at='2027-01-01T17:00:00Z')
        return data, {'account_scope': 'enabled_customer_routable'}

    def test_only_enabled_and_active_bound_accounts_are_inspected_without_input_mutation(self):
        data, config = self.fixture(); original = copy.deepcopy(data)
        result = audit_scope.view(data, config)
        self.assertEqual([a['id'] for a in result['accounts']], [1])
        self.assertEqual([r['id'] for r in result['usage']], [1])
        self.assertEqual(result['detection_scope']['exclusion_counts']['no_active_customer_group'], 2)
        self.assertEqual(data, original)
        self.assertEqual(audit_scope.view(result, config), result)

    def test_historical_usage_does_not_establish_current_group_binding(self):
        data, config = self.fixture(); data['accounts'][0].pop('group_ids')
        result = audit_scope.view(data, config)
        self.assertFalse(result['accounts']); self.assertFalse(result['usage'])
        self.assertEqual(result['detection_scope']['exclusion_counts']['group_binding_not_read'], 1)

    def test_disabled_audit_only_supplier_cannot_return_through_configuration(self):
        data, config = self.fixture(); data['accounts'][0]['schedulable'] = False
        config.update(audit_sources=[dict(origin='https://active.test', name='audit', supplier_id=1)])
        providers, _ = audit.provider_inventory(data, config)
        self.assertEqual(providers, [])

    def test_actual_bill_scope_keeps_only_verified_keys_of_selected_accounts(self):
        data, config = self.fixture(); current = audit_scope.view(data, config)
        bills = {'providers': [dict(origin='https://active.test', account_ref='a', rows=[dict(id=1, api_key_id=7), dict(id=2, api_key_id=8)])]}
        proof = {'identity': [dict(account_id=1, match='exact_origin_key', upstream=[dict(origin='https://active.test', account_ref='a', key_id=7)]),
                              dict(account_id=2, match='exact_origin_key', upstream=[dict(origin='https://active.test', account_ref='a', key_id=8)])]}
        self.assertEqual([b['id'] for b in audit_scope.bills_view(bills, current, proof)['providers'][0]['rows']], [1])

    def test_cached_model_results_cannot_restore_disabled_accounts_or_quotes(self):
        watch = {'probes': [dict(local_accounts=[1, 2], origin='https://active.test', comparisons=[{'rates': 'old'}]),
                            dict(local_accounts=[2], origin='https://active.test')], 'daily_requests': 20}
        original = copy.deepcopy(watch)
        result = audit_scope.bill_only_watch(audit_scope.watch_view(watch, {'https://active.test'}, {1}))
        self.assertEqual(len(result['probes']), 1); self.assertEqual(result['probes'][0]['local_accounts'], [1])
        self.assertNotIn('comparisons', result['probes'][0]); self.assertEqual(result['daily_requests'], 20)
        self.assertEqual(watch, original)

    def test_current_metadata_is_not_inferred_or_written_back_to_original(self):
        data, _ = self.fixture(); original = copy.deepcopy(data)
        meta = {'source': 'production_admin_api', 'observed_at': '2027-01-02T00:00:00+08:00',
                'groups': data['groups'], 'accounts': [dict(id=1, status='active', schedulable=False, group_ids=[10])]}
        result = audit_scope.apply_account_metadata(data, meta)
        self.assertFalse(result['accounts'][0]['schedulable']); self.assertEqual(data, original)
        with self.assertRaises(ValueError): audit_scope.apply_account_metadata(data, {**meta, 'source': 'unverified'})
