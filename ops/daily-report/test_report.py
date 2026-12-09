import copy
from datetime import timedelta
from decimal import Decimal
import importlib.util
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("daily_report", Path(__file__).with_name("run.py"))
report = importlib.util.module_from_spec(spec)
spec.loader.exec_module(report)


def usage(identifier=1, **changes):
    row = {"id": identifier, "user_id": 1, "api_key_id": 2, "account_id": 3, "request_id": "req-" + str(identifier),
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
            "coverage": {"sql_read_only": "on"}, "db_snapshot": [{"usage_count": len(rows), "error_count": len(errors)}],
            "runtime": {"version": "fixture"}, "users": [{"id": 1, "username": "user"}, {"id": 9, "username": "idle"}],
            "groups": [{"id": 4, "name": "group"}], "accounts": [{"id": 3, "name": "account"}],
            "usage": rows, "errors": errors, "prices": [], "intervals": [], "channel_groups": []}


class ReportTests(unittest.TestCase):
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
        base = {"id": 1, "user_id": 1, "api_key_id": 2, "request_id": "req-1", "status_code": 200,
                "error_type": "upstream_error", "created_at": "2026-12-08T01:00:00+00:00", "attempts": []}
        result = report.analyze(snapshot(errors=[base]))
        self.assertEqual(result["summary"]["outcomes"], {"成功观察值": 1})
        base["error_type"] = "stream_failed_after_output"
        self.assertEqual(report.analyze(snapshot(errors=[base]))["summary"]["outcomes"], {"终态错误": 1})

    def test_real_billing_id_namespaces_and_http200_stream_failure(self):
        error = {"id": 1, "user_id": 1, "api_key_id": 2, "request_id": "local-123", "client_request_id": "client-123", "status_code": 200,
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
