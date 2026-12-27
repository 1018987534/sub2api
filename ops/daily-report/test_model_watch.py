import copy
import unittest
import model_watch


def fixture():
    row={'id':1,'api_key_id':1,'request_id':'client:r','model':'new-model','group_id':2,'account_id':3,'created_at':'2026-12-18T12:00:00+08:00'}
    data={'start':'2026-12-18T00:00:00+08:00','end':'2026-12-18T20:00:00+08:00','usage':[row],'errors':[],
          'groups':[{'id':2,'name':'DeepSeek'}],'accounts':[{'id':3,'base_origin':'https://supplier.test'}]}
    watch={'plaza':{'status':'collected','observed_at':'2026-12-19T08:00:00Z','models':[]},'probes':[]}
    return data,watch


class ModelWatchTests(unittest.TestCase):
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
