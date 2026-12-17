import copy
from decimal import Decimal
import gzip
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import pricing_compare as p
import collect as collector


def row(i=1,**kw):
    return {'id':i,'account_id':7,'group_id':127,'model':'gemini-case','created_at':'2026-12-17T10:00:00+08:00',
        'input_tokens':24,'output_tokens':29,'cache_read_tokens':0,'cache_creation_tokens':0,
        'input_cost':'0.000018','output_cost':'0.00010875','cache_read_cost':'0','cache_creation_cost':'0',
        'total_cost':'0.00012675','actual_cost':'0.0000342225','rate_multiplier':'0.27',**kw}


def current():
    return {'date':'2026-12-17','start':'2026-12-17T00:00:00+08:00','end':'2026-12-17T20:00:00+08:00',
        'usage':[row()],'groups':[{'id':127,'name':'Gemini group'}]}


class PricingTests(unittest.TestCase):
    def test_exact_unit_prices_and_discount_are_separate(self):
        points=p.unit_points([row()],consistent_only=True)
        self.assertEqual(points[0]['base_per_million'],'0.750000')
        self.assertEqual(Decimal(points[0]['effective_per_million']),Decimal('0.2025'))
        self.assertEqual(Decimal(points[1]['effective_per_million']),Decimal('1.0125'))

    def test_inconsistent_component_cannot_define_unit_price(self):
        r=row(total_cost='1')
        self.assertFalse(p.unit_points([r],consistent_only=True))

    def test_context_must_keep_exact_window_ids_tokens_and_charges(self):
        c=current();ctx={k:c[k] for k in ('date','start','end')}
        ctx.update(coverage={'sql_read_only':'on'},usage_price_components=[row()])
        self.assertEqual(set(p.validate_components(c,ctx)),{1})
        for field,value in [('start','2026-12-16T00:00:00+08:00'),('end','2026-12-17T21:00:00+08:00')]:
            bad=copy.deepcopy(ctx);bad[field]=value
            with self.assertRaises(ValueError):p.validate_components(c,bad)
        for field,value in [('id',2),('input_tokens',25),('total_cost','1'),('actual_cost','1')]:
            bad=copy.deepcopy(ctx);bad['usage_price_components'][0][field]=value
            with self.assertRaises(ValueError):p.validate_components(c,bad)

    def test_offline_missing_components_never_fetches_or_invents_prices(self):
        c=current();c['usage'][0].pop('input_cost')
        with tempfile.TemporaryDirectory() as tmp:
            rows,state=p.load_components(c,Path(tmp))
        self.assertFalse(rows);self.assertEqual(state['status'],'unverified')

    def test_verified_component_cache_avoids_repeat_production_read(self):
        c=current();c['usage'][0].pop('input_cost')
        ctx={k:c[k] for k in ('date','start','end')};ctx.update(coverage={'sql_read_only':'on'},usage_price_components=[row()])
        with tempfile.TemporaryDirectory() as tmp:
            p.load_components(c,Path(tmp),lambda:ctx)
            rows,state=p.load_components(c,Path(tmp),lambda:(_ for _ in ()).throw(AssertionError('repeated fetch')))
            self.assertEqual(rows[1]['input_cost'],'0.000018')
            self.assertEqual(state['status'],'verified')

    def fixture(self):
        paid=row(100,api_key_id=88,actual_cost='0.00002535',rate_multiplier='0.2',request_id='client:other')
        zero=row(101,api_key_id=88,actual_cost='0',total_cost='0',input_tokens=0,output_tokens=0,input_cost='0',output_cost='0')
        review={'origin':'https://q.example','key_id':88,'model':'gemini-case','code':'UNATTRIBUTED_SUPPLIER_BILL',
            'bills':[paid,zero],'root_cause_analysis':{'categories':{'unexplained':2}}}
        result={'conclusions':{'abnormal':[{'name':'Qiao','supplier_id':'2','reviews':[review],'models':[]}]}}
        bills={'providers':[{'origin':'https://q.example','supplier_id':'2','currency':'supplier_credits','rows':[paid,zero]}]}
        proof={'count_checks':[{'origin':'https://q.example','key_id':88,'production_accounts':[7]}]}
        return result,bills,proof

    def test_zero_bill_is_a_quantity_difference_not_a_charge(self):
        r,b,f=self.fixture();item=p.build(r,current(),b,{1:row()},f)[0]
        self.assertEqual(item['quantity_residual']['rows'],2)
        self.assertEqual(item['quantity_residual']['zero_charge_rows'],1)
        self.assertEqual(item['quantity_residual']['nonzero_charge_rows'],1)
        self.assertEqual(item['quantity_residual']['charged'],'0.00002535')
        self.assertFalse(item['confirmed_overcharge'])

    def test_identical_metering_never_creates_exact_request_join(self):
        r,b,f=self.fixture();item=p.build(r,current(),b,{1:row()},f)[0]
        self.assertEqual(item['sample']['association'],'same_metering_example_not_exact_request_match')
        self.assertFalse(item['quantity_residual']['exact_request_attribution'])
        self.assertEqual(Decimal(item['upstream']['unit_prices'][0]['effective_per_million']),Decimal('0.15'))
        self.assertEqual(Decimal(item['local'][0]['unit_prices'][0]['effective_per_million']),Decimal('0.2025'))

    def test_equal_input_component_gaps_on_both_sides_are_not_blamed_on_upstream_only(self):
        r,b,f=self.fixture();c=current()
        bad=row(input_tokens=1398,output_tokens=106,input_cost='0.00164',output_cost='0.000848',
            total_cost='0.003644',rate_multiplier='0.08',actual_cost='0.00029152')
        good=row(2,input_tokens=10,output_tokens=2,input_cost='0.000020',output_cost='0.000016',
            total_cost='0.000036',rate_multiplier='0.08',actual_cost='0.00000288')
        c['usage']=[bad,good]
        up={**bad,'id':100,'api_key_id':88,'rate_multiplier':'0.055','actual_cost':'0.00020042'}
        b['providers'][0]['rows']=[up]
        r['conclusions']['abnormal'][0]['reviews']=[{'model':'gemini-case','code':'COMPONENT_SUM_MISMATCH','bill_id':100}]
        item=p.build(r,c,b,{1:bad,2:good},f)[0]
        kinds={x['kind'] for x in item['root_causes']}
        self.assertIn('both_sides_component_gap',kinds)
        self.assertNotIn('same_metering_base_agrees',kinds)
        calculation=item['sample']['reconstruction']
        self.assertEqual(Decimal(calculation['base_total']),Decimal('0.003644'))
        self.assertEqual(Decimal(calculation['upstream_total_by_recorded_rate']),Decimal('0.00020042'))
        self.assertEqual(Decimal(calculation['local_total_by_recorded_rate']),Decimal('0.00029152'))
        self.assertFalse(item['confirmed_overcharge'])

    def test_collect_price_context_is_readonly_narrow_and_fixed_window(self):
        fields=set(p.INVARIANTS+['request_id','api_key_id','input_cost','output_cost','cache_read_cost','cache_creation_cost'])
        columns={'usage_logs':fields,'ops_error_logs':{'request_id','created_at','error_type'},'users':set(),'groups':set()}
        args=SimpleNamespace(date='2026-12-17',cutoff_hour=20,through_now=False,postgres='unused',audit_prices_only=True,max_rows=100)
        with patch.object(collector,'schema_columns',return_value=columns),patch.object(collector,'sql',return_value=json.dumps({'row':row()})) as sql:
            d=collector.collect(args)
        text=sql.call_args.args[1]
        self.assertIn('READ ONLY',text);self.assertIn('2026-12-17T20:00:00+08:00',text)
        self.assertNotIn('credentials',text);self.assertNotIn('FROM ops_error_logs',text)
        self.assertEqual(d['usage_price_components'][0]['id'],1)


if __name__=='__main__':unittest.main()
