import argparse
import json
import os
import threading
import time
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from core import Moderator, Store, PRIVILEGED
from cleanup import Cleanup
from classifier import Detector


def log(kind, **values):
    print(json.dumps({'at': int(time.time()), 'kind': kind, **values}, ensure_ascii=False), flush=True)


class OneBot:
    def __init__(self, url, token):
        self.url, self.token = url.rstrip('/'), token
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def request(self, path, data=None, timeout=25):
        return self.opener.open(urllib.request.Request(self.url + path,
            data=None if data is None else json.dumps(data).encode(),
            headers={'Authorization': 'Bearer ' + self.token, 'Content-Type': 'application/json'}), timeout=timeout)

    def __call__(self, action, params):
        with self.request('/' + action, params) as response:
            result = json.load(response)
        if result.get('retcode') != 0 or result.get('status') == 'failed':
            raise RuntimeError('onebot_' + action + '_retcode_' + str(result.get('retcode')))
        return result.get('data')


class Service:
    def __init__(self, config, token):
        from media import MediaInspector
        self.config = config
        self.group, self.self_id = int(config['group_id']), int(config['self_id'])
        for key in ['onebot_url', 'model_url']:
            url = urllib.parse.urlsplit(config[key])
            if url.scheme != 'http' or url.hostname != '127.0.0.1' or url.username or url.password:
                raise ValueError('loopback_' + key + '_required')
        self.store = Store(config['state_path'])
        self.api = OneBot(config['onebot_url'], token)
        self.moderator = Moderator(self.store, self.api, self.group, self.self_id)
        self.cleanup = Cleanup(self.moderator, seed=config.get('mode') == 'enforce')
        if config.get('mode') == 'enforce':
            self.moderator.cleanup = self.cleanup
        self.detector, self.media = Detector(config), MediaInspector(self.api)
        self.connected = False
        self.last_frame, self.last_classification = 0, None
        self.last_error = None
        self.model_ready = False

    def preflight(self):
        login = self.api('get_login_info', {})
        if int(login['user_id']) != self.self_id:
            raise PermissionError('qq_identity_mismatch')
        own = self.api('get_group_member_info', {'group_id': self.group, 'user_id': self.self_id, 'no_cache': True})
        if own.get('role') not in PRIVILEGED:
            raise PermissionError('bot_not_group_admin')
        warm = self.detector.evaluate({'text': '今天接口返回正常，谢谢。', 'ocr': '', 'qr': [], 'images': [], 'incomplete': False})
        self.model_ready = warm['verdict'] == 'clean'
        if not self.model_ready:
            raise RuntimeError('model_clean_preflight_failed')
        log('preflight', identity=True, admin=True, model=True, mode=self.config.get('mode', 'observe'))

    def ingest(self, event):
        self.last_frame = int(time.time())
        if event.get('group_id') != self.group:
            return
        if event.get('post_type') == 'notice' and event.get('notice_type') == 'group_recall':
            self.cleanup.notice(event)
            return
        if event.get('post_type') == 'notice' and event.get('notice_type') == 'group_ban' and event.get('duration') == 0:
            operator = self.api('get_group_member_info', {'group_id': self.group, 'user_id': event.get('operator_id'), 'no_cache': True})
            if operator.get('role') in PRIVILEGED:
                self.store.suspend(self.group, int(event['user_id']))
                log('human_unmute_respected')
            return
        if event.get('post_type') == 'message' and event.get('message_type') == 'group':
            self.cleanup.index(event)
        self.store.put(event, self.group, self.self_id)

    def listen(self):
        delay = 1
        while True:
            try:
                with self.api.request('/_events', timeout=60) as response:
                    self.connected = True
                    delay = 1
                    log('event_stream_connected')
                    history = self.api('get_group_msg_history', {'group_id': self.group, 'count': 100})
                    for missed in sorted(history.get('messages', []), key=lambda item: item.get('time', 0)):
                        self.ingest({**missed, 'post_type': 'message', 'message_type': 'group'})
                    data = []
                    for raw in response:
                        if len(raw) > 2_000_000:
                            raise ValueError('event_frame_limit')
                        line = raw.decode('utf-8').rstrip('\r\n')
                        if line.startswith('data:'):
                            data.append(line[5:].lstrip())
                        elif line == '' and data:
                            payload = json.loads('\n'.join(data))
                            data = []
                            self.ingest(payload)
                        elif line.startswith(':'):
                            self.last_frame = int(time.time())
            except Exception as error:
                self.last_error = type(error).__name__
                log('event_stream_reconnect', error=self.last_error, delay=delay)
            self.connected = False
            time.sleep(delay)
            delay = min(delay * 2, 30)

    def process_event(self, event):
        member = self.moderator.roles(event['user_id'])
        if member['role'] in PRIVILEGED:
            return 'privileged'
        if self.config.get('mode') == 'enforce':
            cleanup = self.cleanup.for_event(event, member)
            if cleanup is not None:
                log('member_cleanup', outcome=cleanup)
                return cleanup
        if int(time.time()) - int(event['time']) > 600:
            return 'stale'
        if int(event['time']) < int(self.config.get('policy_effective_at', 0)):
            return 'before_policy_change'
        decision = self.detector.evaluate(self.media.inspect(event))
        self.last_classification = {k: v for k, v in decision.items() if k not in ('evidence', 'visual_evidence')}
        outcome = (self.moderator.apply(event, decision) if self.config.get('mode') == 'enforce' else decision['verdict'])
        log('classified', outcome=outcome, verdict=decision['verdict'], reason=decision['reason'],
            recall=self.store.recall_state(event), model_duration_ms=decision.get('model_duration_ms'))
        return outcome

    def sweep(self):
        while True:
            try:
                self.cleanup.tick()
            except Exception as error:
                self.last_error = type(error).__name__
                log('cleanup_read_failed', error=self.last_error)
            time.sleep(1)

    def work(self):
        last_renew = 0
        while True:
            try:
                if self.config.get('mode') == 'enforce':
                    for plan in self.store.pending():
                        self.moderator.reconcile(plan, plan.get('event_time') or plan['created_at'])
                    if time.time() - last_renew >= 3600:
                        self.moderator.renew()
                        last_renew = time.time()
                event = self.store.next_event()
                if not event:
                    time.sleep(1)
                    continue
                outcome = 'review'
                try:
                    outcome = self.process_event(event)
                except Exception as error:
                    self.last_error = type(error).__name__
                    log('message_review_required', error=self.last_error)
                needs_review = (outcome in ('review', 'unconfirmed') or outcome.startswith('muted_recall_')
                                or outcome in ('member_cleanup_review', 'member_cleanup_failed',
                                               'member_cleanup_unknown', 'member_cleanup_planned'))
                self.store.finish(self.group, event['message_id'], 'review' if needs_review else 'done')
            except Exception as error:
                self.last_error = type(error).__name__
                log('worker_error', error=self.last_error)
                time.sleep(5)

    def status(self):
        return {'ok': self.connected and self.model_ready, 'service': 'qq-group-guard', 'mode': self.config.get('mode'),
                'policy': 'suspected-ad-sexual-recall-permanent-v2', 'confidence': self.config.get('confidence', 0.55),
                'policy_effective_at': self.config.get('policy_effective_at', 0),
                'group_id': self.group, 'self_id': self.self_id, 'connected': self.connected, 'model_ready': self.model_ready,
                'last_frame': self.last_frame, 'last_classification': self.last_classification,
                'last_error': self.last_error, **self.store.status(), **self.cleanup.status()}

    def run(self):
        self.preflight()
        threading.Thread(target=self.listen, daemon=True).start()
        threading.Thread(target=self.work, daemon=True).start()
        if self.config.get('mode') == 'enforce':
            threading.Thread(target=self.sweep, daemon=True).start()
        service = self
        class Health(BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path != '/healthz':
                    self.send_error(404)
                    return
                payload = json.dumps(service.status()).encode()
                self.send_response(200)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)
            def log_message(self, *args):
                pass
        ThreadingHTTPServer(('127.0.0.1', int(self.config.get('health_port', 17101))), Health).serve_forever()


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--status', action='store_true')
    args = parser.parse_args()
    path = os.environ.get('GUARD_CONFIG', '/run/guard/config.json')
    config = json.loads(Path(path).read_text())
    token = Path(os.environ.get('ONEBOT_TOKEN_FILE', '/run/guard/onebot-token')).read_text().strip()
    if args.status:
        with urllib.request.urlopen('http://127.0.0.1:' + str(config.get('health_port', 17101)) + '/healthz', timeout=5) as response:
            print(response.read().decode())
    else:
        Service(config, token).run()

if __name__ == '__main__':
    main()
