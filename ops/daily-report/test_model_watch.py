import copy
from decimal import Decimal
import unittest
import model_watch


def fixture():
    row={'id':1,'api_key_id':1,'request_id':'client:r','model':'new-model','group_id':2,'account_id':3,'created_at':'2026-12-18T12:00:00+08:00'}
    data={'start':'2026-12-18T00:00:00+08:00','end':'2026-12-18T20:00:00+08:00','usage':[row],'errors':[],
          'groups':[{'id':2,'name':'DeepSeek'}],'accounts':[{'id':3,'base_origin':'https://supplier.test'}]}
    watch={'plaza':{'status':'collected','observed_at':'2026-12-19T08:00:00Z','models':[]},'probes':[]}
    return data,watch


class ModelWatchTests(unittest.TestCase):
    def test_inherited_attention_requires_all_scoped_groups_and_keeps_saved_local_prices(self):
        d,w=fixture();d['accounts'][0]['base_origin']='https://supplier.test'
        d['usage'][0].update(upstream_response_model='mapped',upstream_model_mismatch=True,
            input_tokens=100,output_tokens=1,cache_read_tokens=0,cache_creation_tokens=0,
            input_cost='.0002',output_cost='.000012',cache_read_cost='0',cache_creation_cost='0',total_cost='.000212')
        q={'group_id':2,'effective_billing_model':'mapped',
           'comparison_status':'expected_upstream_mapping_high_price','model_chain':{'status':'exact'}}
        w['probes']=[{'model':'new-model','origin':'https://supplier.test','comparisons':[q]}]
        preference={'inherited_quote_attention':[{'model':'new-model','group_ids':[2],
            'supplier_base_quote_points':[{'origin':'https://supplier.test'}]}]}
        result=model_watch.reconcile_inherited_quotes(preference,w,d,{})
        self.assertEqual(result['inherited_quote_attention'],[])
        evidence=result['explained_inherited_mappings'][0]['local_historical_evidence'][0]
        self.assertEqual(Decimal(evidence['rates']['input']),Decimal('2'))
        self.assertIsNone(evidence['rates']['cache_write'])
        self.assertFalse(evidence['exact_cross_site_request_attribution'])
        preference['inherited_quote_attention'][0]['group_ids'].append(3)
        self.assertEqual(len(model_watch.reconcile_inherited_quotes(preference,w,d,{})['inherited_quote_attention']),1)

    def test_known_bill_does_not_remove_previously_verified_result(self):
        d,w=fixture();w['catalogue_results']=[{'model':'old-verified','status':'verified'},
            {'model':'historical','status':'historical_billed'}]
        r=model_watch.compare(d,w)
        self.assertEqual(r['counts']['exact_bill_verified_models'],1)
        self.assertEqual(r['counts']['historical_billed_models'],1)
        self.assertEqual(r['counts']['catalogue_result_rows'],2)

    def test_missing_model_has_exact_count_and_group(self):
        r=model_watch.compare(*fixture());self.assertEqual(r['counts']['missing_models'],1)
        self.assertEqual(r['missing_successful_models'][0]['successful_requests'],1)
        self.assertEqual(r['missing_successful_models'][0]['groups'],{'DeepSeek':1})

    def test_terminal_stream_failure_with_usage_is_not_success(self):
        d,w=fixture();d['errors']=[{'id':4,'api_key_id':1,'request_id':'client:r','status_code':200,'error_type':'stream_failed','created_at':'2026-12-18T12:00:01+08:00'}]
        self.assertEqual(model_watch.compare(d,w)['counts']['missing_successful_requests'],0)

    def test_duplicate_request_usage_counted_once(self):
        d,w=fixture();d['usage']*=2;self.assertEqual(model_watch.compare(d,w)['counts']['missing_successful_requests'],1)

    def test_requested_name_not_sent_mapping_is_checked(self):
        d,w=fixture();d['usage'][0].update(requested_model='public-model',upstream_model='hidden-supplier-model')
        w['plaza']['models']=[{'id':'public-model','tiers':[{'input':1}]}]
        self.assertEqual(model_watch.compare(d,w)['counts']['missing_models'],0)

    def test_display_identity_is_case_insensitive_but_missing_sku_stays_exact(self):
        d,w=fixture();d['usage'][0]['model']='DeepSeek-New'
        w['plaza']['models']=[{'id':'deepseek-new','tiers':[{}]}]
        self.assertEqual(model_watch.compare(d,w)['counts']['missing_models'],0)
        w['plaza']['models']=[]
        self.assertEqual(model_watch.compare(d,w)['missing_successful_models'][0]['model'],'DeepSeek-New')

    def test_group_only_offer_does_not_cover_other_group(self):
        d,w=fixture();w['plaza']['models']=[{'id':'new-model','group_only':True,'group_offers':[{'group_id':9,'unit':'tokens','tiers':[{}]}]}]
        self.assertEqual(model_watch.compare(d,w)['missing_successful_models'][0]['reason'],'group_offer_missing')

    def test_empty_tiers_do_not_render_a_price_row(self):
        d,w=fixture();w['plaza']['models']=[{'id':'new-model','tiers':[]}]
        self.assertEqual(model_watch.compare(d,w)['missing_successful_models'][0]['reason'],'no_rendered_price_row')

    def test_failure_to_read_plaza_is_not_zero_missing(self):
        d,w=fixture();w['plaza']={'status':'unverified','reason':'HTTP_403'}
        r=model_watch.compare(d,w);self.assertEqual(r['status'],'unverified');self.assertEqual(r['counts'],{})

    def test_unused_catalogue_model_keeps_pending_result(self):
        d,w=fixture();w['probes']=[{'model':'never-called','supplier':'S','status':'budget_pending','checks':[]}]
        r=model_watch.compare(d,w);self.assertEqual(r['counts']['new_supplier_group_models'],1);self.assertEqual(r['new_models'][0]['model'],'never-called')

    def test_normal_mapped_quote_does_not_hide_unused_cache_evidence_gap(self):
        d,w=fixture();w['probes']=[{'model':'mapped','comparisons':[
            {'comparison_status':'expected_upstream_mapping_high_price','unknown_components':['cache_write']}]}]
        counts=model_watch.compare(d,w)['counts']
        self.assertEqual(counts['expected_mapped_quote_models'],1)
        self.assertEqual(counts['pending_or_unverified_models'],1)

    def test_window_end_excluded(self):
        d,w=fixture();d['usage'][0]['created_at']=d['end']
        self.assertEqual(model_watch.compare(d,w)['counts']['missing_successful_requests'],0)

    def test_autofill_readback_resolves_missing_and_preserves_result(self):
        d,w=fixture();w['plaza']['models']=[{'id':'new-model','tiers':[{}]}]
        w['plaza_autofill']={'applied_count':1,'before_count':0,'after_count':1,'issues':[]}
        r=model_watch.compare(d,w)
        self.assertEqual(r['counts']['missing_models'],0)
        self.assertEqual(r['autofill'],w['plaza_autofill'])

if __name__=='__main__':unittest.main()
