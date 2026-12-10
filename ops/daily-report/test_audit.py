import copy
from decimal import Decimal
import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location("audit", Path(__file__).with_name("audit.py"))
audit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(audit)


class AuditTests(unittest.TestCase):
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


if __name__ == "__main__":
    unittest.main()
