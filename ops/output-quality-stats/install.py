#!/usr/bin/env python3
"""Existing control host only. prepare reads aggregate.py from stdin.
No app restart, model calls or business database writes.
"""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import subprocess
import sys


def run(*command):
    return subprocess.check_output(command, text=True).strip()


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('action', choices=['prepare', 'enable', 'status'])
    args = p.parse_args()
    if os.geteuid() != 0:
        raise SystemExit('root required for existing Docker control-host access')
    active = json.loads(Path('/etc/sub2api-releases/active.json').read_text())
    app = json.loads(run('docker', 'inspect', active['name']))[0]
    env = dict(v.split('=', 1) for v in app['Config']['Env'] if '=' in v)
    data = Path(next(m['Source'] for m in app['Mounts'] if m['Destination'] == '/app/data'))
    root = data / 'private' / 'output-quality'
    for path in (data / 'private', root, root / 'instances', root / 'health'):
        if path.is_symlink():
            raise SystemExit('symlink telemetry target rejected')
    uid, gid = map(int, (app['Config'].get('User') or '1000:1000').split(':'))
    if args.action == 'prepare':
        source = sys.stdin.buffer.read(128 * 1024)
        if len(source) >= 128 * 1024:
            raise SystemExit('source budget exceeded')
        compile(source, 'aggregate.py', 'exec')
        directory = Path('/opt/sub2api-output-quality-stats')
        directory.mkdir(mode=0o755, exist_ok=True)
        (directory / 'aggregate.py').write_bytes(source)
        (directory / 'aggregate.py').chmod(0o755)
        for path in (data / 'private', root, root / 'instances', root / 'health'):
            path.mkdir(mode=0o700, exist_ok=True)
            path.chmod(0o700)
            os.chown(path, uid, gid)
        control = root / 'control.json'
        if not control.exists():
            control.write_text(json.dumps(dict(version=1, enabled=True, enabled_since=datetime.now(timezone.utc).isoformat())) + '\n')
            control.chmod(0o600)
            os.chown(control, uid, gid)
        state = Path('/var/lib/sub2api-output-quality-stats')
        state.mkdir(mode=0o700, exist_ok=True)
        service = '''[Unit]
Description=GPT-group output quality read-only statistics
After=docker.service
[Service]
Type=oneshot
ExecStart=/usr/bin/python3 /opt/sub2api-output-quality-stats/aggregate.py --root {root} --database {database} --timezone {tz}
Nice=10
CPUWeight=10
IOWeight=10
CPUQuota=20%
MemoryMax=256M
TimeoutStartSec=45
NoNewPrivileges=true
PrivateTmp=true
PrivateNetwork=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths={root} /var/lib/sub2api-output-quality-stats
'''.format(root=root, database=env.get('DATABASE_DBNAME', 'sub2api'), tz=env.get('TZ', 'Asia/Shanghai'))
        if any('\n' in str(v) or ' ' in str(v) for v in (root, env.get('DATABASE_DBNAME', 'sub2api'), env.get('TZ', 'Asia/Shanghai'))):
            raise SystemExit('unsafe unit argument')
        Path('/etc/systemd/system/sub2api-output-quality-stats.service').write_text(service)
        Path('/etc/systemd/system/sub2api-output-quality-stats.timer').write_text('''[Unit]
Description=Refresh GPT-group output quality statistics every minute
[Timer]
OnBootSec=30s
OnUnitActiveSec=60s
AccuracySec=5s
[Install]
WantedBy=timers.target
''')
        subprocess.run(['systemctl', 'daemon-reload'], check=True)
        print(json.dumps(dict(prepared=True, root=str(root), active_commit=active['commit'], account_mutations=False)))
    elif args.action == 'enable':
        subprocess.run(['systemctl', 'enable', '--now', 'sub2api-output-quality-stats.timer'], check=True)
        subprocess.run(['systemctl', 'start', 'sub2api-output-quality-stats.service'], check=True)
        print(run('systemctl', 'show', 'sub2api-output-quality-stats.service', '-p', 'Result', '-p', 'ExecMainStatus'))
    else:
        print(run('systemctl', 'show', 'sub2api-output-quality-stats.timer', '-p', 'ActiveState', '-p', 'NextElapseUSecMonotonic'))
        print(run('systemctl', 'show', 'sub2api-output-quality-stats.service', '-p', 'Result', '-p', 'ExecMainStatus'))
        snapshot = root / 'snapshot.json'
        if snapshot.exists():
            s = json.loads(snapshot.read_text())
            print(json.dumps({k: s.get(k) for k in ('status', 'scope', 'date', 'updated_at', 'total_calls', 'blank_calls', 'observed_calls', 'unmatched_blank_calls')}, ensure_ascii=False))


if __name__ == '__main__':
    main()
