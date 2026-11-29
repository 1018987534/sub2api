"""Site actions sent through pinned SSH with site_host.py.

This file shares site_host's scoped actions, protected storage, and safe runner.
"""

import io
import tarfile


LIVE_LABEL = 'org.xiaohondou.migration'
LIVE_APP = 'sub2api'
LIVE_NGINX = Path('/etc/nginx/nginx.conf')
LIVE_INCLUDE = '/etc/nginx/conf.d/sub2api-ovh-migration.conf'
LIVE_SITES = '/etc/nginx/sites-enabled/'
LIVE_HOST = 'xiaohondou.com'
LIVE_CONTROL = 'control-origin.xiaohondou.com'
LIVE_DOWNLOADS = 'downloads.xiaohondou.com'
LIVE_ORIGINS = {
    'vmiss-us-01': 'gateway-origin.xiaohondou.com',
    'vmiss-us-02': 'gateway2-origin.xiaohondou.com',
    'dmit-us-01': 'gateway3-origin.xiaohondou.com',
    'ovh-us-01': 'gateway-ovh-origin.xiaohondou.com',
}
LIVE_DOWNLOADS_SNIPPET = '/etc/nginx/snippets/sub2api-client-downloads-static.conf'
CONTROL_VOLUME = Path('/opt/sub2api-gateway-dmit/data')
APP_STATE_LIMIT = 32 * 1024 * 1024
LIVE_DOCKER_IP = '172.30.189.6'
LIVE_DOCKER_GW = '172.30.189.1'
LIVE_WG_SERVICE = 'wg-quick@wg-ovh.service'
LIVE_WG_ORDER = Path('/etc/systemd/system/nginx.service.d/sub2api-ovh-relay.conf')
LIVE_WG_ORDER_TEXT = '[Unit]\nWants=wg-quick@wg-ovh.service\nAfter=wg-quick@wg-ovh.service\n'


def public_ingress_dir(run_id):
    host_dir(run_id)
    root = Path('/var/lib/sub2api-ingress')
    child = root / run_id
    for path in (root, child):
        if not path.exists():
            path.mkdir(mode=0o755)
            path.chmod(0o755)
        require(not path.is_symlink() and path.stat().st_uid == 0 and path.stat().st_mode & 0o777 == 0o755,
                'invalid Nginx worker state directory')
    return child


def guard_file(run_id):
    return public_ingress_dir(run_id) / 'maintenance'


def current_sha(path):
    return digest(path) if path.is_file() else None


def known_nginx_paths(node):
    names = [LIVE_ORIGINS[node]]
    if node == 'dmit-us-01':
        names.extend((LIVE_HOST, LIVE_CONTROL, LIVE_DOWNLOADS))
    if node == 'vmiss-us-01':
        names.append(LIVE_HOST)
    existing = {LIVE_SITES + name for name in names}
    new = {LIVE_INCLUDE}
    if node == 'ovh-us-01':
        new.update((LIVE_SITES + LIVE_HOST, LIVE_SITES + LIVE_CONTROL))
    return existing, new


@action
def live_enable_wireguard(run_id, destination):
    folder = host_dir(run_id)
    key = folder / 'wg-private.key'
    target = Path('/etc/wireguard/wg-ovh.conf')
    require((folder / 'wg-owner').read_text() == run_id and str(key) in target.read_text() and
            run('wg', 'show', WG, 'public-key') == run('wg', 'pubkey', data=key.read_text()),
            'unverified migration WireGuard interface')
    saved_filter = Path('/etc/iptables/rules.v4')
    require(not saved_filter.is_file() or 'SUB2_OVH_WG' not in saved_filter.read_text(),
            'dedicated WireGuard boot firewall would collide with a saved ruleset')
    run('systemctl', 'enable', LIVE_WG_SERVICE)
    require(get('systemctl', 'is-enabled', LIVE_WG_SERVICE) == 'enabled' and
            get('systemctl', 'is-active', LIVE_WG_SERVICE) == 'active', 'WireGuard service not persistent')
    target_peer = str(ipaddress.IPv4Address(destination)) if destination else None
    if target_peer:
        wg_probe(run_id, target_peer)
    return {'enabled': True}


@action
def live_nginx_input(run_id, node):
    host_dir(run_id)
    existing, new = known_nginx_paths(node)
    require(all(Path(p).is_file() for p in existing) and all(not os.path.lexists(p) for p in new),
            'expected original Nginx site files or unused destinations missing')
    if node == 'dmit-us-01':
        existing.add(LIVE_DOWNLOADS_SNIPPET)
    return {path: Path(path).read_text() for path in existing}


def nginx_shape(main):
    conf = 'include /etc/nginx/conf.d/*.conf;'
    sites = 'include /etc/nginx/sites-enabled/*;'
    require(main.count(conf) == 1 and main.count(sites) == 1, 'unexpected Nginx top-level includes')
    return conf, sites


def nginx_syntax(folder, files):
    # Reproduce the live HTTP context and unrelated vhosts with candidate substitutions.
    base = Path(LIVE_NGINX).read_text()
    conf, sites = nginx_shape(base)
    temp = folder / 'nginx-validation'
    temp.mkdir(mode=0o700, exist_ok=True)
    for source, original in (('/etc/nginx/conf.d', conf), ('/etc/nginx/sites-enabled', sites)):
        scope = temp / Path(source).name
        scope.mkdir(mode=0o700, exist_ok=True)
        names = {path.name for path in Path(source).iterdir() if path.is_file()}
        names.update(Path(path).name for path in files if str(Path(path).parent) == source)
        for entry in scope.iterdir():
            if entry.name not in names:
                entry.unlink()
        for name in names:
            absolute = f'{source}/{name}'
            target = scope / name
            if target.is_symlink():
                target.unlink()
            if absolute in files:
                atomic(target, files[absolute])
            else:
                target.unlink(missing_ok=True)
                target.symlink_to(absolute)
        glob = '*.conf' if source.endswith('conf.d') else '*'
        base = base.replace(original, f'include {scope}/{glob};')
    standalone = temp / 'nginx.conf'
    base = re.sub(r'(?m)^pid\s+[^;]+;', f'pid {temp}/validation.pid;', base)
    atomic(standalone, base)
    result = subprocess.run(('nginx', '-p', '/etc/nginx', '-t', '-c', str(standalone)),
                            text=True, capture_output=True, timeout=25)
    # Only report parser location, never an Nginx diagnostic containing a secret include.
    if result.returncode:
        line = re.search(r' in ([^\s:]+):([0-9]+)', result.stderr)
        raise Stop('staged Nginx configuration did not validate' +
                   (f' ({Path(line[1]).name}:{line[2]})' if line else ''))


@action
def live_stage_nginx(run_id, node, original_hashes, planned, paused, support, origin_token, proxy_token):
    folder = host_dir(run_id)
    existing, new = known_nginx_paths(node)
    require(set(planned) == existing | new and set(paused) == existing, 'staged Nginx file list differs from inventory')
    allowed_support = {'cf-peer.geo'} | ({'download-transfer.conf'} if node == 'dmit-us-01' else set())
    require(set(support) == allowed_support, 'unexpected Nginx support files')
    for path, checksum in original_hashes.items():
        require(current_sha(Path(path)) == checksum, 'Nginx source drifted while rendering')
    for name, value in support.items():
        atomic(folder / name.replace('cf-peer.geo', 'production-cf-peer.geo'), value)
    atomic(folder / 'production-edge-token.map', f'~^{token(origin_token)}$ 1;\n')
    atomic(folder / 'production-app-proxy-token.conf', f'proxy_set_header X-Sub2API-Ingress-Proxy-Token {token(proxy_token)};\n')
    # Keep the already running isolated Nginx on its original loopback-only ACL files.
    for path, value in planned.items():
        for name in ('cf-peer.geo', 'edge-token.map', 'app-proxy-token.conf'):
            value = value.replace(f'{folder}/{name}', f'{folder}/production-{name}')
        planned[path] = value
    nginx_syntax(folder, paused)
    nginx_syntax(folder, planned)
    saved = {}
    wireguard_order = node in ('dmit-us-01', 'ovh-us-01')
    if wireguard_order:
        require(not os.path.lexists(LIVE_WG_ORDER), 'Nginx WireGuard dependency file already exists')
    for path in planned:
        original = Path(path)
        label = hashlib.sha256(path.encode()).hexdigest()[:20]
        initial = original.resolve(strict=True) if path in existing else original
        require(initial.is_relative_to('/etc/nginx') and not initial.is_symlink(), 'unexpected Nginx destination')
        prior = current_sha(initial)
        require(prior == original_hashes.get(path), 'original Nginx file changed')
        pair = {'dest': str(initial), 'original': prior, 'paused': None, 'live': None, 'name': label,
                'mode': initial.stat().st_mode & 0o777 if prior else 0o644}
        for name, text in (('original', initial.read_bytes() if prior else None), ('paused', paused.get(path)), ('live', planned[path])):
            if text is not None:
                revision = folder / 'nginx-bundle' / f'{label}.{name}'
                atomic(revision, text)
                pair[name] = digest(revision)
        saved[path] = pair
    index = folder / 'production-nginx.json'
    includes = {'production-' + name for name in ('cf-peer.geo', 'edge-token.map', 'app-proxy-token.conf')}
    includes.update(set(support) - {'cf-peer.geo'})
    atomic(index, json.dumps({'files': saved, 'dependencies': original_hashes, 'main': digest(LIVE_NGINX),
                              'wireguard_order': wireguard_order,
                              'includes': {name: digest(folder / name) for name in sorted(includes)}}, sort_keys=True))
    return {'nginx_test': True, 'bundle_sha': digest(index)}


def nginx_bundle(run_id, checksum):
    folder = host_dir(run_id)
    index = folder / 'production-nginx.json'
    require(index.is_file() and digest(index) == token(checksum), 'staged Nginx bundle identity changed')
    bundle = json.loads(index.read_text())
    require(digest(LIVE_NGINX) == bundle['main'], 'live Nginx context changed')
    for name, expected in bundle['includes'].items():
        require(digest(folder / name) == expected, 'staged Nginx support file changed')
    for path, expected in bundle['dependencies'].items():
        if path not in bundle['files']:
            require(current_sha(Path(path)) == expected, 'Nginx dependency changed')
    for path, record in bundle['files'].items():
        dest = Path(record['dest'])
        require(Path(path).resolve() == dest and current_sha(dest) in (record['original'], record['paused'], record['live']),
                'Nginx destination drifted from the reviewed versions')
        for variant in ('original', 'paused', 'live'):
            if record[variant]:
                item = folder / 'nginx-bundle' / f"{record['name']}.{variant}"
                require(digest(item) == record[variant], 'Nginx bundle file changed')
    if bundle['wireguard_order']:
        require(not os.path.lexists(LIVE_WG_ORDER) or
                (not LIVE_WG_ORDER.is_symlink() and LIVE_WG_ORDER.read_text() == LIVE_WG_ORDER_TEXT),
                'Nginx WireGuard dependency drifted')
    return folder, bundle['files'], bundle['wireguard_order']


@action
def live_nginx_view(run_id, checksum):
    folder, files, needs_order = nginx_bundle(run_id, checksum)
    states = {name: [mode for mode in ('original', 'paused', 'live') if current_sha(Path(row['dest'])) == row[mode]]
              for name, row in files.items()}
    return {'all_live': all('live' in modes for modes in states.values()) and (not needs_order or LIVE_WG_ORDER.is_file()),
            'original': all('original' in modes for modes in states.values()),
            'guarded': all(('paused' in modes or 'live' in modes) for modes in states.values()),
            'maintenance': (guard_file(run_id)).is_file()}


@action
def live_install_nginx(run_id, checksum, revision):
    require(revision in ('original', 'paused', 'live'), 'unexpected Nginx revision')
    folder, files, needs_order = nginx_bundle(run_id, checksum)
    require((guard_file(run_id)).is_file(), 'ingress maintenance marker required before installing Nginx')
    prior_order = needs_order and LIVE_WG_ORDER.is_file()
    if needs_order:
        require(get('systemctl', 'is-active', LIVE_WG_SERVICE) == 'active' and
                get('systemctl', 'is-enabled', LIVE_WG_SERVICE) == 'enabled', 'dedicated WireGuard is not boot-ready')
    prior = {row['dest']: Path(row['dest']).read_bytes() if Path(row['dest']).is_file() else None for row in files.values()}

    def order(present):
        if needs_order and present != LIVE_WG_ORDER.is_file():
            if present:
                atomic(LIVE_WG_ORDER, LIVE_WG_ORDER_TEXT, mode=0o644)
            else:
                LIVE_WG_ORDER.unlink()
            run('systemctl', 'daemon-reload')

    try:
        order(revision == 'live')
        for data in files.values():
            path = Path(data['dest'])
            if not data[revision]:
                path.unlink(missing_ok=True)
            else:
                source = folder / 'nginx-bundle' / f"{data['name']}.{revision}"
                atomic(path, source.read_bytes(), mode=data['mode'])
        run('nginx', '-t')
        run('systemctl', 'reload', 'nginx')
    except (Stop, OSError, subprocess.SubprocessError):
        order(prior_order)
        for data in files.values():
            path = Path(data['dest'])
            if prior[data['dest']] is None:
                path.unlink(missing_ok=True)
            else:
                atomic(path, prior[data['dest']], mode=data['mode'])
        run('nginx', '-t')
        run('systemctl', 'reload', 'nginx')
        raise
    return live_nginx_view(run_id, checksum)


@action
def live_gate(run_id, checksum, paused):
    folder, _, _ = nginx_bundle(run_id, checksum)
    marker = guard_file(run_id)
    if paused:
        atomic(marker, 'maintenance\n', mode=0o644)
    else:
        view = live_nginx_view(run_id, checksum)
        require(view['all_live'] or view['original'], 'cannot open ingress on a mixed Nginx bundle')
        marker.unlink(missing_ok=True)
    return {'maintenance': marker.is_file()}


@action
def live_drain_app(run_id, expected, mode):
    folder = host_dir(run_id)
    require((guard_file(run_id)).is_file(), 'cannot drain before setting the ingress guard')
    container = docker(LIVE_APP)
    require(container and (container['Id'] == expected or container['Config']['Labels'].get(LIVE_LABEL) == run_id),
            'unexpected live application container')
    if mode == 'wait':
        deadline = time.monotonic() + 180
        while time.monotonic() < deadline:
            if not run('ss', '-Htn', 'state', 'established', '( sport = :8080 or dport = :8080 )'):
                return {'drained': True}
            time.sleep(2)
        raise Stop('active application connections remain; keep maintenance on and inspect')
    require(mode == 'stop' and not run('ss', '-Htn', 'state', 'established', '( sport = :8080 or dport = :8080 )'),
            'active application connections remain')
    if container['State']['Running']:
        run('docker', 'update', '--restart=no', container['Id'])
        run('docker', 'stop', '--time', '-1', container['Id'], timeout=145)
    actual = docker(container['Id'])
    require(actual['State']['Status'] == 'exited' and actual['State']['ExitCode'] == 0 and
            actual['HostConfig']['RestartPolicy']['Name'] == 'no', 'application shutdown did not complete cleanly')
    return {'stopped': True}


@action
def live_source_app_payload(run_id, expected):
    host_dir(run_id)
    app = docker(LIVE_APP)
    require(app and app['Id'] == expected, 'DMIT control application identity changed')
    mounts = {m['Destination']: m['Source'] for m in app['Mounts']}
    require(mounts.get('/app/data') == str(CONTROL_VOLUME) and not CONTROL_VOLUME.is_symlink(), 'unexpected source control mount')
    variables = env(app)
    require(variables['INSTANCE_ROLE'] == 'control' and variables['INSTANCE_ID'] == 'dmit-us-01' and
            variables['DATABASE_HOST'] == variables['REDIS_HOST'] == DMIT_DATA and
            variables['DATABASE_DBNAME'] == 'sub2api', 'unexpected source application role or data authority')
    del variables['PATH']
    data = io.BytesIO()
    with tarfile.open(fileobj=data, mode='w:gz') as archive:
        size = 0
        for path in sorted(CONTROL_VOLUME.rglob('*')):
            relative = path.relative_to(CONTROL_VOLUME)
            if relative.parts[0] == 'logs':
                continue
            require(not path.is_symlink() and (path.is_file() or path.is_dir()), 'unexpected control data entry')
            size += path.stat().st_size if path.is_file() else 0
            require(size < APP_STATE_LIMIT, 'control data exceeds the scoped transfer limit')
            archive.add(path, arcname=str(relative), recursive=False)
    logo = Path('/var/www/sub2api/logo.png')
    require(logo.is_file() and logo.stat().st_size < 2**20, 'unexpected site logo file')
    return {'app': variables, 'data': base64.b64encode(data.getvalue()).decode(), 'logo': base64.b64encode(logo.read_bytes()).decode()}


@action
def live_accept_app_state(run_id, payload, binary_hash, sha, mode):
    folder = host_dir(run_id)
    require(mode in ('stage', 'switch') and re.fullmatch(r'[0-9a-f]{40}', sha), 'unexpected app state phase or release')
    require(digest(folder / 'sub2api') == token(binary_hash), 'verified OVH binary drifted')
    variables = payload['app']
    require(variables['INSTANCE_ROLE'] == 'control' and variables['INSTANCE_ID'] == 'dmit-us-01' and
            variables['DATABASE_HOST'] == variables['REDIS_HOST'] == DMIT_DATA, 'unexpected app payload')
    require(all(re.fullmatch(r'[A-Z0-9_]+', k) and '\n' not in v and '\r' not in v for k, v in variables.items()),
            'Docker environment includes an unsupported entry')
    atomic(public_ingress_dir(run_id) / 'site-logo.png', base64.b64decode(payload['logo'], validate=True), mode=0o644)
    if mode == 'stage':
        certs = {}
        for name in (LIVE_HOST, LIVE_CONTROL):
            path = folder / 'tls' / name / 'fullchain.pem'
            run('openssl', 'x509', '-in', str(path), '-checkend', '0', '-noout')
            certs[name] = run('openssl', 'x509', '-in', str(path), '-enddate', '-noout').removeprefix('notAfter=')
        return {'cert_expiry': certs}
    require((guard_file(run_id)).is_file(), 'cannot attach production data before maintenance')
    existing = docker(LIVE_APP)
    require(not existing or not existing['State']['Running'], 'a production container already owns the OVH application port')
    app = STORE / run_id / 'appdata'
    saved = folder / 'production-source-env.json'
    if saved.is_file():
        require(json.loads(saved.read_text()) == variables and (app / '.installed').is_file() and
                (app / 'config.yaml').is_file(), 'existing application handoff data differs from the source')
        return {'app_state_ready': True}
    app.mkdir(mode=0o700, parents=True, exist_ok=True)
    require(not any(app.iterdir()), 'partial application transfer requires inspection')
    blob = base64.b64decode(payload['data'], validate=True)
    require(len(blob) < APP_STATE_LIMIT, 'control data exceeds the scoped transfer limit')
    with tarfile.open(fileobj=io.BytesIO(blob), mode='r:gz') as archive:
        members = archive.getmembers()
        require(sum(m.size for m in members) < APP_STATE_LIMIT and all((m.isfile() or m.isdir()) and
                not Path(m.name).is_absolute() and '..' not in Path(m.name).parts for m in members), 'unsafe app state archive')
        for member in members:
            target = app / member.name
            if member.isdir():
                target.mkdir(mode=0o750, parents=True, exist_ok=True)
            else:
                atomic(target, archive.extractfile(member).read(), mode=0o600, owner=(1000, 1000))
    require((app / '.installed').is_file() and (app / 'config.yaml').is_file(), 'source installation state is incomplete')
    for path in (app, *app.rglob('*')):
        os.chown(path, 1000, 1000)
    atomic(saved, json.dumps(variables))
    return {'app_state_ready': True}


def prepare_app_hba(run_id, user):
    require(re.fullmatch(r'[a-z][a-z0-9_]{0,49}', user), 'unexpected application database identity')
    hba = STORE / run_id / 'pgdata' / 'pg_hba.conf'
    rule = f'host sub2api {user} {LIVE_DOCKER_IP}/32 scram-sha-256 # sub2api-ovh-app-{run_id}\n'
    old = hba.read_text()
    if not old.startswith(rule):
        require(rule not in old, 'unexpected duplicate PostgreSQL admission rule')
        owners = hba.stat()
        atomic(hba, rule + old, mode=owners.st_mode & 0o777, owner=(owners.st_uid, owners.st_gid))
        require(pg_sql(TARGET_PG, 'SELECT pg_reload_conf();') == 't', 'OVH PostgreSQL admission reload failed')
    require(pg_sql(TARGET_PG, 'SELECT count(*) FROM pg_hba_file_rules WHERE error IS NOT NULL;') == '0',
            'OVH PostgreSQL admission rules contain errors')


@action
def live_verify_app_auth(run_id, user, password):
    host_dir(run_id)
    pg = labelled(TARGET_PG, run_id)
    require(pg and pg['State']['Running'] and pg_sql(TARGET_PG, 'SELECT pg_is_in_recovery();') == 't',
            'application credential test requires an OVH read-only database replica')
    prepare_app_hba(run_id, user)
    require(isinstance(password, str) and bool(password) and not re.search(r'[\r\n]', password),
            'application database credential format is unsupported')
    result = run('docker', 'run', '--rm', '-i', '--network', NETWORK, '--ip', LIVE_DOCKER_IP,
                 '--entrypoint', 'sh', pg['Image'], '-ec',
                 'IFS= read -r PGPASSWORD; export PGPASSWORD; '
                 'export PGOPTIONS="-c default_transaction_read_only=on -c statement_timeout=5000"; '
                 'exec psql -XqAt -w -v ON_ERROR_STOP=1 -h "$1" -U "$2" -d sub2api -c "SELECT pg_is_in_recovery();"',
                 'app-auth', TARGET_PG, user, data=password + '\n', timeout=25)
    require(result == 't', 'OVH application credential or read-only state did not verify')
    return {'postgres_app_auth': True}


def live_promotion_env(run_id, variables):
    folder = host_dir(run_id)
    postgres = labelled(TARGET_PG, run_id)
    cache = labelled(TARGET_REDIS, run_id)
    require(postgres and cache and postgres['State']['Running'] and cache['State']['Running'], 'OVH data is unavailable')
    require(pg_sql(TARGET_PG, 'SELECT NOT pg_is_in_recovery();') == 't' and
            'role:master' in redis(TARGET_REDIS, 'INFO', 'replication').splitlines(), 'OVH authority is not writable')
    prepare_app_hba(run_id, variables['DATABASE_USER'])
    require(redis(TARGET_REDIS, 'CONFIG', 'SET', 'masterauth', '', 'masteruser', '') == 'OK' and
            redis(TARGET_REDIS, 'CONFIG', 'REWRITE') == 'OK', 'cannot persist Redis primary configuration')
    persisted = (STORE / run_id / 'redis-conf' / 'redis.conf').read_text()
    require(not re.search(r'^\s*(replicaof|slaveof|masterauth|masteruser)\b', persisted, flags=re.M | re.I),
            'Redis still has a persisted upstream configuration')
    password = env(cache)['REDIS_PASSWORD']
    require(password == json.loads((folder / 'operator-secrets.json').read_text())['redis-target'],
            'OVH Redis credential identity changed')
    return {'DATABASE_HOST': TARGET_PG, 'REDIS_HOST': TARGET_REDIS, 'REDIS_USERNAME': 'default', 'REDIS_PASSWORD': password}


def check_control_ready():
    raw = get('curl', '-fsS', '--max-time', '2', 'http://127.0.0.1:8080/health/ready')
    return bool(raw and json.loads(raw) == {'status': 'ready', 'instance_id': 'ovh-us-01', 'role': 'control',
                                           'checks': {'database': 'ok', 'redis': 'ok'}})


@action
def live_start_app(run_id, old_id, sha, binary_hash, mode):
    folder = host_dir(run_id)
    require(mode in ('source', 'target') and (guard_file(run_id)).is_file(),
            'application start requires a maintenance gate and selected authority')
    require(digest(folder / 'sub2api') == token(binary_hash) and
            f'commit: {sha},' in run(str(folder / 'sub2api'), '--version'), 'prepared application revision changed')
    old = docker(old_id)
    require(old and old['Id'] == old_id and old['State']['Status'] == 'exited', 'original OVH gateway is not stopped')
    app = docker(LIVE_APP)
    if app and app['Id'] == old_id:
        run('docker', 'rename', old_id, 'sub2api-ovh-legacy-' + run_id)
        app = None
    if app:
        labels = app['Config']['Labels']
        require(labels.get(LIVE_LABEL) == run_id and labels.get('org.xiaohondou.release') == sha,
                'existing OVH application belongs to a different deployment')
        if app['State']['Running']:
            require(labels.get('org.xiaohondou.data-authority') == mode, 'running OVH application uses a different authority')
            if check_control_ready():
                return {'app_ready': True, 'authority': mode, 'id': app['Id']}
        else:
            require(app['State']['Status'] == 'exited' and app['State']['ExitCode'] == 0,
                    'previous OVH control failed. Check its private runtime logs')
            run('docker', 'rm', app['Id'])
            app = None
    if not app:
        variables = json.loads((folder / 'production-source-env.json').read_text())
        if mode == 'target':
            variables.update(live_promotion_env(run_id, variables))
        variables.update(AUTO_SETUP='false', INSTANCE_ROLE='control', INSTANCE_ID='ovh-us-01', DATA_DIR='/app/data',
                         SERVER_HOST='0.0.0.0', SERVER_PORT='8080', SERVER_TRUSTED_PROXIES=LIVE_DOCKER_GW,
                         SERVER_TRUSTED_INGRESS_PEER=LIVE_DOCKER_GW,
                         SERVER_TRUSTED_INGRESS_TOKEN_FILE='/run/secrets/sub2-ingress')
        atomic(folder / 'production-app.env', ''.join(f'{key}={value}\n' for key, value in variables.items()))
        path = STORE / run_id / 'appdata'
        args = ('docker', 'run', '-d', '--name', LIVE_APP, '--label', f'{LIVE_LABEL}={run_id}',
                '--label', f'org.xiaohondou.release={sha}', '--label', f'org.xiaohondou.data-authority={mode}',
                '--network', NETWORK, '--ip', LIVE_DOCKER_IP, '--publish', '127.0.0.1:8080:8080', '--restart', 'no',
                '--user', '1000:1000', '--workdir', '/app', '--security-opt', 'no-new-privileges:true',
                '--entrypoint', '/app/sub2api', '--env-file', str(folder / 'production-app.env'),
                '--mount', f'type=bind,src={folder}/sub2api,dst=/app/sub2api,readonly',
                '--mount', f'type=bind,src={folder}/resources,dst=/app/resources,readonly',
                '--mount', f'type=bind,src={path},dst=/app/data',
                '--mount', f'type=bind,src={folder}/app-proxy.token,dst=/run/secrets/sub2-ingress,readonly', old['Image'])
        run(*args)
    until = time.monotonic() + 100
    while time.monotonic() < until and docker(LIVE_APP)['State']['Running']:
        if check_control_ready():
            return {'app_ready': True, 'authority': mode, 'id': docker(LIVE_APP)['Id']}
        time.sleep(1)
    raise Stop('OVH control did not become ready. Keep maintenance active and review the private runtime logs')


@action
def live_restart_original(run_id, old_id, restart, node):
    folder = host_dir(run_id)
    require((guard_file(run_id)).is_file() and restart in ('no', 'always', 'unless-stopped'),
            'unexpected original application restart policy or maintenance state')
    old = docker(old_id)
    current = docker(LIVE_APP)
    require(old and old['Id'] == old_id, 'original application is missing')
    if node == 'ovh-us-01' and current and current['Id'] != old_id:
        require(current['Config']['Labels'].get(LIVE_LABEL) == run_id, 'OVH application identity changed')
        live_drain_app(run_id, old_id, 'stop')
        run('docker', 'rename', current['Id'], 'sub2api-ovh-stopped-' + run_id)
        current = None
    if not current:
        require(node == 'ovh-us-01' and old['Name'] == '/sub2api-ovh-legacy-' + run_id, 'unexpected original application name')
        run('docker', 'rename', old_id, LIVE_APP)
    else:
        require(current['Id'] == old_id, 'production port is owned by an unexpected container')
    if not old['State']['Running']:
        run('docker', 'start', old_id)
    run('docker', 'update', '--restart=' + restart, old_id)
    return {'original_ready': bool(get('curl', '-fsS', '--max-time', '10', 'http://127.0.0.1:8080/health/ready'))}


@action
def live_app_view(run_id):
    host_dir(run_id)
    row = docker(LIVE_APP)
    if not row:
        return {'present': False}
    labels = row['Config']['Labels']
    return {'present': True, 'id': row['Id'], 'state': row['State']['Status'], 'restart': row['HostConfig']['RestartPolicy']['Name'],
            'managed': labels.get(LIVE_LABEL) == run_id, 'mode': labels.get('org.xiaohondou.data-authority'),
            'commit': labels.get('org.xiaohondou.release')}


@action
def live_enable_restart(run_id, expected):
    result = live_app_view(run_id)
    require(result['managed'] and result['id'] == expected and check_control_ready(), 'OVH production control does not match')
    run('docker', 'update', '--restart=unless-stopped', expected)
    return live_app_view(run_id)


@action
def live_storage_admissions(run_id, expected, mode):
    host_dir(run_id)
    require(mode in ('freeze', 'verify', 'open') and set(expected) == {'postgres', 'redis'}, 'unexpected data admission action')
    for kind, name, port in (('postgres', PG, 5432), ('redis', REDIS, 6379)):
        row = docker(name)
        require(row and row['Id'] == expected[kind], 'DMIT data container changed')
        if not row['State']['Running']:
            require(mode == 'verify' and row['State']['Status'] == 'exited' and row['HostConfig']['RestartPolicy']['Name'] == 'no',
                    'DMIT storage stopped before admission fencing')
            continue
        if mode == 'freeze' and kind == 'postgres':
            require(pg_sql(PG, 'SELECT client_addr FROM pg_stat_replication;').splitlines() == [OVH_DATA],
                    'unexpected PostgreSQL replication peer')
        if mode == 'freeze' and kind == 'redis':
            links = redis(REDIS, 'CLIENT', 'LIST', 'TYPE', 'replica').splitlines()
            require(len(links) == 1 and f'addr={OVH_DATA}:' in links[0], 'unexpected Redis replication peer')
        filter_cmd = ('nsenter', '--target', str(row['State']['Pid']), '--net', '--', 'iptables', '-w', '5')
        rule = ('!', '-s', OVH_DATA + '/32', '!', '-i', 'lo', '-p', 'tcp', '--dport', str(port), '-m', 'comment',
                '--comment', 'sub2api-ovh-' + run_id, '-j', 'REJECT')
        exists = subprocess.run((*filter_cmd, '-C', 'INPUT', *rule), capture_output=True, timeout=12).returncode == 0
        if mode == 'freeze' and not exists:
            run(*filter_cmd, '-I', 'INPUT', '1', *rule)
        if mode == 'open' and exists:
            run(*filter_cmd, '-D', 'INPUT', *rule)
        state = subprocess.run((*filter_cmd, '-C', 'INPUT', *rule), capture_output=True, timeout=12).returncode
        require(state == (1 if mode == 'open' else 0), 'DMIT data network admission did not read back')
    return {'admissions': mode}


@action
def live_data_marker(run_id, side):
    host_dir(run_id)
    require(side in ('source', 'target'), 'unexpected data authority')
    name, cache = (PG, REDIS) if side == 'source' else (TARGET_PG, TARGET_REDIS)
    out = pg_sql(name, '''SELECT json_build_object(
        'last_usage', (SELECT COALESCE(max(id), 0) FROM usage_logs),
        'last_payment', (SELECT COALESCE(max(id), 0) FROM payment_orders),
        'ingress_schema', EXISTS (SELECT 1 FROM information_schema.columns WHERE
            table_schema = 'public' AND table_name = 'usage_logs' AND column_name = 'ingress_node_id')
    );''')
    result = json.loads(out)
    persistence = redis(cache, 'INFO', 'persistence')
    require('aof_enabled:1' in persistence.splitlines() and 'aof_last_write_status:ok' in persistence.splitlines(),
            'Redis AOF write health did not validate')
    return result


@action
def live_https_probe(run_id, hostname, path, network, short_token=''):
    host_dir(run_id)
    require(hostname in (LIVE_HOST, LIVE_CONTROL, LIVE_DOWNLOADS, *LIVE_ORIGINS.values()) and
            network in ('loopback', 'resolved') and re.fullmatch(r'/[a-zA-Z0-9_./?=&-]*', path), 'unexpected site probe URL')
    import socket
    with closing(HTTPSConnection(hostname, timeout=10, context=ssl.create_default_context())) as conn:
        if network == 'loopback':
            conn._create_connection = lambda _addr, timeout, source: socket.create_connection(('127.0.0.1', 443), timeout, source)
        headers = {'Host': hostname, 'Cache-Control': 'no-cache'}
        if short_token == 'runtime':
            app_env = env(docker(LIVE_APP))
            headers['X-Gateway-Routing-Token'] = app_env['GATEWAY_ROUTING_RUNTIME_TOKEN']
        elif short_token:
            headers['X-Sub2API-Origin-Auth'] = token(short_token)
            headers['X-Sub2API-Client-IP'] = '203.0.113.42'
        conn.request('GET', path, headers=headers)
        response = conn.getresponse()
        payload = response.read(2**20)
        result = {'status': response.status, 'content_type': response.getheader('Content-Type', ''),
                  'redirect_host': response.getheader('Location', '').split('/')[2:3],
                  'ray': bool(response.getheader('CF-Ray'))}
        if hostname == LIVE_DOWNLOADS and path == '/downloads/clients/fetch':
            result['requires_ticket'] = response.status == 403 and '登录后重新点击下载'.encode() in payload
        if path.startswith('/admin/settings') and response.status == 200:
            asset = re.search(rb'(?:src|href)="(/assets/[^"<>]+\.js)"', payload)
            require(asset, 'admin probe did not receive the embedded frontend')
            result['asset'] = asset.group(1).decode()
        if path in ('/health/ready', '/api/v1/settings/public', '/api/v1/gateway-routing/runtime') and response.status == 200:
            data = json.loads(payload)
            result['ready'] = data.get('status') == 'ready' and data.get('checks') == {'database': 'ok', 'redis': 'ok'}
            result['success'] = data.get('code') == 0
            result['instance'] = data.get('instance_id')
        return result
