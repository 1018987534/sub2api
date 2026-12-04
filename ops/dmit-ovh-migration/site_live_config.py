"""Render a production Nginx overlay for the observed four hosts."""

import ipaddress
import re

from cloudflare import CONTROL, HOST
from site_config import APP, ORIGIN, OVH, RUN, RUNTIME_URI, body, candidates, location, proxy, read_layout


DMIT = 'dmit-us-01'
DOWNLOAD = 'downloads.xiaohondou.com'
DOWNLOAD_SNIPPET = '/etc/nginx/snippets/sub2api-client-downloads-static.conf'
MAIN = '/etc/nginx/nginx.conf'
SITES = '/etc/nginx/sites-enabled/'
INCLUDE = '/etc/nginx/conf.d/sub2api-ovh-migration.conf'
PORT = 18086
APP_TRANSFER = '/api/v1/client-downloads/transfer'
MANIFEST = '/downloads/clients/manifest.json'
ROOT = '/var/www/html'
FLAG_DIR = '/var/lib/sub2api-ingress'
QX_RELAY_SNIPPET = '/etc/nginx/snippets/qx-subscription-relay.conf'


def site_paths(node):
    extra = {DMIT: (HOST, CONTROL, DOWNLOAD), 'vmiss-us-01': (HOST,)}
    return [SITES + name for name in (ORIGIN[node], *extra.get(node, ()))]


def tls_block(text, host):
    blocks = list(re.finditer(r'^server\s*\{[^\n]*\n', text, re.M))
    if len(blocks) != 2 or text[blocks[1].end():].count(f'server_name {host};') != 1:
        raise ValueError('unexpected Nginx vhost layout')
    return text[:blocks[1].start()], blocks[1].group(), text[blocks[1].end():]


def replace_tls(text, host, content):
    prefix, opening, _ = tls_block(text, host)
    return prefix + opening + content.rstrip() + '\n}\n'


def origin_includes(text, node):
    """Retain the independently managed relay without importing private URLs."""
    if QX_RELAY_SNIPPET not in text:
        return []
    _, _, block = tls_block(text, ORIGIN[node])
    directive = f'include {QX_RELAY_SNIPPET};'
    if (node != 'vmiss-us-01' or text.count(QX_RELAY_SNIPPET) != 1 or
            not block.rstrip().endswith(f'\n    {directive}\n}}')):
        raise ValueError('unexpected Quantumult X relay include placement')
    return [directive]


def patch_tls(text, host, transform):
    prefix, opening, block = tls_block(text, host)
    return prefix + opening + transform(block)


def live_paths(text, run):
    return text.replace(RUN + '/', run + '/').replace(run + '/maintenance', f'{FLAG_DIR}/{run.rsplit("/", 1)[-1]}/maintenance')


def tls(name, certificate, snippets):
    return f'''    listen 443 ssl;
    listen [::]:443 ssl;
    server_name {name};
    ssl_certificate {certificate}/fullchain.pem;
    ssl_certificate_key {certificate}/privkey.pem;
    client_max_body_size 256m;
{body(*snippets)}'''


def default_server(name, cert, snippets):
    return f'''server {{
    listen 80;
    listen [::]:80;
    server_name {name};
    location ^~ /.well-known/acme-challenge/ {{ root {ROOT}; }}
    location / {{ return 308 https://{name}$request_uri; }}
}}
server {{
{tls(name, cert, snippets)}
}}
'''


def static_locations(dmit, ovh, gate, run):
    accept = f'if ({gate} = 0) {{ return 403; }}'
    return ''.join((
        location('= /logo.png', accept, f'alias {FLAG_DIR}/{run.rsplit("/", 1)[-1]}/site-logo.png;', 'default_type image/png;',
                 'add_header Cache-Control "public, max-age=300, must-revalidate";'),
        location('= ' + MANIFEST, accept, f'proxy_bind {ovh};', f'proxy_pass http://{dmit}:{PORT};',
                 f'proxy_set_header Host {HOST};', 'proxy_connect_timeout 5s;', 'proxy_read_timeout 10s;',
                 'proxy_next_upstream off;'),
        location('= /downloads/clients/fetch', accept, 'add_header Cache-Control "private, no-store" always;',
                 f'return 307 https://{DOWNLOAD}/downloads/clients/fetch;'),
        location('^~ /downloads/clients/releases/', accept, 'return 403;'),
        location('/downloads/clients/', accept, 'return 404;'),
    ))


def production(layout, node, original, run, networks):
    _, _, _, peers = read_layout(layout)
    ranked_layout = {**layout, 'relay_http_port': PORT}
    raw = candidates(ranked_layout)
    source, target = peers[DMIT][0], peers[OVH][0]
    origin = ORIGIN[node]
    guard = f'open_file_cache off;\nif (-f {FLAG_DIR}/{run.rsplit("/", 1)[-1]}/maintenance) {{ return 503; }}'
    scope = live_paths(raw[f'{node}/http-scope.conf'], run) + '''
map $sub2_cf_peer $sub2_legacy_client {
    default $remote_addr;
    1 $http_cf_connecting_ip;
}
map $sub2_wg_ingress $sub2_private_allowed {
    default 1;
    '' 0;
}
'''
    if node != OVH:
        scope = scope.split('map $sub2_wg_ingress', 1)[0]
    cf = [ipaddress.ip_network(row) for row in networks]
    if len(cf) < 10 or len(cf) > 80 or len(set(cf)) != len(cf) or not all(net.is_global for net in cf):
        raise ValueError('invalid Cloudflare peer inventory')
    support = {'cf-peer.geo': ''.join(f'{net} 1;\n' for net in cf) + '127.0.0.1/32 1;\n::1/128 1;\n'}
    slots = {path: patch_tls(original[path], path.removeprefix(SITES), lambda s: f'    {guard}\n' + s)
             for path in site_paths(node)}
    if node == DMIT:
        path = SITES + DOWNLOAD
        slots[path] = slots[path].replace(f'include {DOWNLOAD_SNIPPET};', f'include {run}/download-transfer.conf;')
    validate = slots.copy()
    if node == DMIT:
        support['download-transfer.conf'] = original[DOWNLOAD_SNIPPET]
        validate[SITES + DOWNLOAD] = validate[SITES + DOWNLOAD].replace(f'include {run}/download-transfer.conf;',
                                                                       f'include {DOWNLOAD_SNIPPET};')
    trusted_origin = live_paths(raw[f'{node}/server-origin.inc'], run)
    if node == OVH:
        trusted_origin += static_locations(source, target, '$sub2_origin_allowed', run)
    slots[SITES + origin] = replace_tls(original[SITES + origin], origin,
                                       tls(origin, '/etc/letsencrypt/live/' + origin,
                                           [trusted_origin, *origin_includes(original[SITES + origin], node)]))
    if node == DMIT:
        legacy = live_paths(proxy(f'{target}:{PORT}', '$sub2_legacy_client', bind=source), run)
        for name, count in ((HOST, 1), (CONTROL, 5)):
            path = SITES + name
            upstream = 'proxy_pass http://127.0.0.1:8080;'
            if slots[path].count(upstream) != count:
                raise ValueError('unexpected DMIT legacy upstream count')
            # Keep the existing TLS hosts, diagnostics, redirect and access rules until DNS caches expire.
            slots[path] = slots[path].replace(upstream, legacy)
        if original[DOWNLOAD_SNIPPET].count(f'proxy_pass http://{APP}{APP_TRANSFER};') != 1:
            raise ValueError('unexpected DMIT download transfer upstream')
        support['download-transfer.conf'] = original[DOWNLOAD_SNIPPET].replace(
            f'proxy_pass http://{APP}{APP_TRANSFER};',
            f'proxy_bind {source};\n    proxy_pass http://{target}:{PORT}{APP_TRANSFER};\n    proxy_next_upstream off;')
        scope += f'''
server {{
    listen {source}:{PORT};
    server_name {HOST};
    {guard}
    location = {MANIFEST} {{
        allow {target};
        deny all;
        root /srv/sub2api-public;
        default_type application/json;
        add_header Cache-Control "no-cache" always;
        add_header X-Content-Type-Options nosniff always;
        try_files $uri =404;
    }}
    location / {{ return 404; }}
}}
'''
    if node == 'vmiss-us-01':
        path = SITES + HOST
        # This legacy vhost is not the public DNS target. Retain its ACLs and fallback behavior.
        if slots[path].count(f'proxy_pass http://{APP};') != 1:
            raise ValueError('unexpected VMISS compatibility vhost')
        slots[path] = slots[path].replace(f'proxy_pass http://{APP};',
            live_paths(proxy(f'{target}:{PORT}', '$sub2_legacy_client', bind=peers[node][0]), run))
    if node == OVH:
        internal = live_paths(raw[f'{node}/private-listeners.conf'], run)
        anchor = f'    server_name {HOST};\n'
        if internal.count(anchor) != 1:
            raise ValueError('unexpected OVH private listener')
        internal = internal.replace(anchor, anchor + body(static_locations(source, target, '$sub2_private_allowed', run)) + '\n')
        # The map using $sub2_wg_ingress may be declared before its source geo.
        scope += internal + f'''
server {{
    listen {target}:{PORT};
    server_name {DOWNLOAD};
    {guard}
    location = {APP_TRANSFER} {{
        allow {source};
        deny all;
        proxy_pass http://{APP};
        proxy_http_version 1.1;
        proxy_set_header Host {DOWNLOAD};
        proxy_set_header X-Real-IP $http_x_real_ip;
        proxy_set_header X-Forwarded-For $http_x_real_ip;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header CF-Connecting-IP "";
        proxy_set_header Forwarded "";
        proxy_set_header X-Sub2API-Ingress-Node-ID {DMIT};
        include {run}/app-proxy-token.conf;
        proxy_ignore_headers X-Accel-Redirect;
        proxy_pass_header X-Accel-Redirect;
        proxy_connect_timeout 5s;
        proxy_read_timeout 15s;
        proxy_next_upstream off;
    }}
    location / {{ return 404; }}
}}
'''
        slots[SITES + HOST] = default_server(HOST, f'{run}/tls/{HOST}', [
            live_paths(raw[f'{node}/server-apex-legacy.inc'], run), static_locations(source, target, '$sub2_cf_peer', run),
        ])
        slots[SITES + CONTROL] = default_server(CONTROL, f'{run}/tls/{CONTROL}', [
            live_paths(raw[f'{node}/server-runtime.inc'], run),
        ])
    slots[INCLUDE] = scope
    return slots, validate, support
