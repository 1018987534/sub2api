#!/usr/bin/env python3
"""Prepare the existing candidate and execute the reviewed site phases."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import time

import cloudflare as cf
import migrate as m
import site_config as config
import site_live_config as render
import site_stage as stage


OVH, DMIT = m.TARGET_NODE, m.SOURCE_NODE
FLEET = config.FLEET
RUN_DIR = '/etc/sub2api-migration/staged'
RUNTIME_PATH = '/api/v1/gateway-routing/runtime'


def read(path):
    return json.loads(path.read_text())


def save(path, data):
    temporary = path.with_name(f'.{path.name}.{os.getpid()}.tmp')
    fd = os.open(temporary, os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_WRONLY, 0o600)
    try:
        with os.fdopen(fd, 'w') as stream:
            json.dump(data, stream, sort_keys=True, indent=2)
            stream.write('\n')
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        temporary.unlink(missing_ok=True)


def prepare(args):
    folder = args.directory.resolve(strict=True)
    m.require(folder.stat().st_uid == os.getuid() and not folder.stat().st_mode & 0o077,
              'candidate metadata directory must be private to the operator')
    run_id = (folder / 'run-id').read_text().strip()
    m.require(re.fullmatch(r'[a-f0-9]{32}', run_id) and re.fullmatch(r'[0-9a-f]{40}', args.commit),
              'invalid preparation run or release revision')
    journal = folder / 'state' / 'journal.json'
    if journal.is_file():
        recorded = read(journal)
        m.require(recorded['run_id'] == run_id and recorded['phase'] in ('baseline', 'staged') and
                  recorded['pending'] in (None, 'stage'), 'production handoff has begun; keep the reviewed candidate pinned')
    links, source, worker = (read(folder / file) for file in ('links.json', 'source.json', 'worker.json'))
    layout = links['layout']
    config.read_layout(layout)
    m.require(set(links['probes']) == set(config.RELAYS) and worker['baseline_unchanged'] and worker['vault_readback'] and
              read(folder / 'data.json')['vault_readback'], 'candidate links and verified credentials are required')
    edge = cf.Edge()
    baseline = m.inventory(check_edge=True)
    edge.check_candidate(worker['candidate'])
    m.require(baseline['edge']['version'] == worker['active'] and worker['active'] != worker['candidate'],
              'inactive Worker candidate or active deployment changed')
    result = stage.check_data(run_id, source)
    m.require(result.get('replicating'), 'the existing OVH replicas must currently stream from DMIT')
    app_marker = stage.host(DMIT, run_id, 'live-data-marker', 'source')
    binary_sha = m.file_hash(args.binary)
    isolated = read(folder / 'ingress.json')
    if args.refresh_ingress or isolated['app']['commit'] != args.commit:
        isolated = stage.stage_ingress(run_id, layout, source, args.binary, args.commit)
        save(folder / 'ingress.json', isolated)
    m.require(set(isolated['ingress']) == set(FLEET), 'four isolated ingress results are required')
    apps = {node: result['app'] for node, result in baseline['nodes'].items()}
    credentials = stage.host(OVH, run_id, 'staging-secrets')
    source_app = stage.host(DMIT, run_id, 'live-source-app-payload', apps[DMIT]['id'])
    tls = stage.host(OVH, run_id, 'live-accept-app-state', source_app, binary_sha, args.commit, 'stage')
    data_access = stage.host(OVH, run_id, 'live-verify-app-auth', source_app['app']['DATABASE_USER'],
                             source_app['app']['DATABASE_PASSWORD'])
    del source_app
    cloudflare_networks = edge.api('GET', '/ips')
    ranges = cloudflare_networks['ipv4_cidrs'] + cloudflare_networks['ipv6_cidrs']
    prefix = f'{RUN_DIR}/{run_id}'

    def nginx(node):
        files = stage.host(node, run_id, 'live-nginx-input', node)
        hashes = {name: hashlib.sha256(value.encode()).hexdigest() for name, value in files.items()}
        planned, paused, support = render.production(layout, node, files, prefix, ranges)
        return stage.host(node, run_id, 'live-stage-nginx', node, hashes, planned, paused, support,
                          credentials['origin'], credentials['proxy'])

    nginx_results = stage.batch(FLEET, nginx)
    wireguard = stage.batch(FLEET, lambda n: stage.host(n, run_id, 'live-enable-wireguard',
                            layout['peers'][OVH]['address'] if n != OVH else ''))
    target = m.ssh(OVH, 'data', 'target')
    current_source = m.ssh(DMIT, 'data', 'source')
    m.replica_pair(current_source, target)
    m.require(m.identities(current_source) == m.identities(baseline['data']) and edge.snapshot() == baseline['edge'],
              'production authority or edge drifted during staging')
    proof = {'run_id': run_id, 'commit': args.commit, 'binary_sha': binary_sha, 'data': source, 'edge': baseline['edge'],
             'source_ids': m.identities(current_source), 'target_ids': m.identities(target), 'apps': apps, 'tls': tls,
             'nginx': nginx_results, 'wireguard': wireguard, 'data_access': data_access, 'worker_version': worker['candidate'], 'replication': result,
             'schema_257_present': app_marker['ingress_schema']}
    candidate = folder / 'release-candidate.json'
    save(candidate, proof)
    hook = folder / 'site-hook'
    wrapper = '#!/bin/sh\nexec python3 -B ' + shlex.quote(str(Path(__file__).resolve())) + ' run "$@"\n'
    m.require(not hook.is_symlink(), 'unexpected profile hook symlink')
    hook.write_text(wrapper)
    hook.chmod(0o700)
    save(folder / 'profile.json', {'schema': 2, 'hook': str(hook), 'release_commit': args.commit, 'candidate': str(candidate)})
    return {'run_id': run_id, 'commit': args.commit, 'replication': result, 'tls': tls, 'nginx': len(nginx_results),
            'candidate_worker': worker['candidate'], 'schema_257_present': proof['schema_257_present'],
            'edge_baseline_intact': True, 'postgres_app_auth': data_access['postgres_app_auth'], 'profile': str(folder / 'profile.json')}


class Site:
    def __init__(self):
        self.candidate = read(Path(os.environ['SUB2API_MIGRATION_CANDIDATE']))
        self.run_id = self.candidate['run_id']
        directory = Path(os.environ['SUB2API_MIGRATION_STATE'])
        self.journal = read(directory / 'journal.json')
        self.path = directory / 'site-progress.json'
        self.progress = read(self.path) if self.path.is_file() else {}
        self.sha = self.candidate['commit']
        m.require(self.run_id == os.environ['SUB2API_MIGRATION_RUN_ID'] == self.journal['run_id'] and
                  self.sha == os.environ['SUB2API_MIGRATION_COMMIT'], 'run, release or journal mismatch')

    def record(self, **data):
        self.progress.update(data)
        save(self.path, self.progress)

    def host(self, node, action, *args, timeout=110):
        return stage.host(node, self.run_id, action, *args, timeout=timeout)

    def bundle(self, node, action, *args):
        return self.host(node, action, self.candidate['nginx'][node]['bundle_sha'], *args)

    def apps(self, node):
        return self.candidate['apps'][node]

    def stage(self):
        statuses = stage.batch(FLEET, lambda n: self.bundle(n, 'live-nginx-view'))
        m.require(all(r['original'] and not r['maintenance'] for r in statuses.values()), 'the Nginx baseline is not live')
        m.require(stage.check_data(self.run_id, self.candidate['data']).get('replicating'), 'OVH replica pairing is unverified')
        return {'worker_version': self.candidate['worker_version']}

    def gate(self, paused):
        statuses = stage.batch(FLEET, lambda n: self.bundle(n, 'live-gate', paused))
        m.require(all(r['maintenance'] is paused for r in statuses.values()), 'site maintenance marker readback differs')

    def drain(self, nodes):
        stage.batch(nodes, lambda n: self.host(n, 'live-drain-app', self.apps(n)['id'], 'wait', timeout=230))
        stage.batch(nodes, lambda n: self.host(n, 'live-drain-app', self.apps(n)['id'], 'stop', timeout=185))

    def start_app(self, mode):
        proof = self.host(OVH, 'live-start-app', self.apps(OVH)['id'], self.sha, self.candidate['binary_sha'], mode, timeout=155)
        self.record(control_id=proof['id'], authority=mode)
        m.require(proof['app_ready'] and proof['authority'] == mode, 'the selected OVH app mode is unready')

    def switch_origins(self):
        if self.progress.get('origins_reopened'):
            self.resume()
            return self.verify_origins()
        self.gate(True)
        if not self.progress.get('app_handoff'):
            current = stage.batch(FLEET, lambda n: self.bundle(n, 'live-nginx-view'))
            for n, view in current.items():
                if view['original']:
                    self.bundle(n, 'live-install-nginx', 'paused')
            self.require_maintenance_entry()
            self.drain(FLEET)
            payload = self.host(DMIT, 'live-source-app-payload', self.apps(DMIT)['id'])
            self.host(OVH, 'live-accept-app-state', payload, self.candidate['binary_sha'], self.sha, 'switch')
            self.record(app_handoff=True)
        self.start_app('source')
        stage.batch(FLEET, lambda n: self.bundle(n, 'live-install-nginx', 'live'))
        self.require_maintenance_entry(all_live=True)
        self.record(origins_reopened=True)
        self.resume()
        return self.verify_origins()

    def require_maintenance_entry(self, all_live=False):
        states = stage.batch(FLEET, lambda n: self.bundle(n, 'live-nginx-view'))
        m.require(all(r['maintenance'] and r['guarded'] and (not all_live or r['all_live']) for r in states.values()),
                  'not all four ingress configurations are guarded by the maintenance marker')
        probes = stage.batch(FLEET, lambda n: self.host(n, 'live-https-probe', config.ORIGIN[n], '/health/ready', 'loopback'))
        m.require(all(r['status'] == 503 for r in probes.values()), 'maintenance did not reach a production TLS listener')
        dmit = self.host(DMIT, 'live-https-probe', cf.HOST, '/api/v1/settings/public', 'loopback')
        download = self.host(DMIT, 'live-https-probe', render.DOWNLOAD, '/downloads/clients/fetch', 'loopback')
        m.require(dmit['status'] == download['status'] == 503, 'maintenance did not reach default entry and download')

    def check_origin_rollback(self):
        m.require(not self.progress.get('origins_reopened'), 'original app volume may be stale after OVH served traffic')

    def verify_maintenance_entry(self):
        self.check_origin_rollback()
        self.gate(True)
        for n in FLEET:
            if self.bundle(n, 'live-nginx-view')['original']:
                self.bundle(n, 'live-install-nginx', 'paused')
        self.require_maintenance_entry()

    def restore_origins(self):
        # All old containers and their original data mounts remain available.
        self.require_maintenance_entry()
        current = self.host(OVH, 'live-app-view')
        if current['present'] and current['managed'] and current['state'] == 'running':
            self.drain((OVH,))
        order = (DMIT, OVH, 'vmiss-us-01', 'vmiss-us-02')
        for n in order:
            self.host(n, 'live-restart-original', self.apps(n)['id'], self.apps(n)['restart'], n)
        for n in order:
            self.bundle(n, 'live-install-nginx', 'original')
        self.gate(False)
        for n in FLEET:
            m.require(m.ssh(n, 'inventory', n)['ready']['status'] == 'ready', f'{n} did not recover its original readiness')

    def probe(self, node, hostname, path, network='loopback', credential=''):
        return self.host(node, 'live-https-probe', hostname, path, network, credential)

    def verify_origins(self):
        statuses = stage.batch(FLEET, lambda n: self.bundle(n, 'live-nginx-view'))
        m.require(all(r['all_live'] and not r['maintenance'] for r in statuses.values()), 'production ingress installation differs')
        edge_secret = self.host(OVH, 'staging-secrets')['origin']

        def origin(n):
            url = config.ORIGIN[n]
            page = self.probe(n, url, '/admin/settings?migration_verify=1', credential=edge_secret)
            m.require(page['status'] == 200 and 'asset' in page, f'{n} did not route the admin page to OVH')
            m.require(self.probe(n, url, page['asset'], credential=edge_secret)['status'] == 200, f'{n} frontend asset failed')
            health = self.probe(n, url, '/health/ready', credential=edge_secret)
            m.require(health.get('ready') and health.get('instance') == OVH, f'{n} did not reach OVH control')
            m.require(self.probe(n, url, '/v1/models', credential=edge_secret)['status'] == 401 and
                      self.probe(n, url, '/admin/settings')['status'] == 403, f'{n} origin auth contract failed')

        stage.batch(FLEET, origin)
        self.verify_legacy_origins()

    def verify_legacy_origins(self):
        m.require(self.probe(DMIT, cf.HOST, '/api/v1/settings/public').get('success'), 'DMIT legacy apex does not reach OVH')
        m.require(self.probe(OVH, cf.HOST, '/api/v1/settings/public').get('success'), 'OVH default apex does not reach OVH control')
        m.require(self.probe(OVH, cf.CONTROL, RUNTIME_PATH, credential='runtime').get('success') and
                  self.probe(OVH, cf.CONTROL, RUNTIME_PATH)['status'] in (401, 403), 'OVH control runtime authentication failed')
        m.require(self.probe(DMIT, render.DOWNLOAD, '/downloads/clients/fetch').get('requires_ticket'),
                  'legacy download ticket check is not connected')

    def verify_dns_origins(self):
        deadline = time.monotonic() + 90
        while time.monotonic() < deadline:
            state = self.probe(OVH, cf.CONTROL, RUNTIME_PATH, 'resolved', 'runtime')
            if state['ray'] and state.get('success'):
                return
            time.sleep(3)
        raise m.Stop('proxied control origin runtime did not become ready')

    def verify_public(self):
        targets = {'/admin/settings': 200, '/api/v1/settings/public': 200, '/v1/models': 401,
                   '/logo.png': 200, render.MANIFEST: 200}
        for path, code in targets.items():
            result = self.probe(OVH, cf.HOST, path, 'resolved')
            m.require(result['status'] == code and result['ray'], f'public probe {path} returned {result["status"]}')
        self.verify_dns_origins()

    def verify_legacy_public(self):
        for path, code in (('/admin/settings', 200), ('/api/v1/settings/public', 200), ('/v1/models', 401)):
            result = self.probe(OVH, cf.HOST, path, 'resolved')
            m.require(result['status'] == code and result['ray'], f'legacy public probe failed on {path}')

    def freeze(self):
        self.gate(True)
        self.require_maintenance_entry(all_live=True)
        self.drain((OVH,))
        self.host(DMIT, 'live-storage-admissions', self.candidate['source_ids'], 'freeze')
        self.record(frozen_data=self.host(DMIT, 'live-data-marker', 'source'))
        self.verify_maintenance()

    def verify_maintenance(self):
        self.require_maintenance_entry(all_live=True)
        self.host(DMIT, 'live-storage-admissions', self.candidate['source_ids'], 'verify')

    def verify_data_gate(self):
        self.gate(True)
        self.require_maintenance_entry(all_live=True)

    def attach_local_data(self):
        target = self.host(OVH, 'live-data-marker', 'target')
        m.require(all(target[key] >= self.progress['frozen_data'][key] for key in ('last_usage', 'last_payment')),
                  'OVH data high-water marks precede the write freeze')
        self.start_app('target')

    def attach_source_data(self):
        self.host(DMIT, 'live-storage-admissions', self.candidate['source_ids'], 'open')
        self.start_app('source')

    def verify_data(self):
        marker = self.host(OVH, 'live-data-marker', 'target')
        m.require(marker['ingress_schema'] and self.progress['authority'] == 'target',
                  'updated usage audit schema or authority not verified')

    def resume(self):
        m.require(self.progress.get('control_id'), 'OVH control identity was not recorded')
        self.host(OVH, 'live-enable-restart', self.progress['control_id'])
        self.gate(False)

    def finalize(self):
        self.verify_origins()
        self.verify_data()
        # Acceptance record; storage destruction and unrelated service changes are outside this operation.
        self.record(finalized=True)


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('mode', choices=('prepare', 'run'))
    ap.add_argument('phase', nargs='?')
    ap.add_argument('--directory', type=Path)
    ap.add_argument('--binary', type=Path)
    ap.add_argument('--commit')
    ap.add_argument('--refresh-ingress', action='store_true')
    args = ap.parse_args()
    if args.mode == 'prepare':
        m.require(args.directory and args.binary and args.commit, 'prepare requires a candidate directory, binary and release revision')
        with m.Journal(str(args.directory.resolve(strict=True) / 'state')):
            print(json.dumps(prepare(args)))
        return
    site = Site()
    allowed = {'stage', 'switch-origins', 'verify-origins', 'verify-dns-origins', 'verify-public', 'freeze',
               'verify-maintenance', 'verify-data-gate', 'attach-local-data', 'attach-source-data', 'verify-data', 'resume',
               'verify-legacy-origins', 'verify-legacy-public', 'finalize', 'check-origin-rollback',
               'verify-maintenance-entry', 'restore-origins'}
    m.require(args.phase in allowed, 'unknown site phase')
    result = getattr(site, args.phase.replace('-', '_'))()
    print(json.dumps({'ok': True, 'phase': args.phase, 'run_id': site.run_id, **(result or {})}))


if __name__ == '__main__':
    os.umask(0o077)
    try:
        main()
    except (m.Stop, cf.Stop, OSError, KeyError, ValueError, TypeError, subprocess.SubprocessError) as exc:
        print('SITE STOP: ' + (str(exc) if isinstance(exc, (m.Stop, cf.Stop)) else type(exc).__name__), file=sys.stderr)
        sys.exit(1)
