import copy
from datetime import datetime
from decimal import Decimal
import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("audit", Path(__file__).with_name("audit.py"))
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)


class AuditTests(unittest.TestCase):
    def test_current_scope_excludes_yuandian_and_only_keeps_enabled_routable_qiao(self):
        config = audit.daily.load(Path(__file__).with_name("upstreams.json"))
        data = {"groups": [{"id": 1, "status": "active"}], "suppliers": [
            {"id": 1, "name": "哈基米", "base_url": "https://active.example"},
            {"id": 10, "name": "元点 AI", "base_url": "https://www.airelay.pro"}],
            "accounts": [
                {"id": 1010, "type": "apikey", "supplier_id": 10, "base_origin": "https://www.airelay.pro"},
                {"id": 1002, "type": "apikey", "status": "active", "schedulable": True, "group_ids": [1], "supplier_id": None, "base_origin": "https://mdkj.lol"}]}
        original = copy.deepcopy(data)
        providers, issues = audit.provider_inventory(data, config)
        self.assertNotIn(10, config["active_supplier_ids"])
        self.assertEqual(len(config["expected_suppliers"]), 6)
        self.assertFalse(any("元点" in name for name in config["expected_suppliers"]))
        self.assertFalse(any(p["supplier_id"] == "10" or p["origin"] == "https://www.airelay.pro" for p in providers))
        qiao = next(p for p in providers if p["name"] == "Qiao")
        self.assertTrue(qiao["audit_only"])
        self.assertEqual(qiao["local_account_ids"], [1002])
        self.assertEqual(issues, [])
        self.assertEqual(data, original)
        data['accounts'][1]['schedulable'] = False
        self.assertFalse(any(p['origin'] == 'https://mdkj.lol' for p in audit.provider_inventory(data, config)[0]))

    def test_default_retry_only_for_incomplete_cache_of_exact_window_and_config(self):
        bills = {"cache_key": "same", "start": "START", "end": "END",
                 "providers": [{"status": "collected"}, {"status": "unverified"}]}
        self.assertTrue(audit.billing_cache_has_gaps(bills, "same", "START", "END"))
        for key, start, end in [("other", "START", "END"), ("same", "OLD", "END"), ("same", "START", "OLD")]:
            self.assertFalse(audit.billing_cache_has_gaps(bills, key, start, end))
        bills["providers"][1]["status"] = "collected"
        self.assertFalse(audit.billing_cache_has_gaps(bills, "same", "START", "END"))

    def fixture(self):
        local = {"id": 10, "user_id": 1, "group_id": 103, "account_id": 3, "request_id": "client:request-1", "created_at": "2026-12-10T08:00:00+08:00",
                 "model": "gpt-case", "input_tokens": 100, "output_tokens": 20, "actual_cost": "0.02"}
        data = {"date": "2026-12-10", "start": "2026-12-10T00:00:00+08:00", "end": "2026-12-11T00:00:00+08:00",
                "usage": [local], "errors": [], "accounts": [{"id": 3, "type": "apikey", "base_origin": "https://billing.example"}]}
        row = {"id": 1, "request_id": "request-1", "created_at": local["created_at"], "model": "gpt-case", "input_tokens": 100, "output_tokens": 20, "actual_cost": "0.01"}
        bills = {"providers": [{"origin": "https://billing.example", "name": "fixture", "status": "collected", "adapter": "sub2api", "currency": "supplier_credits", "rows": [row]}]}
        return data, bills

    def test_self_and_test_calls_remain_and_namespaced_id_matches(self):
        d, b = self.fixture()
        r = audit.reconcile([d], b, {})
        self.assertEqual(r["totals"]["local_requests_with_bill_match"], 1)
        self.assertEqual(r["totals"]["matched_api_request_percent"], Decimal(100))
        self.assertEqual(r["matches"][0]["local_customer_charge_coins"], "0.02")

    def test_ambiguous_identity_never_uses_time_or_tokens_to_guess(self):
        d, b = self.fixture()
        d["usage"].append({**d["usage"][0], "id": 11, "account_id": 4})
        d["accounts"].append({**d["accounts"][0], "id": 4})
        self.assertEqual(audit.reconcile([d], b, {})["matches"][0]["match_status"], "ambiguous")
        b["providers"][0]["rows"][0]["request_id"] = "different"
        self.assertEqual(audit.reconcile([d], b, {})["matches"][0]["match_status"], "unmatched")

    def test_multiple_charge_and_token_difference_are_review_findings(self):
        d, b = self.fixture()
        b["providers"][0]["rows"].append({**b["providers"][0]["rows"][0], "id": 2, "input_tokens": 99})
        codes = [f["code"] for f in audit.reconcile([d], b, {})["findings"]]
        self.assertIn("TOKEN_DIFFERENCE", codes)
        self.assertIn("MULTIPLE_BILLED_ATTEMPTS_REVIEW", codes)

    def test_missing_supplier_is_unverified_not_zero_normal(self):
        d, b = self.fixture()
        b["providers"] = [{"origin": "https://billing.example", "name": "fixture", "status": "unverified", "reason": "HUMAN_AUTH_REQUIRED", "rows": []}]
        r = audit.reconcile([d], b, {})
        self.assertEqual(r["totals"]["provider_accounts_unverified"], 1)
        self.assertEqual(r["totals"]["matched_api_request_percent"], 0)

    def test_free_tier_replay_retains_long_context_and_model_prices(self):
        ordinary = {"id": 1, "model": "gpt-case", "service_tier": "default", "group_id": 113, "input_tokens": 100, "output_tokens": 10,
                    "cache_read_tokens": 200, "cache_creation_tokens": 0, "input_cost": "0.0004", "output_cost": "0.00015", "cache_read_cost": "0.00004", "cache_creation_cost": "0",
                    "total_cost": "0.00059", "actual_cost": "0.0001003", "rate_multiplier": "0.17", "long_context_billing_applied": True}
        fast = {**ordinary, "id": 2, "service_tier": "ultrafast", "input_cost": "0.0012", "output_cost": "0.00045", "cache_read_cost": "0.00012", "total_cost": "0.00177", "actual_cost": "0.0003009"}
        p = {"origin": "https://billing.example", "adapter": "sub2api", "rows": [ordinary, fast]}
        config = {"free_tier_rules": [{"origin": p["origin"], "group_id": 113, "tier": "ultrafast", "evidence": "fixture"}]}
        f = audit.price_findings(p, config)
        self.assertEqual(f[0]["expected_free_tier"], Decimal("0.0001003"))
        self.assertEqual(f[0]["difference"], Decimal("0.0002006"))
        calculation = f[0]["free_tier_calculation"]
        self.assertEqual(calculation["ordinary_reference_bill_ids"], [1])
        self.assertEqual(calculation["ordinary_unit_prices_per_million"]["input_tokens"], Decimal("4"))
        self.assertEqual(calculation["ordinary_base_cost"], Decimal("0.00059"))
        p["rows"][1]["long_context_billing_applied"] = False
        self.assertEqual(audit.price_findings(p, config)[0]["code"], "FREE_TIER_PRICE_UNVERIFIED")

    def test_supplier_merge_and_wrong_registered_brand_keep_actual_origin(self):
        d = {"suppliers": [{"id": 1, "name": "A", "base_url": "https://a.example", "gateway_urls": ["https://b.example"]},
                          {"id": 2, "name": "old", "base_url": "https://b.example", "merged_into_id": 1}],
             "accounts": [{"id": 4, "type": "apikey", "supplier_id": "2", "base_origin": "https://b.example/v1"}]}
        providers, issues = audit.provider_inventory(d)
        self.assertFalse(issues)
        self.assertEqual(next(p for p in providers if p["origin"] == "https://b.example")["supplier_id"], "1")
        d["accounts"][0]["supplier_id"] = "999"
        self.assertEqual(audit.provider_inventory(d)[1][0]["code"], "SUPPLIER_ASSOCIATION_MISMATCH")

    def test_upstream_request_id_connects_when_local_request_id_is_different(self):
        d, b = self.fixture()
        d["usage"][0]["request_id"] = "local:different"
        d["usage"][0]["upstream_request_id"] = "request-1"
        self.assertEqual(audit.reconcile([d], b, {})["totals"]["local_requests_with_bill_match"], 1)

    def test_seven_supplier_policy_excludes_retired_origins_even_if_historical_account_exists(self):
        d = {"suppliers": [{"id": 1, "name": "active", "base_url": "https://active.example"},
                          {"id": 2, "name": "retired", "base_url": "https://old.example"}],
             "accounts": [{"id": 3, "type": "apikey", "supplier_id": "2", "base_origin": "https://old.example"}]}
        p, _ = audit.provider_inventory(d, {"active_supplier_ids": [1], "excluded_origins": ["https://old.example"]})
        self.assertEqual([x["supplier_id"] for x in p], ["1"])

    def test_yesterday_uses_shanghai_not_host_calendar_and_rejects_unfinished_dates(self):
        now = datetime.fromisoformat('2026-12-10T18:00:00+00:00')
        self.assertEqual(audit.analysis_day(now=now), '2026-12-10')
        self.assertEqual(audit.analysis_day('2026-12-09', now=now), '2026-12-09')
        for day in ('2026-12-11', '2026-12-12'):
            with self.assertRaisesRegex(ValueError, 'completed'):
                audit.analysis_day(day, now=now)

    def test_complete_single_day_rejects_partial_snapshot_and_wrong_date(self):
        d, _ = self.fixture()
        d.update(schema_version=1, timezone='Asia/Shanghai', coverage={'sql_read_only': 'on'},
                 db_snapshot=[{'usage_count': 1, 'error_count': 0}])
        audit.validate_complete_day(d, '2026-12-10')
        with self.assertRaises(ValueError):
            audit.validate_complete_day(d, '2026-12-09')
        d['end'] = '2026-12-10T23:43:00+08:00'
        with self.assertRaisesRegex(ValueError, 'complete single-day'):
            audit.validate_complete_day(d, '2026-12-10')

    def test_bill_cutoff_is_exclusive_even_with_claimed_correct_envelope(self):
        d, b = self.fixture()
        b.update(start=d['start'], end=d['end'])
        audit.validate_bill_window(b, d['start'], d['end'])
        b['providers'][0]['rows'][0]['created_at'] = d['end']
        with self.assertRaisesRegex(ValueError, 'outside'):
            audit.validate_bill_window(b, d['start'], d['end'])

    def test_account_analysis_keeps_zero_rate_and_uses_explicit_fallback(self):
        d, b = self.fixture()
        d['usage'][0].update(account_stats_cost='0.05', total_cost='0.04', account_rate_multiplier='0')
        r = audit.reconcile([d], b, {})
        self.assertEqual(r['accounts'][0]['estimated_cost_coins'], Decimal('0'))
        d['usage'][0].update(account_stats_cost=None, account_rate_multiplier=None)
        self.assertEqual(audit.reconcile([d], b, {})['accounts'][0]['estimated_cost_coins'], Decimal('0.04'))
        self.assertIsNone(r['accounts'][0]['supplier_actual_cost'])

    def test_retained_idle_accounts_are_shown_but_other_idle_channels_are_not_invented(self):
        d, b = self.fixture()
        d['accounts'] += [{'id': 4, 'type': 'apikey', 'base_origin': 'https://billing.example'},
                          {'id': 5, 'type': 'oauth'}]
        r = audit.reconcile([d], b, {})
        self.assertEqual({x['account_id'] for x in r['accounts']}, {3, 4})
        self.assertEqual(r['totals']['account_overview']['idle_api_key_accounts'], 1)

    def test_account_failover_success_prevents_false_final_failure(self):
        d, b = self.fixture()
        d['errors'] = [{'id': 1, 'account_id': 4, 'request_id': 'client:request-1', 'status_code': 503,
                        'created_at': d['usage'][0]['created_at']}]
        d['accounts'].append({'id': 4, 'type': 'apikey', 'base_origin': 'https://billing.example'})
        r = audit.reconcile([d], b, {})
        self.assertEqual(next(a for a in r['accounts'] if a['account_id'] == 4)['unrecovered_terminal_requests'], 0)

    def test_component_gap_is_separate_from_multiplier_overcharge(self):
        d, b = self.fixture()
        b['providers'][0]['rows'][0].update(input_cost='0.001', output_cost='0.002', cache_creation_cost='0',
            cache_read_cost='0', total_cost='0.004', rate_multiplier='0.1', actual_cost='0.0004')
        r = audit.reconcile([d], b, {})
        gaps = [x for x in r['findings'] if x['code'] == 'COMPONENT_SUM_MISMATCH']
        self.assertEqual(gaps[0]['component_charge_gap'], Decimal('0.0001'))
        self.assertFalse(any(x['code'] == 'MULTIPLIER_MISMATCH' for x in r['findings']))

    def test_upstream_empty_history_is_skipped_not_anomaly(self):
        d, b = self.fixture()
        b['providers'][0]['rows'] = []
        r = audit.reconcile([d], b, {})
        self.assertEqual(r['providers'][0]['alignment_status'], 'skipped_no_logs')
        self.assertEqual(r['findings'], [])
        self.assertEqual(r['totals']['aligned_api_key_usage_rows'], 0)
        self.assertIn('跳过', r['brand_coverage'][0]['verdict'])
        self.assertEqual(r['brand_coverage'][0]['amounts'], {})

    def test_upstream_time_window_excludes_local_rows_outside_available_logs(self):
        d, b = self.fixture()
        d['usage'] += [{**d['usage'][0], 'id': 11, 'created_at': '2026-12-10T07:59:59+08:00'},
                       {**d['usage'][0], 'id': 12, 'created_at': '2026-12-10T08:00:01+08:00'}]
        r = audit.reconcile([d], b, {})
        self.assertEqual(r['totals']['api_key_usage_rows'], 3)
        self.assertEqual(r['totals']['aligned_api_key_usage_rows'], 1)
        self.assertEqual(r['providers'][0]['aligned_local_charge_coins'], Decimal('0.02'))

    def conclusion_fixture(self):
        return {"providers": [{"origin": "https://billing.example", "account_ref": "a", "supplier_id": 11,
                               "name": "黄桃", "currency": "supplier_credits"}],
                "brand_coverage": [{"supplier_id": 11, "name": "黄桃", "bill_rows": 4, "login_accounts_collected": 1}],
                "findings": []}

    def conclusion_finding(self, **fields):
        return {"origin": "https://billing.example", "account_ref": "a", "bill_id": 1, "model": "gpt-case",
                "group_id": 113, "code": "FREE_TIER_SURCHARGE_CANDIDATE", "actual_cost": "0.3",
                "expected_free_tier": "0.1", "difference": "0.2", "historical_policy_verified": False, **fields}

    def test_conclusions_sum_exact_model_amounts_without_duplicate_findings(self):
        r = self.conclusion_fixture()
        f = self.conclusion_finding()
        r["findings"] = [f, copy.deepcopy(f), self.conclusion_finding(bill_id=2, actual_cost="0.6", expected_free_tier="0.2", difference="0.4"),
                         self.conclusion_finding(bill_id=3, model="other")]
        models = audit.billing_conclusions(r)["abnormal"][0]["models"]
        a = next(x for x in models if x["model"] == "gpt-case")
        self.assertEqual((a["rows"], a["charged"], a["expected"], a["difference"]), (2, Decimal("0.9"), Decimal("0.3"), Decimal("0.6")))
        self.assertFalse(a["policy_verified"])

    def test_conclusions_do_not_net_overcharge_undercharge_or_rule_overlap(self):
        r = self.conclusion_fixture()
        r["findings"] = [self.conclusion_finding(), self.conclusion_finding(code="MULTIPLIER_MISMATCH", expected="0.6", difference="-0.3")]
        supplier = audit.billing_conclusions(r)["abnormal"][0]
        self.assertEqual({x["direction"] for x in supplier["models"]}, {"overcharge", "undercharge"})
        self.assertTrue(supplier["overlapping_rules"])
        self.assertEqual(len(supplier["models"]), 2)

    def test_conclusions_do_not_combine_different_groups_or_currencies(self):
        r = self.conclusion_fixture()
        r["providers"].append({**r["providers"][0], "account_ref": "b", "currency": "USD"})
        r["findings"] = [self.conclusion_finding(), self.conclusion_finding(bill_id=2, group_id=88), self.conclusion_finding(bill_id=3, account_ref="b")]
        self.assertEqual(len(audit.billing_conclusions(r)["abnormal"][0]["models"]), 3)

    def test_conclusions_normal_skipped_and_unverified_stay_separate(self):
        d, b = self.fixture()
        b["providers"][0]["rows"][0].update(total_cost="0.1", rate_multiplier="0.1")
        self.assertEqual(audit.reconcile([d], b, {})["conclusions"]["normal"], ["fixture"])
        b["providers"][0]["rows"] = []
        self.assertEqual(audit.reconcile([d], b, {})["conclusions"]["skipped"], ["fixture"])
        b["providers"][0]["status"] = "unverified"
        self.assertEqual(audit.reconcile([d], b, {})["conclusions"]["unverified"], ["fixture"])

    def test_conclusions_nonfinancial_findings_cannot_invent_money(self):
        r = self.conclusion_fixture()
        r["findings"] = [self.conclusion_finding(code="COMPONENT_SUM_MISMATCH", difference=None)]
        c = audit.billing_conclusions(r)
        self.assertFalse(c["normal"])
        self.assertEqual(c["abnormal"][0]["models"], [])
        self.assertEqual(len(c["abnormal"][0]["reviews"]), 1)

    def test_component_review_preserves_both_formulas_without_confirming_overcharge(self):
        r=self.conclusion_fixture()
        r['findings']=[self.conclusion_finding(code='COMPONENT_SUM_MISMATCH',difference=None,
            total_cost='3',rate_multiplier='0.1',component_sum='2',created_at='2026-12-17T10:00:00+08:00')]
        review=audit.billing_conclusions(r)['abnormal'][0]['reviews'][0]
        self.assertEqual(review['charged'],'0.3')
        self.assertEqual(review['billed_formula_expected'],Decimal('0.3'))
        self.assertEqual(review['component_formula_expected'],Decimal('0.2'))
        self.assertEqual(review['billed_formula_difference'],0)
        self.assertIsNone(review['expected']);self.assertIsNone(review['difference'])
        self.assertEqual(review['created_at'],'2026-12-17T10:00:00+08:00')

    def test_conclusions_inconsistent_arithmetic_is_rejected(self):
        r = self.conclusion_fixture()
        r["findings"] = [self.conclusion_finding(difference="0.21")]
        with self.assertRaisesRegex(ValueError, "arithmetic"):
            audit.billing_conclusions(r)

    def test_conclusions_policy_must_be_verified_for_every_bill(self):
        r = self.conclusion_fixture()
        r["findings"] = [self.conclusion_finding(historical_policy_verified=True), self.conclusion_finding(bill_id=2)]
        self.assertFalse(audit.billing_conclusions(r)["abnormal"][0]["models"][0]["policy_verified"])

    def test_report_contains_only_verdicts_and_abnormal_evidence_not_account_metrics(self):
        d, b = self.fixture()
        b["providers"][0]["rows"][0].update(total_cost="0.1", rate_multiplier="0.1")
        r = audit.reconcile([d], b, {})
        html = audit.report_html(r, ["2026-12-10 00:00", "2026-12-11 00:00", "/tmp"], None)
        self.assertIn("正常供应商", html)
        self.assertIn("异常供应商", html)
        self.assertNotIn("<table", html)
        for label in ("任务说明", "完成了什么", "昨天逐账号", "终态失败", "匹配覆盖率", "本站估算提醒"):
            self.assertNotIn(label, html)


class CoveredWindowSessionTests(unittest.TestCase):
    def test_exact_used_identity_coverage_does_not_require_unrelated_logins(self):
        d,b=AuditTests().fixture();b['providers'][0]['account_ref']='ref'
        proof={'window':{k:d[k] for k in ['date','start','end']},'identity':[{'account_id':3,'usage_rows':1,'match':'exact_origin_key','upstream':[{'origin':'https://billing.example','account_ref':'ref'}]}]}
        self.assertTrue(audit.used_identity_proof_covers_window(d,b,proof))
        changed=copy.deepcopy(proof);changed['window']['date']='2026-12-11'
        self.assertFalse(audit.used_identity_proof_covers_window(d,b,changed))
        changed=copy.deepcopy(proof);changed['identity'][0]['usage_rows']=2
        self.assertFalse(audit.used_identity_proof_covers_window(d,b,changed))
        changed=copy.deepcopy(b);changed['providers'][0]['status']='unverified'
        self.assertFalse(audit.used_identity_proof_covers_window(d,changed,proof))


class QuantityConclusionTests(unittest.TestCase):
    def test_formula_correct_supplier_with_more_than_twenty_residuals_is_not_normal(self):
        d,b=AuditTests().fixture();b['providers'][0]['rows'][0].update(total_cost='0.1',rate_multiplier='0.1')
        r=audit.reconcile([d],b,{})
        r['followthrough']={'quantity_reviews':[{'origin':'https://billing.example','name':'fixture','model':'gpt-case','rows':21,'charged':'0.01','currency':'supplier_credits','status':'unattributable_from_retained_identifiers','bills':[b['providers'][0]['rows'][0]]}]}
        r['conclusions']=audit.billing_conclusions(r)
        self.assertEqual(r['conclusions']['normal'],[])
        self.assertEqual(r['conclusions']['abnormal'][0]['reviews'][0]['code'],'UNATTRIBUTED_SUPPLIER_BILL')
        html=audit.report_html(r,['2026-12-10 00:00','2026-12-11 00:00','/tmp'],None)
        self.assertIn('不是已确认多扣',html)
        self.assertIn('无法证明应收为零',html)


    def quantity_result(self, counts):
        d,b=AuditTests().fixture();b['providers'][0]['rows'][0].update(total_cost='0.1',rate_multiplier='0.1')
        r=audit.reconcile([d],b,{})
        r['providers'][0]['supplier_id']='1'
        r['brand_coverage'][0]['supplier_id']='1'
        reviews=[];offset=0
        for index,n in enumerate(counts):
            bills=[{**b['providers'][0]['rows'][0],'id':offset+i+1} for i in range(n)];offset+=n
            reviews.append({'origin':'https://billing.example','name':'fixture','key_id':index+1,'model':'case-'+str(index),'rows':n,
                'charged':'0.01','currency':'supplier_credits','status':'unattributable_from_retained_identifiers','bills':bills})
        r['followthrough']={'quantity_reviews':reviews}
        return r

    def test_quantity_tolerance_is_inclusive_and_keeps_detail(self):
        for n in (0,1,19,20,21):
            with self.subTest(rows=n):
                r=self.quantity_result([n]);before=copy.deepcopy(r);c=audit.billing_conclusions(r)
                self.assertEqual(bool(c['abnormal']),n>20)
                self.assertEqual(c['normal'],['哈基米'] if n<=20 else [])
                self.assertEqual(c['quantity_reporting_policy']['tolerance_rows_inclusive'],20)
                self.assertEqual(r,before)

    def test_quantity_tolerance_aggregates_keys_and_models_before_filtering(self):
        self.assertFalse(audit.billing_conclusions(self.quantity_result([10,10]))['abnormal'])
        c=audit.billing_conclusions(self.quantity_result([10,11]))
        self.assertEqual(len(c['abnormal'][0]['reviews']),2)

    def test_quantity_tolerance_aggregates_registered_gateways_of_same_supplier(self):
        r=self.quantity_result([10,11]);r['providers'].append({**r['providers'][0],'origin':'https://second.example'})
        r['followthrough']['quantity_reviews'][1]['origin']='https://second.example'
        self.assertEqual(len(audit.billing_conclusions(r)['abnormal'][0]['reviews']),2)

    def test_quantity_tolerance_deduplicates_bill_identity_not_model_or_key(self):
        r=self.quantity_result([20]);r['followthrough']['quantity_reviews'].append(copy.deepcopy(r['followthrough']['quantity_reviews'][0]))
        self.assertFalse(audit.billing_conclusions(r)['abnormal'])

    def test_local_only_residuals_use_same_tolerance_without_bill_amounts(self):
        for n in (20,21):
            r=self.quantity_result([])
            r['followthrough']['quantity_reviews']=[{'origin':'https://billing.example','name':'fixture',
                'key_id':1,'model':'case','direction':'local_only','rows':n,'bills':[],
                'local_usage':[{'id':i} for i in range(n)],'charged':None,'expected':None,'difference':None}]
            c=audit.billing_conclusions(r)
            self.assertEqual(bool(c['abnormal']),n>20)
            if n>20:
                review=c['abnormal'][0]['reviews'][0]
                self.assertEqual(review['code'],'LOCAL_USAGE_WITHOUT_SUPPLIER_BILL')
                self.assertIsNone(review['charged'])

    def test_opposite_residual_directions_do_not_cancel_or_duplicate(self):
        r=self.quantity_result([11])
        local={'origin':'https://billing.example','name':'fixture','key_id':2,'model':'case',
            'direction':'local_only','rows':10,'bills':[],'local_usage':[{'id':i} for i in range(10)]}
        r['followthrough']['quantity_reviews'] += [local,copy.deepcopy(local)]
        self.assertTrue(audit.billing_conclusions(r)['abnormal'])

    def test_quantity_tolerance_does_not_combine_different_suppliers(self):
        r=self.quantity_result([15,15]);r['providers'].append({**r['providers'][0],'origin':'https://second.example','supplier_id':'3'})
        r['brand_coverage'].append({**r['brand_coverage'][0],'supplier_id':'3'})
        r['followthrough']['quantity_reviews'][1]['origin']='https://second.example'
        c=audit.billing_conclusions(r);self.assertFalse(c['abnormal']);self.assertEqual(c['normal'],['哈基米','小白'])

    def test_quantity_tolerance_never_hides_a_monetary_formula_finding(self):
        r=self.quantity_result([1]);r['findings']=[{'origin':'https://billing.example','account_ref':None,'bill_id':1,
            'model':'gpt-case','code':'MULTIPLIER_MISMATCH','actual_cost':'0.02','expected':'0.01','difference':'0.01'}]
        c=audit.billing_conclusions(r)
        self.assertFalse(c['normal']);self.assertEqual(len(c['abnormal'][0]['models']),1)
        self.assertEqual(c['abnormal'][0]['models'][0]['difference'],Decimal('0.01'))
        self.assertFalse(c['abnormal'][0]['reviews'])

    def test_tolerated_quantity_is_absent_from_report_body(self):
        r=self.quantity_result([20]);r['conclusions']=audit.billing_conclusions(r)
        html=audit.report_html(r,['2026-12-10 00:00','2026-12-11 00:00','/tmp'],None)
        self.assertNotIn('UNATTRIBUTED_SUPPLIER_BILL',html)
        self.assertNotIn('上游有收费记录但本站缺对应计量',html)
        self.assertIn('正常供应商',html)

    def test_large_quantity_review_keeps_only_representatives_in_html(self):
        r=self.quantity_result([100]);r['conclusions']=audit.billing_conclusions(r)
        html=audit.report_html(r,['2026-12-10 00:00','2026-12-11 00:00','/tmp'],None)
        self.assertEqual(html.count('账单#'),3)
        self.assertIn('unattributed-bills.csv',html)
        self.assertEqual(len(r['followthrough']['quantity_reviews'][0]['bills']),100)


if __name__ == "__main__":
    unittest.main()

class AuditOnlySourceTests(unittest.TestCase):
    def test_qiao_unassociated_accounts_are_read_only_audit_sources(self):
        cfg={'active_supplier_ids':[1], 'audit_sources':[{'origin':'https://mdkj.lol','supplier_id':'2','name':'Qiao'}]}
        data={'accounts':[{'id':2,'type':'apikey','supplier_id':None,'schedulable':False,'base_origin':'https://mdkj.lol'}]}
        original=copy.deepcopy(data)
        providers,issues=audit.provider_inventory(data,cfg)
        self.assertEqual(providers[0]['local_account_ids'],[2]);self.assertEqual(issues,[])
        self.assertEqual(data,original);self.assertTrue(providers[0]['audit_only'])

    def test_excluded_source_remains_excluded(self):
        with self.assertRaises(ValueError):
            audit.provider_inventory({}, {'excluded_origins':['https://retired.example'],
                'audit_sources':[{'origin':'https://retired.example','supplier_id':'2','name':'retired'}]})

    def test_model_conversion_does_not_exempt_billing_formula(self):
        p={'origin':'https://billing.example','adapter':'sub2api','rows':[{'id':1,'model':'billed',
            'requested_model':'requested','upstream_model':'sent','actual_cost':'0.2',
            'total_cost':'0.1','rate_multiplier':'1'}]}
        fs=audit.price_findings(p,{})
        mismatch=next(f for f in fs if f['code']=='MULTIPLIER_MISMATCH')
        self.assertEqual(mismatch['model'],'billed');self.assertEqual(mismatch['difference'],Decimal('0.1'))
