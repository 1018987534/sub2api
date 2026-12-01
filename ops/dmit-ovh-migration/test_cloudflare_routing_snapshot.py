import copy
import json
import unittest

from cloudflare import Edge, RUNTIME, Stop


class RoutingSnapshotCandidateTests(unittest.TestCase):
    version = "00000000-0000-0000-0000-000000000001"

    def candidate(self):
        snapshot = {"schema_version": 1, "config_url": RUNTIME, "updated_at": 1000,
                    "nodes": [{"id": "dmit-us-01", "origin": "https://gateway3-origin.xiaohondou.com", "effective_weight": 100}]}
        return {"id": self.version, "resources": {"bindings": [
            {"name": "ROUTING_CONFIG_URL", "type": "plain_text", "text": RUNTIME},
            {"name": "ROUTING_CONFIG_TOKEN", "type": "secret_text"},
            {"name": "ORIGIN_AUTH_TOKEN", "type": "secret_text"},
            {"name": "ROUTING_CONFIG_STORE", "type": "kv_namespace", "namespace_id": "1" * 32},
            {"name": "ROUTING_CONFIG_SNAPSHOT", "type": "plain_text", "text": json.dumps(snapshot)},
        ]}}

    def check(self, candidate):
        edge = object.__new__(Edge)
        edge.worker = "/fixture"
        edge.api = lambda *args: candidate
        edge.check_candidate(self.version)

    def test_accepts_a_valid_persistent_bootstrap(self):
        self.check(self.candidate())

    def test_rejects_candidates_that_could_start_without_a_safe_snapshot(self):
        for broken in ("store", "snapshot", "empty", "origin", "url", "boolean weight"):
            with self.subTest(broken=broken):
                candidate = copy.deepcopy(self.candidate())
                bindings = candidate["resources"]["bindings"]
                if broken in ("store", "snapshot"):
                    name = "ROUTING_CONFIG_STORE" if broken == "store" else "ROUTING_CONFIG_SNAPSHOT"
                    bindings[:] = [item for item in bindings if item["name"] != name]
                else:
                    item = next(item for item in bindings if item["name"] == "ROUTING_CONFIG_SNAPSHOT")
                    snapshot = json.loads(item["text"])
                    if broken == "empty": snapshot["nodes"] = []
                    if broken == "origin": snapshot["nodes"][0]["origin"] = "https://unapproved.example"
                    if broken == "url": snapshot["config_url"] = "https://other.example/runtime"
                    if broken == "boolean weight": snapshot["nodes"][0]["effective_weight"] = True
                    item["text"] = json.dumps(snapshot)
                with self.assertRaises(Stop): self.check(candidate)
