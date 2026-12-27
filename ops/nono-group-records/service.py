#!/usr/bin/env python3
"""Independent authenticated views + passive collection. Python standard library."""
import argparse
import json
import os
import sqlite3
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from records import Archive, number

ASSETS = Path(__file__).parent / 'static'
NO_PROXY = urllib.request.build_opener(urllib.request.ProxyHandler({}))
READ_ACTIONS = {'get_login_info', 'get_group_member_list', 'get_group_msg_history', 'get_msg', 'get_group_member_info', 'get_stranger_info'}


# The deployed OneBot listens only inside the existing QQ network namespace.
# Use docker's supported exec transport; no host port or QQ configuration changes.
REMOTE_READER = r"""
import json,sys,urllib.request
try:
 p=json.loads(sys.stdin.readline())
 allowed={'/_events','/get_login_info','/get_group_member_list','/get_group_msg_history','/get_msg','/get_group_member_info','/get_stranger_info'}
 if p['path'] not in allowed:raise ValueError('read_only_path_required')
 token=open('/run/guard/onebot-token').read().strip()
 request=urllib.request.Request('http://127.0.0.1:3000'+p['path'],
  data=None if p['data'] is None else json.dumps(p['data']).encode(),
  headers={'Authorization':'Bearer '+token,'Content-Type':'application/json'})
 opener=urllib.request.build_opener(urllib.request.ProxyHandler({}))
 with opener.open(request,timeout=60 if p['path']=='/_events' else 25) as response:
  if p['path']=='/_events':
   for line in response:
    sys.stdout.buffer.write(line);sys.stdout.buffer.flush()
  else:sys.stdout.buffer.write(response.read(4000000))
except Exception as e:
 print(type(e).__name__,file=sys.stderr);sys.exit(2)
"""


class StreamResponse:
    def __init__(self, process):
        self.process = process
    def __enter__(self):
        return self.process.stdout
    def __exit__(self, kind, value, tb):
        process = self.process
        if process.poll() is None:
            process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill(); process.wait()
        process.stdout.close(); process.stderr.close()
        if kind is None and process.returncode not in {0, -15}:
            raise RuntimeError('onebot_stream_ended')


class OneBot:
    def __init__(self, url, token_path, container=None):
        self.url, self.token_path, self.container = url, token_path, container

    def command(self):
        return ['docker','exec','-i',self.container,'python','-u','-c',REMOTE_READER]

    def open(self, path, data=None, timeout=30):
        if self.container:
            if path != '/_events':
                raise ValueError('stream_path_required')
            process = subprocess.Popen(self.command(), stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            process.stdin.write((json.dumps({'path':path,'data':data})+'\n').encode())
            process.stdin.close()
            return StreamResponse(process)
        token = Path(self.token_path).read_text().strip()
        return NO_PROXY.open(urllib.request.Request(self.url + path,
            data=None if data is None else json.dumps(data).encode(),
            headers={'Authorization': 'Bearer ' + token, 'Content-Type': 'application/json'}), timeout=timeout)

    def call(self, action, data):
        if action not in READ_ACTIONS:
            raise ValueError('read_only_action_required')
        if self.container:
            result = subprocess.run(self.command(), input=(json.dumps({'path':'/'+action,'data':data})+'\n').encode(),
                stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=35)
            if result.returncode:
                raise RuntimeError('onebot_read_failed')
            result = json.loads(result.stdout)
        else:
            with self.open('/' + action, data) as response:
                result = json.load(response)
        if result.get('retcode') != 0 or result.get('status') == 'failed':
            raise RuntimeError('onebot_read_failed')
        return result.get('data')


def check_auth(token, upstream='http://127.0.0.1:15099'):
    if not token or len(token) > 512 or '\r' in token or '\n' in token:
        return 401
    try:
        with NO_PROXY.open(urllib.request.Request(upstream + '/api/auth/state',
                headers={'x-notrainmeow-token': token}), timeout=5) as response:
            result = json.load(response)
            if not isinstance(result, dict) or not isinstance(result.get('mustChangePassword'), bool):
                return 503
            return 403 if result['mustChangePassword'] else 200
    except urllib.error.HTTPError as error:
        return error.code if error.code in {401, 403} else 503
    except (OSError, ValueError):
        return 503


class Collector:
    def __init__(self, archive, api, config):
        self.archive, self.api, self.config = archive, api, config
        self.connected, self.last_frame, self.last_error = False, 0, None
        self.stop = threading.Event()
        self.recovery_attempted = set()
        self.refresh_error = None
        self.name_refresh = threading.Event()
        self.name_attempts = {}

    def maintenance(self):
        while not self.stop.is_set():
            try:
                login = self.api.call('get_login_info', {})
                if number(login.get('user_id')) != int(self.config['self_id']):
                    raise RuntimeError('identity_mismatch')
                observed = int(time.time())
                members = self.api.call('get_group_member_list', {'group_id': self.archive.group, 'no_cache': True})
                if not isinstance(members, list):
                    raise RuntimeError('invalid_roster')
                self.archive.roster(members, observed)
                self.refresh_error = None
                history = self.api.call('get_group_msg_history', {'group_id': self.archive.group, 'count': 100}) or {}
                for event in history.get('messages', []):
                    self.archive.ingest({**event, 'post_type': 'message', 'message_type': 'group'}, 'qq_history')
                self.archive.import_logs(self.config['logs_dir'])
                missing = self.archive.import_guard(self.config['guard_db'])
                self.name_refresh.set()
                for mid in missing[:200]:
                    if mid in self.recovery_attempted:
                        continue
                    self.recovery_attempted.add(mid)
                    try:
                        event = self.api.call('get_msg', {'message_id': mid})
                        if isinstance(event, dict):
                            self.archive.ingest({**event, 'post_type': 'message', 'message_type': 'group'}, 'qq_get_msg')
                    except (OSError, ValueError, RuntimeError):
                        pass  # Known ID with unavailable original remains explicitly unknown.
            except Exception as error:
                self.refresh_error = type(error).__name__
                print(json.dumps({'event': 'collection_refresh_error', 'type': self.refresh_error}), flush=True)
            self.stop.wait(300)

    def refresh_names_once(self):
        bans = self.archive.bans(self.config['guard_db'])
        candidates = self.archive.name_candidates(row['user_id'] for row in [*bans['list'], *bans['history']])
        now = int(time.time())
        eligible = [uid for uid in candidates if now-self.name_attempts.get(uid,0)>=3600]
        for uid in eligible[:100]:
            if self.stop.is_set():
                break
            self.name_attempts[uid] = now
            try:
                profile = self.api.call('get_group_member_info', {'group_id': self.archive.group, 'user_id': uid, 'no_cache': True})
                if isinstance(profile, dict) and number(profile.get('user_id')) == uid and number(profile.get('group_id')) == self.archive.group:
                    # Even a successful empty fallback cannot establish group membership or erase a known card.
                    self.archive.remember_name(uid, profile.get('card'), profile.get('nickname'), at=now)
            except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
                pass
            try:
                if self.archive.identity(uid)['name_type'] not in {'group_card','qq_nickname'}:
                    profile = self.api.call('get_stranger_info', {'user_id': uid, 'no_cache': True})
                    if isinstance(profile, dict) and number(profile.get('user_id')) == uid:
                        self.archive.remember_name(uid, nickname=profile.get('nickname'), at=now)
            except (OSError, ValueError, RuntimeError, subprocess.SubprocessError):
                continue

    def names(self):
        while not self.stop.is_set():
            self.name_refresh.wait(60)
            self.name_refresh.clear()
            if self.stop.is_set():
                break
            try:
                self.refresh_names_once()
            except (OSError, sqlite3.Error):
                pass

    def listen(self):
        delay = 1
        while not self.stop.is_set():
            try:
                with self.api.open('/_events', timeout=60) as response:
                    self.connected = True
                    self.last_error, delay = None, 1
                    print(json.dumps({'event': 'passive_stream_connected'}), flush=True)
                    data, size = [], 0
                    for raw in response:
                        self.last_frame = int(time.time())
                        size += len(raw)
                        if size > 2_000_000:
                            raise ValueError('frame_too_large')
                        line = raw.decode('utf8').rstrip('\r\n')
                        if line.startswith('data:'):
                            data.append(line[5:].lstrip())
                        elif not line:
                            if data:
                                event = json.loads('\n'.join(data))
                                if isinstance(event, dict):
                                    if self.archive.ingest(event) and event.get('post_type')=='notice':
                                        self.name_refresh.set()
                            data, size = [], 0
            except Exception as error:
                self.last_error = type(error).__name__
                print(json.dumps({'event': 'passive_stream_reconnect', 'type': self.last_error}), flush=True)
            self.connected = False
            self.stop.wait(delay)
            delay = min(delay * 2, 30)


def handler_for(archive, config, collector=None, authenticate=None):
    authenticate = authenticate or (lambda token: check_auth(token, config['webui_url']))
    assets = {'/group-records': ('index.html', 'text/html; charset=utf-8'),
              '/group-records/': ('index.html', 'text/html; charset=utf-8'),
              '/group-records-assets/app.js': ('app.js', 'text/javascript; charset=utf-8'),
              '/group-records-assets/menu.js': ('menu.js', 'text/javascript; charset=utf-8'),
              '/group-records-assets/style.css': ('style.css', 'text/css; charset=utf-8')}

    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass  # No query contents, credentials, or private messages in logs.

        def respond(self, status, data, content_type='application/json; charset=utf-8'):
            if not isinstance(data, bytes):
                data = json.dumps(data, ensure_ascii=False).encode()
            self.send_response(status)
            self.send_header('Content-Type', content_type)
            self.send_header('Content-Length', str(len(data)))
            self.send_header('Cache-Control', 'no-store')
            self.send_header('X-Content-Type-Options', 'nosniff')
            self.send_header('Referrer-Policy', 'no-referrer')
            self.send_header('X-Frame-Options', 'DENY')
            self.send_header('Content-Security-Policy', "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'none'; connect-src 'self'; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self):
            url = urllib.parse.urlsplit(self.path)
            if url.path in assets:
                filename, mime = assets[url.path]
                self.respond(200, (ASSETS / filename).read_bytes(), mime)
                return
            if url.path == '/health':
                self.respond(200, {'ok': True, 'connected': bool(collector and collector.connected)})
                return
            if not url.path.startswith('/api/group-records/'):
                self.respond(404, {'error': 'not_found'})
                return
            status = authenticate(self.headers.get('x-notrainmeow-token', ''))
            if status != 200:
                self.respond(status, {'error': {401: 'login_required', 403: 'password_change_required'}.get(status, 'login_service_unavailable')})
                return
            params = urllib.parse.parse_qs(url.query)
            try:
                user = params.get('user', [''])[0]
                if user and (not user.isascii() or not user.isdigit() or len(user) > 12):
                    raise ValueError('user')
                limit = int(params.get('limit', ['50'])[0])
                offset = int(params.get('offset', ['0'])[0])
                if not 1 <= limit <= 100 or not 0 <= offset <= 1000000:
                    raise ValueError('pagination')
                if url.path == '/api/group-records/summary':
                    result = archive.summary()
                    result['collector'] = {'connected': bool(collector and collector.connected),
                                           'last_frame': collector.last_frame if collector else 0,
                                           'last_error': collector.last_error if collector else None,
                                           'refresh_error': collector.refresh_error if collector else None}
                elif url.path == '/api/group-records/events':
                    result = archive.events(params.get('kind', [''])[0], number(user), limit, offset)
                elif url.path == '/api/group-records/members':
                    result = archive.members(number(user), limit, offset)
                elif url.path == '/api/group-records/bans':
                    result = archive.bans(config['guard_db'])
                else:
                    self.respond(404, {'error': 'not_found'}); return
                self.respond(200, result)
            except ValueError:
                self.respond(400, {'error': 'invalid_parameters'})
            except (OSError, sqlite3.Error):
                self.respond(503, {'error': 'data_temporarily_unavailable'})

        def do_POST(self):
            self.respond(405, {'error': 'read_only'})
        do_PUT = do_DELETE = do_PATCH = do_POST
    return Handler


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--config', required=True)
    args = parser.parse_args()
    config = json.loads(Path(args.config).read_text())
    os.umask(0o077)
    Path(config['database']).parent.mkdir(parents=True, exist_ok=True)
    archive = Archive(config['database'], config['group_id'])
    api = OneBot('http://127.0.0.1:3000', config['token_file'], config.get('onebot_container', 'qq-group-guard'))
    identity = api.call('get_login_info', {})
    if number(identity.get('user_id')) != int(config['self_id']):
        raise RuntimeError('identity_mismatch')
    collector = Collector(archive, api, config)
    for method in [collector.listen, collector.maintenance, collector.names]:
        threading.Thread(target=method, daemon=True).start()
    ThreadingHTTPServer(('127.0.0.1', 15100), handler_for(archive, config, collector)).serve_forever()


if __name__ == '__main__':
    main()
