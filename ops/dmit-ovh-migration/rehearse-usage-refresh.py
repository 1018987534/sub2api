#!/usr/bin/env python3
"""Compare lossless usage-list transport on isolated loopback Nginx only."""

import argparse
import gzip
import hashlib
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import importlib
import json
from pathlib import Path
import shutil
import socket
from socketserver import ThreadingTCPServer, BaseRequestHandler
import subprocess
import sys
import tempfile
from threading import Thread
import time
from urllib.parse import parse_qs, urlsplit


def digest(data):
    return hashlib.sha256(data).hexdigest()


def fixture(path):
    query = parse_qs(urlsplit(path).query, keep_blank_values=True)
    size = int(query.get('page_size', ['20'])[0])
    page = int(query.get('page', ['1'])[0])
    if page < 1:
        return 400, b'{"code":400,"message":"Invalid page"}'
    rows = [] if page > 5 else [
        {'id': 1000 - i, 'created_at': '2026-12-06T23:59:59.999+08:00',
         'model': 'fixture-requested-model', 'upstream_model': 'fixture-upstream-model',
         'input_tokens': 123456, 'output_tokens': 321, 'cache_read_tokens': 987654,
         'total_cost': 0.0012345678, 'actual_cost': 0.0000123456,
         'account_stats_cost': 0.0012345678, 'account_rate_multiplier': 1.2345,
         'user': {'id': 1, 'email': 'fixture@example.invalid', 'username': 'fixture',
                  'preferences': 'synthetic-ui-preference;' * 19},
         'api_key': {'id': 1, 'name': 'fixture-only', 'metadata': 'synthetic-key-metadata;' * 20},
         'account': {'id': 1, 'name': 'fixture-account'},
         'group': {'id': 1, 'name': 'fixture-group', 'model_config': 'synthetic-model-mapping;' * 55},
         'billing_type': 0, 'billing_mode': 'token', 'request_type': 'stream',
         'ingress_node_id': 'ovh-us-01', 'user_agent': 'fixture-agent;' * 20}
        for i in range(size)]
    return 200, json.dumps({'code': 0, 'message': 'success', 'data': {
        'items': rows, 'page': page, 'page_size': size, 'total': 101, 'pages': 6,
        'fixture_query': query}}, separators=(',', ':')).encode()


class App(BaseHTTPRequestHandler):
    protocol_version = 'HTTP/1.1'
    seen = []

    def do_GET(self):
        type(self).seen.append((self.path, self.headers.get('Authorization'),
                                self.headers.get('X-Sub2API-Ingress-Node-ID'),
                                self.headers.get('X-Sub2API-Ingress-Proxy-Token')))
        if self.path.startswith('/api/v1/admin/usage?'):
            status, data = fixture(self.path)
        elif self.path == '/stream':
            self.send_response(200)
            self.send_header('Content-Type', 'text/event-stream')
            self.send_header('Connection', 'close')
            self.end_headers()
            self.wfile.write(b'data: fixture\n\n')
            self.wfile.flush()
            self.close_connection = True
            return
        else:
            status, data = 200, b'{"fixture":"unrelated endpoint"}'
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        self.end_headers()
        try:
            self.wfile.write(data)
        except (BrokenPipeError, ConnectionResetError):
            pass

    def log_message(self, *args):
        pass


def free_port():
    with socket.socket() as sock:
        sock.bind(('127.0.0.1', 0))
        return sock.getsockname()[1]


class ShapedLink(ThreadingTCPServer):
    daemon_threads = True

    def __init__(self, port, rate_kib):
        class Handler(BaseRequestHandler):
            def handle(self):
                request = b''
                while b'\r\n\r\n' not in request:
                    chunk = self.request.recv(4096)
                    if not chunk:
                        return
                    request += chunk
                with socket.create_connection(('127.0.0.1', port), timeout=5) as upstream:
                    upstream.sendall(request)
                    while True:
                        data = upstream.recv(4096)
                        if not data:
                            break
                        time.sleep(len(data) / (rate_kib * 1024))
                        self.request.sendall(data)
        super().__init__(('127.0.0.1', 0), Handler)
        Thread(target=self.serve_forever, daemon=True).start()


def compare(source, rate_kib=0):
    sys.path.insert(0, str(source))
    site = importlib.import_module('site_config')
    nginx = shutil.which('nginx')
    if not nginx:
        raise RuntimeError('nginx is required; install the local CLI without starting a service')
    app = ThreadingHTTPServer(('127.0.0.1', 0), App)
    Thread(target=app.serve_forever, daemon=True).start()
    try:
        with tempfile.TemporaryDirectory(prefix='usage-refresh-transport-') as tmp:
            root = Path(tmp)
            layout = json.loads((source / 'site-layout.example.json').read_text())
            files = site.candidates(layout)
            edge, private, ops, direct, apex = [free_port() for _ in range(5)]
            (root / 'cf-peer.geo').write_text('127.0.0.1/32 1;\n')
            (root / 'edge-token.map').write_text('~^fixture-edge-token$ 1;\n')
            (root / 'app-proxy-token.conf').write_text('proxy_set_header X-Sub2API-Ingress-Proxy-Token fixture-ingress;\n')
            replacements = [(site.RUN, str(root)), (site.APP, '127.0.0.1:' + str(app.server_port)),
                            (site.OPS, '127.0.0.1:' + str(ops)),
                            ('10.213.15.1:' + str(layout['relay_http_port']), '127.0.0.1:' + str(private)),
                            ('10.213.15.4', '127.0.0.1')]
            def rewrite(text):
                for old, new in replacements:
                    text = text.replace(old, new)
                return text
            def public(port, node, name):
                return 'server { listen 127.0.0.1:' + str(port) + '; ' + rewrite(files[node + '/' + name]) + ' }'
            config = '\n'.join([
                'pid ' + str(root / 'nginx.pid') + '; error_log ' + str(root / 'error.log') + '; daemon off; events {}',
                'http { access_log off; gzip on; client_body_temp_path ' + str(root / 'body') + '; proxy_temp_path ' + str(root / 'proxy') + ';',
                rewrite(files['dmit-us-01/http-scope.conf']), rewrite(files[site.OVH + '/private-listeners.conf']),
                public(edge, 'dmit-us-01', 'server-origin.inc'),
                public(direct, site.OVH, 'server-origin.inc'),
                public(apex, site.OVH, 'server-apex-legacy.inc'), '}'])
            conf = root / 'nginx.conf'
            conf.write_text(config)
            command = [nginx, '-p', tmp + '/', '-c', str(conf)]
            check = subprocess.run([*command, '-t'], capture_output=True, text=True)
            if check.returncode:
                raise RuntimeError(check.stderr)
            process = subprocess.Popen(command, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                for _ in range(60):
                    try:
                        with socket.create_connection(('127.0.0.1', edge), timeout=.1):
                            break
                    except ConnectionRefusedError:
                        time.sleep(.025)
                base = '/api/v1/admin/usage?start_date=2026-12-06&end_date=2026-12-06&timezone=Asia%2FShanghai&page=1&page_size=20&exact_total=false&sort_by=created_at&sort_order=desc'
                cases = [
                    ('default', base), ('page-size-50', base.replace('page_size=20', 'page_size=50')),
                    ('filter-sort-page', base.replace('page=1', 'page=2').replace('sort_by=created_at', 'sort_by=model').replace('sort_order=desc', 'sort_order=asc') + '&model=fixture%2Bmodel&group_id=9&request_type=stream&billing_type=0&billing_mode=token'),
                    ('date-boundary', base.replace('2026-12-06', '2026-11-01').replace('timezone=Asia%2FShanghai', 'timezone=America%2FNew_York')),
                    ('empty-page', base.replace('page=1', 'page=99')),
                    ('error', base.replace('page=1', 'page=0')),
                    ('exact-total-export', base.replace('exact_total=false', 'exact_total=true').replace('page_size=20', 'page_size=100'))]
                if rate_kib:
                    cases = [('shaped-page-size-50', cases[1][1])]
                results = []
                for route, port, host, ingress in [('relay', edge, site.ORIGIN['dmit-us-01'], 'dmit-us-01'),
                                                   ('direct', direct, site.ORIGIN[site.OVH], site.OVH),
                                                   ('apex', apex, site.HOST, site.OVH)]:
                    link = ShapedLink(port, rate_kib) if rate_kib else None
                    for label, path in cases:
                        headers = {'Host': host, 'X-Sub2API-Origin-Auth': 'fixture-edge-token',
                                   'X-Sub2API-Client-IP': '203.0.113.7', 'Authorization': 'Bearer fixture',
                                   'Accept-Encoding': 'gzip', 'Via': '1.1 fixture-edge', 'Connection': 'close'}
                        conn = HTTPConnection('127.0.0.1', link.server_address[1] if link else port, timeout=10)
                        start = time.perf_counter()
                        conn.request('GET', path, headers=headers)
                        response = conn.getresponse()
                        ttfb = (time.perf_counter() - start) * 1000
                        wire = response.read()
                        elapsed = (time.perf_counter() - start) * 1000
                        encoding = response.getheader('Content-Encoding') or 'identity'
                        decoded = gzip.decompress(wire) if encoding == 'gzip' else wire
                        expected_status, expected = fixture(path)
                        assert response.status == expected_status and decoded == expected
                        assert App.seen[-1] == (path, 'Bearer fixture', ingress, 'fixture-ingress')
                        assert response.getheader('Cache-Control') == 'no-store'
                        if encoding == 'gzip':
                            assert 'Accept-Encoding' in response.getheader('Vary', '')
                        results.append({'route': route, 'case': label, 'status': response.status, 'encoding': encoding,
                                        'wire_bytes': len(wire), 'decoded_bytes': len(decoded), 'sha256': digest(decoded),
                                        'ttfb_ms': round(ttfb, 3), 'total_ms': round(elapsed, 3), 'semantic_equal': True})
                        conn.close()
                    if link:
                        link.shutdown(); link.server_close()
                for encoding in ['identity', 'gzip;q=0', 'br']:
                    conn = HTTPConnection('127.0.0.1', edge, timeout=3)
                    conn.request('GET', base, headers={'Host': site.ORIGIN['dmit-us-01'],
                                 'X-Sub2API-Origin-Auth': 'fixture-edge-token', 'Accept-Encoding': encoding})
                    resp = conn.getresponse()
                    assert resp.getheader('Content-Encoding') is None and resp.read() == fixture(base)[1]
                    conn.close()
                conn = HTTPConnection('127.0.0.1', edge, timeout=3)
                conn.request('GET', base, headers={'Host': site.ORIGIN['dmit-us-01'], 'Accept-Encoding': 'gzip'})
                resp = conn.getresponse()
                assert resp.status == 403
                resp.read(); conn.close()
                conn = HTTPConnection('127.0.0.1', edge, timeout=3)
                conn.request('GET', '/stream', headers={'Host': site.ORIGIN['dmit-us-01'],
                             'X-Sub2API-Origin-Auth': 'fixture-edge-token', 'Accept-Encoding': 'gzip'})
                resp = conn.getresponse()
                assert resp.getheader('Content-Encoding') is None and resp.readline() == b'data: fixture\n'
                conn.close()
                # A cancelled client must leave the next refresh usable, without a proxy retry.
                count = len(App.seen)
                with socket.create_connection(('127.0.0.1', edge), timeout=2) as sock:
                    sock.sendall(('GET ' + base + ' HTTP/1.1\r\nHost: ' + site.ORIGIN['dmit-us-01'] + '\r\nX-Sub2API-Origin-Auth: fixture-edge-token\r\nConnection: close\r\n\r\n').encode())
                    sock.recv(512)
                time.sleep(.05)
                assert len(App.seen) == count + 1
                conn = HTTPConnection('127.0.0.1', edge, timeout=3)
                conn.request('GET', base, headers={'Host': site.ORIGIN['dmit-us-01'],
                             'X-Sub2API-Origin-Auth': 'fixture-edge-token'})
                resp = conn.getresponse()
                assert resp.status == 200 and resp.read() == fixture(base)[1]
                conn.close()
                print(json.dumps({'source_sha256': digest((source / 'site_config.py').read_bytes()),
                                  'input': 'fixed synthetic payload; no production customer rows', 'rate_kib': rate_kib, 'results': results,
                                  'checks': ['lossless bytes and coin decimals', 'path/query/order/date/page/total unchanged',
                                             'relay/direct/apex auth and ingress retained', 'gzip negotiation and Via',
                                             'empty and error responses', 'SSE uncompressed and immediate',
                                             'client cancellation without retry'], 'check_count': 7}, separators=(',', ':')))
                return results
            finally:
                process.terminate()
                process.wait(timeout=5)
    finally:
        app.shutdown(); app.server_close()


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source', type=Path, default=Path(__file__).resolve().parent)
    parser.add_argument('--rate-kib', type=int, default=0, help='Optional loopback link rate; never a production measurement')
    args = parser.parse_args()
    compare(args.source.resolve(), args.rate_kib)
