import copy
import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location('audit_metering_test', Path(__file__).with_name('audit.py'))
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)
m = audit.metering


def fixture():
    local = {'id': 1, 'account_id': 7, 'request_id': 'client:local',
             'created_at': '2026-12-18T16:00:30+08:00', 'model': 'gemini-case',
             'input_tokens': 0, 'cache_read_tokens': 77987, 'output_tokens': 6727,
             'cache_creation_tokens': 0, 'actual_cost': '.01243011', 'total_cost': '.031075275'}
    bill = {**local, 'id': 10, 'request_id': 'client:other', 'api_key_id': 88,
            'input_tokens': 77987, 'cache_read_tokens': 0, 'actual_cost': '.02511495', 'total_cost': '.0837165'}
    current = {'start': '2026-12-18T00:00:00+08:00', 'end': '2026-12-18T20:00:00+08:00', 'usage': [local]}
    source = {'origin': 'https://q.example', 'account_ref': 'account-a', 'supplier_id': '2',
              'name': 'Qiao', 'currency': 'supplier_credits', 'rows': [bill]}
    scope = {'origin': source['origin'], 'account_ref': source['account_ref'], 'key_id': 88}
    proof = {'count_checks': [{**scope, 'production_accounts': [7]}],
             'identity': [{'account_id': 7, 'match': 'exact_origin_key', 'upstream': [scope]}], 'exact_matches': []}
    return current, {'providers': [source]}, proof


class MeteringRiskTests(unittest.TestCase):
    def test_one_redistribution_is_reported_despite_quantity_tolerance(self):
        c, b, p = fixture(); original = copy.deepcopy((c, b, p))
        risks = m.build(c, b, p)
        self.assertEqual(len(risks), 1)
        risk = risks[0]
        self.assertFalse(risk['exact_request_attribution'])
        self.assertFalse(risk['quantity_tolerance_applies'])
        self.assertIsNone(risk['confirmed_loss'])
        self.assertEqual((c, b, p), original)
        result = {'providers': b['providers'], 'brand_coverage': [{'name': 'Qiao', 'supplier_id': '2', 'bill_rows': 1}],
                  'findings': [], 'followthrough': {'metering_risks': risks}}
        verdict = audit.billing_conclusions(result)
        self.assertNotIn('Qiao', verdict['normal'])
        self.assertEqual(verdict['abnormal'][0]['reviews'][0]['code'], 'INPUT_CACHE_REDISTRIBUTION')

    def test_genuine_cache_and_mixed_input_match_normally(self):
        for i, cache in [(0, 77987), (123, 77864), (77987, 0)]:
            c, b, p = fixture()
            for row in [c['usage'][0], b['providers'][0]['rows'][0]]:
                row.update(input_tokens=i, cache_read_tokens=cache)
            self.assertEqual(m.build(c, b, p), [])

    def test_only_explicit_unique_request_evidence_upgrades_association(self):
        c, b, p = fixture()
        scope = p['count_checks'][0]
        p['exact_matches'] = [{**scope, 'local_usage_id': 1, 'bill_id': 10}]
        risk = m.build(c, b, p)[0]
        self.assertEqual(risk['association'], 'explicit_request_id')
        self.assertTrue(risk['exact_request_attribution'])
        self.assertIsNone(risk['confirmed_loss'])
        self.assertEqual(len(m.build(c, b, p)), 1)

    def test_ambiguous_duplicates_stay_a_multiset_not_arbitrary_joins(self):
        c, b, p = fixture(); c['usage'].append({**c['usage'][0], 'id': 2})
        risk = m.build(c, b, p)[0]
        self.assertTrue(risk['ambiguous'])
        self.assertFalse(risk['exact_request_attribution'])
        self.assertEqual(risk['candidate_pair_capacity'], 1)
        self.assertEqual(risk['local_usage_ids'], [1, 2])

    def test_strict_matches_are_consumed_before_relaxation(self):
        c, b, p = fixture()
        b['providers'][0]['rows'].append({**b['providers'][0]['rows'][0], 'id': 11, 'input_tokens': 0, 'cache_read_tokens': 77987})
        self.assertEqual(m.build(c, b, p), [])

    def test_duplicate_provider_and_scope_do_not_double_count(self):
        c, b, p = fixture(); b['providers'].append(copy.deepcopy(b['providers'][0]))
        p['count_checks'].append(copy.deepcopy(p['count_checks'][0]))
        self.assertEqual(len(m.build(c, b, p)), 1)

    def test_conflicting_bill_id_is_not_trusted(self):
        c, b, p = fixture()
        b['providers'][0]['rows'].append({**b['providers'][0]['rows'][0], 'input_tokens': 20})
        self.assertEqual(m.build(c, b, p), [])

    def test_key_origin_login_identity_and_production_account_boundaries(self):
        for mutate in [lambda c,b,p: b['providers'][0]['rows'][0].update(api_key_id=89),
                         lambda c,b,p: b['providers'][0].update(origin='https://other.example'),
                         lambda c,b,p: b['providers'][0].update(account_ref='account-b'),
                         lambda c,b,p: p['identity'][0].update(match='unverified'),
                         lambda c,b,p: c['usage'][0].update(account_id=8)]:
            c,b,p=fixture();mutate(c,b,p)
            self.assertEqual(m.build(c,b,p), [])

    def test_fixed_window_and_retained_log_alignment_are_both_required(self):
        for timestamp in ['2026-12-18T20:00:00+08:00', '2026-12-17T23:59:59+08:00']:
            c,b,p=fixture();b['providers'][0]['rows'][0]['created_at']=timestamp
            self.assertEqual(m.build(c,b,p), [])
        c,b,p=fixture();p['count_checks'][0]['alignment_end']='2026-12-18T15:00:00+08:00'
        self.assertEqual(m.build(c,b,p), [])

    def test_missing_fields_image_and_nonconserved_counts_are_not_cache_candidates(self):
        for changes in [{'cache_read_tokens': None}, {'input_tokens': -1}, {'input_tokens': 1.5},
                        {'image_count': 1}, {'billing_mode': 'per_request'}, {'output_tokens': 1},
                        {'cache_creation_tokens': 1}, {'input_tokens': 1}]:
            c,b,p=fixture();b['providers'][0]['rows'][0].update(changes)
            self.assertEqual(m.build(c,b,p), [])

    def test_missing_prices_and_different_currencies_never_invent_loss(self):
        c,b,p=fixture();b['providers'][0]['currency']='other_currency'
        for row in [c['usage'][0],b['providers'][0]['rows'][0]]:
            row.pop('total_cost');row.pop('actual_cost')
        risk=m.build(c,b,p)[0]
        self.assertEqual(risk['supplier_currency'],'other_currency')
        self.assertIsNone(risk['expected_charge']);self.assertIsNone(risk['confirmed_loss'])


if __name__ == '__main__':
    unittest.main()
