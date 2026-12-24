import copy
from decimal import Decimal
import unittest
import pricing_policy
import output_quality
import fullflow_remote
import pricing_brief
from test_pricing_brief import fixture


class PricingPolicyTests(unittest.TestCase):
    def setUp(self):
        self.local={'created_at':'2026-12-22T10:00:00+08:00','long_context_billing_applied':True,'group_id':5}
        self.up={'long_context_billing_applied':False}

    def match(self, supplier='CCCX', model='gpt-6.1-sol', own=('4','15','.2',None), up=('2','10','.1',None)):
        values=lambda row:tuple(Decimal(x) if x is not None else None for x in row)
        return pricing_policy.match(supplier,model,self.local,self.up,values(own),values(up))

    def test_confirmed_long_context_is_expected(self):
        self.assertEqual(self.match()['kind'],'free_long_context')

    def test_not_a_blanket_supplier_or_model_waiver(self):
        self.assertIsNone(self.match(supplier='聪明AI'))
        self.assertIsNone(self.match(model='gpt-6.2-sol'))
        self.assertIsNone(self.match(up=('3','10','.1',None)))

    def test_long_context_flag_is_required(self):
        self.local['long_context_billing_applied']=False
        self.assertIsNone(self.match())

    def test_unknown_triggered_cache_price_is_not_waived(self):
        self.assertIsNone(self.match(own=('4','15','.2','0'),up=('2','10','.1','0')))

    def test_no_backdating_beyond_confirmed_historical_day(self):
        self.local['created_at']='2026-12-21T15:59:59Z'
        self.assertIsNone(self.match())

    def test_beijing_day_not_utc_day(self):
        self.local['created_at']='2026-12-21T16:01:00Z'
        self.assertIsNotNone(self.match())

    def test_ht_peak_valley_keeps_exact_model_and_historical_rates(self):
        matched=self.match(supplier='黄桃（HT）',model='deepseek-v4.1-flash-1214',
            own=('2','8','.04',None),up=('1','4','.02',None))
        self.assertEqual(matched['kind'],'peak_valley')
        self.assertIsNone(self.match(supplier='黄桃（HT）',model='deepseek-new-alias',
            own=('2','8','.04',None),up=('1','4','.02',None)))

    def test_mapping_exception_is_only_exact_historical_mapping(self):
        self.local.update(group_id=79,model_mapping_chain='gpt-5.2→gpt-6.1-sol')
        args={'supplier':'小白','model':'gpt-6.1-sol','own':('1.75','14',None,None),'up':('2','10',None,None)}
        self.assertEqual(self.match(**args)['kind'],'user_accepted_mapping')
        self.local['created_at']='2026-12-23T10:00:00+08:00'
        self.assertIsNone(self.match(**args))

    def test_build_separates_expected_and_new_real_price_change(self):
        current,bills,proof=fixture()
        current.update(date='2026-12-22',start='2026-12-22T00:00:00+08:00',end='2026-12-22T20:00:00+08:00')
        local=current['usage'][0];up=bills['providers'][0]['rows'][0]
        local.update(created_at='2026-12-22T10:00:00+08:00',input_cost='.0002',output_cost='.00008',cache_read_cost='.000002',total_cost='.000282')
        up['created_at']=local['created_at']
        result=pricing_brief.build(current,bills,proof,{}, {})
        self.assertEqual(len(result['expected_pricing_differences']),1)
        self.assertFalse(result['price_differences']);self.assertFalse(result['base_fee_differences'])
        local.update(input_cost='.0003',total_cost='.000382')
        result=pricing_brief.build(current,bills,proof,{}, {})
        self.assertEqual(len(result['price_differences']),1);self.assertFalse(result['expected_pricing_differences'])

    def test_congming_confirmed_exact_long_context_models_from_dec24(self):
        self.local['created_at']='2026-12-24T10:00:00+08:00'
        for model in ('gpt-6.1-sol','gpt-6.2-sol'):
            matched=self.match(supplier='聪明AI',model=model)
            self.assertEqual(matched['kind'],'free_long_context')
            self.assertEqual(matched['authority'],'user_confirmed_2026-12-24')
        self.assertEqual(self.match(supplier='聪明AI',model='gpt-6.3-astra',
            own=('16','60','.8',None),up=('8','40','.4',None))['kind'],'free_long_context')

    def test_congming_rule_does_not_waive_changed_prices_models_flags_or_unknown_cache(self):
        self.local['created_at']='2026-12-24T10:00:00+08:00'
        self.assertIsNone(self.match(supplier='聪明AI',model='gpt-6.2-sol-new'))
        self.assertIsNone(self.match(supplier='聪明AI',up=('3','10','.1',None)))
        self.assertIsNone(self.match(supplier='聪明AI',own=('4','15','.2','0'),up=('2','10','.1','0')))
        self.local['long_context_billing_applied']=False
        self.assertIsNone(self.match(supplier='聪明AI'))
        self.local['long_context_billing_applied']=True
        self.up['long_context_billing_applied']=True
        self.assertIsNone(self.match(supplier='聪明AI'))

    def test_confirmed_policies_are_attachment_only_not_rendered_as_tables(self):
        current,bills,proof=fixture()
        current.update(date='2026-12-24',start='2026-12-24T00:00:00+08:00',end='2026-12-24T20:00:00+08:00')
        report=pricing_brief.build(current,bills,proof,{}, {})
        report['expected_pricing_differences']=[{'supplier':'POLICY_ONLY_MARKER'}]
        html=pricing_brief.render(report)
        self.assertNotIn('POLICY_ONLY_MARKER',html)
        self.assertNotIn('非问题的政策差',html)
        self.assertIn('expected-pricing.csv',html)


class OutputQualityTests(unittest.TestCase):
    def fixture(self,n=6):
        current=fixture()[0];uses=[];telemetry=[]
        for i in range(n):
            uses.append({'id':i+1,'account_id':9,'api_key_id':7,'group_id':114+i%2,'model':'model-a',
                'requested_model':'model-a','request_id':f'{i+1:032x}','created_at':'2026-12-18T10:00:00+08:00'})
            telemetry.append({'request_id':uses[-1]['request_id'],'account_id':9,
                'at':'2026-12-18T10:00:01+08:00','stage':'first_text_delta_flush','first_text_delta_bytes':1,
                'preamble_pending_lines':25,'first_semantic_event_type':'response.output_item.added'})
        current['usage']=uses
        evidence={'status':'collected','window':{k:current[k] for k in ('date','start','end')},'rows':telemetry,
            'account_states':[{'id':9,'status':'inactive','schedulable':False}]}
        return current,evidence

    def test_five_only_observation_six_is_review_candidate(self):
        r=output_quality.build(*self.fixture(5));self.assertFalse(r['issues']);self.assertEqual(len(r['observations']),1)
        r=output_quality.build(*self.fixture(6));self.assertEqual(r['issues'][0]['candidate_requests'],6)

    def test_cross_group_counts_are_aggregated_and_deduplicated(self):
        c,e=self.fixture();e['rows']*=3;r=output_quality.build(c,e)
        self.assertEqual(r['sampled_requests'],6);self.assertEqual(r['candidate_requests'],6)
        self.assertEqual(len(r['issues'][0]['groups']),2)

    def test_one_byte_not_confirmed_whitespace_or_actual_split(self):
        c,e=self.fixture();r=output_quality.build(c,e);self.assertEqual(r['confirmed_whitespace_requests'],0)
        e['rows'][0]['first_text_delta_is_whitespace']=True
        self.assertEqual(output_quality.build(c,e)['confirmed_whitespace_requests'],1)

    def test_one_byte_semantic_event_and_preamble_conditions_all_required(self):
        c,e=self.fixture(3)
        e['rows'][0]['first_semantic_event_type']='response.output_text.delta'
        e['rows'][1]['preamble_pending_lines']=24
        e['rows'][2]['first_text_delta_bytes']=2
        self.assertEqual(output_quality.build(c,e)['candidate_requests'],0)

    def test_stopped_accounts_historical_hits_not_claimed_as_current_scheduling(self):
        c,e=self.fixture();r=output_quality.build(c,e)
        self.assertEqual(r['candidate_requests'],6)
        self.assertFalse(r['issues'][0]['state_at_read']['schedulable'])

    def test_exact_failed_requests_without_usage_are_not_dropped(self):
        c,e=self.fixture(6)
        c['errors']=[dict(u,client_request_id=u['request_id']) for u in c['usage']]
        c['usage']=[]
        r=output_quality.build(c,e)
        self.assertEqual(r['candidate_requests'],6)
        self.assertEqual(len(r['issues']),1)
        self.assertIsNone(r['request_evidence'][0]['usage_id'])
        self.assertIsNotNone(r['request_evidence'][0]['error_id'])

    def test_wrong_window_never_healthy(self):
        c,e=self.fixture();e['window']['end']='2026-12-18T24:00:00+08:00'
        r=output_quality.build(c,e);self.assertEqual(r['status'],'unavailable');self.assertFalse(r['issues'])

    def test_twenty_o_clock_exclusive_and_no_guess_without_exact_id(self):
        c,e=self.fixture(2);e['rows'][0]['at']=c['end'];e['rows'][1]['request_id']='unknown'
        r=output_quality.build(c,e);self.assertEqual(r['sampled_requests'],0);self.assertEqual(r['unmatched_telemetry_rows'],1)

    def test_read_query_uses_exact_logger_index_fixed_window_and_no_customer_text_export(self):
        queries=[]
        def sql(q):
            queries.append(q)
            return 't' if 'to_regclass' in q else ''
        c,_=self.fixture();params={k:c[k] for k in ('date','start','end')}
        result=fullflow_remote.collect_output_quality(sql,params,'9')
        self.assertEqual(result['status'],'unavailable')
        telemetry=[q for q in queries if 'FROM ops_system_logs WHERE' in q]
        self.assertEqual(len(telemetry),1)
        self.assertIn("component='service.openai_gateway.latency_trace'",telemetry[0])
        self.assertIn("extra->>'stage'='first_text_delta_flush'",telemetry[0])
        self.assertIn(c['start'],telemetry[0]);self.assertIn(c['end'],telemetry[0])
        self.assertTrue(all('response_body' not in q and 'extra::text' not in q for q in queries))




class WhitespaceAccountSummaryTests(unittest.TestCase):
    def test_account_summary_excludes_small_models_and_keeps_ht6a(self):
        rows = [dict(account_id=12535,account='ht-fl-6a',model='gpt-6.3-astra',candidate_requests=25,samples=668,groups={}),
                dict(account_id=1,account='fixture',model='a',candidate_requests=6,samples=10,groups={}),
                dict(account_id=1,account='fixture',model='b',candidate_requests=5,samples=9,groups={})]
        summary=output_quality.account_issues(rows)
        self.assertEqual(summary[0]['account_id'],12535);self.assertEqual(summary[0]['review_candidate_requests'],25)
        self.assertEqual(summary[1]['review_candidate_requests'],6)
        self.assertEqual(summary[1]['observation_candidate_requests'],5)

    def test_five_plus_five_does_not_create_issue_account(self):
        rows=[dict(account_id=1,account='fixture',model=m,candidate_requests=5,samples=10,groups={}) for m in ['a','b']]
        self.assertFalse(output_quality.account_issues(rows))

    def test_whitespace_is_visible_without_terminal_failure_or_twenty_threshold(self):
        c,e=OutputQualityTests().fixture(6);c['accounts'][0].update(type='apikey',name='ht-fl-6a')
        c['errors']=[];c,b,p=(c,fixture()[1],fixture()[2]);p['output_quality']=e
        result=pricing_brief.build(c,b,p,{},{});text=pricing_brief.render(result)
        self.assertIn('ht-fl-6a',text);self.assertIn('应单列的特征命中数',text)
        self.assertIn('3. 空格问题专项',text);self.assertNotIn('<h3>全账号复核',text)
        self.assertNotIn('最终失败请求</th>',text)

    def test_unavailable_evidence_keeps_account_issue_array_empty_not_normal(self):
        c,e=OutputQualityTests().fixture(6);e['status']='unavailable';q=output_quality.build(c,e)
        self.assertEqual(q['account_issues'],[]);self.assertEqual(q['status'],'unavailable')


if __name__=='__main__':unittest.main()
