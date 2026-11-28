#!/usr/bin/env python3
"""Exercise generated proxy fragments on loopback with synthetic requests only."""

import base64
from hashlib import sha1
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import re
import shutil
import socket
import subprocess
import tempfile
from threading import Event, Thread
import time

import site_config as site


HERE = Path(__file__).resolve().parent
TOKEN = "Fixture-Only-No-Real-Credential-27"
SOURCE = "203.0.113.42"
DMIT = "dmit-us-01"


class App(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    release = Event()

    def do_POST(self):
        self.do_GET()

    def do_GET(self):
        if self.path == "/stream":
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.send_header("Connection", "close")
            self.end_headers()
            self.wfile.write(b"data: first\n\n")
            self.wfile.flush()
            self.release.wait(4)
            self.close_connection = True
            return
        if self.path == "/socket" and self.headers.get("Upgrade") == "websocket":
            key = self.headers["Sec-WebSocket-Key"] + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"
            self.send_response(101)
            self.send_header("Upgrade", "websocket")
            self.send_header("Connection", "Upgrade")
            self.send_header("Sec-WebSocket-Accept", base64.b64encode(sha1(key.encode()).digest()).decode())
            self.end_headers()
            self.wfile.write(b"\x81\x02ok")
            self.close_connection = True
            return
        expect = ("Host", "Authorization", "Cookie", "X-Real-IP", "X-Sub2API-Ingress-Node-ID",
                  "X-Sub2API-Origin-Auth", "X-Sub2API-Ingress-Proxy-Token")
        data = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        result = json.dumps({"path": self.path, "method": self.command, "body": data.decode(),
                             "headers": {header: self.headers.get(header) for header in expect}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(result)))
        self.send_header("Set-Cookie", "session=fixture; Secure")
        self.end_headers()
        self.wfile.write(result)

    def log_message(self, *args):
        pass


def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def request(port, path, *, host=None, body=None, headers=None):
    conn = HTTPConnection("127.0.0.1", port, timeout=2)
    head = {"Host": host or site.ORIGIN[DMIT], **(headers or {})}
    conn.request("GET" if body is None else "POST", path, body=body, headers=head)
    return conn, conn.getresponse()


def response(port, path, **kw):
    conn, resp = request(port, path, **kw)
    try:
        return resp.status, resp.getheader("Set-Cookie"), resp.read()
    finally:
        conn.close()


def rehearsal(root, app_port):
    nginx = shutil.which("nginx")
    if nginx is None:
        raise SystemExit("nginx with http_realip_module is required for this rehearsal")
    layout = json.loads((HERE / "site-layout.example.json").read_text())
    files = site.candidates(layout)
    edge, private, ops, apex, control, direct = {free_port() for _ in range(6)}
    (root / "cf-peer.geo").write_text("127.0.0.1/32 1;\n")
    (root / "edge-token.map").write_text(f"~^{re.escape(TOKEN)}$ 1;\n")
    (root / "app-proxy-token.conf").write_text("proxy_set_header X-Sub2API-Ingress-Proxy-Token local-fixture;\n")
    original = [(site.RUN, str(root)), (site.APP, f"127.0.0.1:{app_port}"), (site.OPS, f"127.0.0.1:{ops}"),
                (f"10.213.15.1:{layout['relay_http_port']}", f"127.0.0.1:{private}"), ("10.213.15.4", "127.0.0.1")]

    def rewrite(text):
        for old, new in original:
            text = text.replace(old, new)
        return text

    def public(port, node, filename):
        return f"server {{ listen 127.0.0.1:{port}; {rewrite(files[f'{node}/{filename}'])} }}"

    opts = f"pid {root}/nginx.pid; error_log {root}/error.log; daemon off; events {{}}"
    config = "\n".join([opts, "http { access_log off;", f"client_body_temp_path {root}/body;", f"proxy_temp_path {root}/proxy;",
                        rewrite(files[f"{DMIT}/http-scope.conf"]), rewrite(files[f"{site.OVH}/private-listeners.conf"]),
                        public(edge, DMIT, "server-origin.inc"), public(direct, site.OVH, "server-origin.inc"),
                        public(apex, site.OVH, "server-apex-legacy.inc"), public(control, site.OVH, "server-runtime.inc"), "}"])
    path = root / "nginx.conf"
    path.write_text(config)
    command = [nginx, "-p", f"{root}/", "-c", str(path)]
    subprocess.run([*command, "-t"], check=True)
    process = subprocess.Popen(command)
    try:
        headers = {"X-Sub2API-Origin-Auth": TOKEN, "X-Sub2API-Client-IP": SOURCE}
        for _ in range(30):
            try:
                assert response(edge, "/", headers=headers)[0] == 200
                break
            except ConnectionRefusedError:
                time.sleep(.05)
        else:
            raise RuntimeError("isolated nginx did not start")

        for uri in ("/admin/settings", "/asset%2Fx.css?v=2", "/v1/messages", "/api/payment/callback?x=%2B&x=%20"):
            status, cookie, data = response(edge, uri, body="exact-body" if "messages" in uri else None,
                                             headers={**headers, "Authorization": "Bearer fixture", "Cookie": "c=1",
                                                      "X-Real-IP": "spoof", "X-Sub2API-Ingress-Node-ID": site.OVH,
                                                      "X-Sub2API-Ingress-Proxy-Token": "spoof"})
            seen = json.loads(data)
            assert (status, cookie, seen["path"]) == (200, "session=fixture; Secure", uri), (status, uri)
            assert seen["body"] == ("exact-body" if "messages" in uri else "")
            assert seen["headers"] == {"Host": site.HOST, "Cookie": "c=1", "Authorization": "Bearer fixture",
                                       "X-Real-IP": SOURCE, "X-Sub2API-Ingress-Node-ID": DMIT,
                                       "X-Sub2API-Origin-Auth": None, "X-Sub2API-Ingress-Proxy-Token": "local-fixture"}
        assert response(edge, "/admin/settings")[0] == 403
        assert response(edge, "/v1/responses/subpath", headers={"CF-Connecting-IP": SOURCE})[0] == 200
        assert response(edge, "/v1/responses", headers={"X-Sub2API-Origin-Auth": TOKEN.lower()})[0] == 403
        assert response(edge, "/", host="different.example", headers=headers)[0] == 421
        assert response(apex, "/admin/settings", host=site.HOST)[0] == 200
        assert response(control, "/admin/settings", host=site.CONTROL)[0] == 404
        assert response(control, site.RUNTIME_URI, host=site.CONTROL)[0] == 200
        assert response(direct, "/", host=site.ORIGIN[site.OVH], headers=headers)[0] == 200
        assert response(ops, site.RUNTIME_URI)[0] == 200
        assert response(ops, "/admin/settings")[0] == 404

        conn, resp = request(edge, "/stream", headers=headers)
        try:
            assert resp.readline() == b"data: first\n"
        finally:
            App.release.set()
            resp.close()
            conn.close()
        with socket.create_connection(("127.0.0.1", edge), timeout=2) as sock:
            message = (f"GET /socket HTTP/1.1\r\nHost: {site.ORIGIN[DMIT]}\r\nX-Sub2API-Origin-Auth: {TOKEN}\r\n"
                       "Upgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n"
                       "Sec-WebSocket-Version: 13\r\n\r\n")
            sock.sendall(message.encode())
            stream = sock.makefile("rb")
            assert b" 101 " in stream.readline()
            while stream.readline() not in (b"\r\n", b""):
                pass
            assert stream.read(4) == b"\x81\x02ok"
            stream.close()

        (root / "maintenance").touch()
        assert response(edge, "/api/payment/callback", headers=headers)[0] == 503
        assert response(apex, "/", host=site.HOST)[0] == 503
        assert response(control, site.RUNTIME_URI, host=site.CONTROL)[0] == 503
        assert response(ops, site.RUNTIME_URI)[0] == 200
        (root / "maintenance").unlink()
        assert response(edge, "/admin/settings", headers=headers)[0] == 200
    finally:
        process.terminate()
        process.wait(timeout=5)


if __name__ == "__main__":
    app = ThreadingHTTPServer(("127.0.0.1", 0), App)
    thread = Thread(target=app.serve_forever, daemon=True)
    thread.start()
    try:
        with tempfile.TemporaryDirectory(prefix="ovh-ingress-rehearsal-") as tmp:
            rehearsal(Path(tmp), app.server_port)
        print("Two-hop Nginx: path/query/body, authentication, legacy routes, SSE, WebSocket and maintenance passed.")
    finally:
        app.shutdown()
        app.server_close()
