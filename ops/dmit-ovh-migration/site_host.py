"""Fixed operations for the dedicated OVH candidate and its source replication access."""

from contextlib import closing
import base64
import hashlib
import hmac
from http.client import HTTPSConnection
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import ssl
import subprocess
import time


ROOT = Path('/etc/sub2api-migration')
STAGING = ROOT / 'staged'
STORE = Path('/opt/sub2api-ovh-migration')
WG = 'wg-ovh'
PG = 'sub2api-migration-postgres'
REDIS = 'sub2api-migration-redis'
TARGET_PG = 'sub2api-ovh-postgres'
TARGET_REDIS = 'sub2api-ovh-redis'
ROLE = 'sub2api_ovh_repl'
DMIT_DATA = '10.20.0.1'
OVH_DATA = '10.20.3.2'
NETWORK = 'sub2api-ovh-control'
SAFE_TOKEN = re.compile(r'[a-f0-9]{64}\Z')
ACTIONS = {}


class Stop(RuntimeError):
    pass


def require(condition, reason):
    if not condition:
        raise Stop(reason)


def run(*cmd, data=None, timeout=30, ok=(0,)):
    p = subprocess.run(cmd, input=data, text=True, capture_output=True, timeout=timeout)
    require(p.returncode in ok, f'{cmd[0]} {cmd[1] if len(cmd) > 1 else ""} returned {p.returncode}')
    return p.stdout.strip()


def get(*cmd):
    p = subprocess.run(cmd, capture_output=True, text=True, timeout=12)
    return p.stdout.strip() if p.returncode == 0 else ''


def atomic(path, value, mode=0o600, owner=None):
    path = Path(path)
    require(not path.is_symlink(), f'unexpected symlink {path.name}')
    path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    tmp = path.with_name(f'.{path.name}.{os.getpid()}.tmp')
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, mode)
    try:
        with os.fdopen(fd, 'wb') as stream:
            stream.write(value.encode() if isinstance(value, str) else value)
            stream.flush()
            os.fchmod(stream.fileno(), mode)
            os.fsync(stream.fileno())
        if owner:
            os.chown(tmp, *owner)
        os.replace(tmp, path)
    finally:
        tmp.unlink(missing_ok=True)


def token(value):
    require(isinstance(value, str) and SAFE_TOKEN.fullmatch(value), 'invalid migration token format')
    return value


def scram(password):
    salt = os.urandom(16)
    key = hashlib.pbkdf2_hmac('sha256', password.encode(), salt, 4096)
    client = hmac.digest(key, b'Client Key', 'sha256')
    server = hmac.digest(key, b'Server Key', 'sha256')
    encoded = lambda value: base64.b64encode(value).decode('ascii')
    return f'SCRAM-SHA-256$4096:{encoded(salt)}${encoded(hashlib.sha256(client).digest())}:{encoded(server)}'


def digest(path):
    with Path(path).open('rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


def docker(name):
    text = get('docker', 'inspect', '--type', 'container', name)
    return json.loads(text)[0] if text else None


def env(container):
    return dict(row.split('=', 1) for row in container['Config']['Env'] if '=' in row)


def labelled(name, run_id):
    container = docker(name)
    if container:
        require(container['Config']['Labels'].get('org.xiaohondou.migration') == run_id,
                f'{name} belongs to another operation')
    return container


def action(function):
    ACTIONS[function.__name__.replace('_', '-')] = function
    return function


def host_dir(run_id):
    require(re.fullmatch(r'[a-f0-9]{32}', run_id) is not None, 'invalid migration run id')
    folder = STAGING / run_id
    folder.mkdir(mode=0o700, parents=True, exist_ok=True)
    require(not folder.is_symlink() and folder.stat().st_uid == 0 and not folder.stat().st_mode & 0o077,
            'unsafe migration directory')
    return folder


@action
def host_plan(run_id, wg_network, docker_network, ports, expected_node):
    live = docker('sub2api')
    require(live and live['State']['Running'] and env(live).get('INSTANCE_ID') == expected_node,
            'unexpected live container')
    routes = json.loads(run('ip', '-j', '-4', 'route'))
    own_wg = (Path('/etc/wireguard') / (WG + '.conf')).is_file() and (STAGING / run_id / 'wg-owner').is_file()
    for row in routes:
        if row['dst'] == 'default' or (row.get('dev') == WG and own_wg):
            continue
        active = ipaddress.IPv4Network(row['dst'], strict=False)
        if row.get('dev') == 'br-' + get('docker', 'network', 'inspect', '--format', '{{.Id}}', NETWORK)[:12]:
            continue
        require(not active.overlaps(ipaddress.IPv4Network(wg_network)) and
                not active.overlaps(ipaddress.IPv4Network(docker_network)), f'{expected_node}: subnet collision')
    for proto, port in ports:
        occupied = get('ss', '-Hln' + proto, 'sport', '=', str(port))
        if occupied and own_wg:
            if proto == 'u' and port == 51829:
                continue
            if 'nginx' in get('ss', '-Hlnp' + proto, 'sport', '=', str(port)) and (STAGING / run_id / 'nginx.pid').exists():
                continue
            if port == 18082 and labelled('sub2api-ovh-candidate', run_id):
                continue
        require(not occupied, f'{expected_node}: reserved {proto} port {port} occupied')
    return {'image': live['Image']}


@action
def wg_identity(run_id):
    folder = host_dir(run_id)
    key = folder / 'wg-private.key'
    if not key.exists():
        require(not (Path('/etc/wireguard') / (WG + '.conf')).exists() and not get('ip', 'link', 'show', 'dev', WG),
                'migration WireGuard interface exists without this run')
        atomic(key, run('wg', 'genkey') + '\n')
        atomic(folder / 'wg-owner', run_id)
    require((folder / 'wg-owner').read_text() == run_id and key.is_file() and not key.stat().st_mode & 0o077,
            'unowned WireGuard identity')
    return {'public_key': run('wg', 'pubkey', data=key.read_text())}


@action
def wg_install(run_id, config, udp_port, ovh_ip, allowed_ips):
    folder = host_dir(run_id)
    require((folder / 'wg-owner').read_text() == run_id, 'WireGuard run mismatch')
    key = folder / 'wg-private.key'
    target = Path('/etc/wireguard') / (WG + '.conf')
    config = config.replace(str(ROOT / 'wg-private.key'), str(key))
    if allowed_ips:
        target_ip = str(ipaddress.IPv4Address(ovh_ip))
        port = int(udp_port)
        require(1024 <= port <= 65535 and shutil.which('ip6tables'), 'unsupported WireGuard firewall runtime')
        addresses = [str(ipaddress.IPv4Address(s)) for s in allowed_ips]
        chain = 'SUB2_OVH_WG'
        rules = '\n'.join(f'iptables -w -A {chain} -s {a}/32 -j ACCEPT' for a in addresses)
        # Install the gate before the interface binds. Keep rule changes scoped to the dedicated port.
        up = folder / 'wg-fence-up'
        down = folder / 'wg-fence-down'
        jump4 = f'-p udp -d {target_ip} --dport {port} -m comment --comment sub2api-ovh-migration -j {chain}'
        jump6 = f'-p udp --dport {port} -m comment --comment sub2api-ovh-migration -j DROP'
        atomic(up, f'''#!/bin/sh
set -eu
iptables -w -N {chain}
{rules}
iptables -w -A {chain} -j DROP
iptables -w -I INPUT 1 {jump4}
ip6tables -w -I INPUT 1 {jump6}
''', 0o700)
        atomic(down, f'''#!/bin/sh
iptables -w -D INPUT {jump4} 2>/dev/null || true
ip6tables -w -D INPUT {jump6} 2>/dev/null || true
iptables -w -F {chain} 2>/dev/null || true
iptables -w -X {chain} 2>/dev/null || true
''', 0o700)
        config = config.replace('[Interface]\n', f'[Interface]\nPreUp = {up}\nPostDown = {down}\n', 1)
    if target.exists():
        require(target.read_text() == config, 'WireGuard config drifted')
    else:
        atomic(target, config)
    if get('systemctl', 'is-active', 'wg-quick@' + WG) != 'active':
        try:
            run('systemctl', 'start', 'wg-quick@' + WG)
        except Stop:
            if allowed_ips and not get('ip', 'link', 'show', 'dev', WG):
                run(str(folder / 'wg-fence-down'))
            raise
    require(bool(get('wg', 'show', WG, 'public-key')), 'WireGuard device is not ready')
    return {'state': 'up'}


@action
def wg_probe(run_id, destination):
    host_dir(run_id)
    address = str(ipaddress.IPv4Address(destination))
    run('ping', '-n', '-I', WG, '-c', '3', '-W', '2', '-M', 'do', '-s', '1320', address, timeout=16)
    return {'mtu_payload': 1320, 'received': 3}


def pg_sql(name, sql):
    cfg = env(docker(name))
    return run('docker', 'exec', '-i', '-u', 'postgres', name, 'psql', '-XqAt', '-w', '-v', 'ON_ERROR_STOP=1',
               '-U', cfg['POSTGRES_USER'], '-d', 'sub2api', data=sql + '\n')


def redis(name, *args):
    return run('docker', 'exec', name, 'env', '-u', 'REDISCLI_AUTH', 'redis-cli', '-e', '--raw', *args)


def resp(*words):
    return f'*{len(words)}\r\n' + ''.join(f'${len(s.encode())}\r\n{s}\r\n' for s in words)


@action
def source_data_plan(run_id):
    folder = host_dir(run_id)
    postgres, cache = docker(PG), docker(REDIS)
    require(postgres['State']['Running'] and cache['State']['Running'], 'DMIT data stores are not active')
    live_pg = env(postgres)
    require(live_pg.get('PG_MAJOR') == '18' and live_pg['PGDATA'] == '/var/lib/postgresql/data',
            'unexpected PostgreSQL layout')
    require(postgres['NetworkSettings']['Ports'].get('5432/tcp') == [{'HostIp': DMIT_DATA, 'HostPort': '5432'}] and
            cache['NetworkSettings']['Ports'].get('6379/tcp') == [{'HostIp': DMIT_DATA, 'HostPort': '6379'}],
            'source data ports must remain bound on the dedicated WireGuard address')
    settings = json.loads(pg_sql(PG, "SELECT json_build_object('primary', NOT pg_is_in_recovery(), 'spaces', (SELECT count(*) FROM pg_tablespace WHERE spcname NOT IN ('pg_default','pg_global')), 'hba', current_setting('hba_file'), 'slots', (SELECT count(*) FROM pg_replication_slots), 'size', pg_database_size(current_database()));"))
    require(settings['primary'] and settings['spaces'] == 0 and
            settings['hba'] == '/var/lib/postgresql/data/pg_hba.conf', 'unexpected source replication settings')
    info = redis(REDIS, 'INFO', 'replication')
    require('role:master' in info.splitlines(), 'source Redis is not primary')
    if not (folder / 'source-auth').exists():
        require(settings['slots'] == 0 and 'connected_slaves:0' in info.splitlines(), 'unexpected existing replica or slot')
    vfs = os.statvfs('/')
    require(vfs.f_bavail * vfs.f_frsize > 5 * 1024**3, 'source disk below replication safety reserve')
    return {'postgres': postgres['Image'], 'redis': cache['Image'], 'pg_superuser': live_pg['POSTGRES_USER'],
            'pg_container': postgres['Id'], 'redis_container': cache['Id'], 'size': settings['size']}


@action
def source_auth(run_id, pg_password, redis_password, source):
    folder = host_dir(run_id)
    pg_password, redis_password = token(pg_password), token(redis_password)
    require(docker(PG)['Id'] == source['pg_container'] and docker(REDIS)['Id'] == source['redis_container'],
            'source data identity changed')
    hba_dest = '/var/lib/postgresql/data'
    mounts = [m for m in docker(PG)['Mounts'] if m['Destination'] == hba_dest and m['RW']]
    require(len(mounts) == 1 and mounts[0]['Type'] == 'bind', 'source PostgreSQL HBA mount changed')
    hba = Path(mounts[0]['Source']) / 'pg_hba.conf'
    backup = folder / 'pg_hba.conf.before'
    rule = f'host replication {ROLE} {OVH_DATA}/32 scram-sha-256 # sub2api-ovh-{run_id}\n'
    pg_owner = hba.stat()
    state = folder / 'source-auth'
    if not state.exists():
        require(pg_sql(PG, f"SELECT count(*) FROM pg_roles WHERE rolname='{ROLE}';") == '0', 'replication role already exists')
        require(ROLE not in redis(REDIS, 'ACL', 'USERS').splitlines(), 'Redis replication user already exists')
        atomic(backup, hba.read_bytes())
        atomic(state, json.dumps({'pg': hashlib.sha256(pg_password.encode()).hexdigest(),
                                  'redis': hashlib.sha256(redis_password.encode()).hexdigest()}))
    else:
        require(json.loads(state.read_text()) == {'pg': hashlib.sha256(pg_password.encode()).hexdigest(),
                                                   'redis': hashlib.sha256(redis_password.encode()).hexdigest()},
                'replication credential changed within this run')
    original = backup.read_text()
    require(hba.read_text() in (original, rule + original), 'HBA changed since source preparation')
    if pg_sql(PG, f"SELECT count(*) FROM pg_roles WHERE rolname='{ROLE}';") == '0':
        pg_sql(PG, f"CREATE ROLE {ROLE} LOGIN REPLICATION NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT CONNECTION LIMIT 4 PASSWORD '{scram(pg_password)}';")
    require(pg_sql(PG, f"SELECT rolcanlogin AND rolreplication AND NOT rolsuper FROM pg_roles WHERE rolname='{ROLE}';") == 't',
            'replication role policy differs')
    if hba.read_text() == original:
        atomic(hba, rule + original, pg_owner.st_mode & 0o777, (pg_owner.st_uid, pg_owner.st_gid))
    require(pg_sql(PG, "SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL;") == '0', 'invalid HBA configuration')
    require(pg_sql(PG, 'SELECT pg_reload_conf();') == 't', 'PostgreSQL reload failed')
    output = run('docker', 'exec', '-i', REDIS, 'env', '-u', 'REDISCLI_AUTH', 'redis-cli', '--pipe',
                 data=resp('ACL', 'SETUSER', ROLE, 'reset', 'on', '>' + redis_password,
                           '+ping', '+replconf', '+psync'))
    require('errors: 0, replies: 1' in output, 'Redis replication ACL was rejected')
    return {'pg_hba': digest(hba), 'redis_account': ROLE}


@action
def candidate_images(run_id, source):
    host_dir(run_id)
    for kind in ('postgres', 'redis'):
        image = source[kind]
        require(re.fullmatch(r'sha256:[a-f0-9]{64}', image), 'invalid image identity')
        require(get('docker', 'image', 'inspect', '--format', '{{.Os}}/{{.Architecture}} {{.Id}}', image) ==
                f'linux/amd64 {image}', f'the exact DMIT {kind} image is missing on OVH')
    return {'images_match': True}


@action
def staging_secrets(run_id):
    # This action feeds the authenticated operator process via pinned SSH.
    # The operator persists verified credentials in Vaultwarden.
    folder = host_dir(run_id)
    file = folder / 'operator-secrets.json'
    if not file.exists():
        atomic(file, json.dumps({k: secrets.token_hex(32) for k in
                                 ('postgres', 'redis-repl', 'redis-target', 'origin', 'proxy')}))
    require(not file.is_symlink() and not file.stat().st_mode & 0o077, 'staging secret permissions changed')
    return json.loads(file.read_text())


def network(cidr, run_id):
    address = ipaddress.IPv4Network(cidr)
    details = get('docker', 'network', 'inspect', NETWORK)
    if not details:
        run('docker', 'network', 'create', '--label', 'org.xiaohondou.migration=' + run_id, '--subnet', str(address), NETWORK)
        details = run('docker', 'network', 'inspect', NETWORK)
    row = json.loads(details)[0]
    require(row['Labels'].get('org.xiaohondou.migration') == run_id and row['IPAM']['Config'][0]['Subnet'] == str(address),
            'unexpected OVH candidate network')


@action
def target_data(run_id, source, docker_network, pg_password, redis_password, local_password):
    folder = host_dir(run_id)
    candidate_images(run_id, source)
    pg_password, redis_password, local_password = token(pg_password), token(redis_password), token(local_password)
    require(get('ip', 'route', 'get', DMIT_DATA).find(f'dev wg0 src {OVH_DATA}') >= 0,
            'OVH replication is not on the existing private source path')
    network(docker_network, run_id)
    location = STORE / run_id
    location.mkdir(mode=0o700, parents=True, exist_ok=True)
    label = 'org.xiaohondou.migration=' + run_id
    pg_version = env(docker(TARGET_PG)) if docker(TARGET_PG) else {}
    pg_user = source['pg_superuser']
    require(re.fullmatch(r'[a-z][a-z0-9_]{0,49}', pg_user), 'invalid PostgreSQL owner')
    require(not pg_version or pg_version.get('POSTGRES_USER') == pg_user, 'target PostgreSQL owner changed')
    pg_uid, pg_gid = [int(v) for v in run('docker','run','--rm','--network','none','--entrypoint','sh',source['postgres'],
                                         '-ec','id -u postgres; id -g postgres').splitlines()]
    pgdata = location / 'pgdata'
    pgpass = folder / 'replication.pgpass'
    atomic(pgpass, f'{DMIT_DATA}:5432:replication:{ROLE}:{pg_password}\n', owner=(pg_uid, pg_gid))
    bootstrap = labelled('sub2api-ovh-basebackup', run_id)
    if not labelled(TARGET_PG, run_id):
        if not bootstrap and not (pgdata / 'standby.signal').exists():
            pgdata.mkdir(mode=0o700, exist_ok=True)
            require(not any(pgdata.iterdir()), 'existing partial base backup requires inspection')
            os.chown(pgdata, pg_uid, pg_gid)
            run('docker', 'run', '-d', '--name', 'sub2api-ovh-basebackup', '--label', label, '--network', 'host',
                '--user', f'{pg_uid}:{pg_gid}', '-e', 'PGPASSFILE=/run/sub2api-replication.pgpass',
                '--mount', f'type=bind,src={pgpass},dst=/run/sub2api-replication.pgpass,readonly',
                '--mount', f'type=bind,src={pgdata},dst=/var/lib/postgresql/data', '--entrypoint', 'pg_basebackup',
                source['postgres'], '-d', f'host={DMIT_DATA} port=5432 user={ROLE} sslmode=disable application_name=sub2api_ovh passfile=/run/sub2api-replication.pgpass',
                '-D', '/var/lib/postgresql/data', '-w', '-X', 'stream', '-R', '--checkpoint=spread', '--max-rate=8192k')
    rdata = location / 'redis'
    rdata.mkdir(mode=0o700, exist_ok=True)
    redis_uid, redis_gid = [int(v) for v in run('docker','run','--rm','--network','none','--entrypoint','sh',source['redis'],
                                               '-ec','id -u redis; id -g redis').splitlines()]
    redis_dir = location / 'redis-conf'
    redis_dir.mkdir(mode=0o700, exist_ok=True)
    os.chown(redis_dir, redis_uid, redis_gid)
    os.chown(rdata, redis_uid, redis_gid)
    config = redis_dir / 'redis.conf'
    if not labelled(TARGET_REDIS, run_id):
        atomic(config, f'''bind 0.0.0.0
protected-mode yes
port 6379
dir /data
appendonly yes
appendfsync everysec
save 60 1
requirepass {local_password}
replicaof {DMIT_DATA} 6379
masteruser {ROLE}
masterauth {redis_password}
replica-read-only yes
''', owner=(redis_uid, redis_gid))
        redis_env = folder / 'redis.env'
        atomic(redis_env, f'REDIS_PASSWORD={local_password}\n')
        run('docker', 'run', '-d', '--name', TARGET_REDIS, '--label', label, '--network', NETWORK,
            '--restart', 'unless-stopped', '--env-file', str(redis_env),
            '--mount', f'type=bind,src={rdata},dst=/data', '--mount',
            f'type=bind,src={redis_dir},dst=/run/redis-config', source['redis'], 'redis-server', '/run/redis-config/redis.conf')
    return {'basebackup_started': True, 'redis_started': True}


@action
def target_finish(run_id, source):
    folder = host_dir(run_id)
    pgdata = STORE / run_id / 'pgdata'
    if labelled(TARGET_PG, run_id):
        return {'postgres_running': bool(docker(TARGET_PG)['State']['Running'])}
    backup = labelled('sub2api-ovh-basebackup', run_id)
    require(backup, 'basebackup container missing')
    if backup['State']['Running']:
        return {'postgres_running': False, 'basebackup': 'running'}
    require(backup['State']['ExitCode'] == 0 and (pgdata / 'standby.signal').is_file(),
            f"basebackup exited {backup['State']['ExitCode']}; inspect dedicated log before recreating")
    require('/run/sub2api-replication.pgpass' in (pgdata / 'postgresql.auto.conf').read_text(), 'backup missing standby passfile')
    label = 'org.xiaohondou.migration=' + run_id
    pgpass = folder / 'replication.pgpass'
    run('docker', 'run', '-d', '--name', TARGET_PG, '--label', label, '--network', NETWORK,
        '--restart', 'unless-stopped', '-e', f"POSTGRES_USER={source['pg_superuser']}", '-e', 'PGDATA=/var/lib/postgresql/data',
        '--mount', f'type=bind,src={pgdata},dst=/var/lib/postgresql/data', '--mount',
        f'type=bind,src={pgpass},dst=/run/sub2api-replication.pgpass,readonly', source['postgres'],
        'postgres', '-c', 'listen_addresses=*', '-c', 'hot_standby=on')
    return {'postgres_running': True}


@action
def verify_data_access(run_id, source, redis_password, local_password):
    folder = host_dir(run_id)
    token(redis_password)
    token(local_password)
    pgpass = folder / 'replication.pgpass'
    info = run('docker', 'run', '--rm', '--network', 'host', '--user', f'{pgpass.stat().st_uid}:{pgpass.stat().st_gid}',
               '--mount', f'type=bind,src={pgpass},dst=/run/sub2api-replication.pgpass,readonly', '--entrypoint', 'psql',
               source['postgres'], '-XqAt', '-w',
               f'host={DMIT_DATA} port=5432 dbname=replication user={ROLE} replication=true sslmode=disable passfile=/run/sub2api-replication.pgpass connect_timeout=6',
               '-c', 'IDENTIFY_SYSTEM')
    require(info.partition('|')[0].isdigit(), 'PostgreSQL replication authentication not verified')
    for hostname, username, password in ((DMIT_DATA, ROLE, redis_password), (TARGET_REDIS, 'default', local_password)):
        result = run('docker', 'run', '--rm', '-i', '--network', NETWORK, '--entrypoint', 'sh', source['redis'], '-ec',
                     'IFS= read -r REDISCLI_AUTH; export REDISCLI_AUTH; exec redis-cli --raw -e -h "$1" --user "$2" PING',
                     'redis-check', hostname, username, data=password + '\n')
        require(result == 'PONG', 'Redis credential did not verify')
    return True


def invoke(raw):
    try:
        os.umask(0o077)
        name, run_id, *args = json.loads(raw)
        print(json.dumps(ACTIONS[name](run_id, *args)))
    except (Stop, ValueError, OSError, KeyError, TypeError, subprocess.SubprocessError) as exc:
        import sys
        print('SITE STOP: ' + (str(exc) if isinstance(exc, Stop) else type(exc).__name__), file=sys.stderr)
        sys.exit(1)


@action
def tls_bundle(run_id, names):
    host_dir(run_id)
    require(set(names) == {'xiaohondou.com', 'control-origin.xiaohondou.com'}, 'unexpected TLS transfer scope')
    base = Path('/etc/letsencrypt/live')
    return {name: {part: (base / name / part).read_text() for part in ('fullchain.pem', 'privkey.pem')} for name in names}


@action
def receive_tls(run_id, bundle):
    folder = host_dir(run_id)
    require(set(bundle) == {'xiaohondou.com', 'control-origin.xiaohondou.com'}, 'unexpected TLS bundle')
    for name, parts in bundle.items():
        require(set(parts) == {'fullchain.pem', 'privkey.pem'}, 'invalid TLS pair')
        certificate, private_key = (folder / 'tls' / name / part for part in ('fullchain.pem', 'privkey.pem'))
        atomic(certificate, parts['fullchain.pem'])
        atomic(private_key, parts['privkey.pem'])
        matched = run('openssl', 'x509', '-in', str(certificate), '-noout', '-checkhost', name)
        require('does match certificate' in matched, f'OVH TLS does not match {name}')
        run('openssl', 'x509', '-in', str(certificate), '-noout', '-checkend', '1209600')
        public = run('openssl', 'x509', '-in', str(certificate), '-pubkey', '-noout')
        require(public == run('openssl', 'pkey', '-in', str(private_key), '-pubout'), 'TLS key mismatch')
    return {'tls_certificates': sorted(bundle)}


@action
def stage_app(run_id, sha, binary_hash, price_hash, source, proxy_token):
    folder = host_dir(run_id)
    proxy_token = token(proxy_token)
    binary = folder / 'sub2api'
    pricing = folder / 'resources/model-pricing/model_prices_and_context_window.json'
    require(digest(binary) == binary_hash and digest(pricing) == price_hash, 'OVH application artifact checksum mismatch')
    require(re.fullmatch(r'[a-f0-9]{40}', sha), 'candidate is not pinned to a full source revision')
    with binary.open('rb') as handle:
        header = handle.read(20)
    require(header.startswith(b'\x7fELF\x02\x01\x01') and header[18:20] == b'\x3e\x00',
            'application artifact is not Linux x86-64 ELF')
    reported = subprocess.run([str(binary), '--version'], capture_output=True, text=True, timeout=10, check=True)
    require(f'commit: {sha},' in reported.stdout + reported.stderr, 'candidate binary reports unexpected commit')
    runtime = docker('sub2api')['Image']
    require(get('docker','image','inspect','--format','{{.Os}}/{{.Architecture}}',runtime) == 'linux/amd64',
            'OVH application image is not linux/amd64')
    fixture_network = 'sub2api-ovh-fixture'
    label = 'org.xiaohondou.migration=' + run_id
    if not get('docker', 'network', 'inspect', fixture_network):
        run('docker','network','create','--internal','--label',label,'--subnet','172.30.190.0/28','--gateway','172.30.190.1',fixture_network)
    detail = json.loads(run('docker','network','inspect',fixture_network))[0]
    bridge = json.loads(run('ip', '-j', '-4', 'addr', 'show', 'dev', 'br-' + detail['Id'][:12]))
    require(detail['Labels'].get('org.xiaohondou.migration') == run_id and detail['Internal'] is True and
            detail['IPAM']['Config'][0]['Subnet'] == '172.30.190.0/28' and any(
                addr['local'] == '172.30.190.1' for link in bridge for addr in link['addr_info']), 'fixture network mismatch')
    authfile = folder / 'fixture.json'
    if not authfile.exists():
        atomic(authfile, json.dumps({'db':secrets.token_hex(32),'admin':secrets.token_hex(24),'jwt':secrets.token_hex(32)}))
    auth = json.loads(authfile.read_text())
    for name in ('db','jwt'):
        token(auth[name])
    pg_name = 'sub2api-ovh-fixture-pg'
    rr_name = 'sub2api-ovh-fixture-redis'
    app_name = 'sub2api-ovh-candidate'
    if not labelled(pg_name,run_id):
        pg_env = folder / 'fixture-pg.env'
        atomic(pg_env, f"POSTGRES_DB=sub2api\nPOSTGRES_USER=sub2api\nPOSTGRES_PASSWORD={auth['db']}\n")
        run('docker','run','-d','--name',pg_name,'--label',label,'--network',fixture_network,
            '--env-file',str(pg_env),source['postgres'])
    if not labelled(rr_name,run_id):
        run('docker','run','-d','--name',rr_name,'--label',label,'--network',fixture_network,
            source['redis'],'redis-server','--protected-mode','no','--save','','--appendonly','no')
    auth_path = folder / 'app-proxy.token'
    atomic(auth_path, proxy_token + '\n', 0o640, (0, 1000))
    fixture_state = folder / 'fixture-app-data'
    fixture_state.mkdir(mode=0o700,exist_ok=True)
    os.chown(fixture_state, 1000, 1000)
    existing = labelled(app_name, run_id)
    if existing and existing['State']['Running'] and get('docker', 'exec', app_name, 'sha256sum', '/app/sub2api').split()[:1] != [binary_hash]:
        run('docker', 'stop', '--time', '20', existing['Id'])
        existing = labelled(app_name, run_id)
    if existing and not existing['State']['Running']:
        run('docker', 'rm', existing['Id'])
        existing = None
    if not existing:
        for _ in range(30):
            if get('docker','exec',pg_name,'pg_isready','-U','sub2api','-d','sub2api'):
                break
            time.sleep(1)
        config = {
            'AUTO_SETUP':'true','INSTANCE_ROLE':'control','INSTANCE_ID':'ovh-us-01','DATA_DIR':'/app/data',
            'SERVER_HOST':'0.0.0.0','SERVER_PORT':'8080','SERVER_MODE':'release','SERVER_TRUSTED_PROXIES':'172.30.190.1',
            'SERVER_TRUSTED_INGRESS_PEER':'172.30.190.1','SERVER_TRUSTED_INGRESS_TOKEN_FILE':'/run/secrets/sub2-ingress',
            'DATABASE_HOST':pg_name,'DATABASE_PORT':'5432','DATABASE_USER':'sub2api','DATABASE_PASSWORD':auth['db'],
            'DATABASE_DBNAME':'sub2api','DATABASE_SSLMODE':'disable','REDIS_HOST':rr_name,'REDIS_PORT':'6379',
            'ADMIN_EMAIL':'ovh-migration-fixture@example.invalid','ADMIN_PASSWORD':auth['admin'],
            'JWT_SECRET':auth['jwt'],'TOTP_ENCRYPTION_KEY':auth['jwt'],'GATEWAY_ROUTING_RUNTIME_TOKEN':auth['jwt'],
        }
        config_file = folder / 'fixture-app.env'
        atomic(config_file, ''.join(f'{k}={v}\n' for k,v in config.items()))
        run('docker','run','-d','--name',app_name,'--label',label,'--network',fixture_network,'--ip','172.30.190.10',
            '--user','1000:1000','--workdir','/app','--entrypoint','/app/sub2api','--env-file',str(config_file),
            '--mount',f'type=bind,src={binary},dst=/app/sub2api,readonly',
            '--mount',f'type=bind,src={folder / "resources"},dst=/app/resources,readonly',
            '--mount',f'type=bind,src={fixture_state},dst=/app/data',
            '--mount',f'type=bind,src={auth_path},dst=/run/secrets/sub2-ingress,readonly',runtime)
    for _ in range(70):
        if get('curl','-fsS','--max-time','2','http://172.30.190.10:8080/health/ready'):
            return {'role':'control','commit':sha,'fixture':'ready'}
        if not docker(app_name)['State']['Running']:
            raise Stop('OVH isolated application stopped before readiness')
        time.sleep(1)
    raise Stop('OVH isolated application readiness timed out')


@action
def stage_nginx(run_id, node, files, origin_token, proxy_token):
    folder = host_dir(run_id)
    origin_token, proxy_token = token(origin_token), token(proxy_token)
    hosts = {'dmit-us-01':'gateway3-origin.xiaohondou.com','ovh-us-01':'gateway-ovh-origin.xiaohondou.com',
             'vmiss-us-01':'gateway-origin.xiaohondou.com','vmiss-us-02':'gateway2-origin.xiaohondou.com'}
    require(node in hosts, 'unknown relay')
    config_path = folder / 'nginx.conf'
    pid = folder / 'nginx.pid'
    atomic(folder / 'cf-peer.geo','127.0.0.1/32 1;\n')
    atomic(folder / 'edge-token.map',f'~^{origin_token}$ 1;\n')
    atomic(folder / 'app-proxy-token.conf',f'proxy_set_header X-Sub2API-Ingress-Proxy-Token {proxy_token};\n')
    def rewrite(text):
        return text.replace(str(ROOT), str(folder)).replace('127.0.0.1:8080','172.30.190.10:8080')
    def vhost(name, filename):
        dst = folder / 'tls' / name if name in ('xiaohondou.com','control-origin.xiaohondou.com') else Path('/etc/letsencrypt/live') / name
        return f'''server {{
    listen 127.0.0.1:18443 ssl;
    server_name {name};
    ssl_certificate {dst}/fullchain.pem;
    ssl_certificate_key {dst}/privkey.pem;
    client_max_body_size 256m;
{rewrite(files[filename])}
}}'''
    blocks = [vhost(hosts[node], 'server-origin.inc')]
    if node == 'ovh-us-01':
        blocks.extend((rewrite(files['private-listeners.conf']),vhost('xiaohondou.com','server-apex-legacy.inc'),
                       vhost('control-origin.xiaohondou.com','server-runtime.inc')))
    else:
        require(set(files) == {'http-scope.conf','server-origin.inc'}, 'unexpected relay candidate configuration')
    config = f'''pid {pid};
error_log {folder}/nginx-error.log;
worker_processes 1;
events {{ worker_connections 128; }}
http {{
access_log off;
client_body_temp_path {folder}/nginx-body;
proxy_temp_path {folder}/nginx-proxy;
{rewrite(files['http-scope.conf'])}
{chr(10).join(blocks)}
}}
'''
    atomic(config_path, config)
    cmd = ('nginx','-c',str(config_path),'-p',str(folder) + '/')
    prior = pid.read_text().strip() if pid.exists() else ''
    run(*cmd,'-t')
    if not prior:
        run(*cmd)
    else:
        process = int(prior)
        require(str(config_path) in Path(f'/proc/{process}/cmdline').read_bytes().decode(errors='replace'),
                'unexpected isolated Nginx PID')
        run(*cmd,'-s','reload')
    return {'isolated_tls_port':18443}


@action
def ingress_probe(run_id, node, origin_token):
    host_dir(run_id)
    names = {'dmit-us-01':'gateway3-origin.xiaohondou.com','ovh-us-01':'gateway-ovh-origin.xiaohondou.com',
             'vmiss-us-01':'gateway-origin.xiaohondou.com','vmiss-us-02':'gateway2-origin.xiaohondou.com'}
    host = names[node]
    origin_token = token(origin_token)
    def request(path, signed=True):
        # The HTTPS hostname stays equal to the production vhost during both SNI and certificate verification.
        import socket
        with closing(HTTPSConnection(host, port=18443, timeout=10, context=ssl.create_default_context())) as conn:
            conn._create_connection = lambda _addr, timeout, source: socket.create_connection(('127.0.0.1',18443), timeout, source)
            headers = {'Host':host,'X-Sub2API-Client-IP':'203.0.113.42'}
            if signed:
                headers['X-Sub2API-Origin-Auth'] = origin_token
            conn.request('GET',path,headers=headers)
            response = conn.getresponse()
            return response.status, response.getheader('Content-Type',''), response.read(2**20)
    code, kind, body = request('/admin/settings?migration_fixture=1')
    require(code == 200 and 'text/html' in kind and b'/assets/' in body, 'embedded admin frontend did not traverse the relay')
    match = re.search(rb'(?:src|href)="(/assets/[^"<>]+\.js)"',body)
    require(match is not None and request(match.group(1).decode())[0] == 200, 'embedded frontend asset failed through the relay')
    code, _, body = request('/api/v1/settings/public')
    require(code == 200 and json.loads(body).get('code') == 0, 'public JSON API did not traverse the relay')
    require(request('/v1/models')[0] == 401, 'model API authentication contract changed')
    require(request('/admin/settings',signed=False)[0] == 403, 'relay accepted an unsigned admin request')
    return {'admin_html':200,'asset':200,'public_api':200,'unauthenticated_models':401,'unsigned_ingress':403}
