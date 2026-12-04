import json
from pathlib import Path
import unittest

import site_config as site
import site_live_config as live


class LiveOriginConfigTests(unittest.TestCase):
    def setUp(self):
        self.layout = json.loads(Path(__file__).with_name('site-layout.example.json').read_text())
        self.node = 'vmiss-us-01'
        self.origin = site.ORIGIN[self.node]
        self.path = live.SITES + self.origin
        self.directive = f'include {live.QX_RELAY_SNIPPET};'
        self.original = {
            self.path: live.default_server(self.origin, '/fixture/tls', ['location / { return 403; }']),
            live.SITES + live.HOST: live.default_server(live.HOST, '/fixture/tls',
                                                       [f'location / {{ proxy_pass http://{site.APP}; }}']),
        }

    def render(self):
        return live.production(self.layout, self.node, self.original, '/root/fixture-run',
                               [f'8.8.{index}.0/24' for index in range(10)])

    def test_existing_relay_survives_render_with_ingress_guards(self):
        self.original[self.path] = live.default_server(self.origin, '/fixture/tls',
                                                       ['location / { return 403; }', self.directive])
        slots, validate, _ = self.render()
        result = slots[self.path]
        self.assertEqual(result.count(self.directive), 1)
        self.assertIn('if ($sub2_origin_allowed = 0) { return 403; }', result)
        self.assertIn('if ($sub2_health_allowed = 0) { return 403; }', result)
        self.assertIn(f'if ($host != {self.origin}) {{ return 421; }}', result)
        self.assertIn('proxy_pass http://10.213.15.1:18086;', result)
        self.assertIn('/var/lib/sub2api-ingress/fixture-run/maintenance', result)
        self.assertTrue(result.endswith('    ' + self.directive + '\n}\n'))
        self.assertIn(self.directive, validate[self.path])
        self.assertNotIn('quantumult-x.conf', result)

    def test_absent_relay_is_not_added_and_arbitrary_include_is_not_carried(self):
        self.original[self.path] = live.default_server(self.origin, '/fixture/tls',
                                                       ['include /fixture/unrelated.conf;'])
        slots, _, _ = self.render()
        self.assertNotIn(live.QX_RELAY_SNIPPET, slots[self.path])
        self.assertNotIn('/fixture/unrelated.conf', slots[self.path])

    def test_duplicate_nested_http_or_reordered_relay_fails_closed(self):
        invalid = [
            [self.directive, self.directive],
            ['location /nested {\n    ' + self.directive + '\n}'],
            [self.directive, 'location / { return 403; }'],
        ]
        for snippets in invalid:
            with self.subTest(snippets=snippets):
                self.original[self.path] = live.default_server(self.origin, '/fixture/tls', snippets)
                with self.assertRaisesRegex(ValueError, 'relay include placement'):
                    self.render()
        self.original[self.path] = live.default_server(self.origin, '/fixture/tls', []).replace(
            '    location / { return 308', '    ' + self.directive + '\n    location / { return 308')
        with self.assertRaisesRegex(ValueError, 'relay include placement'):
            self.render()

    def test_relay_on_other_origin_is_rejected(self):
        node = 'vmiss-us-02'
        origin = site.ORIGIN[node]
        text = live.default_server(origin, '/fixture/tls', [self.directive])
        with self.assertRaisesRegex(ValueError, 'relay include placement'):
            live.origin_includes(text, node)
