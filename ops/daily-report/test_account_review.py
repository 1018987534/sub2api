import copy
import json
from pathlib import Path
import unittest
import audit
import audit_scope
import test_audit as audit_fixtures
import account_review
import output_quality
import pricing_brief
import stability
from test_pricing_brief import fixture
import test_report_rules as quality_fixtures


class AccountReviewTests(unittest.TestCase):
    def data(self):
        c, e = quality_fixtures.OutputQualityTests().fixture(6)
        c['accounts'][0].update(name='candidate',type='apikey')
        c['accounts'] += [{'id':10,'name':'no-telemetry','type':'apikey','base_origin':'https://vendor.test'},
                          {'id':11,'name':'idle','type':'apikey','base_origin':'https://vendor.test'}]
        c['usage'].append({**c['usage'][0],'id':20,'account_id':10,'request_id':'other'})
        c['errors']=[]
        return c,e

    def build(self,c,e):
        return account_review.build(c,{'https://vendor.test':'fixture'},output_quality.build(c,e),stability.analyze(c),{})

    def test_all_accounts_includes_no_telemetry_and_idle_without_normal_claim(self):
        c,e=self.data();r=self.build(c,e)
        self.assertEqual(r['summary']['accounts'],3)
        rows={r['account_id']:r for r in r['accounts']}
        self.assertEqual(rows[10]['quality_status'],'no_telemetry')
        self.assertIn('不判正常',rows[10]['conclusion'])
        self.assertEqual(rows[11]['activity'],'no_activity')
        self.assertIn('不推定正常',rows[11]['conclusion'])

    def test_unavailable_quality_does_not_remove_accounts(self):
        c,e=self.data();e['status']='unavailable';r=self.build(c,e)
        self.assertEqual(len(r['accounts']),3)
        self.assertEqual(r['accounts'][0]['quality_status'],'unavailable')

    def test_five_per_model_not_sum_across_models(self):
        c,e=self.data()
        for row in c['usage'][3:6]:row['model']=row['requested_model']='different'
        r=self.build(c,e)
        row=next(r for r in r['accounts'] if r['account_id']==9)
        self.assertEqual(row['quality_candidates'],6);self.assertFalse(row['quality_review_models'])

    def test_repeated_error_stages_are_not_terminal_request_count(self):
        c,e=self.data();base={'account_id':10,'api_key_id':7,'model':'failure','status_code':502,
            'error_type':'upstream','created_at':c['usage'][0]['created_at'],'request_id':'failure','id':30}
        c['errors']=[{**base,'id':i} for i in range(30,34)]
        r=self.build(c,e);row=next(r for r in r['accounts'] if r['account_id']==10)
        self.assertEqual(row['raw_error_rows'],4);self.assertEqual(row['final_failure'],1)

    def test_failed_request_without_usage_and_nonterminal_recovery_kept(self):
        c,e=self.data();c['usage']=[u for u in c['usage'] if u['account_id']!=10]
        c['errors']=[{'id':30,'account_id':10,'api_key_id':7,'model':'failure','status_code':502,
            'error_type':'upstream','created_at':c['usage'][0]['created_at'],'request_id':'failure'},
            {'id':31,'account_id':9,'api_key_id':7,'model':'model-a','status_code':0,
            'error_type':'upstream','created_at':c['usage'][0]['created_at'],'request_id':c['usage'][0]['request_id']}]
        r=self.build(c,e);rows={r['account_id']:r for r in r['accounts']}
        self.assertEqual(rows[10]['final_failure'],1);self.assertEqual(rows[10]['activity'],'observed')
        self.assertEqual(rows[9]['recovered'],1)

    def test_same_price_row_not_double_counted_and_policy_separate(self):
        c,e=self.data();q=output_quality.build(c,e)
        p={'price_differences':[{'local_record_ids':[1]}],'base_fee_differences':[{'local_record_ids':[1]}],
           'expected_pricing_differences':[{'local_record_ids':[2]}]}
        r=account_review.build(c,{'https://vendor.test':'fixture'},q,{},p)
        row=next(r for r in r['accounts'] if r['account_id']==9)
        self.assertEqual(row['unexplained_price_usage_rows'],1);self.assertEqual(row['expected_policy_usage_rows'],1)

    def test_render_preserves_first_four_and_adds_capability_with_explicit_window(self):
        c,b,p=fixture();c['accounts'][0].update(type='apikey',name='fixture');c['errors']=[]
        r=pricing_brief.build(c,b,p,{},stability.analyze(c));s=pricing_brief.render(r)
        self.assertEqual(s.count('<h2>'),5);self.assertIn('系统检测与运行记录',s)
        self.assertNotIn('空格检查覆盖',s);self.assertNotIn('没有本专项遥测',s)

    def test_retired_daily_quality_keeps_accounts_without_zero_or_missing_claims(self):
        c,e=self.data()
        q=output_quality.managed_by_system(c)
        q['rows']=[{'malformed':'must not recheck old telemetry'}]
        errors=stability.analyze(c)
        r=account_review.build(c,{'https://vendor.test':'fixture'},q,errors,{})
        self.assertEqual(r['summary']['accounts'],3)
        self.assertIsNone(r['summary']['quality_review_accounts'])
        self.assertIsNone(r['summary']['used_accounts_without_quality_telemetry'])
        for row in r['accounts']:
            self.assertEqual(row['quality_status'],'managed_by_system')
            self.assertIsNone(row['quality_candidates'])
            self.assertIsNone(row['confirmed_whitespace'])
            self.assertNotIn('无本专项遥测',row['conclusion'])
            for model in row['models']:
                self.assertIsNone(model['quality_candidates'])
        self.assertIn('不表示0个问题',r['note'])


class RetiredScopeTests(unittest.TestCase):
    def test_tnt_excluded_even_if_associated_with_other_supplier_id(self):
        config=json.loads(Path(__file__).with_name('upstreams.json').read_text())
        data={'suppliers':[{'id':1,'name':'active','base_url':'https://active.test'},
            {'id':5,'name':'TNTAPI','base_url':'https://tntapi.com'}],
            'accounts':[{'id':1,'type':'apikey','supplier_id':1,'base_origin':'https://tntapi.com/v1'}]}
        providers,_=audit.provider_inventory(data,config)
        self.assertNotIn(5,config['active_supplier_ids']);self.assertEqual(len(config['expected_suppliers']),6)
        self.assertFalse(any(p['origin']=='https://tntapi.com' for p in providers))

    def test_view_filters_attempt_fallback_and_preserves_original(self):
        config={'excluded_origins':['https://tntapi.com']}
        data={'accounts':[{'id':5,'base_origin':'https://tntapi.com/v1'},{'id':1,'base_origin':'https://active.test'}],
            'usage':[{'account_id':5},{'account_id':1}],
            'errors':[{'account_id':5,'attempts':[]},{'account_id':1,'attempts':[{'account_id':5},{'account_id':1}]}]}
        original=copy.deepcopy(data);r=audit_scope.view(data,config)
        self.assertEqual(data,original);self.assertEqual(len(r['usage']),1)
        self.assertEqual(r['errors'][0]['attempts'],[{'account_id':1}])

    def test_cached_watch_filters_all_lists_without_resetting_budget(self):
        watch={k:[{'origin':'https://tntapi.com'},{'origin':'https://active.test'}]
            for k in ('directories','probes','gaps','catalogue_results')}
        watch.update(daily_requests=20,observed_cost_by_origin={'https://tntapi.com':.1,'https://active.test':.2})
        original=copy.deepcopy(watch);r=audit_scope.watch_view(watch,{'https://active.test'})
        self.assertEqual(watch,original);self.assertEqual(r['daily_requests'],20)
        for k in ('directories','probes','gaps','catalogue_results'):self.assertEqual(len(r[k]),1)
        self.assertNotIn('https://tntapi.com',r['observed_cost_by_origin'])

    def test_reconciliation_excludes_retired_account_rows_without_touching_input(self):
        c,b=audit_fixtures.AuditTests().fixture();c['usage'].append({**c['usage'][0],'id':22,'account_id':5})
        c['accounts'].append({'id':5,'type':'apikey','name':'TNT','base_origin':'https://tntapi.com'})
        c['errors']=[];original=copy.deepcopy(c)
        result=audit.reconcile([c],b,{'excluded_origins':['https://tntapi.com']})
        self.assertNotIn(5,[a['account_id'] for a in result['accounts']]);self.assertEqual(c,original)

    def test_retired_supplier_cannot_reenter_routing_through_supplier_fallback(self):
        c,b,p=fixture();c['accounts'] += [{'id':5,'name':'TNT','supplier_id':5,'base_origin':'https://tntapi.com'}]
        c['suppliers']=[{'id':5,'name':'TNTAPI'}]
        errors={'error_evidence':[{'outcome':'final_failure','account_id':5,'owner':'upstream','model':'m','code':'UPSTREAM_HTTP_FAILURE'}]*30}
        r=pricing_brief.build(c,b,p,{},errors)
        self.assertFalse(r['routing']);self.assertFalse(r['routing_high'])


if __name__=='__main__':unittest.main()
