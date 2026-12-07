import hashlib
import json
from pathlib import Path
import tempfile
import unittest

import site_config as site


SAMPLE = Path(__file__).with_name("site-layout.example.json")


class SiteConfigTests(unittest.TestCase):
    def setUp(self):
        self.layout = json.loads(SAMPLE.read_text())

    def test_only_ovh_has_application_data_and_private_listener(self):
        files = site.candidates(self.layout)
        for node in site.RELAYS:
            self.assertNotIn(f"{node}/compose.json", files)
            vhost = files[f"{node}/server-origin.inc"]
            self.assertIn(f"proxy_bind {self.layout['peers'][node]['address']};", vhost)
            self.assertIn("proxy_pass http://10.213.15.1:18080;", vhost)
            self.assertIn("proxy_next_upstream off;", vhost)
            self.assertIn('proxy_set_header X-Sub2API-Ingress-Node-ID "";', vhost)
        compose = json.loads(files[f"{site.OVH}/compose.json"])["services"]
        self.assertEqual(compose["sub2api"]["ports"][0]["host_ip"], "127.0.0.1")
        self.assertEqual(compose["sub2api"]["environment"]["SERVER_TRUSTED_INGRESS_PEER"], "172.30.189.1")
        for name in ("postgres", "redis"):
            self.assertNotIn("ports", compose[name])
        self.assertIn("proxy_set_header X-Sub2API-Ingress-Node-ID $sub2_wg_ingress;", files[f"{site.OVH}/private-listeners.conf"])
        self.assertNotIn("\nPrivateKey =", "".join(files.values()))

    def test_rejects_duplicate_tunnel_overlap_and_unexpected_keys(self):
        self.layout["peers"]["vmiss-us-01"]["address"] = self.layout["peers"][site.OVH]["address"]
        with self.assertRaisesRegex(ValueError, "duplicate"):
            site.candidates(self.layout)
        self.setUp()
        self.layout["docker_network"] = "10.20.0.0/24"
        with self.assertRaisesRegex(ValueError, "separate private"):
            site.candidates(self.layout)
        self.setUp()
        self.layout["peers"][site.OVH]["private_key"] = "must be rejected"
        with self.assertRaisesRegex(ValueError, "secrets are not accepted"):
            site.candidates(self.layout)

    def test_usage_compression_is_exact_uri_control_origin_only(self):
        files = site.candidates(self.layout)
        expected = {f"{site.OVH}/{name}" for name in (
            "server-origin.inc", "private-listeners.conf", "server-apex-legacy.inc")}
        compressed = {name for name, text in files.items() if "gzip_types application/json;" in text}
        self.assertEqual(compressed, expected)
        for name in expected:
            text = files[name]
            self.assertEqual(text.count("location = /api/v1/admin/usage {"), 1)
            self.assertEqual(text.count("gzip_types application/json;"), 1)
            self.assertIn("gzip_proxied any;", text)
            self.assertIn("gzip_vary on;", text)
            self.assertNotIn("gzip_types *", text)
            self.assertNotIn("gzip_types text/event-stream", text)
        forward = site.proxy(site.APP, "$http_x_real_ip", site.OVH)
        locations = site.application_locations("if ($fixture = 0) { return 403; }", forward)
        self.assertEqual(locations.count(forward.strip().splitlines()[0]), 2)
        self.assertEqual(locations.count("if ($fixture = 0) { return 403; }"), 2)

    def test_only_finite_usage_json_changes_upstream_buffering(self):
        files = site.candidates(self.layout)
        for name in ("server-origin.inc", "private-listeners.conf", "server-apex-legacy.inc"):
            text = files[f"{site.OVH}/{name}"]
            start = text.index("location = /api/v1/admin/usage {")
            end = text.index("\n    location / {", start) if name == "private-listeners.conf" else text.index("\nlocation / {", start)
            exact, rest = text[start:end], text[end:]
            self.assertEqual(exact.count("proxy_buffering on;"), 1)
            self.assertNotIn("proxy_buffering off;", exact)
            self.assertIn("gzip_comp_level 6;", exact)
            self.assertIn("proxy_buffering off;", rest)
            self.assertNotIn("gzip_comp_level", rest)
            for directive in ("proxy_cache off;", "proxy_request_buffering off;",
                              "proxy_next_upstream off;", "proxy_read_timeout 7200s;"):
                self.assertIn(directive, exact)
                self.assertIn(directive, rest)
        for node in site.RELAYS:
            text = files[f"{node}/server-origin.inc"]
            self.assertNotIn("proxy_buffering on;", text)
            self.assertNotIn("gzip_comp_level", text)

    def test_render_refuses_overwrite_and_records_hashes(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = Path(tmp) / "bundle"
            result = site.render(SAMPLE, out)
            manifest = json.loads((out / "manifest.json").read_text())
            self.assertEqual(len(manifest["files"]), result["files"])
            for name, digest in manifest["files"].items():
                self.assertEqual(hashlib.sha256((out / name).read_bytes()).hexdigest(), digest)
            with self.assertRaises(FileExistsError):
                site.render(SAMPLE, out)
