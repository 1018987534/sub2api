"""Prepare and validate an isolated OVH migration candidate through pinned SSH."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import hashlib
import json
import os
from pathlib import Path
import shlex
import subprocess
import sys

import migrate
import site_config


HERE = Path(__file__).resolve().parent
HOST_SCRIPTS = (HERE / 'site_host.py', HERE / 'site_live_host.py')
OVH = site_config.OVH
DMIT = 'dmit-us-01'
WG_NET = '10.213.15.0/29'
DOCKER_NET = '172.30.189.0/28'
WG_PORT = 51829
RELAY_PORT = 18080
STAGE_TLS_PORT = 18443
STAGE_APP_PORT = 18082


def ssh_args(node, command):
    if node == OVH:
        root = os.environ.get('CODEX_SKILLS_ROOT') or migrate.local([
            'plutil', '-extract', 'skills', 'raw', '-o', '-',
            str(Path.home() / 'Library/Application Support/CDD Sync/paths.plist'),
        ])
        helper = Path(root) / 'pwd-xiaofanqie-login/scripts/ssh-login.mjs'
        return ['node', str(helper), 'run', migrate.NODES[node] + ':22', command]
    return ['ssh', '-T', '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes', '-o', 'UpdateHostKeys=no',
            '-o', 'IgnoreUnknown=UseKeychain', '-o', 'UseKeychain=no', '-o', 'PasswordAuthentication=no',
            '-o', 'KbdInteractiveAuthentication=no', '-o', 'ConnectTimeout=8', migrate.NODES[node], command]


def host(node, run_id, action, *args, timeout=110):
    command = 'sudo -n python3 -' if node == OVH else 'python3 -'
    script = '\n'.join(path.read_text() for path in HOST_SCRIPTS) + '\ninvoke(' + repr(json.dumps([action, run_id, *args])) + ')\n'
    result = subprocess.run(ssh_args(node, command), input=script, capture_output=True, text=True, timeout=timeout)
    if result.returncode:
        safe = next((line for line in result.stderr.splitlines() if line.startswith('SITE STOP: ')), '')
        raise migrate.Stop(f'{node} {action}: {safe or f"SSH exited {result.returncode}"}')
    return json.loads(result.stdout)


def batch(nodes, operation):
    with ThreadPoolExecutor(max_workers=len(nodes)) as pool:
        work = {node: pool.submit(operation, node) for node in nodes}
        return {node: task.result() for node, task in work.items()}


def verified_layout(run_id):
    def inventory(node):
        ports = [['t', STAGE_TLS_PORT]]
        if node == OVH:
            ports += [['t', RELAY_PORT], ['t', STAGE_APP_PORT], ['u', WG_PORT]]
        return host(node, run_id, 'host-plan', WG_NET, DOCKER_NET, ports, node)

    batch(site_config.FLEET, inventory)
    keys = batch(site_config.FLEET, lambda n: host(n, run_id, 'wg-identity')['public_key'])
    addresses = dict(zip(site_config.FLEET, range(2, 6))) | {OVH: 1}
    public = {node: target.rsplit('@', 1)[-1] for node, target in migrate.NODES.items()} | {DMIT: '179.255.105.184'}
    layout = {'schema': 1, 'wireguard_port': WG_PORT, 'relay_http_port': RELAY_PORT,
              'wg_network': WG_NET, 'docker_network': DOCKER_NET,
              'peers': {n: {'address': f'10.213.15.{addresses[n]}', 'public_ipv4': public[n], 'wg_public_key': keys[n]}
                        for n in site_config.FLEET}}
    site_config.read_layout(layout)
    return layout


def establish_links(run_id):
    layout = verified_layout(run_id)
    files = site_config.candidates(layout)
    peers = layout['peers']
    host(OVH, run_id, 'wg-install', files[f'{OVH}/wg-ovh.conf'], WG_PORT, peers[OVH]['public_ipv4'],
         [peers[n]['public_ipv4'] for n in site_config.RELAYS])
    batch(site_config.RELAYS, lambda n: host(n, run_id, 'wg-install', files[f'{n}/wg-ovh.conf'], WG_PORT,
                                            peers[OVH]['public_ipv4'], []))
    probes = batch(site_config.RELAYS, lambda n: host(n, run_id, 'wg-probe', peers[OVH]['address']))
    return {'layout': layout, 'probes': probes}


def start_data(run_id, credentials):
    source = host(DMIT, run_id, 'source-data-plan')
    host(OVH, run_id, 'candidate-images', source)
    host(DMIT, run_id, 'source-auth', credentials['postgres'], credentials['redis-repl'], source)
    host(OVH, run_id, 'target-data', source, DOCKER_NET, credentials['postgres'],
         credentials['redis-repl'], credentials['redis-target'])
    return {'source': source, 'credentials_verified': host(OVH, run_id, 'verify-data-access', source,
                                                              credentials['redis-repl'], credentials['redis-target'])}


def check_data(run_id, source):
    progress = host(OVH, run_id, 'target-finish', source)
    if not progress['postgres_running']:
        return progress
    source_health = migrate.ssh(DMIT, 'data', 'source')
    target_health = migrate.ssh(OVH, 'data', 'target')
    try:
        migrate.replica_pair(source_health, target_health)
    except migrate.Stop as reason:
        return {**progress, 'replicating': False, 'detail': str(reason)}
    return {**progress, 'replicating': True,
            'postgres_lag_bytes': max(0, migrate.lsn(source_health['postgres']['lsn']) - migrate.lsn(target_health['postgres']['lsn'])),
            'redis_lag_bytes': max(0, source_health['redis']['offset'] - target_health['redis']['offset'])}


def upload_artifact(run_id, name, source):
    migrate.require(name in ('sub2api', 'resources/model-pricing/model_prices_and_context_window.json'),
                    'unknown OVH artifact')
    with source.open('rb') as stream:
        checksum = hashlib.file_digest(stream, 'sha256').hexdigest()
    place = f'/etc/sub2api-migration/staged/{run_id}/{name}'
    receiver = '''set -eu
target="$1"
checksum="$2"
mkdir -m 0755 -p "$(dirname "$target")"
tmp=$(mktemp "${target}.XXXXXXXX")
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
test "$(sha256sum "$tmp" | cut -d ' ' -f1)" = "$checksum"
chmod 0755 "$tmp"
mv -f "$tmp" "$target"
'''
    command = shlex.join(['sudo', '-n', 'sh', '-c', receiver, 'artifact', place, checksum])
    with source.open('rb') as stream:
        result = subprocess.run(ssh_args(OVH, command), stdin=stream, capture_output=True, timeout=180)
    migrate.require(result.returncode == 0, f'OVH artifact transfer failed for {name}')
    return checksum


def stage_ingress(run_id, layout, source, binary, sha):
    # Keep TLS material and origin credentials in the authenticated transfer process.
    secrets = host(OVH, run_id, 'staging-secrets')
    names = ['xiaohondou.com', 'control-origin.xiaohondou.com']
    tls = host(OVH, run_id, 'receive-tls', host(DMIT, run_id, 'tls-bundle', names))
    package = migrate.REPO / 'backend/resources/model-pricing/model_prices_and_context_window.json'
    app = host(OVH, run_id, 'stage-app', sha, upload_artifact(run_id, 'sub2api', binary),
               upload_artifact(run_id, 'resources/model-pricing/model_prices_and_context_window.json', package),
               source, secrets['proxy'], timeout=150)
    files = site_config.candidates(layout)
    def nginx(node):
        local_files = {key.split('/', 1)[1]: value for key, value in files.items()
                       if key.startswith(node + '/') and not key.endswith(('/wg-ovh.conf','/compose.json'))}
        return host(node, run_id, 'stage-nginx', node, local_files, secrets['origin'], secrets['proxy'])
    batch(site_config.FLEET, nginx)
    proof = batch(site_config.FLEET, lambda n: host(n, run_id, 'ingress-probe', n, secrets['origin']))
    return {'tls': tls, 'app': app, 'ingress': proof}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('action', choices=('links', 'start-data', 'check-data', 'direct-data-plan', 'ingress'))
    p.add_argument('--run-id', required=True)
    p.add_argument('--execute', action='store_true')
    p.add_argument('--binary', type=Path)
    p.add_argument('--commit')
    args = p.parse_args()
    if not args.execute:
        p.error('candidate actions require --execute')
    if args.action == 'links':
        output = establish_links(args.run_id)
    elif args.action == 'direct-data-plan':
        output = host(DMIT, args.run_id, 'source-data-plan')
    elif args.action == 'ingress':
        migrate.require(args.binary and args.commit, 'ingress requires the reviewed binary and its source commit')
        payload = json.load(sys.stdin)
        output = stage_ingress(args.run_id, payload['layout'], payload['source'], args.binary, args.commit)
    else:
        payload = json.load(sys.stdin)
        output = start_data(args.run_id, payload) if args.action == 'start-data' else check_data(args.run_id, payload)
    print(json.dumps(output))


if __name__ == '__main__':
    os.umask(0o077)
    try:
        main()
    except (migrate.Stop, ValueError, KeyError, OSError, subprocess.SubprocessError) as exc:
        print('STOP: ' + (str(exc) if isinstance(exc, migrate.Stop) else type(exc).__name__), file=sys.stderr)
        sys.exit(1)
