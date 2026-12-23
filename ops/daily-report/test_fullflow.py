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
    def test_counts_use_available_provider_window_and_skip_empty_history(self):
        c=context([local(),local(2,created_at='2026-12-13T09:00:00+08:00')])
        counts,_=f.analyze_counts(c,envelope(),identity(),[])
        self.assertEqual(counts[0]['local_rows'],1)
        self.assertEqual(counts[0]['difference'],0)
        empty=envelope();empty['providers'][0]['rows']=[]
        self.assertEqual(f.analyze_counts(c,empty,identity(),[]),([],[]))

    def test_indexed_trace_uses_contiguous_half_hour_windows_and_deduplicates(self):
        import fullflow_remote as remote
        import re
        windows=[]
        def sql(q):
            if 'to_regclass' in q:return 't'
            if 'FROM ops_system_logs WHERE' not in q:return ''
            lo,hi=re.search(r"created_at>='([^']+)' AND created_at<'([^']+)'",q).groups()
            windows.append((f.instant(lo),f.instant(hi)))
            if (windows[-1][1]-windows[-1][0]).total_seconds()>1800:raise RuntimeError('WIDE_QUERY')
            return json.dumps({'request_id':'11111111-1111-4111-8111-111111111111',
                'upstream_request_id':'22222222-2222-4222-8222-222222222222','account_id':7,'at':lo})
        result=remote.collect_traces({**{k:context()[k] for k in ('start','end')},
            'account_ids':[7],'request_ids':[]},sql,lambda args:'',[],[],'{}')
        self.assertEqual(result['log_coverage']['status'],'collected')
        self.assertEqual(len(windows),40)
        self.assertEqual(windows[0][0],f.instant(context()['start']))
        self.assertEqual(windows[-1][1],f.instant(context()['end']))
        self.assertTrue(all(a[1]==b[0] for a,b in zip(windows,windows[1:])))
        self.assertEqual(len(result['traces']),1)

    def test_failed_indexed_chunk_stays_partial_with_safe_command_evidence(self):
        import fullflow_remote as remote
        def sql(q):
            if 'to_regclass' in q:return 't'
            if 'FROM ops_system_logs WHERE' in q:raise RuntimeError(json.dumps({'stage':'docker','exit_code':3,
                'stderr_bytes':17,'stderr_sha256':'abc','private_error':'PRIVATE_CANARY'}))
            return ''
        result=remote.collect_traces({**{k:context()[k] for k in ('start','end')},
            'account_ids':[7],'request_ids':[]},sql,lambda args:'',[],[],'{}')
        self.assertEqual(result['log_coverage']['status'],'partial')
        self.assertEqual(result['log_coverage']['source_errors'][0]['exit_code'],3)
        self.assertNotIn('PRIVATE_CANARY',json.dumps(result))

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

    def test_optional_upstream_detail_timeout_preserves_independent_key_identity(self):
        host={'accounts':[{'account_id':7,'origin':'https://a.example','key_sha256':'private-hash'}],
              'database':{'upstream_request_ids':0},'log_coverage':{'status':'collected'},'traces':[]}
        upstream={'keys':[{'origin':'https://a.example','account_ref':'ref','key_id':88,
                          'key_sha256':'private-hash'}],'checks':[],'refreshed':[]}
        modes=[]
        def read(command,payload,**kwargs):
            request=json.loads(payload);modes.append(request.get('identity_only',False))
            if request.get('identity_only'):return upstream
            raise RuntimeError('DETAIL_TIMEOUT_FIXTURE')
        with tempfile.TemporaryDirectory() as d:
            root=Path(d)
            with patch.dict(os.environ,{'SUB2API_BILLING_PRIVATE_ROOT':str(root/'private')}), \
                 patch.object(f,'collect_host',return_value=host),patch.object(f,'run_json',side_effect=read):
                result=f.complete_followthrough(project=root,current=context(),bills=envelope(),result={},
                    skills=root,ssh='unused',output=root/'out',live=True)
            self.assertEqual(modes,[True,False])
            self.assertEqual(result['identity']['verified_used_records'],1)
            self.assertEqual(result['execution_status'],'completed_with_stage_errors')
            self.assertTrue(any(x['phase']=='upstream_key_identity' and x['status']=='collected' for x in result['stages']))
            for data in (root/'out').glob('*.json'):
                self.assertNotIn('private-hash',data.read_text())
            self.assertEqual(len(list((root/'private').glob('*-upstream-identity-stage.json'))),1)

    def test_identity_transport_has_full_snapshot_budget_but_trace_remains_bounded(self):
        metadata={'accounts':[{'account_id':7}], 'database':{'upstream_request_ids':0}}
        with patch.object(f,'run_json',return_value=metadata) as stage:
            f.collect_host(context(),envelope(),Path('/unused'),'unused')
        self.assertEqual([c.kwargs['timeout'] for c in stage.call_args_list],[1800,300])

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


class HistoricalTraceTests(unittest.TestCase):
    def test_console_and_json_sources_decode_explicit_ids(self):
        import fullflow_remote as remote
        event={'request_id':'11111111-1111-4111-8111-111111111111','client_request_id':'22222222-2222-4222-8222-222222222222','upstream_request_id':'33333333-3333-4333-8333-333333333333','account_id':7}
        line='2026-12-13T10:00:00+08:00'+chr(9)+'INFO'+chr(9)+'request completed'+chr(9)+json.dumps(event)
        at,decoded=remote.log_record(json.dumps({'time':'2026-12-13T02:00:00Z','log':line}),True)
        rows=remote.safe_traces(decoded,at,'fixture',{7},set())
        self.assertEqual(rows[0]['upstream_request_id'],event['upstream_request_id'])
        self.assertEqual(rows[0]['event'],'request completed')

    def test_attempt_summary_preserves_explicit_retry_id_without_private_fields(self):
        import fullflow_remote as remote
        e={'request_id':'11111111-1111-4111-8111-111111111111','client_request_id':'22222222-2222-4222-8222-222222222222','account_id':7,'prompt':'PRIVATE','authorization':'PRIVATE','attempt_summaries':[{'account_id':7,'upstream_request_id':'req_attempt','failed':True,'upstream_remote_addr':'PRIVATE'}]}
        rows=remote.safe_traces(e,f.instant('2026-12-13T10:00:00+08:00'),'fixture',{7},set())
        self.assertEqual(rows[-1]['upstream_request_id'],'req_attempt')
        self.assertNotIn('PRIVATE',json.dumps(rows))

    def test_disjoint_account_does_not_join(self):
        import fullflow_remote as remote
        self.assertEqual(remote.safe_traces({'request_id':'req_fixture','account_id':8},f.instant('2026-12-13T10:00:00+08:00'),'fixture',{7},set()),[])

    def test_explicit_message_id_is_not_token_or_time_matching(self):
        import fullflow_remote as remote
        rows=remote.safe_traces({'message':'relay_dial_ok account_id=7 upstream_request_id=req_fixture','request_id':'11111111-1111-4111-8111-111111111111','account_id':7},f.instant('2026-12-13T10:00:00+08:00'),'fixture',{7},set())
        self.assertEqual(rows[0]['upstream_request_id'],'req_fixture')
        self.assertEqual(rows[0]['event'],'other')

    def test_remote_transport_is_bounded_and_does_not_use_stdin(self):
        c=context([local(i) for i in range(10000)])
        metadata={'accounts':[],'traces':[],'log_coverage':{}}
        with patch.object(f,'run_json',return_value=metadata) as stage:
            f.collect_host(c,envelope(),Path('/unused'),'unused')
        for call in stage.call_args_list:
            self.assertEqual(call.args[1],'')
            self.assertIn('python3 -c',call.args[0][-1])
            self.assertLess(len(call.args[0][-1]),50000)

    def test_large_supplier_trace_streams_complete_source_without_long_arguments(self):
        import ast, base64, gzip, random, shlex, uuid
        rng=random.Random(20261215)
        ids=[str(uuid.UUID(int=rng.getrandbits(128),version=4)) for _ in range(5000)]
        rows=[bill(i,request_id='client:'+value,input_tokens=i+1) for i,value in enumerate(ids)]
        calls=[]
        def stage(command,payload,timeout=900):
            self.assertLessEqual(len(command[-1].encode()),60000)
            if payload:
                source=gzip.decompress(base64.b64decode(payload)).decode()
                invocation=next(n for n in ast.walk(ast.parse(source)) if isinstance(n,ast.Call)
                    and isinstance(n.func,ast.Name) and n.func.id=='run')
                params=ast.literal_eval(invocation.args[0])
                self.assertEqual(params['request_ids'],sorted(ids))
                self.assertEqual(params['start'],context()['start'])
                self.assertEqual(params['end'],context()['end'])
                self.assertIn('sys.stdin.buffer.read()',shlex.split(command[-1])[-1])
                calls.append(len(params['request_ids']))
            return {'accounts':[],'traces':[],'log_coverage':{'status':'collected'}}
        with patch.object(f,'run_json',side_effect=stage):
            f.collect_host(context([local(input_tokens=999999)]),envelope(rows),Path('/unused'),'unused')
        self.assertEqual(calls,[5000])

    def test_literal_scan_reads_fixed_window_once_and_never_exports_error_body(self):
        import fullflow_remote as remote
        import random, uuid
        rng=random.Random(20261215)
        ids=[str(uuid.UUID(int=rng.getrandbits(128),version=4)) for _ in range(5000)]
        text='BODY_CANARY '+ids[0]+' client:'+ids[-1]+' '+ids[1]+'suffix'
        queries=[]
        def sql(query):
            queries.append(query)
            self.assertNotIn('CROSS JOIN (VALUES',query)
            if 'to_regclass' in query:return 'f'
            if "'_literal_text'" in query:
                return json.dumps({'error_id':7,'request_id':ids[2],'client_request_id':ids[3],
                    'account_id':7,'at':'2026-12-13T10:00:00+08:00','_literal_text':text})
            return ''
        result=remote.collect_traces({**{k:context()[k] for k in ('start','end')},
            'account_ids':[7],'request_ids':ids,'focus_only':False},sql,lambda args:'',[],[],'{}')
        references={row['supplier_bill_reference'] for row in result['traces']}
        self.assertEqual(references,{ids[0],ids[-1]})
        self.assertEqual(result['log_coverage']['status'],'collected')
        self.assertNotIn('BODY_CANARY',json.dumps(result))
        self.assertLess(max(map(len,queries)),2000)

    def test_large_log_keeps_early_window_identifiers(self):
        import fullflow_remote as remote
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);app=root/'data';(app/'logs').mkdir(parents=True)
            logfile=root/'docker.log'
            event={'request_id':'11111111-1111-4111-8111-111111111111','client_request_id':'22222222-2222-4222-8222-222222222222','upstream_request_id':'33333333-3333-4333-8333-333333333333','account_id':7}
            with logfile.open('w') as stream:
                stream.write(json.dumps({'time':'2026-12-12T16:01:00Z','log':json.dumps(event)})+chr(10))
                filler=json.dumps({'time':'2026-12-13T13:00:00Z','log':'x'*65536})+chr(10)
                for _ in range(520):stream.write(filler)
            info={'Name':'/fixture','State':{'Running':False},'Mounts':[{'Destination':'/app/sub2api','Source':'/binary'},{'Destination':'/app/data','Source':str(app)}],'LogPath':str(logfile)}
            def sql(q):
                if 'to_regclass' in q:return 'f'
                return ''
            def command(args):
                return json.dumps([info]) if args[1]=='inspect' else 'fixture'
            d=remote.collect_traces({'start':'2026-12-13T00:00:00+08:00','end':'2026-12-13T20:00:00+08:00','account_ids':[7],'request_ids':[event['client_request_id']]},sql,command,[],[],'{}')
            self.assertTrue(any(r.get('upstream_request_id')==event['upstream_request_id'] for r in d['traces']))
            self.assertFalse(d['log_coverage']['log_input_truncated'])

    def test_repeated_edge_does_not_expand_export(self):
        import fullflow_remote as remote
        from types import SimpleNamespace
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);logfile=root/'docker.log'
            event={'request_id':'11111111-1111-4111-8111-111111111111','client_request_id':'22222222-2222-4222-8222-222222222222','upstream_request_id':'33333333-3333-4333-8333-333333333333','account_id':7}
            logfile.write_text(''.join(json.dumps({'time':'2026-12-13T01:00:'+str(i).zfill(2)+'Z','log':json.dumps(event)})+chr(10) for i in range(10)))
            info={'Name':'/fixture','State':{'Running':False},'Mounts':[{'Destination':'/app/sub2api'}],'LogPath':str(logfile)}
            d=remote.collect_traces({'start':'2026-12-13T00:00:00+08:00','end':'2026-12-13T20:00:00+08:00','account_ids':[7],'request_ids':[],'focus_only':False},lambda q:'f' if 'to_regclass' in q else '',lambda args:json.dumps([info]) if args[1]=='inspect' else 'fixture',[],[],'{}')
            self.assertEqual(len(d['traces']),1)

    def test_local_and_upstream_log_events_can_form_exact_id_chain(self):
        rows,missing=f.exact_links([local(request_id='client:client-id')],[bill(request_id='client:supplier-id')],[{'request_id':'local-id','client_request_id':'client-id','account_id':7},{'request_id':'local-id','upstream_request_id':'supplier-id','account_id':7}])
        self.assertEqual(missing,[]);self.assertEqual(rows[0]['local_usage_id'],1)




class SelectionTests(unittest.TestCase):
    def test_supplier_filter_has_no_false_negatives_and_stays_bounded(self):
        import base64,hashlib
        values=['supplier-id-'+str(i) for i in range(40000)]
        selection=f.request_filter(values);bits=base64.b64decode(selection['bits'])
        self.assertLessEqual(len(bits),32768)
        for value in values[::31]:
            digest=hashlib.sha256(value.encode()).digest()
            for i in range(5):
                position=int.from_bytes(digest[i*4:i*4+4],'big')%(len(bits)*8)
                self.assertTrue(bits[position//8]&(1<<(position%8)))

    def test_plain_native_log_preserves_explicit_request_fields(self):
        import fullflow_remote as remote
        event='[OpenAI] request_id=11111111-1111-4111-8111-111111111111 upstream_request_id=req_fixture account_id=7'
        at,decoded=remote.log_record(json.dumps({'time':'2026-12-13T01:00:00Z','log':event}),True)
        rows=remote.safe_traces(decoded,at,'fixture',{7},set())
        self.assertEqual(rows[0]['upstream_request_id'],'req_fixture')


class FocusedResidualContinuationTests(unittest.TestCase):
    def test_exact_key_residual_scope_is_retraced_when_global_diagnostic_scope_differs(self):
        host={'accounts':[{'account_id':7,'origin':'https://a.example','key_sha256':'x'}], 'schema':[], 'database':{'upstream_request_ids':0},'traces':[], 'log_coverage':{'status':'collected','exported_events':0,'literal_supplier_query_ids':['wrong-global-id']}}
        focused={**host,'log_coverage':{'status':'collected','exported_events':0,'literal_supplier_query_ids':['upstream-1']}}
        upstream={'keys':[{'origin':'https://a.example','account_ref':'ref','key_id':88,'key_sha256':'x'}],'checks':[]}
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp)
            with patch.dict(os.environ,{'SUB2API_BILLING_PRIVATE_ROOT':str(root/'private')}),patch.object(f,'collect_host',side_effect=[host,focused]) as collect,patch.object(f,'run_json',return_value=upstream):
                result=f.complete_followthrough(project=root,current=context(),bills=envelope([bill(1),bill(2)]),result={},skills=root,ssh='unused',output=root/'out',live=True)
            self.assertEqual(collect.call_count,2)
            self.assertEqual(collect.call_args_list[-1].kwargs['focus_request_ids'],{'upstream-1'})
            evidence=json.loads((root/'out/followthrough-evidence.json').read_text())
            self.assertTrue(evidence['trace_coverage']['focused_residual_query_complete'])
            self.assertEqual(result['stages'][-1]['phase'],'focused_residual_trace')
            self.assertEqual(result['stages'][-1]['status'],'collected')


if __name__ == '__main__':
    unittest.main()

class ModelAndCauseTests(unittest.TestCase):
    def test_sent_model_removes_false_residual_not_exact_identity(self):
        c=context([local(model='requested',upstream_model='billed')])
        counts,links=f.analyze_counts(c,envelope([bill(model='billed')]),identity(),[])
        self.assertEqual(counts[0]['residual_upstream'],[])
        self.assertEqual(counts[0]['model_alignment_additional_common_rows'],1)
        self.assertEqual(counts[0]['model_transformations'][0]['requested_model'],'requested')
        self.assertEqual(links,[])

    def test_observed_upstream_conversion_requires_saved_mismatch(self):
        row=local(model='requested',upstream_model='sent',upstream_response_model='billed',upstream_model_mismatch=True)
        self.assertEqual(f.metering_model(row),'billed')
        row['upstream_model_mismatch']=False
        self.assertEqual(f.metering_model(row),'sent')

    def test_alias_does_not_bleed_into_another_account_or_raw_bill(self):
        c=context([local(model='requested')])
        counts,_=f.analyze_counts(c,envelope([bill(model='billed',upstream_model='requested')]),identity(),[])
        self.assertEqual(counts[0]['aggregate_signature_common_rows'],0)
        self.assertEqual(counts[0]['status'],'requires_causal_evidence')

    def test_model_alignment_never_hides_nonzero_charge_or_token_difference(self):
        c=context([local(upstream_model='billed')])
        counts,_=f.analyze_counts(c,envelope([bill(model='billed',output_tokens=99)]),identity(),[])
        self.assertEqual(len(counts[0]['residual_upstream']),1)

    def test_contextual_error_is_not_an_exact_join_or_refund(self):
        c=context();c['errors']=[{'id':91,'account_id':7,'model':'model','request_id':'different',
            'created_at':'2026-12-13T10:00:00+08:00','diagnostic_tags':['STREAM_INCOMPLETE']}]
        count={'production_accounts':[7],'residual_upstream':[bill(duration_ms=1000)],'residual_local':[], 'residual_error_links':[]}
        cause=f.residual_causes(count,c,{})['rows'][0]
        self.assertEqual(cause['category'],'error_or_retry_candidate')
        self.assertFalse(cause['overcharge_confirmed']);self.assertIsNone(cause['difference'])
        self.assertEqual(cause['attribution'],'context_only_not_exact_bill_attribution')
        self.assertIsNone(cause['exact_error_id'])

    def test_other_account_or_model_is_not_a_cause_candidate(self):
        c=context();c['errors']=[{'id':91,'account_id':8,'model':'model','created_at':'2026-12-13T10:00:00+08:00'}]
        count={'production_accounts':[7],'residual_upstream':[bill(duration_ms=1000)],'residual_local':[]}
        self.assertEqual(f.residual_causes(count,c,{})['rows'][0]['category'],'unexplained')

    def test_background_probe_is_only_context_until_request_id_proves_it(self):
        count={'production_accounts':[7],'residual_upstream':[bill(duration_ms=1000)],'residual_local':[]}
        host={'non_usage_activities':[{'rows':[{'id':1,'account_id':7,'model':'model',
            'started_at':'2026-12-13T09:59:59+08:00','finished_at':'2026-12-13T10:00:01+08:00'}]}]}
        cause=f.residual_causes(count,context(),host)['rows'][0]
        self.assertEqual(cause['category'],'background_activity_candidate')
        self.assertFalse(cause['overcharge_confirmed'])

    def test_causal_error_raw_text_stays_host_local(self):
        import fullflow_remote as remote
        rows=remote.causal_error_rows(lambda q:json.dumps({'id':1,'_body':'PRIVATE stream_failed_after_output connection reset'}),'START','END','7')
        self.assertNotIn('PRIVATE',json.dumps(rows));self.assertNotIn('_body',rows[0])
        self.assertIn('CONNECTION_RESET',rows[0]['cause_tags'])

    def test_billed_key_without_successful_usage_is_still_checked(self):
        c=context();c['usage']=[]
        ids=identity();ids[0]['usage_rows']=0
        counts,_=f.analyze_counts(c,envelope(),ids,[])
        self.assertEqual(counts[0]['local_rows'],0)
        self.assertEqual(counts[0]['difference'],1)
        self.assertEqual(len(counts[0]['residual_upstream']),1)

    def test_manual_test_route_body_query_and_other_account_are_not_exported(self):
        import fullflow_remote as remote
        at=f.instant('2026-12-13T10:00:00+08:00')
        e={'path':'/api/v1/admin/accounts/7/test?private=SECRET','method':'POST','latency_ms':1000,
            'request_id':'req_test','requested_model':'model','prompt':'SECRET','authorization':'SECRET'}
        row=remote.manual_test_activity(e,at,{7})
        self.assertEqual(row['account_id'],7);self.assertEqual(row['model'],'model')
        self.assertNotIn('SECRET',json.dumps(row))
        self.assertIsNone(remote.manual_test_activity(e,at,{8}))

    def test_cluster_equality_remains_aggregate_not_exact_attribution(self):
        c=context();c['errors']=[{'id':91,'account_id':7,'model':'model','created_at':'2026-12-13T10:00:00+08:00'}]
        count={'production_accounts':[7],'residual_upstream':[bill(duration_ms=1000)],'residual_local':[]}
        cluster=f.residual_causes(count,c,{})['error_clusters'][0]
        self.assertTrue(cluster['aggregate_model_counts_equal']);self.assertFalse(cluster['exact_bill_attribution'])

    def test_supplier_can_bill_received_alias_despite_different_response_model(self):
        c=context([local(model='alias',upstream_model=None,upstream_response_model='underlying',upstream_model_mismatch=True)])
        counts,_=f.analyze_counts(c,envelope([bill(model='alias')]),identity(),[])
        self.assertEqual(counts[0]['residual_upstream'],[])
        self.assertEqual(counts[0]['aggregate_signature_common_rows'],1)
        self.assertEqual(counts[0]['model_transformations'][0]['comparison_model'],'alias')

    def test_strict_model_match_has_priority_over_another_rows_alias_candidate(self):
        rows=[local(1,model='a',upstream_model='b'),local(2,model='b')]
        counts,_=f.analyze_counts(context(rows),envelope([bill(model='b')]),identity(),[])
        self.assertEqual(counts[0]['residual_local'][0]['id'],1)
        self.assertEqual(counts[0]['aggregate_signature_common_rows'],1)

    def test_new_supplier_bill_identifiers_invalidate_historical_trace_cache(self):
        c=context();b=envelope();before=f.host_cache_fingerprint(c,b)
        added=deepcopy(b);added['providers'][0]['rows'].append(bill(2,request_id='client:new-supplier-request'))
        self.assertNotEqual(f.host_cache_fingerprint(c,added),before)
        self.assertEqual(f.host_cache_fingerprint(c,envelope()),before)
        added['providers'][0]['rows'].reverse()
        ordered=deepcopy(added);ordered['providers'][0]['rows'].reverse()
        self.assertEqual(f.host_cache_fingerprint(c,added),f.host_cache_fingerprint(c,ordered))
