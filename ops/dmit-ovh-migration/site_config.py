"""Render offline single-OVH candidates. Never install or read secrets here."""

import argparse
import base64
import hashlib
import ipaddress as ip
import json
from pathlib import Path
import re
import sys

from cloudflare import CONTROL, HOST, ORIGIN_HOSTS


RELAYS = ("vmiss-us-01", "vmiss-us-02", "dmit-us-01")
OVH = "ovh-us-01"
FLEET = (*RELAYS, OVH)
ORIGIN = dict(zip(FLEET, ORIGIN_HOSTS))
RUN = "/etc/sub2api-migration"
RUNTIME_URI = "/api/v1/gateway-routing/runtime"
APP = "127.0.0.1:8080"
OPS = "127.0.0.1:18081"
LEGACY_URI = r"~^/(?:v1/|backend-api/codex/)?responses(?:/|$) 1;"
RFC1918 = tuple(map(ip.IPv4Network, ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16")))


def check(condition, message):
    if not condition:
        raise ValueError(message)


def private(net):
    return any(net.subnet_of(base) for base in RFC1918)


def read_layout(document):
    check(set(document) == {"schema", "wireguard_port", "relay_http_port", "wg_network", "docker_network", "peers"}
          and document["schema"] == 1, "unexpected site layout fields or schema")
    wg_port, http_port = (document[k] for k in ("wireguard_port", "relay_http_port"))
    check(all(type(x) is int and 1024 <= x <= 65535 for x in (wg_port, http_port))
          and wg_port != http_port and http_port not in (8080, 18081, 5432, 6379), "invalid migration ports")
    wg, docker = (ip.IPv4Network(document[k]) for k in ("wg_network", "docker_network"))
    old = ip.IPv4Network("10.20.0.0/24")
    check(private(wg) and private(docker) and wg.prefixlen == 29 and 24 <= docker.prefixlen <= 28
          and not wg.overlaps(docker) and not wg.overlaps(old) and not docker.overlaps(old),
          "require a separate private /29 for WireGuard and /24 to /28 for Docker")
    check(set(document["peers"]) == set(FLEET), "layout must name exactly the four site nodes")
    peers = {}
    for node in FLEET:
        row = document["peers"][node]
        check(set(row) == {"address", "public_ipv4", "wg_public_key"}, "unexpected peer fields; secrets are not accepted")
        tunnel, endpoint = (ip.IPv4Address(row[k]) for k in ("address", "public_ipv4"))
        check(wg.network_address < tunnel < wg.broadcast_address, f"{node}: address is not a usable tunnel IP")
        check(not any((endpoint.is_multicast, endpoint.is_loopback, endpoint.is_link_local, endpoint.is_unspecified,
                       endpoint.is_reserved)) and (endpoint.is_global or endpoint in ip.IPv4Network("192.0.2.0/24")),
              f"{node}: endpoint must be public IPv4 (192.0.2.0/24 is for rehearsal)")
        key = row["wg_public_key"]
        check(isinstance(key, str) and re.fullmatch(r"[A-Za-z0-9+/]{43}=", key) is not None
              and len(base64.b64decode(key, validate=True)) == 32, f"{node}: require a WireGuard public key")
        peers[node] = (str(tunnel), str(endpoint), key)
    check(all(len(set(values)) == len(FLEET) for values in zip(*peers.values())), "duplicate WireGuard identity or address")
    return wg_port, http_port, docker, peers


def wireguard(node, port, peers):
    address, _, _ = peers[node]
    config = f"[Interface]\nAddress = {address}/32\nMTU = 1380\n"
    if node == OVH:
        config += f"ListenPort = {port}\n"
    config += f"PostUp = wg set %i private-key {RUN}/wg-private.key\n"
    for remote in (RELAYS if node == OVH else (OVH,)):
        address, endpoint, key = peers[remote]
        config += f"\n[Peer]\nPublicKey = {key}\nAllowedIPs = {address}/32\n"
        if node != OVH:
            config += f"Endpoint = {endpoint}:{port}\nPersistentKeepalive = 25\n"
    return config


def shared_nginx(peers):
    # These include files contain the reviewed Cloudflare transport CIDRs and
    # a root-protected `~^<origin-auth-token>$ 1;`, respectively. A plain
    # nginx map string is case-insensitive, so use an anchored regex.
    return f"""geo $realip_remote_addr $sub2_cf_peer {{
    default 0;
    include {RUN}/cf-peer.geo;
}}
geo $realip_remote_addr $sub2_direct_probe {{
    default 0;
    {peers['dmit-us-01'][1]}/32 1;
    {peers[OVH][1]}/32 1;
}}
geo $http_cf_connecting_ip $sub2_cf_probe {{
    default 0;
    {peers['dmit-us-01'][1]}/32 1;
    {peers[OVH][1]}/32 1;
}}
map $http_x_sub2api_origin_auth $sub2_edge_secret {{
    volatile;
    default 0;
    include {RUN}/edge-token.map;
}}
map $uri $sub2_legacy_uri {{
    default 0;
    {LEGACY_URI}
    ~^/(?:v1/)?chat/completions$ 1;
}}
map "$sub2_cf_peer:$sub2_edge_secret:$sub2_legacy_uri:$http_x_sub2api_origin_auth" $sub2_origin_allowed {{
    default 0;
    ~^1:1: 1;
    "1:0:1:" 1;
}}
map "$sub2_cf_peer:$sub2_direct_probe:$sub2_cf_probe:$sub2_edge_secret" $sub2_health_allowed {{
    default 0;
    ~^.:1: 1;
    ~^1:.:1: 1;
    ~^1:.:.:1$ 1;
}}
map $sub2_edge_secret $sub2_public_client {{
    default $http_cf_connecting_ip;
    1 $http_x_sub2api_client_ip;
}}
map $http_upgrade $sub2_upgrade {{
    default upgrade;
    '' close;
}}
"""


def proxy(upstream, client_ip, node=None, bind=None):
    node_header = f"{node}" if node else '""'
    token = f"include {RUN}/app-proxy-token.conf;" if node else 'proxy_set_header X-Sub2API-Ingress-Proxy-Token "";'
    bind_line = f"proxy_bind {bind};\n" if bind else ""
    return f"""{bind_line}proxy_pass http://{upstream};
proxy_http_version 1.1;
proxy_set_header Host {HOST};
proxy_set_header X-Forwarded-Host {HOST};
proxy_set_header X-Forwarded-Proto https;
proxy_set_header X-Forwarded-Port 443;
proxy_set_header X-Original-URL "";
proxy_set_header X-Rewrite-URL "";
proxy_set_header Forwarded "";
proxy_set_header True-Client-IP "";
proxy_set_header X-Client-IP "";
proxy_set_header CF-Connecting-IP {client_ip};
proxy_set_header X-Real-IP {client_ip};
proxy_set_header X-Forwarded-For {client_ip};
proxy_set_header X-Sub2API-Origin-Auth "";
proxy_set_header X-Sub2API-Client-IP "";
proxy_set_header X-Sub2API-Ingress-Node-ID {node_header};
{token}
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection $sub2_upgrade;
proxy_connect_timeout 5s;
proxy_read_timeout 7200s;
proxy_send_timeout 7200s;
proxy_request_buffering off;
proxy_buffering off;
proxy_cache off;
proxy_intercept_errors off;
proxy_next_upstream off;
proxy_redirect off;
"""


def body(*lines):
    return "\n".join("    " + line for chunk in lines for line in chunk.rstrip().splitlines())


def location(path, *lines):
    return f"location {path} {{\n{body(*lines)}\n}}\n"


def application_locations(*lines):
    # Buffer only this finite JSON response so gzip does not flush on each
    # unbuffered upstream read. Real payloads at level 3 were larger than the
    # existing edge encoding; level 6 with buffering preserves that benefit.
    # Keep auth/forwarding and the ordinary streaming location unchanged.
    json_lines = tuple(chunk.replace("proxy_buffering off;", "proxy_buffering on;")
                       for chunk in lines)
    return location(
        "= /api/v1/admin/usage", *json_lines,
        "gzip on;", "gzip_types application/json;", "gzip_proxied any;",
        "gzip_vary on;", "gzip_min_length 1024;", "gzip_comp_level 6;",
    ) + location("/", *lines)


def vhost_guard(host):
    return f"open_file_cache off;\nif ($host != {host}) {{ return 421; }}\nif (-f {RUN}/maintenance) {{ return 503; }}"


def public_origin(node, port, peers):
    forward = (proxy(APP, "$sub2_public_client", OVH) if node == OVH else
               proxy(f"{peers[OVH][0]}:{port}", "$sub2_public_client", bind=peers[node][0]))
    guard = "if ($sub2_origin_allowed = 0) { return 403; }"
    forwarding = (application_locations(guard, forward) if node == OVH else
                  location("/", guard, forward))
    return (vhost_guard(ORIGIN[node]) + "\n" +
            location("= /health/ready", "if ($sub2_health_allowed = 0) { return 403; }", forward) +
            forwarding)


def private_listeners(port, peers):
    addresses = "\n".join(f"    {peers[node][0]}/32 {node};" for node in RELAYS)
    return f"""geo $realip_remote_addr $sub2_wg_ingress {{
    default '';
{addresses}
}}
server {{
    listen {peers[OVH][0]}:{port} default_server;
    server_name {HOST};
    client_max_body_size 256m;
{body(vhost_guard(HOST), application_locations("if ($sub2_wg_ingress = '') { return 403; }", proxy(APP, '$http_x_real_ip', '$sub2_wg_ingress')))}
}}
server {{
    listen {OPS} default_server;
    server_name _;
{body(location('= ' + RUNTIME_URI, proxy(APP, '$remote_addr', OVH)), location('/', 'return 404;'))}
}}
"""


def compose(network):
    gateway = str(next(network.hosts()))
    def mount(source, target, read_only=False):
        return {"type": "bind", "source": source, "target": target, "read_only": read_only,
                "bind": {"create_host_path": False}}

    def required(name):
        return "${" + name + ":?required}"

    return {
        "name": "sub2api-ovh",
        "networks": {"control": {"driver": "bridge", "ipam": {"config": [{"subnet": str(network), "gateway": gateway}]}}},
        "services": {
            "sub2api": {
                "container_name": "sub2api", "image": required("OVH_SUB2API_IMAGE"), "restart": "no",
                "security_opt": ["no-new-privileges:true"], "networks": ["control"],
                "ports": [{"host_ip": "127.0.0.1", "published": "8080", "target": 8080}],
                "env_file": [required("OVH_APP_ENV_FILE")],
                "environment": {
                    "AUTO_SETUP": "false", "INSTANCE_ROLE": "control", "INSTANCE_ID": OVH,
                    "SERVER_HOST": "0.0.0.0", "SERVER_PORT": "8080", "SERVER_TRUSTED_PROXIES": gateway,
                    "SERVER_TRUSTED_INGRESS_PEER": gateway, "SERVER_TRUSTED_INGRESS_TOKEN_FILE": "/run/secrets/sub2-ingress",
                    "DATABASE_DBNAME": "sub2api", "DATABASE_HOST": required("OVH_DATABASE_HOST"),
                    "REDIS_HOST": required("OVH_REDIS_HOST"),
                },
                "stop_grace_period": "120s",
                "volumes": [mount(required("OVH_APP_DATA"), "/app/data"),
                            mount(required("OVH_APP_BINARY"), "/app/sub2api", True),
                            mount(required("OVH_APP_RESOURCES"), "/app/resources", True),
                            mount(RUN + "/app-proxy.token", "/run/secrets/sub2-ingress", True)],
            },
            "postgres": {
                "container_name": "sub2api-ovh-postgres", "image": required("OVH_POSTGRES_IMAGE"), "restart": "no",
                "networks": ["control"], "profiles": ["target-data"],
                "env_file": [required("OVH_POSTGRES_ENV_FILE")],
                "volumes": [mount(required("OVH_POSTGRES_DATA"), "/var/lib/postgresql")],
            },
            "redis": {
                "container_name": "sub2api-ovh-redis", "image": required("OVH_REDIS_IMAGE"), "restart": "no",
                "networks": ["control"], "profiles": ["target-data"],
                "command": ["redis-server", "/run/redis-config/redis.conf"],
                "env_file": [required("OVH_REDIS_ENV_FILE")],
                "volumes": [mount(required("OVH_REDIS_DATA"), "/data"),
                            mount(required("OVH_REDIS_CONFIG_DIR"), "/run/redis-config")],
            },
        },
    }


def candidates(document):
    wg_port, http_port, network, peers = read_layout(document)
    files = {}
    for node in FLEET:
        files[f"{node}/wg-ovh.conf"] = wireguard(node, wg_port, peers)
        files[f"{node}/http-scope.conf"] = shared_nginx(peers)
        files[f"{node}/server-origin.inc"] = public_origin(node, http_port, peers)
    files[f"{OVH}/private-listeners.conf"] = private_listeners(http_port, peers)
    files[f"{OVH}/server-apex-legacy.inc"] = vhost_guard(HOST) + "\n" + application_locations(
        "if ($sub2_cf_peer = 0) { return 403; }", proxy(APP, "$http_cf_connecting_ip", OVH))
    files[f"{OVH}/server-runtime.inc"] = vhost_guard(CONTROL) + "\n" + location(
        "= " + RUNTIME_URI, "if ($sub2_cf_peer = 0) { return 403; }", proxy(APP, "$http_cf_connecting_ip", OVH)) + location("/", "return 404;")
    files[f"{OVH}/compose.json"] = json.dumps(compose(network), indent=2) + "\n"
    return files


def render(layout, output):
    document = json.loads(layout.read_text())
    files = candidates(document)
    output.mkdir(mode=0o700)
    for name, text in sorted(files.items()):
        path = output / name
        path.parent.mkdir(mode=0o700, exist_ok=True)
        path.write_text(text)
        path.chmod(0o600)
    manifest = {"schema": 1, "layout_sha256": hashlib.sha256(layout.read_bytes()).hexdigest(),
                "files": {name: hashlib.sha256(text.encode()).hexdigest() for name, text in sorted(files.items())}}
    path = output / "manifest.json"
    path.write_text(json.dumps(manifest, indent=2) + "\n")
    path.chmod(0o600)
    return {"status": "candidate-only", "output": str(output.resolve()), "files": len(files)}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("layout", type=Path)
    p.add_argument("output", type=Path)
    args = p.parse_args()
    try:
        print(json.dumps(render(args.layout, args.output)))
    except (ValueError, OSError, TypeError, KeyError) as exc:
        # Invalid input can include credentials mistakenly pasted into the layout.
        print(f"site configuration not rendered ({type(exc).__name__}); check the schema and use an empty destination",
              file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
