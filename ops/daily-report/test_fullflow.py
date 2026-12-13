from copy import deepcopy
from pathlib import Path
import json
import os
import tempfile
import subprocess
import sys
import time
import unittest
from unittest.mock import patch

import fullflow as f


def local(i=1, **kw):
    return {'id': i, 'account_id': 7, 'request_id': 'client:local-' + str(i),
        'model': 'model', 'created_at': '2026-12-13T10:00:00+08:00',
        'input_tokens': 10, 'output_tokens': 3, 'actual_cost': '0.2', **kw}


def bill(i=1, **kw):
    return {'id': i, 'api_key_id': 88, 'request_id': 'client:upstream-' + str(i),
        'model': 'model', 'created_at': '2026-12-13T10:00:00+08:00',
        'input_tokens': 10, 'output_tokens': 3, 'actual_cost': '0.1', **kw}


def context(rows=None):
    return {'date': '2026-12-13', 'start': '2026-12-13T00:00:00+08:00',
        'end': '2026-12-13T20:00:00+08:00', 'usage': rows or [local()], 'errors': [],
        'accounts': [{'id': 7, 'type': 'apikey', 'supplier_id': 1, 'base_origin': 'https://a.example'}],
        'suppliers': [{'id': 1, 'base_url': 'https://a.example', 'gateway_urls': ['https://b.example'] }]}


def envelope(rows=None):
    return {'providers': [{'origin': 'https://a.example', 'account_ref': 'ref',
        'status': 'collected', 'rows': rows or [bill()]}]}


def identity():
    return [{'account_id': 7, 'usage_rows': 1, 'match': 'exact_origin_key',
        'upstream': [{'origin': 'https://a.example', 'account_ref': 'ref', 'key_id': 88}]}]


class FollowthroughTests(unittest.TestCase):
    def test_equal_tokens_and_time_do_not_create_request_match(self):
        links, missing = f.exact_links([local()], [bill()], [])
        self.assertEqual(links, []); self.assertEqual(len(missing), 1)

    def test_explicit_upstream_id_restores_exact_match(self):
        links, missing=f.exact_links([local(upstream_request_id='upstream-1')],[bill()],[])
        self.assertEqual(links[0]['local_usage_id'],1);self.assertEqual(missing,[])

    def test_explicit_log_field_restores_exact_match(self):
        links,_=f.exact_links([local()],[bill()],[{'client_request_id':'local-1',
            'upstream_request_id':'upstream-1','account_id':7}])
        self.assertEqual(links[0]['evidence'],'explicit_log_upstream_request_id')

    def test_wrong_account_log_is_rejected(self):
        links,_=f.exact_links([local()],[bill()],[{'client_request_id':'local-1',
            'upstream_request_id':'upstream-1','account_id':8}])
        self.assertEqual(links,[])

    def test_ambiguous_request_id_is_not_linked(self):
        links,missing=f.exact_links([local(),local(2,request_id='client:local-1')],
            [bill(request_id='local-1')],[])
        self.assertFalse(links);self.assertEqual(missing[0]['status'],'ambiguous')

    def test_free_zero_token_records_explain_count_only(self):
        c=context([local(),local(2,input_tokens=0,output_tokens=0,actual_cost='0')])
        counts,links=f.analyze_counts(c,envelope(),identity(),[])
        self.assertEqual(counts[0]['status'],'zero_cost_zero_metering_records')
        self.assertEqual(links,[])

    def test_nonzero_fixed_request_charge_is_never_dropped(self):
        self.assertFalse(f.zero_free(local(input_tokens=0,output_tokens=0,actual_cost='0.01')))
        self.assertFalse(f.zero_free(local(input_tokens=0,output_tokens=0,actual_cost='0',image_count=1)))

    def test_same_zero_count_does_not_override_token_difference(self):
        c=context([local(),local(2,input_tokens=0,output_tokens=0,actual_cost='0')])
        counts,_=f.analyze_counts(c,envelope([bill(input_tokens=20)]),identity(),[])
        self.assertEqual(counts[0]['status'],'requires_causal_evidence')

    def test_duplicate_key_local_accounts_are_aggregated(self):
        c=context([local(),local(2,account_id=8)])
        ids=identity()+[{**identity()[0],'account_id':8}]
        counts,_=f.analyze_counts(c,envelope([bill(),bill(2)]),ids,[])
        self.assertEqual(len(counts),1);self.assertEqual(counts[0]['local_rows'],2)

    def test_cross_gateway_requires_registered_same_brand(self):
        host={'accounts':[{'account_id':7,'origin':'https://a.example','key_sha256':'same'}]}
        upstream={'keys':[{'origin':'https://b.example','account_ref':'r','key_id':1,'key_sha256':'same'}]}
        self.assertEqual(f.ownership(context(),host,upstream)[0]['match'],'registered_gateway_key')
        upstream['keys'][0]['origin']='https://unrelated.example'
        self.assertEqual(f.ownership(context(),host,upstream)[0]['match'],'unverified')

    def test_hashes_do_not_escape_identity_evidence(self):
        host={'accounts':[{'account_id':7,'origin':'https://a.example','key_sha256':'secret-hash'}]}
        upstream={'keys':[{'origin':'https://a.example','account_ref':'r','key_id':1,'key_sha256':'secret-hash'}]}
        self.assertNotIn('secret-hash',f.dump(f.ownership(context(),host,upstream)))

    def test_recharge_history_is_not_independent_balance_verification(self):
        row=f.verify_ledger({'origin':'https://a.example','account_ref':'r','credits':[{'rows':[{'value':10}]}]},'2026-12-13T00:00:00+08:00','2026-12-13T20:00:00+08:00')
        self.assertFalse(row['fixed_window_balance_verified'])
        self.assertEqual(row['credit_history_rows'],1)

    def test_incomplete_ledger_does_not_pass(self):
        row=f.verify_ledger({'origin':'https://a.example','account_ref':'r','ledgers':[{'endpoint':'/ledger','complete':False,'rows':[{'balance_before':10,'amount':-1,'balance_after':9}]}]},'2026-12-13T00:00:00+08:00','2026-12-13T20:00:00+08:00')
        self.assertFalse(row['ledger_assessments'][0]['arithmetic_verified'])

    def test_atomic_json_is_parseable_and_reopens(self):
        with tempfile.TemporaryDirectory() as d:
            p=Path(d)/'test.json';f.save(p,{'status':'done'})
            self.assertEqual(p.read_text().strip(),'{"status":"done"}')
            self.assertFalse((p.parent/'.test.json.next').exists())

    def test_real_complete_boundary_ledger_can_pass(self):
        start,end='2026-12-13T00:00:00+08:00','2026-12-13T20:00:00+08:00'
        check={'origin':'https://a.example','account_ref':'r','ledgers':[{'endpoint':'/ledger','complete':True,
            'coverage_start':start,'coverage_end':end,'opening_balance':'10','closing_balance':'9',
            'rows':[{'id':1,'created_at':'2026-12-13T10:00:00+08:00','balance_before':'10','amount':'-1','balance_after':'9'}]}]}
        self.assertTrue(f.verify_ledger(check,start,end)['fixed_window_balance_verified'])
        check['ledgers'][0]['closing_balance']='8'
        self.assertFalse(f.verify_ledger(check,start,end)['fixed_window_balance_verified'])

    def test_complete_followthrough_replay_runs_all_stages_without_network(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d);fixture=root/'input.json';out=root/'report'
            fixture.write_text(json.dumps({'host':{'accounts':[{'account_id':7,'origin':'https://a.example','key_sha256':'private-hash'}],
                'traces':[],'database':{'upstream_request_ids':0}},
                'upstream':{'keys':[{'origin':'https://a.example','account_ref':'ref','key_id':88,'key_sha256':'private-hash'}],
                    'checks':[{'origin':'https://a.example','account_ref':'ref','status':'checked','session_action':'reused'}]}}))
            result=f.complete_followthrough(project=root,current=context(),bills=envelope(),result={},
                skills=root,ssh='unused',output=out,live=False,evidence_input=fixture)
            self.assertEqual(result['identity']['verified_used_records'],1)
            self.assertEqual(result['counts']['keys_checked'],1)
            self.assertEqual(result['request_matching']['exact_bill_links'],0)
            self.assertEqual(result['balances']['sources_checked'],1)
            for p in out.glob('*.json'):
                obj=json.loads(p.read_text());self.assertNotIn('private-hash',json.dumps(obj))

    def test_retired_provider_is_not_reintroduced_by_fullflow(self):
        c=context();c['accounts'].append({'id':99,'type':'apikey','supplier_id':2,'base_origin':'https://retired.example'})
        c['usage'].append(local(99,account_id=99))
        with tempfile.TemporaryDirectory() as d:
            root=Path(d);fixture=root/'input.json'
            fixture.write_text(json.dumps({'host':{},'upstream':{}}))
            r=f.complete_followthrough(project=root,current=c,bills=envelope(),result={},skills=root,
                ssh='unused',output=root/'out',live=False,evidence_input=fixture)
            self.assertEqual(r['identity']['used_production_records'],1)

    def test_slow_log_read_preserves_collected_identity(self):
        metadata={'accounts':[{'account_id':7}], 'database':{'upstream_request_ids':0},'schema':[],'traces':[]}
        with patch.object(f,'run_json',side_effect=[metadata,subprocess.TimeoutExpired('node',95)]):
            d=f.collect_host(context(),envelope(),Path('/unused'),'unused')
        self.assertEqual(d['accounts'],metadata['accounts'])
        self.assertEqual(d['log_coverage']['status'],'unavailable')

    def test_failed_live_host_stage_does_not_turn_missing_cache_into_none_crash(self):
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            with patch.dict(os.environ,{'SUB2API_BILLING_PRIVATE_ROOT':str(root/'private')}), \
                 patch.object(f,'collect_host',side_effect=RuntimeError('HOST_READ_FAILED')), \
                 patch.object(f,'run_json',return_value={'keys':[],'checks':[]}):
                result=f.complete_followthrough(project=root,current=context(),bills=envelope(),result={},
                    skills=root,ssh='unused',output=root/'out',live=True)
            self.assertEqual(result['execution_status'],'completed_with_stage_errors')
            self.assertEqual(result['identity']['verified_used_records'],0)
            self.assertIn('production_key_identity_not_fully_verified',result['remaining_evidence_gaps'])

    def test_stage_timeout_kills_descendant_pipe_holders(self):
        before=time.monotonic()
        code="import subprocess,sys,time;subprocess.Popen([sys.executable,'-c','import time;time.sleep(10)']);time.sleep(10)"
        with self.assertRaisesRegex(RuntimeError,'STAGE_TIMEOUT'):
            f.run_json([sys.executable,'-c',code],'',timeout=0.1)
        self.assertLess(time.monotonic()-before,3)


if __name__ == '__main__':
    unittest.main()
