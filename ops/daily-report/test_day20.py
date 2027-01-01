import copy
from datetime import datetime
import importlib.util
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

HERE = Path(__file__).parent


def load(name, file):
    spec = importlib.util.spec_from_file_location(name, HERE / file)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


audit = load("day20_audit", "audit.py")
collector = load("day20_collector", "collect.py")
stability = audit.stability


def usage(id=1, **fields):
    return {"id": id, "api_key_id": 9, "request_id": "client:r1", "user_id": 1,
            "group_id": 61, "account_id": 5, "model": "gpt-image-2", "created_at": "2026-12-10T10:00:00+08:00",
            "actual_cost": "0.01", **fields}


def error(id=1, **fields):
    return {"id": id, "api_key_id": 9, "request_id": "local1", "client_request_id": "r1", "user_id": 1,
            "group_id": 61, "account_id": 5, "model": "gpt-image-2", "created_at": "2026-12-10T10:00:00+08:00",
            "status_code": 502, "upstream_status_code": 503, "error_type": "upstream_error",
            "error_owner": "provider", "error_phase": "upstream", "attempts": [], **fields}


def snapshot(rows=None, errors=None):
    rows, errors = rows or [], errors or []
    return {"schema_version": 1, "date": "2026-12-10", "timezone": "Asia/Shanghai",
            "start": "2026-12-10T00:00:00+08:00", "end": "2026-12-10T20:00:00+08:00",
            "collected_at": "2026-12-10T20:00:02+08:00", "core_errors_version": 2, "model_evidence_version": 1,
            "coverage": {"sql_read_only": "on"}, "db_snapshot": [{"usage_count": len(rows), "error_count": len(errors)}],
            "usage": rows, "errors": errors, "groups": [{"id": 61, "name": "生图专用", "status": "active"}, {"id": 74, "name": "Gemini", "status": "active"}],
            "accounts": [{"id": 5, "type": "apikey", "status": "active", "schedulable": True, "group_ids": [61], "supplier_id": "1", "base_origin": "https://billing.example"}],
            "suppliers": [{"id": 1, "name": "哈基米", "base_url": "https://billing.example"}]}


class Day20Tests(unittest.TestCase):
    def test_default_is_today_and_delayed_run_keeps_twenty_cutoff(self):
        now = datetime.fromisoformat("2026-12-12T14:30:00+00:00")
        w = audit.analysis_window(now=now)
        self.assertEqual((w["date"], w["start"], w["end"], w["hours"]),
                         ("2026-12-12", "2026-12-12T00:00:00+08:00", "2026-12-12T20:00:00+08:00", 20))

    def test_before_cutoff_and_future_rejected(self):
        now = datetime.fromisoformat("2026-12-12T19:59:59+08:00")
        for day in (None, "2026-12-13"):
            with self.assertRaisesRegex(ValueError, "not ended"):
                audit.analysis_window(day, now=now)

    def test_twenty_hours_accepted_but_partial_mixed_or_full_day_rejected(self):
        w = audit.analysis_window("2026-12-10")
        d = snapshot([usage()])
        audit.validate_analysis_window(d, w)
        for end in ("2026-12-10T19:59:59+08:00", "2026-12-10T20:00:01+08:00", "2026-12-11T00:00:00+08:00"):
            with self.assertRaises(ValueError):
                audit.validate_analysis_window({**d, "end": end}, w)

    def test_row_at_twenty_or_yesterday_rejected(self):
        w = audit.analysis_window("2026-12-10")
        for instant in (w["end"], "2026-12-09T23:59:59+08:00"):
            with self.assertRaisesRegex(ValueError, "Out-of-window"):
                audit.validate_analysis_window(snapshot([usage(created_at=instant)]), w)

    def test_supplier_envelope_and_cutoff_are_exact(self):
        w = audit.analysis_window("2026-12-10")
        b = {"start": w["start"], "end": w["end"], "providers": [{"rows": [usage()]}]}
        audit.validate_bill_window(b, w["start"], w["end"])
        b["providers"][0]["rows"][0]["created_at"] = w["end"]
        with self.assertRaisesRegex(ValueError, "outside"):
            audit.validate_bill_window(b, w["start"], w["end"])

    def test_historical_full_day_replay_remains_explicit(self):
        self.assertEqual(audit.analysis_window("2026-12-10", cutoff_hour=24)["end"], "2026-12-11T00:00:00+08:00")

    def test_window_cache_requires_exact_end_and_core_diagnostics(self):
        w = audit.analysis_window("2026-12-10")
        with tempfile.TemporaryDirectory() as tmp:
            p = Path(tmp) / "本站-2026-12-10-00-20.json.gz"
            import gzip
            p.write_bytes(gzip.compress(json.dumps(snapshot()).encode()))
            with patch.object(audit.daily, "collect_remote", side_effect=AssertionError("cache must be reused")):
                audit.collect_snapshot(w["date"], Path(tmp), HERE, "HOST", window=w)
            legacy = snapshot(); legacy.pop("model_evidence_version")
            p.write_bytes(gzip.compress(json.dumps(legacy).encode()))
            with patch.object(audit.daily, "collect_remote", return_value=snapshot()) as call:
                fresh = audit.collect_snapshot(w["date"], Path(tmp), HERE, "HOST", window=w)
                self.assertEqual(call.call_args.kwargs, {"audit_only": True, "cutoff_hour": 20, "core_errors": True})
                self.assertEqual(fresh['model_evidence_version'],1)
            old = snapshot(); old["end"] = "2026-12-11T00:00:00+08:00"
            p.write_bytes(gzip.compress(json.dumps(old).encode()))
            with patch.object(audit.daily, "collect_remote", return_value=snapshot()) as call:
                audit.collect_snapshot(w["date"], Path(tmp), HERE, "HOST", window=w)
                self.assertEqual(call.call_args.kwargs, {"audit_only": True, "cutoff_hour": 20, "core_errors": True})

    def test_recovered_retry_is_not_final_failure_and_owner_test_calls_remain(self):
        r = stability.analyze(snapshot([usage()], [error(status_code=200)]))
        self.assertEqual(r["stability"]["outcomes"], {"recovered": 1})
        self.assertEqual(r["image_specialist"]["observed_requests"], 1)

    def test_http200_stream_failed_after_output_is_failure_even_with_usage(self):
        r = stability.analyze(snapshot([usage()], [error(status_code=200, attempts=[{"kind": "stream_failed_after_output"}])]))
        self.assertEqual(r["stability"]["outcomes"], {"final_failure": 1})
        self.assertEqual(r["error_evidence"][0]["code"], "STREAM_INCOMPLETE")

    def test_expected_client_rejections_separate_from_server_failures(self):
        cases = [("CLIENT_CANCELLED", 499, "client_cancelled"), ("MODEL_UNSUPPORTED", 400, "expected_rejection"),
                 ("CONTENT_POLICY", 400, "expected_rejection"), ("LOCAL_IMAGE_DISABLED", 403, "expected_rejection")]
        for tag, status, expected in cases:
            r = stability.analyze(snapshot(errors=[error(status_code=status, diagnostic_tags=[tag])]))
            self.assertEqual(r["stability"]["outcomes"], {expected: 1})

    def test_no_candidates_is_local_but_not_confirmed_bug(self):
        r = stability.analyze(snapshot(errors=[error(error_phase="routing", error_owner="platform", upstream_status_code=0,
            diagnostic_tags=["NO_ELIGIBLE_ACCOUNT"])]))
        e = r["error_evidence"][0]
        self.assertEqual((e["owner"], e["code"], e["bug_assessment"]), ("local", "NO_ELIGIBLE_ACCOUNT", "needs_candidate_trace"))
        self.assertEqual(r["stability"]["confirmed_bugs"], [])

    def test_upstream_no_accounts_message_is_not_local_scheduler_bug(self):
        r = stability.cause(error(upstream_status_code=400, diagnostic_tags=["NO_ELIGIBLE_ACCOUNT"]))
        self.assertEqual((r["owner"], r["code"]), ("upstream", "UPSTREAM_NO_ELIGIBLE_ACCOUNT"))

    def test_generic_upstream_403_never_claims_expired_credentials(self):
        r = stability.cause(error(upstream_status_code=403))
        self.assertEqual(r["code"], "ACCESS_DENIED")
        self.assertNotIn("过期", r["reason"])

    def test_upstream_400_is_observed_provider_rejection_with_unverified_root(self):
        r = stability.cause(error(status_code=400, upstream_status_code=400))
        self.assertEqual((r["owner"], r["code"], r["bug_assessment"]), ("upstream", "UPSTREAM_REQUEST_REJECTED", "unverified"))

    def test_local_panic_is_suspected_not_confirmed_bug(self):
        r = stability.cause(error(error_owner="platform", upstream_status_code=None, diagnostic_tags=["LOCAL_INTERNAL_EXCEPTION"]))
        self.assertEqual((r["owner"], r["bug_assessment"]), ("local", "suspected"))

    def test_unknown_does_not_invent_owner_or_cause(self):
        r = stability.cause(error(error_owner="", error_phase="", upstream_status_code=None, status_code=0))
        self.assertEqual((r["owner"], r["bug_assessment"]), ("unknown", "unverified"))

    def test_identity_is_api_key_scoped_and_missing_ids_never_merge(self):
        rows = [usage(), usage(2, api_key_id=10), usage(3, request_id=None), usage(4, request_id=None)]
        errors = [error(), error(2, request_id=None, client_request_id=None), error(3, request_id=None, client_request_id=None)]
        r = stability.analyze(snapshot(rows, errors))
        self.assertEqual(r["stability"]["observed_requests"], 6)

    def test_gemini_text_is_not_image_just_from_group_platform(self):
        d = snapshot([usage(model="gemini-3.5-flash", group_id=74)])
        self.assertEqual(stability.analyze(d)["image_specialist"]["observed_requests"], 0)
        d["usage"][0]["model"] = "gemini-3.1-flash-image"
        self.assertEqual(stability.analyze(d)["image_specialist"]["observed_requests"], 1)

    def test_explicit_image_group_endpoint_and_actual_image_usage_detected(self):
        for changes in ({"group_id": 999}, {"request_path": "/v1/images/edits"}, {"media_type": "image"}):
            d = snapshot(errors=[error(model="text", group_id=74, **changes)]) if "group_id" not in changes else snapshot(errors=[error(model="text", **changes)])
            self.assertEqual(stability.analyze(d, {"image_group_ids": [999]})["image_specialist"]["observed_requests"], 1)

    def test_image_local_and_upstream_causes_stay_separate(self):
        d = snapshot(errors=[error(diagnostic_tags=["RATE_LIMIT"], upstream_status_code=429),
            error(2, request_id="local2", client_request_id="r2", error_owner="platform", upstream_status_code=None,
                  error_phase="routing", diagnostic_tags=["NO_ELIGIBLE_ACCOUNT"])])
        r = stability.analyze(d)["image_specialist"]
        self.assertEqual(r["by_owner"]["upstream"][0]["code"], "RATE_LIMIT")
        self.assertEqual(r["by_owner"]["local"][0]["code"], "NO_ELIGIBLE_ACCOUNT")

    def test_unknown_image_result_protection_not_retried_or_called_bug(self):
        r = stability.cause(error(diagnostic_tags=["IMAGE_OUTCOME_UNKNOWN"]))
        self.assertEqual((r["owner"], r["bug_assessment"]), ("local", "needs_causal_trace"))
        self.assertIn("不要自动重发", r["next_action"])
        self.assertTrue(r["expected_rejection"])

    def test_upstream_attempt_causes_retained_after_recovery_and_deduplicated(self):
        attempt = {"kind": "http_error", "account_id": 5, "at_unix_ms": 1, "upstream_status_code": 429, "diagnostic_tags": ["RATE_LIMIT"]}
        e = error(status_code=200, attempts=[attempt, copy.deepcopy(attempt)])
        r = stability.analyze(snapshot([usage()], [e]))
        self.assertEqual(r["stability"]["outcomes"], {"recovered": 1})
        self.assertEqual(r["image_specialist"]["upstream_attempt_causes"], {"RATE_LIMIT": 1})

    def test_safe_error_text_tags_never_export_secrets_or_prompt(self):
        text = 'API key sk-test-secret prompt=private image size unsupported; no image output; rate limit'
        tags = collector.diagnostic_tags(text)
        self.assertIn("RATE_LIMIT", tags)
        self.assertIn("EMPTY_IMAGE_OUTPUT", tags)
        self.assertNotIn("sk-test-secret", json.dumps(tags))

    def test_remote_collector_fixed_cutoff_rejects_early_run_and_delay(self):
        args = SimpleNamespace(date="2026-12-12", cutoff_hour=20, through_now=True)
        with self.assertRaises(ValueError):
            collector.collection_window(args, datetime.fromisoformat("2026-12-12T19:59:59+08:00"))
        start, end, _ = collector.collection_window(args, datetime.fromisoformat("2026-12-12T23:59:59+08:00"))
        self.assertEqual((end - start).total_seconds(), 20 * 3600)
        self.assertEqual(end.isoformat(), "2026-12-12T20:00:00+08:00")

    def test_actual_message_and_attempt_projection_is_private_and_readonly(self):
        fields = {"usage_logs": set(collector.USAGE_FIELDS), "ops_error_logs": set(collector.ERROR_FIELDS) | {"error_message", "upstream_error_message", "upstream_errors"},
                  "users": {"id"}, "groups": set(collector.GROUP_FIELDS), "accounts": {"id", "type"}, "manual_upstream_suppliers": {"id"}}
        e = error(request_path="/v1/images/generations?key=private-secret")
        raw = [{"section": "db_snapshot", "row": {"usage_count": 0, "error_count": 1, "read_only": "on"}},
               {"section": "errors", "row": e},
               {"section": "core_error_messages", "row": {"id": 1, "error_message": "rate limit sk-private-secret prompt=private",
                "upstream_error_message": "no image output", "raw_attempts": [{"kind": "http_error", "account_id": 5,
                "upstream_status_code": 429, "message": "rate limit token=private-secret"}]}}]
        args = SimpleNamespace(date="2026-12-10", cutoff_hour=20, through_now=False, postgres="DB", app="APP", context_only=False,
                               audit_only=True, core_errors=True, max_rows=100)
        with patch.object(collector, "schema_columns", return_value=fields), patch.object(collector, "sql", return_value="\n".join(json.dumps(r) for r in raw)) as sql:
            d = collector.collect(args)
        output = json.dumps(d)
        self.assertNotIn("private-secret", output)
        self.assertNotIn("prompt=", output)
        self.assertNotIn("raw_attempts", output)
        self.assertEqual(d["errors"][0]["request_path"], "/v1/images/generations")
        self.assertEqual(d["errors"][0]["attempts"][0]["diagnostic_tags"], ["RATE_LIMIT"])
        self.assertIn("READ ONLY", sql.call_args.args[1])
        self.assertIn("2026-12-10T20:00:00+08:00", sql.call_args.args[1])

    def test_no_logs_does_not_erase_core_or_image_failure(self):
        d = snapshot(errors=[error()])
        self.assertEqual(stability.analyze(d)["stability"]["outcomes"], {"final_failure": 1})
        b = {"providers": [{"origin": "https://billing.example", "name": "哈基米", "status": "collected", "rows": []}]}
        self.assertEqual(audit.reconcile([d], b, {})["findings"], [])

    def test_real_render_and_manifest_readback_offline(self):
        d = snapshot([usage()], [error(status_code=200)])
        b = {"start": d["start"], "end": d["end"], "providers": [{"origin": "https://billing.example", "name": "哈基米", "supplier_id": "1",
            "status": "collected", "adapter": "sub2api", "currency": "supplier_credits", "rows": []}]}
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            (root / "local.json").write_text(json.dumps(d)); (root / "bills.json").write_text(json.dumps(b))
            args = SimpleNamespace(project_root=tmp, date=d["date"], cutoff_hour=20, skills_root=None, ssh="HOST", refresh=False,
                local_input=str(root / "local.json"), bills_input=str(root / "bills.json"), skip_business=True, retry_unverified=False, metadata_input=None, refresh_output_quality=True)
            with patch.object(audit.daily, "collect_remote", side_effect=AssertionError("offline must not query production")):
                result = audit.execute(args)
            self.assertEqual(result["window"]["hours"], 20)
            self.assertIn("stability", result); self.assertIn("image_specialist", result)
            dest = Path(result["report"]).parent
            manifest = audit.daily.load(dest / "manifest.json")
            import hashlib
            for name, sha in manifest.items():
                self.assertEqual(hashlib.sha256((dest / name).read_bytes()).hexdigest(), sha)
            body = (dest / "index.html").read_text()
            self.assertIn("2026-12-10 20:00", body)
            self.assertIn('调度与调用异常巡检', body)
            self.assertIn('新型号发现与验证', body)
            self.assertEqual(result['pricing_brief']['output_quality']['status'],'managed_by_system')
            for name in ('output-quality-evidence.json','output-quality.json','output-quality.csv','whitespace-accounts.csv'):
                self.assertFalse((dest/name).exists(),name)
            self.assertTrue((dest/'account-review.csv').is_file())


if __name__ == "__main__":
    unittest.main()
