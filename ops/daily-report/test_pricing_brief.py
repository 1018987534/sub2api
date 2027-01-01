import copy
from decimal import Decimal
import unittest
from unittest.mock import patch
import pricing_brief as brief


def fixture():
    def row(id, rates):
        return {'id': id, 'account_id': 9, 'group_id': 114, 'api_key_id': 7,
            'model': 'deepseek-v4.1-flash-1214', 'created_at': '2026-12-18T10:00:00+08:00',
            'input_tokens': 100, 'output_tokens': 10, 'cache_read_tokens': 50, 'cache_creation_tokens': 0,
            'input_cost': str(100*rates[0]), 'output_cost': str(10*rates[1]),
            'cache_read_cost': str(50*rates[2]), 'cache_creation_cost': '0',
            'total_cost': str(100*rates[0]+10*rates[1]+50*rates[2]), 'actual_cost': '999', 'rate_multiplier': '999'}
    local=row(1,(.15e-6,.6e-6,.003e-6));up=row(2,(1e-6,4e-6,.02e-6))
    current={'date':'2026-12-18','start':'2026-12-18T00:00:00+08:00','end':'2026-12-18T20:00:00+08:00',
        'groups':[{'id':114,'name':'DeepSeek'}], 'usage':[local],
        'accounts':[{'id':9,'base_origin':'https://vendor.test'}]}
    bills={'providers':[{'origin':'https://vendor.test','account_ref':'ref','name':'黄桃','rows':[up]}]}
    proof={'count_checks':[{'origin':'https://vendor.test','account_ref':'ref','key_id':7,'production_accounts':[9]}],
        'identity':[{'account_id':9,'match':'exact_origin_key','upstream':[{'origin':'https://vendor.test','account_ref':'ref','key_id':7}]}]}
    return current,bills,proof


class PricingBriefTests(unittest.TestCase):
    def build(self, data=None, errors=None):
        return brief.build(*(data or fixture()),{},errors or {})

    def test_previously_normal_model_is_compared_without_old_abnormal_list(self):
        r=self.build()
        self.assertEqual(len(r['price_differences']),1)
        self.assertEqual(r['price_differences'][0]['model'],'deepseek-v4.1-flash-1214')
        self.assertEqual(r['price_differences'][0]['local_rows'],1)
        self.assertEqual(r['price_differences'][0]['supplier_reference_rows'],1)

    def test_multipliers_never_change_unit_or_base_comparison(self):
        data=fixture();a=self.build(data)
        data[0]['usage'][0].update(rate_multiplier='0',actual_cost='0')
        data[1]['providers'][0]['rows'][0].update(rate_multiplier='100000',actual_cost='999999')
        b=self.build(data)
        self.assertEqual(a,b)

    def test_matching_prices_have_no_difference(self):
        data=fixture();data[1]['providers'][0]['rows']=[{**data[0]['usage'][0],'id':2}]
        r=self.build(data)
        self.assertFalse(r['price_differences']);self.assertFalse(r['base_fee_differences'])

    def test_identity_required(self):
        data=fixture();data[2]['identity']=[]
        self.assertFalse(self.build(data)['price_differences'])

    def test_missing_identity_cannot_render_empty_prices_as_normal(self):
        data=fixture();data[2].update(identity=[],count_checks=[])
        result=self.build(data)
        self.assertEqual(result['unverified'][0]['reason'],'key_identity_unverified')
        self.assertEqual(result['unverified'][0]['local_rows'],1)
        text=brief.render(result)
        self.assertIn('价格核验未完成',text)
        self.assertNotIn('可对照样本未发现单价差异',text)
        self.assertNotIn('可对照样本未发现基础费用差异',text)

    def test_verified_identity_without_count_scope_remains_explicit(self):
        data=fixture();data[2]['count_checks']=[]
        result=self.build(data)
        self.assertEqual(result['unverified'][0]['reason'],'bill_scope_unverified')
        self.assertEqual(result['coverage']['unverified_counts']['bill_scope_unverified'],1)

    def test_routing_threshold_and_counts_are_per_group(self):
        evidence=[{'outcome':'final_failure','account_id':9,'owner':'upstream','model':'gemini-case',
                   'code':'STREAM_INCOMPLETE','group_id':gid,'group':str(gid)}
                  for gid,n in [(127,23),(128,4)] for _ in range(n)]
        result=self.build(errors={'error_evidence':evidence})
        self.assertEqual(len(result['routing']),2)
        self.assertEqual([(r['group_id'],r['final_failure']) for r in result['routing_high']],[(127,23)])
        self.assertNotIn('最终失败请求</th>',brief.render(result))

    def test_cross_key_bills_are_not_compared(self):
        data=fixture();data[1]['providers'][0]['rows'][0]['api_key_id']=8
        r=self.build(data)
        self.assertFalse(r['price_differences']);self.assertEqual(len(r['unverified']),1)

    def test_multiple_quotes_are_not_arbitrarily_paired(self):
        data=fixture();u=copy.deepcopy(data[1]['providers'][0]['rows'][0]);u.update(id=3,input_cost='.0002',total_cost='.000241')
        data[1]['providers'][0]['rows'].append(u)
        r=self.build(data);self.assertFalse(r['price_differences']);self.assertEqual(r['unverified'][0]['reason'],'ambiguous_quote')

    def test_zero_token_tools_are_not_token_price_errors(self):
        data=fixture()
        for r in [data[0]['usage'][0],data[1]['providers'][0]['rows'][0]]:
            r.update(input_tokens=0,output_tokens=0,cache_read_tokens=0,total_cost='.01')
        self.assertFalse(self.build(data)['base_fee_differences'])

    def test_missing_cache_is_not_zero_price(self):
        r=self.build();self.assertEqual(r['price_differences'][0]['local_units'][3],[])
        self.assertIn('—',brief.render(r))

    def unit_only_fixture(self):
        data=fixture()
        local=data[0]['usage'][0]
        local['long_context_billing_applied']=False
        other={**local,'id':2}
        for _, token, cost in brief.PARTS:
            other[token]*=2
            other[cost]=str(Decimal(other[cost])*2)
        other['total_cost']=str(Decimal(other['total_cost'])*2)
        data[1]['providers'][0]['rows']=[other]
        return data

    def test_uniform_actual_bill_units_do_not_need_equal_token_counts(self):
        result=self.build(self.unit_only_fixture())
        self.assertFalse(result['unverified'])
        self.assertFalse(result['price_differences'])
        self.assertFalse(result['base_fee_differences'])
        self.assertEqual(result['coverage']['local_rows_with_unambiguous_quote'],0)
        self.assertEqual(result['coverage']['local_rows_with_verified_unit_quote'],1)
        row=result['unit_only_observations'][0]
        self.assertFalse(row['unit_difference']);self.assertFalse(row['base_fee_compared'])
        self.assertIsNone(row['supplier_units'][3])
        self.assertEqual(row['supplier_reference_ids'],[2])

    def test_actual_unit_fallback_requires_explicit_context_and_same_tier(self):
        for change in ({'long_context_billing_applied':None},{'long_context_billing_applied':True},
                       {'service_tier':'priority'}):
            data=self.unit_only_fixture();data[1]['providers'][0]['rows'][0].update(change)
            result=self.build(data)
            self.assertFalse(result['unit_only_observations'])
            self.assertEqual(result['unverified'][0]['reason'],'no_same_metering_reference')

    def test_multiple_actual_rates_or_supplier_groups_are_not_selected(self):
        for change in ({'input_cost':'.1','total_cost':'.1000123'},{'group_id':999}):
            data=self.unit_only_fixture()
            other={**data[1]['providers'][0]['rows'][0],'id':3,**change}
            data[1]['providers'][0]['rows'].append(other)
            result=self.build(data)
            self.assertFalse(result['unit_only_observations'])
            self.assertTrue(result['unverified'])

    def test_uniform_actual_units_can_reveal_difference_without_fee_claim(self):
        data=self.unit_only_fixture()
        row=data[1]['providers'][0]['rows'][0]
        row['input_cost']=str(Decimal(row['input_cost'])*2)
        row['total_cost']=str(sum(Decimal(row[cost]) for _,_,cost in brief.PARTS))
        result=self.build(data)
        self.assertTrue(result['unit_only_observations'][0]['unit_difference'])
        self.assertFalse(result['base_fee_differences'])
        self.assertIn('单价不同，费用未作跨请求比较',brief.render(result))

    def test_verified_key_and_explicit_bill_block_are_not_identity_unknown(self):
        data=fixture();data[2]['count_checks']=[]
        data[1]['providers'][0].update(status='unverified',reason='CLOUDFLARE_ACCESS_BLOCKED',rows=[])
        result=self.build(data)
        self.assertEqual(result['unverified'][0]['reason'],'bill_access_blocked')
        self.assertIn('账单站明确返回403封禁',brief.render(result))

    def test_component_conflict_is_unverified_not_a_trusted_quote(self):
        data=fixture();data[0]['usage'][0]['total_cost']='5'
        r=self.build(data);self.assertFalse(r['price_differences'])
        self.assertEqual(r['unverified'][0]['reason'],'incomplete_or_inconsistent_components')

    def test_duplicate_bills_do_not_inflate_counts(self):
        data=fixture();data[1]['providers'][0]['rows']*=2
        self.assertEqual(self.build(data)['price_differences'][0]['supplier_reference_rows'],1)

    def test_out_of_window_rows_are_excluded(self):
        data=fixture();data[0]['usage'][0]['created_at']='2026-12-18T20:00:00+08:00'
        self.assertFalse(self.build(data)['price_differences'])

    def test_price_window_does_not_truncate_last_local_commit(self):
        data=fixture()
        data[0]['usage'][0]['created_at']='2026-12-18T02:00:00.090000+00:00'
        data[1]['providers'][0]['rows'][0]['created_at']='2026-12-18T10:00:00.020000+08:00'
        data[2]['count_checks'][0].update(
            alignment_start='2026-12-18T10:00:00.020000+08:00',
            alignment_end='2026-12-18T10:00:00.020001+08:00')
        result=self.build(data)
        self.assertEqual(result['coverage']['local_rows_with_unambiguous_quote'],1)
        self.assertFalse(result['unverified'])
        self.assertEqual(len(result['price_differences']),1)

    def test_price_window_respects_explicit_bill_dataset_bounds(self):
        data=fixture()
        data[1].update(start='2026-12-18T11:00:00+08:00',end=data[0]['end'])
        result=self.build(data)
        self.assertEqual(result['coverage']['local_rows_with_unambiguous_quote'],0)
        self.assertEqual(result['unverified'][0]['reason'],'bill_scope_unverified')

    def test_price_window_cannot_pull_supplier_bill_after_cutoff(self):
        data=fixture()
        data[1]['providers'][0]['rows'][0]['created_at']=data[0]['end']
        data[2]['count_checks'][0]['alignment_end']='2026-12-19T00:00:00+08:00'
        result=self.build(data)
        self.assertEqual(result['coverage']['local_rows_with_unambiguous_quote'],0)
        self.assertEqual(result['unverified'][0]['reason'],'no_same_metering_reference')

    def test_routing_counts_final_and_recovered_separately_and_resolves_unlinked_origin(self):
        errors={'error_evidence':[{'outcome':kind,'account_id':9,'owner':'upstream','model':'gemini-case',
                    'code':'STREAM_INCOMPLETE'} for kind in ['final_failure']*23+['recovered']*4]}
        r=self.build(errors=errors);row=r['routing_high'][0]
        self.assertEqual(row['supplier'],'黄桃（HT）');self.assertEqual(row['final_failure'],23);self.assertEqual(row['recovered'],4)

    def test_fixed_task_sections_and_no_effective_prices(self):
        text=brief.render(self.build())
        self.assertEqual(text.count('<h2>'),9)
        self.assertNotIn('>999<',text);self.assertNotIn('rate_multiplier',text);self.assertNotIn('折后',text)

    def test_daily_report_does_not_repeat_system_whitespace_detection(self):
        for status in ('collected', 'partial', 'unavailable'):
            with self.subTest(status=status):
                report=self.build()
                report['output_quality']={'status':status,'account_issues':[
                    {'account':'legacy-whitespace-account','review_candidate_requests':99}]}
                text=brief.render(report)
                self.assertIn('调度与调用异常巡检',text)
                self.assertIn('每日任务不再重复采集、检测',text)
                for legacy in ('优先看空格','legacy-whitespace-account','空格检查覆盖',
                               'whitespace-accounts.csv','output-quality.csv','待核账号：0个'):
                    self.assertNotIn(legacy,text)
                self.assertEqual(text.count('<h2>'),9)

    def test_daily_build_does_not_interpret_cached_whitespace_evidence(self):
        current,bills,proof=fixture()
        proof['output_quality']={'status':'collected','rows':[{'malformed':'old telemetry'}]}
        with patch.object(brief.output_quality,'build',side_effect=AssertionError('daily scan retired')):
            report=brief.build(current,bills,proof,{}, {})
        self.assertEqual(report['output_quality']['status'],'managed_by_system')
        self.assertFalse(report['output_quality']['daily_check_enabled'])
        self.assertNotIn('sampled_requests',report['output_quality'])

    def test_general_watch_is_in_its_own_task_not_historical_price_section(self):
        current,bills,proof=fixture()
        rates={'input':'4','output':'20','cache_read':None,'cache_write':None}
        watch={'general_price_watch':{'status':'checked_with_gaps','checked_at':'2026-12-25T15:30:00Z','unverified_count':1,
            'alerts':[{'model':'gemini-4-carbon','group_id':118,'group':'企业118','config_rows':1,
                'general_rates':rates,'local_rates':{**rates,'input':'2','output':'10'},
                'differences':[{'component':'input','general':'4','local':'2'}]}]}}
        original=self.build()
        report=brief.build(current,bills,proof,{}, {},watch=watch)
        self.assertEqual(report['general_price_watch'],watch['general_price_watch'])
        self.assertEqual(report['price_differences'],original['price_differences'])
        self.assertEqual(report['base_fee_differences'],original['base_fee_differences'])
        text=brief.render(report)
        self.assertEqual(text.count('<h2>'),9)
        self.assertIn('<h2>低于通用价监测</h2>',text)
        for expected in ('gemini-4-carbon','企业118','2026-12-25 23:30:00','不自动改其他价格','不代表缓存实测','general-price-watch.json','缺数据不能判正常'):
            self.assertIn(expected,text)

    def test_missing_current_watch_is_not_claimed_safe(self):
        report=self.build()
        self.assertEqual(report['general_price_watch']['status'],'not_recorded')
        self.assertIn('通用价预警尚有未核实项',brief.render(report))

    def test_autofill_report_shows_before_after_and_no_remaining_gap(self):
        current,bills,proof=fixture()
        watch={'plaza':{'status':'collected','observed_at':'2026-12-19T08:00:00Z',
            'models':[{'id':'deepseek-v4.1-flash-1214','tiers':[{}]}]},
            'plaza_autofill':{'applied_count':75,'before_count':50,'after_count':119,'issues':[]}}
        text=brief.render(brief.build(current,bills,proof,{}, {}, {},watch))
        self.assertIn('75个展示项',text);self.assertIn('型号50→119',text)
        self.assertIn('没有剩余漏项',text);self.assertEqual(text.count('<h2>'),9)



    def test_autofill_report_names_preserved_hidden_and_unknown_models(self):
        current,bills,proof=fixture()
        watch={'plaza':{'status':'collected','observed_at':'2026-12-22T12:32:12Z','models':[]},
            'plaza_autofill':{'applied_count':1,'before_count':1,'after_count':2,'issues':[],
                'display_outcomes':{'preserved_hidden_models':['deepseek-v4-flash'],
                    'unknown_price_models':['new-unknown']}}}
        text=brief.render(brief.build(current,bills,proof,{}, {}, {},watch))
        self.assertIn('保留用户隐藏',text);self.assertIn('deepseek-v4-flash',text)
        self.assertIn('无明确展示价（显示—）',text);self.assertIn('new-unknown',text)
        self.assertEqual(text.count('<h2>'),9)

    def test_catalogue_body_keeps_current_calls_and_old_differences_out_of_long_ledger(self):
        current,bills,proof=fixture()
        def probe(model,at,different=False):
            return {'supplier':'S','origin':'https://vendor.test','model':model,'group_id':1,
                'status':'verified','checks':[{'started_at':at}],
                'comparisons':[{'group':'G','comparison_status':'different' if different else 'partially_equal',
                    'rates':{'input':'1'},'differences':[{'component':'input','supplier':'2','local':'1'}] if different else []}],
                'measured_rates':{'input':'2' if different else '1'}}
        watch={'observed_at':'2026-12-19T08:00:00Z','executed_requests':1,
            'plaza':{'status':'collected','models':[]},'probes':[
                probe('old-equal','2026-12-18T08:00:00Z'),
                probe('old-different','2026-12-18T08:00:00Z',True),
                probe('current-new','2026-12-19T08:01:00Z')]}
        catalogue=brief.build(current,bills,proof,{}, {}, {},watch)['model_catalogue']
        text=brief.catalogue_html(catalogue)
        self.assertNotIn('old-equal',text);self.assertIn('old-different',text);self.assertIn('current-new',text)
        self.assertIn('本期新增真实调用1次',text);self.assertIn('既有实测',text);self.assertIn('本期新调用',text)
        self.assertEqual(len(catalogue['new_models']),3)

    def test_old_normal_mapped_quote_is_kept_in_attachments_not_the_problem_body(self):
        current,bills,proof=fixture()
        mapped={'supplier':'S','origin':'https://vendor.test','model':'old-mapped',
            'group_id':1,'status':'verified','checks':[{'started_at':'2026-12-18T08:00:00Z'}],
            'comparisons':[{'group_id':1,'group':'G','rates':{'input':'2'},
                'comparison_status':'expected_upstream_mapping_high_price',
                'effective_billing_model':'mapped-model','differences':[],
                'unknown_components':['cache_write']}]}
        watch={'observed_at':'2026-12-19T08:00:00Z','executed_requests':0,
            'plaza':{'status':'collected','models':[]},'probes':[mapped]}
        catalogue=brief.build(current,bills,proof,{}, {}, {},watch)['model_catalogue']
        self.assertNotIn('old-mapped',brief.catalogue_html(catalogue))
        self.assertEqual(catalogue['new_models'][0],mapped)
        self.assertEqual(catalogue['counts']['expected_mapped_quote_models'],1)


if __name__=='__main__':unittest.main()
