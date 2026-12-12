import copy
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from migrate import migrate, convert

class MigrationTest(unittest.TestCase):
    def card(self):
        return {'id':'fixture','billing_enabled':True,'fast_multiplier':2,'flex_multiplier':.5,'ultrafast_multiplier':1,
                'tiers':[dict(min_tokens=0,max_tokens=272000,input=8,output=40,cache_read=.4,cache_write=0,cache_write_1h=0,cache_write_12h=0),
                         dict(min_tokens=272000,max_tokens=0,input=16,output=60,cache_read=.8,cache_write=0,cache_write_1h=0,cache_write_12h=0)]}
    def test_lossless_threshold_and_zero(self):
        v=convert(self.card());self.assertEqual(v['long_context_input_token_threshold'],272000)
        self.assertEqual(v['input_cost_per_token'],8e-6);self.assertEqual(v['long_context_output_cost_multiplier'],1.5)
        self.assertEqual(v['cache_creation_input_token_cost_above_12hr'],0)
    def test_official_api_export(self):
        c=self.card();c['default_tiers']=c.pop('tiers')
        self.assertEqual(migrate({'data':[c]})[1],['fixture'])
    def test_display_only_and_deleted_do_not_migrate(self):
        a=self.card();a['billing_enabled']=False;b=self.card();b['deleted']=True
        self.assertEqual(migrate([a,b]),({},[]))
    def test_unrelated_override_and_group_config_unchanged(self):
        payload={'data':{'plaza_records':[self.card()],'groups':[{'rate_multiplier':.27}]}}
        before=copy.deepcopy(payload);existing={'other':{'input_cost_per_token':.0123}}
        result,ids=migrate(payload,existing)
        self.assertEqual(payload,before);self.assertEqual(existing,{'other':{'input_cost_per_token':.0123}})
        self.assertEqual(result['other'],existing['other']);self.assertEqual(ids,['fixture'])
    def test_conflict_requires_review(self):
        with self.assertRaises(ValueError):migrate([self.card()],{'fixture':{'input_cost_per_token':999}})
    def test_idempotent_merge(self):
        a,_=migrate([self.card()]);b,_=migrate([self.card()],a);self.assertEqual(a,b)
    def test_missing_and_invalid_rates_are_not_free(self):
        for value in [None,-1,True,'NaN','Infinity']:
            c=self.card();c['tiers'][0]['cache_write']=value
            with self.subTest(value=value),self.assertRaises(ValueError):convert(c)
    def test_gap_is_not_flattened(self):
        c=self.card();c['tiers'][1]['min_tokens']+=1
        with self.assertRaises(ValueError):convert(c)
    def test_independent_cache_ladder_is_not_approximated(self):
        c=self.card();c['tiers'][1]['cache_read']=.9
        with self.assertRaises(ValueError):convert(c)
    def test_zero_to_positive_requires_channel_intervals(self):
        c=self.card();c['tiers'][1]['cache_write']=1
        with self.assertRaises(ValueError):convert(c)
    def test_duplicate_sku_rejected(self):
        with self.assertRaises(ValueError):migrate([self.card(),self.card()])
    def test_publication_is_exclusive(self):
        with tempfile.TemporaryDirectory() as d:
            source=Path(d)/'source.json';output=Path(d)/'output.json';source.write_text(json.dumps([self.card()]));output.write_text('unchanged')
            r=subprocess.run([sys.executable,str(Path(__file__).with_name('migrate.py')),'--input',str(source),'--output',str(output)],capture_output=True)
            self.assertNotEqual(r.returncode,0);self.assertEqual(output.read_text(),'unchanged')
if __name__=='__main__':unittest.main()
