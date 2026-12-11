import copy
from datetime import timedelta
from decimal import Decimal
import importlib.util
from html.parser import HTMLParser
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("daily_report", Path(__file__).with_name("run.py"))
report = importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


def usage(identifier=1, **changes):
    row = {"id": identifier, "user_id": 2, "api_key_id": 2, "account_id": 3, "request_id": "req-" + str(identifier),
           "created_at": "2026-12-08T01:00:00+00:00", "model": "test-model", "requested_model": "requested-model",
           "billing_mode": "token", "input_tokens": 100, "output_tokens": 50, "input_cost": "0.001", "output_cost": "0.002",
           "cache_creation_cost": "0", "cache_read_cost": "0", "total_cost": "0.003", "actual_cost": "0.00375", "rate_multiplier": "1.25",
           "first_token_ms": 100, "duration_ms": 1500, "group_id": 4}
    row.update(changes)
    return row


def snapshot(rows=None, errors=None):
    rows = rows if rows is not None else [usage()]
    errors = errors or []
    return {"schema_version": 1, "date": "2026-12-08", "timezone": "Asia/Shanghai",
            "start": "2026-12-08T00:00:00+08:00", "end": "2026-12-09T00:00:00+08:00", "collected_at": "2026-12-09T09:00:00+08:00",
            "coverage": {"sql_read_only": "on"}, "billing_context_version": 1,
            "db_snapshot": [{"usage_count": len(rows), "error_count": len(errors)}],
            "runtime": {"version": "fixture"}, "users": [{"id": 2, "username": "user"}, {"id": 9, "username": "idle"}],
            "groups": [{"id": 4, "name": "group"}], "accounts": [{"id": 3, "name": "account"}],
            "usage": rows, "errors": errors, "prices": [], "intervals": [], "channel_groups": []}


class ReportTests(unittest.TestCase):
    def test_daily_report_uses_current_task_contract(self):
        data = snapshot()
        body = report.report_body(report.analyze(data), data, lambda _: "<nav></nav>")
        headings = []
        class Headings(HTMLParser):
            def handle_starttag(self, tag, attrs):
                self.in_heading = tag == "h2"
            def handle_data(self, value):
                if getattr(self, "in_heading", False):
                    headings.append(value)
            def handle_endtag(self, tag):
                if tag == "h2":
                    self.in_heading = False
        Headings().feed(body)
        self.assertEqual(headings, ["任务说明", "完成了什么", "还差什么", "是否需要人工协助或者确认点"])
        self.assertIn('data-report-layout="task"', body)
        self.assertIn('data-report-solution-action', body)
        self.assertIn('data-report-solution-owner', body)
        self.assertIn('data-report-solution-validation', body)
        self.assertIn('data-report-solution-status', body)
        self.assertNotIn('data-report-result', body)

    def test_landing_page_uses_current_contract_and_latest_date(self):
        body = report.landing_body(["2026-12-08", "2026-12-10"])
        self.assertIn('data-report-layout="task"', body)
        self.assertEqual(body.count('<h2>'), 4)
        self.assertIn('最新一期：<a href="2026-12-10/index.html">', body)
        self.assertNotIn('data-report-result', body)

    def margin_trace_fixture(self):
        data = snapshot([usage(account_stats_cost="0.006", account_rate_multiplier="1")])
        event = {"msg": "billing.service_tier_resolution", "client_request_id": "req-1", "request_id": "local-1",
                 "account_id": 3, "ts": "2026-12-08T09:00:00+08:00", "requested_tier": "",
                 "observed_tier": "priority", "billed_tier": "", "account_cost_tier": "priority"}
        data["cost_evidence"] = {"version": 1, "date": data["date"], "events": [event]}
        return data, event

    def test_margin_trace_proves_tier_split_and_keeps_exact_example(self):
        data, event = self.margin_trace_fixture()
        result = report.analyze(data)
        row = result["insights"]["pricing"]["estimated_margin_groups"][0]
        explanation = row["explanation"]
        self.assertEqual(explanation["confirmed_rows"], 1)
        self.assertEqual(explanation["cause_code"], "UPSTREAM_PRIORITY_CUSTOMER_STANDARD")
        self.assertEqual(explanation["sample"]["id"], 1)
        self.assertEqual(explanation["sample"]["gap"], Decimal("0.00225"))
        self.assertEqual(explanation["sample"]["components"][0]["unit_price_per_million"], Decimal("10"))
        body = report.report_body(result, data, lambda _: "<nav></nav>")
        self.assertIn("1/1 笔", body)
        self.assertIn("一笔真实账单", body)
        self.assertIn("请求没有选择加速档", body)
        self.assertFalse(result["pricing_risks"][0]["proven_loss"])

    def test_margin_two_times_without_logs_is_not_a_proven_cause(self):
        data, _ = self.margin_trace_fixture()
        data.pop("cost_evidence")
        explanation = report.analyze(data)["insights"]["pricing"]["estimated_margin_groups"][0]["explanation"]
        self.assertEqual(explanation["confirmed_rows"], 0)
        self.assertEqual(explanation["cause_code"], "NEEDS_RECORD_TRACE")
        self.assertIsNone(explanation["sample"]["tier_evidence"])

    def test_margin_trace_wrong_account_date_or_time_does_not_match(self):
        for change in ("account", "day", "time", "ratio", "tier"):
            with self.subTest(change=change):
                data, event = self.margin_trace_fixture()
                if change == "account": event["account_id"] = 99
                if change == "day": data["cost_evidence"]["date"] = "2026-12-07"
                if change == "time": event["ts"] = "2026-12-08T08:59:50+08:00"
                if change == "ratio": data["usage"][0]["account_stats_cost"] = "0.009"
                if change == "tier": event["requested_tier"] = "priority"
                explanation = report.analyze(data)["insights"]["pricing"]["estimated_margin_groups"][0]["explanation"]
                self.assertEqual(explanation["confirmed_rows"], 0)

    def test_margin_trace_ambiguous_request_or_duplicate_event_is_not_proof(self):
        for duplicate in ("usage", "event"):
            data, event = self.margin_trace_fixture()
            if duplicate == "usage":
                data["usage"].append(usage(2, request_id="req-1", api_key_id=88))
                data["db_snapshot"][0]["usage_count"] += 1
            else:
                data["cost_evidence"]["events"].append(dict(event))
            explanation = report.analyze(data)["insights"]["pricing"]["estimated_margin_groups"][0]["explanation"]
            self.assertEqual(explanation["confirmed_rows"], 0)

    def test_cost_log_reader_supports_json_console_and_redacts_payloads(self):
        import gzip
        import json
        collect_spec = importlib.util.spec_from_file_location("cost_log_collector", Path(__file__).with_name("collect.py"))
        collector = importlib.util.module_from_spec(collect_spec)
        collect_spec.loader.exec_module(collector)
        data, event = self.margin_trace_fixture()
        event["authorization"] = "PRIVATE_TOKEN"
        event["prompt"] = "PRIVATE_PROMPT"
        data["usage"][0]["request_id"] = "client:req-1"
        start = collector.datetime.fromisoformat(data["start"])
        end = collector.datetime.fromisoformat(data["end"])
        with tempfile.TemporaryDirectory() as folder:
            logs = Path(folder)
            (logs / "sub2api.log").write_text(json.dumps(event) + chr(10))
            console = event["ts"] + chr(9) + "INFO" + chr(9) + event["msg"] + chr(9) + json.dumps(event) + chr(10)
            with gzip.open(logs / "sub2api-2026-12-08T12-00-00.000.log.gz", "wt") as f:
                f.write(console)
            result = collector.read_cost_tier_logs(logs, data["usage"], start, end)
            self.assertEqual(len(result["events"]), 2)
            self.assertEqual(result["rejected_lines"], 0)
            self.assertNotIn("PRIVATE_", json.dumps(result))
            self.assertNotIn("prompt", json.dumps(result))

    def test_cost_evidence_wrong_snapshot_refuses_to_replace_report(self):
        import hashlib
        skills = report.skills_root()
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "input.json"
            source.write_text(report.dump(snapshot()))
            args = SimpleNamespace(date="2026-12-08", input=str(source), output_root=str(root / "reports"),
                                   skills_root=str(skills), refresh=False, ssh="unused")
            report.execute(args)
            day = root / "reports" / args.date
            original = (day / "index.html").read_bytes()
            args.input = None
            sidecar = day / "cost-evidence.json"
            sidecar.write_text(report.dump({"version": 1, "date": args.date, "snapshot_sha256": "wrong", "events": []}))
            with self.assertRaisesRegex(ValueError, "Cost evidence does not match"):
                report.execute(args)
            self.assertEqual((day / "index.html").read_bytes(), original)
            sidecar.write_text(report.dump({"version": 1, "date": args.date,
                "snapshot_sha256": hashlib.sha256((day / "snapshot.json.gz").read_bytes()).hexdigest(), "events": []}))
            report.execute(args)
            manifest = report.load(day / "manifest.json")
            self.assertIn("cost-evidence.json", manifest["sha256"])
            args.input = None
            with patch.object(report, "collect_remote", side_effect=AssertionError("Offline evidence must not query production")):
                self.assertTrue(report.execute(args)["reused_existing"])

    def test_scope_excludes_owner_across_groups_and_test_group_for_other_users(self):
        rows = [usage(1, user_id=1, api_key_id=100), usage(2, user_id=1, api_key_id=101, group_id=5),
                usage(3, group_id=103), usage(4, account_id=3)]
        data = snapshot(rows)
        data["groups"].extend([{"id": 103, "name": "测试不降智"}, {"id": 5, "name": "customer-group"}])
        data["users"].append({"id": 1, "username": "owner"})
        original = copy.deepcopy(data)
        result = report.analyze(data)
        self.assertEqual(result["summary"]["usage_rows"], 1)
        self.assertEqual(result["summary"]["charge_coins"], Decimal("0.00375"))
        self.assertEqual(result["summary"]["scope"]["excluded_usage_rows"], 3)
        self.assertEqual(result["summary"]["scope"]["excluded_charge_coins"], Decimal("0.01125"))
        self.assertEqual([r["用量ID"] for r in result["ledger"]], [4])
        self.assertFalse(any(row["用户ID"] == 1 for row in result["users"]))
        self.assertFalse(any(row.get("group_id") == 103 for row in result["pricing_coverage"]))
        self.assertEqual(data, original)

    def test_scope_excludes_owner_error_chain_but_keeps_other_api_key(self):
        rows = [usage(user_id=1, api_key_id=100, request_id="client:shared", requested_model="gpt-6.1-sol"),
                usage(2, api_key_id=200, request_id="client:shared", requested_model="gpt-6.1-sol")]
        base = {"user_id": None, "group_id": None, "client_request_id": "shared", "model": "gpt-6.1-sol",
                "created_at": "2026-12-08T01:00:00+00:00", "error_phase": "routing",
                "error_type": "upstream_error", "status_code": 503}
        errors = [{**base, "id": 10, "api_key_id": 100, "request_id": "owner-local"},
                  {**base, "id": 11, "api_key_id": 200, "request_id": "customer-local"}]
        result = report.analyze(snapshot(rows, errors))
        main = result["insights"]["scheduling"][0]
        self.assertEqual(main["requests"], 1)
        self.assertEqual(main["routing_failures"], 1)
        self.assertEqual(result["summary"]["scope"]["excluded_error_rows"], 1)

    def test_scope_excludes_name_match_without_joining_missing_request_ids(self):
        data = snapshot([usage(request_id=None, api_key_id=None)])
        data["groups"].append({"id": 901, "name": "测试不降智"})
        data["errors"] = [{"id": 1, "user_id": None, "group_id": 901, "request_id": None, "api_key_id": None,
                           "created_at": "2026-12-08T01:00:00+00:00", "status_code": 503, "error_phase": "routing"}]
        data["db_snapshot"][0]["error_count"] = 1
        result = report.analyze(data)
        self.assertEqual(result["summary"]["usage_rows"], 1)
        self.assertEqual(result["summary"]["error_rows"], 0)
        self.assertIn(901, result["insights"]["scope"]["excluded_group_ids"])

    def test_all_users_and_exact_charge_reconciliation(self):
        result = report.analyze(snapshot())
        self.assertEqual(len(result["users"]), 2)
        self.assertTrue(result["users"][1]["无调用"])
        self.assertEqual(set(result["summary"]["reconciliation"].values()), {Decimal("0.00375")})
        self.assertEqual(result["summary"]["multiplier_mismatch_rows"], 0)
        self.assertEqual(result["model_prices"][0]["输入单价_每百万"], Decimal(10))

    def test_no_average_across_different_price_or_group(self):
        data = snapshot([usage(), usage(2, input_cost="0.002", total_cost="0.004", actual_cost="0.005"), usage(3, group_id=8)])
        self.assertEqual(len(report.analyze(data)["model_prices"]), 3)

    def test_recovered_error_and_stream_error_with_usage(self):
        base = {"id": 1, "user_id": 2, "api_key_id": 2, "request_id": "req-1", "status_code": 200,
                "error_type": "upstream_error", "created_at": "2026-12-08T01:00:00+00:00", "attempts": []}
        result = report.analyze(snapshot(errors=[base]))
        self.assertEqual(result["summary"]["outcomes"], {"成功观察值": 1})
        base["error_type"] = "stream_failed_after_output"
        self.assertEqual(report.analyze(snapshot(errors=[base]))["summary"]["outcomes"], {"终态错误": 1})

    def test_real_billing_id_namespaces_and_http200_stream_failure(self):
        error = {"id": 1, "user_id": 2, "api_key_id": 2, "request_id": "local-123", "client_request_id": "client-123", "status_code": 200,
                 "error_type": "upstream_error", "created_at": "2026-12-08T01:00:00+00:00", "attempts": [{"kind": "failover"}]}
        for row in (usage(request_id="client:client-123"), usage(request_id="local:local-123")):
            result = report.analyze(snapshot([row], [error]))
            self.assertEqual(result["summary"]["observed_requests"], 1)
            self.assertEqual(result["summary"]["outcomes"], {"成功观察值": 1})
        error["attempts"] = [{"kind": "stream_failed_after_output"}]
        result = report.analyze(snapshot([usage(request_id="client:client-123")], [error]))
        self.assertEqual(result["summary"]["outcomes"], {"终态错误": 1})

    def test_request_id_scope_and_missing_identifiers(self):
        data = snapshot([usage(), usage(2, request_id="req-1", api_key_id=12), usage(3, request_id=None), usage(4, request_id=None)])
        result = report.analyze(data)
        self.assertEqual(result["summary"]["observed_requests"], 4)
        self.assertFalse(any(f["code"] == "DUPLICATE_USAGE" for f in result["findings"]))
        data["usage"].append(usage(5, request_id="req-1"))
        data["db_snapshot"][0]["usage_count"] += 1
        self.assertTrue(any(f["code"] == "DUPLICATE_USAGE" for f in report.analyze(data)["findings"]))

    def test_zero_price_distinct_from_unknown_quantity(self):
        prices = report.observed_prices(usage(input_cost="0", output_tokens=0, output_cost=0))
        self.assertEqual(prices["输入单价_每百万"], 0)
        self.assertIsNone(prices["输出单价_每百万"])

    def test_image_token_separation_and_actual_mismatch(self):
        row = usage(input_tokens=110, image_input_tokens=10, image_input_cost="0.0003", output_tokens=70,
                    image_output_tokens=20, image_output_cost="0.001", total_cost="0.0043", actual_cost="0.9")
        result = report.analyze(snapshot([row]))
        self.assertEqual(result["model_prices"][0]["输入单价_每百万"], 10)
        self.assertEqual(result["model_prices"][0]["图片输入单价_每百万"], 30)
        self.assertEqual(result["summary"]["multiplier_mismatch_rows"], 1)

    def test_snapshot_refuses_incomplete_or_wrong_day(self):
        data = snapshot()
        data["db_snapshot"][0]["usage_count"] = 2
        with self.assertRaisesRegex(ValueError, "Incomplete"):
            report.analyze(data)
        data = snapshot([usage(created_at="2026-12-08T16:00:00+00:00")])
        with self.assertRaisesRegex(ValueError, "Out-of-window"):
            report.analyze(data)

    def test_cache_ttl_mixture_is_not_falsely_split(self):
        data = snapshot([usage(cache_creation_tokens=100, cache_creation_5m_tokens=20, cache_creation_1h_tokens=80,
                               cache_creation_cost="0.006", total_cost="0.009", actual_cost="0.01125")])
        price = report.analyze(data)["model_prices"][0]
        self.assertEqual(price["缓存写加权单价_每百万"], 60)
        self.assertNotIn("缓存写1h单价_每百万", price)
        self.assertEqual(price["cache_creation_1h_tokens"], 80)

    def test_fixed_billing_is_a_separate_component(self):
        row = usage(billing_mode="per_request", input_tokens=0, output_tokens=0, input_cost=0, output_cost=0,
                    total_cost="0.01", actual_cost="0.0125")
        result = report.analyze(snapshot([row]))
        self.assertEqual(result["model_prices"][0]["固定计价基础费"], Decimal("0.01"))
        self.assertEqual(result["summary"]["unitemized_rows"], 0)
        self.assertEqual(result["model_prices"][0]["按次成交单价"], Decimal("0.01"))

    def test_configured_zero_and_unused_model(self):
        data = snapshot()
        data["prices"] = [{"id": 7, "channel_id": 8, "models": ["unused"], "billing_mode": "token", "input_price": "0", "output_price": None}]
        data["channel_groups"] = [{"channel_id": 8, "group_id": 4}]
        result = report.analyze(data)
        self.assertEqual(result["configuration_prices"][0]["input_price_每百万"], 0)
        self.assertIsNone(result["configuration_prices"][0]["output_price_每百万"])
        self.assertTrue(next(r for r in result["model_inventory"] if r["模型或模式"] == "unused")["当天无调用_全组"])

    def test_csv_formula_and_html_escape(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "test.csv"
            report.csv_write(path, [{"user": "=cmd()", "amount": Decimal("-1.25")}])
            text = path.read_text(encoding="utf-8-sig")
            self.assertIn("'=cmd()", text)
            self.assertIn("-1.25", text)
        self.assertNotIn("<script>", report.table([{"user": "<script>"}]))

    def test_focus_retains_mainstream_failures_ignores_noise_and_recovery(self):
        base = {"user_id": 2, "api_key_id": 2, "model": "gpt-6.1-sol", "group_id": 4,
                "created_at": "2026-12-08T01:00:00+00:00", "error_phase": "upstream", "error_type": "upstream_error"}
        errors = [{**base, "id": 1, "request_id": "req-1", "status_code": 200},
                  {**base, "id": 2, "request_id": "fail", "status_code": 503, "error_phase": "routing"},
                  {**base, "id": 3, "request_id": "unsupported", "status_code": 400},
                  {**base, "id": 4, "request_id": "cancel", "status_code": 499},
                  {**base, "id": 5, "request_id": "stream", "status_code": 200,
                   "attempts": [{"kind": "stream_failed_after_output"}]},
                  {**base, "id": 6, "request_id": "noise", "model": "not-a-supported-model", "status_code": 503}]
        data = snapshot([usage(model="gpt-6.1-sol", requested_model="gpt-6.1-sol")], errors)
        data["error_diagnostics"] = [{"id": 3, "unsupported_model": True}]
        focused = report.analyze(data)["insights"]["scheduling"]
        self.assertEqual(len(focused), 1)
        self.assertEqual(focused[0]["service_failures"], 2)
        self.assertEqual(focused[0]["routing_failures"], 1)
        self.assertEqual(focused[0]["recovered"], 1)
        self.assertEqual(focused[0]["requests"], 4)

    def test_gemini_rare_custom_gap_and_exact_coverage(self):
        data = snapshot([usage(model="gemini-4-carbon", requested_model="gemini-4-carbon"),
                         usage(2, model="gemini-new-variant", requested_model="gemini-new-variant")])
        data["groups"][0]["model_pricing"] = [{"models": ["gemini-4-carbon"], "input_price": 0, "output_price": 2}]
        result = report.analyze(data)
        gaps = [row for row in result["pricing_risks"] if row["code"] == "CUSTOM_PRICE_GAP"]
        self.assertEqual([row["model"] for row in gaps], ["gemini-new-variant"])
        self.assertEqual(result["insights"]["pricing"]["gemini_uncovered_calls"], 1)
        self.assertFalse(gaps[0]["proven_loss"])

    def test_custom_exact_precedes_wildcard_and_literal_tag(self):
        entries = [{"models": ["gemini-*"], "input_price": 1},
                   {"models": ["gemini-4-carbon"], "input_price": 2},
                   {"models": ["gemini-4-carbon:tag"], "input_price": 3}]
        self.assertEqual(report.INSIGHTS.match_price(entries, "gemini-4-carbon")[0]["input_price"], 2)
        self.assertEqual(report.INSIGHTS.match_price(entries, "gemini-new")[1], "wildcard")
        self.assertEqual(report.INSIGHTS.match_price(entries, "gemini-4-carbon:tag")[0]["input_price"], 3)
        self.assertIsNone(report.INSIGHTS.match_price(entries[1:], "gemini-4-carbon-sonar")[0])

    def test_margin_applies_account_multiplier_and_is_only_an_estimate(self):
        data = snapshot([usage(account_stats_cost="0.03", account_rate_multiplier="0.01")])
        self.assertFalse(any(row["code"] == "ESTIMATED_MARGIN_INVERSION" for row in report.analyze(data)["pricing_risks"]))
        data["usage"][0]["account_rate_multiplier"] = "0.2"
        risk = next(row for row in report.analyze(data)["pricing_risks"] if row["code"] == "ESTIMATED_MARGIN_INVERSION")
        self.assertEqual(risk["estimated_gap_coins"], Decimal("0.00225"))
        self.assertEqual(risk["affected_charge_coins"], Decimal("0.00375"))
        self.assertEqual(risk["estimated_cost_coins"], Decimal("0.006"))
        self.assertFalse(risk["proven_loss"])

    def test_margin_amounts_only_include_the_same_affected_records(self):
        data = snapshot([usage(account_stats_cost="0.03", account_rate_multiplier="0.2"),
                         usage(2, actual_cost="0.0075", rate_multiplier="2.5",
                               account_stats_cost="0.03", account_rate_multiplier="0.1"),
                         usage(3)])
        result = report.analyze(data)
        pricing = result["insights"]["pricing"]
        row = pricing["estimated_margin_groups"][0]
        self.assertEqual(row["affected_rows"], 1)
        self.assertEqual(row["group_name"], "group")
        self.assertEqual(row["affected_charge_coins"], Decimal("0.00375"))
        self.assertEqual(row["estimated_cost_coins"], Decimal("0.006"))
        self.assertEqual(row["estimated_gap_coins"], row["estimated_cost_coins"] - row["affected_charge_coins"])
        self.assertEqual(pricing["estimated_margin_totals"]["affected_charge_coins"], row["affected_charge_coins"])
        body = report.report_body(result, data, lambda items: "<nav></nav>")
        for text in ("异常笔数", "用户费用", "估算成本", "高出金额", "0.00375000", "0.00600000", "0.00225000"):
            self.assertIn(text, body)

    def test_gemini_fee_and_prices_include_every_recorded_user_multiplier(self):
        data = snapshot([usage(model="gemini-test", requested_model="gemini-test"),
                         usage(2, model="gemini-test", requested_model="gemini-test",
                               rate_multiplier="0.5", actual_cost="0.0015")])
        data["groups"][0]["model_pricing"] = [{"models": ["gemini-test"], "input_price": "0.00001"}]
        result = report.analyze(data)
        pricing = result["insights"]["pricing"]
        self.assertEqual(pricing["gemini_charge_coins"], Decimal("0.00525"))
        row = pricing["gemini_models"][0]
        self.assertEqual(row["calls"], 2)
        self.assertEqual(row["user_rate_multipliers"], [Decimal("0.5"), Decimal("1.25")])
        self.assertEqual(report.unit_price_summary(row), "输入10 / 输出40")
        self.assertEqual(report.unit_price_summary(row, "effective_price_points"), "输入5～12.5 / 输出20～50")
        body = report.report_body(result, data, lambda items: "<nav></nav>")
        self.assertIn("0.00525000", body)
        self.assertIn("实际扣费", body)
        self.assertIn("折后单价/百万token", body)

    def test_all_margin_groups_are_visible_without_expanding_normal_models(self):
        data = snapshot([usage(index, requested_model="gpt-case-" + str(index),
                               account_stats_cost="0.03", account_rate_multiplier="0.2")
                         for index in range(1, 10)])
        result = report.analyze(data)
        pricing = result["insights"]["pricing"]
        self.assertEqual(len(pricing["estimated_margin_groups"]), 9)
        self.assertEqual(pricing["estimated_margin_totals"]["affected_rows"], 9)
        self.assertEqual(pricing["estimated_margin_totals"]["estimated_gap_coins"], Decimal("0.02025"))
        body = report.report_body(result, data, lambda items: "<nav></nav>")
        for index in range(1, 10):
            self.assertIn("gpt-case-" + str(index), body)
        self.assertLess(len(body.encode()), 14000)
        self.assertLessEqual(body.count("<tr>"), 26)

    def test_zero_quantity_is_not_a_free_charge_alert(self):
        data = snapshot([usage(input_tokens=0, output_tokens=0, input_cost=0, output_cost=0, total_cost=0, actual_cost=0)])
        self.assertFalse(any(row["code"] == "ZERO_CHARGE_WITH_USAGE" for row in report.analyze(data)["pricing_risks"]))
        data["usage"][0]["input_tokens"] = 100
        self.assertTrue(any(row["code"] == "ZERO_CHARGE_WITH_USAGE" for row in report.analyze(data)["pricing_risks"]))

    def test_new_model_and_rate_drift_require_a_previous_baseline(self):
        data = snapshot([usage(model="gpt-6.1-sol", requested_model="gpt-6.1-sol")])
        data["catalogs"] = [{"models": {"gpt-6.1-sol": {}}}]
        data["billing_context"] = [{"id": 3, "probe_status": "ok", "fresh_until": "2026-12-09T09:10:00+08:00",
                                    "upstream_rates": {"resolved_rate_multiplier": "0.4"}}]
        first = report.analyze(data)
        self.assertFalse(any(row["code"] == "NEW_MODEL_PRICE_REVIEW" for row in first["pricing_risks"]))
        self.assertEqual(first["insights"]["pricing"]["upstream_rate_increase_count"], 0)
        previous = {"date": "2026-12-07", "models": {}, "upstream_rates": {"3": "0.3"}}
        second = report.analyze(data, previous)
        self.assertTrue(any(row["code"] == "NEW_MODEL_PRICE_REVIEW" for row in second["pricing_risks"]))
        self.assertEqual(second["insights"]["pricing"]["upstream_rate_increase_count"], 1)
        self.assertIn("未取得", second["insights"]["pricing"]["upstream_model_price_verification"])

    def test_media_default_zero_fields_do_not_mask_missing_text_price(self):
        data = snapshot([usage(model="gemini-new", requested_model="gemini-new", billing_mode="per_request")])
        data["groups"][0].update(model_pricing=[{"models": ["gemini-known"], "input_price": 1}], image_price_1k=0)
        self.assertTrue(any(row["code"] == "CUSTOM_PRICE_GAP" for row in report.analyze(data)["pricing_risks"]))

    def test_reference_price_increase_is_not_claimed_as_supplier_cost(self):
        data = snapshot([usage(model="gemini-4-carbon", requested_model="gemini-4-carbon")])
        data["catalogs"] = [{"source": "fixture", "sha256": "fixture",
                             "models": {"gemini-4-carbon": {"input_cost_per_token": "0.000002"}}}]
        first = report.analyze(data)
        self.assertEqual(first["insights"]["pricing"]["reference_catalog_increase_count"], 0)
        previous = first["pricing_state"]
        data["catalogs"][0]["models"]["gemini-4-carbon"]["input_cost_per_token"] = "0.000004"
        second = report.analyze(data, previous)
        changes = second["insights"]["pricing"]["reference_catalog_increases"]
        self.assertEqual(len(changes), 1)
        self.assertIn("尚未证实", changes[0]["basis"])

    def test_new_variant_under_wildcard_still_requires_price_review(self):
        data = snapshot([usage(model="gemini-new", requested_model="gemini-new")])
        data["groups"][0]["model_pricing"] = [{"models": ["gemini-*"], "input_price": 1}]
        first = report.analyze(data)
        self.assertEqual(first["insights"]["pricing"]["gemini_uncovered_calls"], 0)
        result = report.analyze(data, {"date": "2026-12-07", "models": {}})
        self.assertTrue(any(row["code"] == "NEW_MODEL_PRICE_REVIEW" for row in result["pricing_risks"]))

    def test_report_has_bounded_rows_without_embedded_full_users(self):
        data = snapshot()
        result = report.analyze(data)
        result["users"] *= 1000
        body = report.report_body(result, data, lambda items: "<nav></nav>")
        self.assertLess(len(body.encode()), 14000)
        self.assertLessEqual(body.count("<tr>"), 12)
        self.assertNotIn('id="users"', body)
        self.assertNotIn("hourly-cost.svg", body)

    def test_old_cache_only_collects_lightweight_context_once(self):
        skills = report.skills_root()
        if not (skills / "html-report" / "scripts" / "report.py").is_file():
            self.skipTest("html-report is not installed on this host")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "input.json"
            data = snapshot()
            data.pop("billing_context_version")
            source.write_text(report.dump(data))
            args = SimpleNamespace(date="2026-12-08", input=str(source), output_root=str(root / "reports"),
                                   skills_root=str(skills), refresh=False, ssh="unused-fixture")
            report.execute(args)
            manifest = root / "reports" / args.date / "manifest.json"
            old = report.load(manifest)
            old["script_sha256"] = "old-source"
            manifest.write_text(report.dump(old))
            args.input = None
            with patch.object(report, "collect_remote", return_value={"date": args.date, "billing_context_version": 1}) as collect:
                result = report.execute(args)
                collect.assert_called_once_with(args, skills, args.date, context_only=True)
                self.assertFalse(result["reused_existing"])
            with patch.object(report, "collect_remote", side_effect=AssertionError("No repeat collection")):
                self.assertTrue(report.execute(args)["reused_existing"])

    def test_real_render_reuse_integrity_failure_and_lock(self):
        skills = report.skills_root()
        if not (skills / "html-report" / "scripts" / "report.py").is_file():
            self.skipTest("html-report is not installed on this host")
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "input.json"
            source.write_text(report.dump(snapshot()))
            output = root / "reports"
            args = SimpleNamespace(date="2026-12-08", input=str(source), output_root=str(output), skills_root=str(skills), refresh=False, ssh="unused-fixture")
            result = report.execute(args)
            day = output / args.date
            self.assertEqual(result["status"], "completed")
            original = (day / "index.html").read_bytes()
            self.assertIn("model_inventory.csv", (day / "index.html").read_text())
            args.input = None
            with patch.object(report, "collect_remote", side_effect=AssertionError("Repeated production collection")):
                self.assertTrue(report.execute(args)["reused_existing"])
                (day / "users.csv").write_text("tampered")
                self.assertFalse(report.execute(args)["reused_existing"])
                (output / "index.html").unlink()
                self.assertFalse(report.execute(args)["reused_existing"])
                self.assertTrue((output / "index.html").is_file())
            args.input = str(source)
            with patch.object(report, "render", side_effect=RuntimeError("fixture render failure")):
                with self.assertRaisesRegex(RuntimeError, "fixture render failure"):
                    report.execute(args)
            self.assertEqual((day / "index.html").read_bytes(), original)
            with (output / ".run.lock").open("a") as lock:
                report.fcntl.flock(lock, report.fcntl.LOCK_EX | report.fcntl.LOCK_NB)
                with self.assertRaisesRegex(RuntimeError, "already active"):
                    report.execute(args)


if __name__ == "__main__":
    unittest.main()
