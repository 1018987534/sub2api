import copy
import json
from pathlib import Path
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch
import audit


class PlazaAutofillTests(unittest.TestCase):
    def test_offline_or_disabled_never_invokes_cli(self):
        for flags in ({'enabled':True,'offline':True},{'enabled':False,'offline':False}):
            with patch.object(audit.subprocess,'run',side_effect=AssertionError('must not write production')):
                w={'plaza':{'status':'collected','models':[]}}
                self.assertEqual(audit.autofill_plaza({},copy.deepcopy(w),Path('/unused'),Path('/skills'),**flags),w)

    def run_fake(self, writer):
        with tempfile.TemporaryDirectory() as tmp:
            out=Path(tmp)
            def invoke(cmd, **kw):
                self.assertEqual(cmd[0],'node');self.assertEqual(cmd[-1],'--execute')
                req=json.loads(kw['input']);writer(out,req)
                return SimpleNamespace(returncode=0)
            with patch.object(audit.subprocess,'run',side_effect=invoke):
                return audit.autofill_plaza({}, {'plaza':{'status':'collected','models':[]}},out,Path('/skills'),enabled=True)

    def test_current_complete_readback_updates_watch(self):
        def write(out,req):
            (out/'plaza-autofill.json').write_text(json.dumps({'run_id':req['run_id'],'finished_at':'2026-12-19T08:00:00Z','public_after':[{'id':'new-model','tiers':[{}]}],'applied':[{'id':'new-model'}],'public_before_count':0,'public_after_count':1,'missing_after':[],'issues':[],'billing_unchanged':True}))
        w=self.run_fake(write);self.assertEqual(w['plaza_autofill']['applied_count'],1);self.assertEqual(w['plaza']['models'][0]['id'],'new-model');self.assertNotIn('gaps',w)

    def test_stale_checkpoint_cannot_claim_new_success(self):
        w=self.run_fake(lambda out,req:(out/'plaza-autofill.json').write_text(json.dumps({'run_id':'old','finished_at':'old'})))
        self.assertNotIn('plaza_autofill',w);self.assertIn('CURRENT_READBACK',w['gaps'][0]['reason'])

    def test_timeout_is_reported_not_retried(self):
        with tempfile.TemporaryDirectory() as tmp,patch.object(audit.subprocess,'run',side_effect=subprocess.TimeoutExpired('node',1800)) as call:
            w=audit.autofill_plaza({}, {},Path(tmp),Path('/skills'),enabled=True)
            self.assertEqual(call.call_count,1);self.assertIn('TIMEOUT',w['gaps'][0]['reason'])

    def test_malformed_checkpoint_is_not_normal(self):
        w=self.run_fake(lambda out,req:(out/'plaza-autofill.json').write_text('{bad'))
        self.assertEqual(w['gaps'][0]['reason'],'PLAZA_AUTOFILL_INVALID_RESULT')


class DisplayOutcomeTests(unittest.TestCase):
    def test_hidden_unknown_zero_native_price_and_review_are_distinct(self):
        outcomes=audit.plaza_display_outcomes({
            'plan':[{'id':'hidden-model','status':'preserved_hidden'}],
            'applied':[{'id':'unknown-model','method':'POST'},{'id':'image-model','method':'PUT'}],
            'public_after':[{'id':'unknown-model','tiers':[{'input':None,'output':None}]},
                {'id':'image-model','group_offers':[{'unit':'images','unit_price':0}]}],
            'missing_after':['hidden-model','pending-model','pending-model'],
            'issues':[{'id':'unsafe-model','reason':'SOURCE_IDENTITY_DISCLOSURE'}]})
        self.assertEqual(outcomes,{'added_models':['unknown-model'],'extended_models':['image-model'],
            'preserved_hidden_models':['hidden-model'],'unknown_price_models':['unknown-model'],
            'remaining_models':['pending-model'],'review_models':['unsafe-model']})
