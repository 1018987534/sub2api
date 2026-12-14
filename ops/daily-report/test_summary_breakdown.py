import importlib.util
from pathlib import Path
import unittest

SPEC = importlib.util.spec_from_file_location("summary_breakdown", Path(__file__).with_name("stability.py"))
stability = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(stability)


def error(i, **fields):
    row = {"id": i, "api_key_id": 9, "request_id": "r" + str(i),
        "client_request_id": "c" + str(i), "group_id": 85, "model": "gpt-image-2",
        "created_at": "2026-12-14T10:00:00+08:00", "status_code": 400,
        "upstream_status_code": None, "error_type": "invalid_request_error",
        "error_phase": "request", "attempts": []}
    return {**row, **fields}


def data(errors, usage=()):
    return {"core_errors_version": 2, "usage": list(usage), "errors": errors,
        "groups": [{"id": 85, "name": "生图"}], "accounts": [], "suppliers": []}


class SummaryBreakdownTests(unittest.TestCase):
    def test_invalid_and_unsupported_are_disjoint_from_other_expected(self):
        result = stability.analyze(data([error(1), error(2, diagnostic_tags=["MODEL_UNSUPPORTED"]),
            error(3, diagnostic_tags=["QUOTA_EXHAUSTED"])]))["stability"]
        counts = result["request_classification_counts"]
        self.assertEqual((counts["invalid_request"], counts["model_unsupported"], counts["other_expected_rejection"]), (1, 1, 1))
        self.assertEqual(result["outcomes"], {"expected_rejection": 3})

    def test_exact_key_and_id_only_no_retry_double_count(self):
        rows = [error(1, status_code=200, upstream_status_code=404, error_owner="provider"),
            error(2, request_id="r1", client_request_id="c1", status_code=200,
                upstream_status_code=404, error_owner="provider"),
            error(3, api_key_id=10, request_id="r1", client_request_id="c1", status_code=502,
                upstream_status_code=503, error_owner="provider")]
        usage = [{"id": 1, "api_key_id": 9, "request_id": "client:c1", "group_id": 85, "model": "gpt-image-2"}]
        result = stability.analyze(data(rows, usage))["stability"]
        self.assertEqual(result["outcomes"], {"recovered": 1, "final_failure": 1})
        self.assertEqual(sum(r["requests"] for r in result["error_classes"]), 2)

    def test_http200_output_failure_and_unknown_guard_remain_distinct(self):
        result = stability.analyze(data([
            error(1, status_code=200, error_type="stream_failed_after_output", error_owner="provider"),
            error(2, status_code=409, error_type="image_outcome_unknown")]))["image_specialist"]
        self.assertEqual(result["phase_counts"]["explicit_failure_after_output"], 1)
        self.assertEqual(result["phase_counts"]["image_outcome_unknown_protection"], 1)
        self.assertEqual(result["outcomes"], {"final_failure": 1, "expected_rejection": 1})

    def test_all_classes_are_available_beyond_top_four(self):
        tags = ["MODEL_UNSUPPORTED", "QUOTA_EXHAUSTED", "CONTENT_POLICY", "LOCAL_IMAGE_DISABLED", "IMAGE_CAPABILITY_MISMATCH"]
        rows = [error(i + 1, diagnostic_tags=[tag]) for i, tag in enumerate(tags)] + [error(6)]
        result = stability.analyze(data(rows))["stability"]
        self.assertEqual(len(result["core_conclusions"]), 4)
        self.assertEqual(len(result["error_classes"]), 6)
        self.assertEqual(sum(r["requests"] for r in result["error_classes"]), 6)
        self.assertTrue(all(r["samples"] and r["affected"] and r["next_action"] for r in result["error_classes"]))

    def test_html_exposes_breakdown_and_explicit_phase_proof(self):
        result = stability.analyze(data([error(1)]))
        body = stability.report_html(result["stability"], result["image_specialist"])
        self.assertIn("无效请求1", body)
        self.assertIn("模型不支持0", body)
        self.assertIn("全部错误类别与代表因果链", body)
        self.assertIn("明确标记出图后失败0", body)


if __name__ == "__main__":
    unittest.main()
