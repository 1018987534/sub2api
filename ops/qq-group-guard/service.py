import argparse
import hashlib
import json
import os
import threading
import time
import urllib.parse
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from collections import OrderedDict
from core import Moderator, Store, PRIVILEGED, REPEAT_SECONDS, REPEAT_COUNT, REPEAT_MIN_CHARS
from cleanup import Cleanup
from classifier import Detector, quick_decision, uncertain_decision
from media import collect_segments
from sharing import SHARE_TYPES, share_types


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
        self.init_pipeline()
        self.connected = False
        self.last_frame, self.last_classification = 0, None
        self.last_error = None
        self.model_ready = False

    def init_pipeline(self):
        self.model_cache = OrderedDict()
        self.model_cache_lock = threading.Lock()
        self.media_lock = threading.Lock()
        self.stopping = threading.Event()

    @staticmethod
    def text_media(event, member=None):
        texts, images, _ = collect_segments(event.get('message', []))
        names, incomplete = [], False
        # Read both the name visible when sending and the fresh member record.
        # Never treat the group's title or quoted/forwarded authors as sender.
        for source in (event.get('sender') or {}, member or {}):
            if not isinstance(source, dict):
                incomplete = True
                continue
            if str(source.get('user_id', event.get('user_id'))) != str(event.get('user_id')):
                continue
            for field in ('card', 'nickname'):
                name = source.get(field)
                if name is None or name == '':
                    continue
                if not isinstance(name, str) or len(name) > 256:
                    incomplete = True
                    continue
                if name.strip() and name not in names:
                    names.append(name)
        return {'text': '\n'.join(texts)[:8000], 'member_names': names, 'incomplete_names': incomplete,
                'image_count': len(images), 'share_types': share_types(event.get('message', []))}

    def inspect_event(self, event, member):
        identity = self.text_media(event, member)
        names = {key: identity[key] for key in ('member_names', 'incomplete_names', 'share_types')}
        with self.media_lock:
            media = self.media.inspect(event, on_progress=lambda part: quick_decision(
                {**part, **names}, self.config.get('self_domains', ())))
        return {**media, **names}

    def preflight(self):
        login = self.api('get_login_info', {})
        if int(login['user_id']) != self.self_id:
            raise PermissionError('qq_identity_mismatch')
        own = self.api('get_group_member_info', {'group_id': self.group, 'user_id': self.self_id, 'no_cache': True})
        if own.get('role') not in PRIVILEGED:
            raise PermissionError('bot_not_group_admin')
        warm = self.analyse({'text': '今天接口返回正常，谢谢。', 'ocr': '', 'qr': [], 'images': [], 'incomplete': False})
        self.model_ready = warm['verdict'] == 'clean'
        # Identity and admin access stay mandatory even in strict mode.
        log('preflight', identity=True, admin=True, model=self.model_ready,
            fail_closed=True, mode=self.config.get('mode', 'observe'))

    def ingest(self, event):
        self.last_frame = int(time.time())
        if event.get('group_id') != self.group:
            return
        if event.get('post_type') == 'notice' and event.get('notice_type') == 'group_recall':
            self.cleanup.notice(event)
            return
        if event.get('post_type') == 'notice' and event.get('notice_type') in ('group_increase', 'group_decrease'):
            user = int(event['user_id'])
            if self.config.get('mode') != 'enforce' or user == self.self_id:
                return
            if event['notice_type'] == 'group_increase':
                self.moderator.renew_member(user)
            else:
                with self.moderator.member_lock(user):
                    self.store.await_rejoin(self.group, user, int(event.get('time', time.time())))
            return
        if event.get('post_type') == 'notice' and event.get('notice_type') == 'group_ban' and event.get('duration') == 0:
            if self.config.get('mode') != 'enforce':
                return
            operator = self.api('get_group_member_info', {'group_id': self.group, 'user_id': event.get('operator_id'), 'no_cache': True})
            if operator.get('role') in PRIVILEGED:
                user = int(event['user_id'])
                with self.moderator.member_lock(user):
                    target = self.moderator.roles(user)
                    if target.get('absent'):
                        self.store.await_rejoin(self.group, user)
                    elif not target.get('shut_up_timestamp'):
                        self.store.suspend(self.group, user)
                        log('human_unmute_respected')
            return
        if event.get('post_type') == 'message' and event.get('message_type') == 'group':
            self.cleanup.index(event)
        fast = bool(quick_decision(self.text_media(event), self.config.get('self_domains', ())))
        self.store.put(event, self.group, self.self_id, fast=fast,
                       repetition_since=int(self.config.get('policy_effective_at', 0)))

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

    def process_event(self, event, defer=False):
        started = time.monotonic()
        timing = {'queue_ms': max(0, time.time_ns() // 1_000_000 -
                                 event.get('_guard_received_ms', time.time_ns() // 1_000_000))}
        immediate = (self.store.repetition_decision(event)
                     or quick_decision(self.text_media(event), self.config.get('self_domains', ())))
        if (immediate and self.config.get('mode') == 'enforce'
                and int(event['time']) >= int(self.config.get('policy_effective_at', 0))
                and int(event['time']) >= self.store.activated_at
                and int(time.time()) - int(event['time']) <= 600):
            # apply() itself performs the fresh own/target permission check.
            # There is no OCR/model interval requiring a preceding duplicate.
            return self.complete(event, immediate, started, timing)
        member = self.moderator.roles(event['user_id'])
        if member['role'] in PRIVILEGED:
            return 'privileged'
        if self.config.get('mode') == 'enforce':
            state = self.store.member(self.group, event['user_id'])
            if state and state['permanent'] and self.moderator.returned(state, member):
                self.moderator.renew_member(event['user_id'])
                member = self.moderator.roles(event['user_id'])
            cleanup = self.cleanup.for_event(event, member)
            if cleanup is not None:
                log('member_cleanup', outcome=cleanup)
                return cleanup
        if int(time.time()) - int(event['time']) > 600:
            return 'stale'
        if int(event['time']) < int(self.config.get('policy_effective_at', 0)):
            return 'before_policy_change'
        decision = (self.store.repetition_decision(event)
                    or quick_decision(self.text_media(event, member), self.config.get('self_domains', ())))
        if decision:
            return self.complete(event, decision, started, timing)
        media_started = time.monotonic()
        try:
            media = self.inspect_event(event, member)
        except Exception as error:
            return self.complete(event, uncertain_decision('media_analysis_failed',
                                 error_type=type(error).__name__), started, timing)
        timing['media_ms'] = round((time.monotonic() - media_started) * 1000)
        decision = media.pop('_quick_decision', None) or quick_decision(media, self.config.get('self_domains', ()))
        if decision:
            return self.complete(event, decision, started, timing)
        if defer:
            # Only the original event is durable. Decoded media stays in this
            # bounded cache. A full cache must never stall OCR for later ads;
            # uncached media can be reconstructed by the model worker.
            with self.model_cache_lock:
                if len(self.model_cache) < 16:
                    key = (event['group_id'], str(event['message_id']))
                    self.model_cache[key] = (media, started, timing, time.monotonic())
            self.store.defer_model(event)
            return None
        analysis_started = time.monotonic()
        decision = self.analyse(media)
        timing['analysis_ms'] = round((time.monotonic() - analysis_started) * 1000)
        return self.complete(event, decision, started, timing)

    def analyse(self, media):
        try:
            return self.detector.evaluate(media)
        except Exception as error:
            return uncertain_decision('content_analysis_failed', error_type=type(error).__name__)

    def complete(self, event, decision, started, timing):
        if decision.get('verdict') not in ('ad', 'clean', 'uncertain'):
            decision = uncertain_decision('uncertain_classification_result')
        self.last_classification = {k: v for k, v in decision.items() if k not in ('evidence', 'visual_evidence')}
        moderation_started = time.monotonic()
        # Fast text and OCR can complete alongside the visual worker. Serialize
        # each member's punishment so a burst still creates only one incident.
        operations = {}
        with self.moderator.member_lock(event['user_id']):
            outcome = (self.moderator.apply(event, decision, metrics=operations) if self.config.get('mode') == 'enforce' else decision['verdict'])
        finished_ms = time.time_ns() // 1_000_000
        received_ms = event.get('_guard_received_ms')
        for operation, at_ms in operations.items():
            if received_ms is not None:
                timing['since_received_to_' + operation.removesuffix('_at_ms') + '_ms'] = max(0, at_ms - received_ms)
        log('classified', outcome=outcome, verdict=decision['verdict'], reason=decision['reason'],
            recall=self.store.recall_state(event), model_duration_ms=decision.get('model_duration_ms'),
            modality=decision.get('modality'), cache_hit=decision.get('cache_hit', False),
            message_ref=hashlib.sha256(str(event['message_id']).encode()).hexdigest()[:12],
            processing_ms=round((time.monotonic() - started) * 1000),
            moderation_ms=round((time.monotonic() - moderation_started) * 1000),
            since_received_ms=max(0, finished_ms - event.get('_guard_received_ms', finished_ms)),
            since_message_ms=max(0, finished_ms - int(event['time']) * 1000), **timing)
        return outcome

    def finish_event(self, event, outcome):
        # These are observed execution errors, never a classification-review
        # queue. Persist unknown writes without replaying an unsafe mutation.
        if outcome in ('unconfirmed', 'execution_unconfirmed', 'muted_recall_unknown',
                       'member_cleanup_unknown', 'member_cleanup_planned'):
            state = 'execution_unconfirmed'
        elif outcome == 'execution_failed' or outcome.endswith(('_failed', '_identity_mismatch')):
            state = 'execution_failed'
        elif outcome == 'uncertain':
            state = 'uncertain'
        else:
            state = 'done'
        self.store.finish(self.group, event['message_id'], state)

    def model_work(self):
        while not self.stopping.is_set():
            event = self.store.next_event(model=True)
            if not event:
                self.store.wait_for_event(model=True)
                continue
            outcome = 'execution_failed'
            try:
                key = (event['group_id'], str(event['message_id']))
                with self.model_cache_lock:
                    cached = self.model_cache.pop(key, None)
                if cached:
                    media, started, timing, queued = cached
                else:
                    started = queued = time.monotonic()
                    timing = {'media_rebuilt': True}
                    try:
                        member = self.moderator.roles(event['user_id'])
                        media = self.inspect_event(event, member)
                    except Exception as error:
                        media = {'_quick_decision': uncertain_decision('media_analysis_failed',
                                 error_type=type(error).__name__)}
                    timing['media_ms'] = round((time.monotonic() - started) * 1000)
                timing['model_queue_ms'] = round((time.monotonic() - queued) * 1000)
                analysis_started = time.monotonic()
                decision = media.pop('_quick_decision', None) or self.analyse(media)
                timing['analysis_ms'] = round((time.monotonic() - analysis_started) * 1000)
                outcome = self.complete(event, decision, started, timing)
            except Exception as error:
                self.last_error = type(error).__name__
                log('moderation_execution_failed', error=self.last_error, lane='model')
            finally:
                try:
                    self.finish_event(event, outcome)
                except Exception as error:
                    self.last_error = type(error).__name__
                    log('worker_error', error=self.last_error, lane='model')

    def sweep(self):
        while True:
            try:
                self.cleanup.tick()
            except Exception as error:
                self.last_error = type(error).__name__
                log('cleanup_read_failed', error=self.last_error)
            time.sleep(1)

    def work(self, fast=False):
        last_renew = 0
        while not self.stopping.is_set():
            try:
                if not fast and self.config.get('mode') == 'enforce':
                    for plan in self.store.pending():
                        with self.moderator.member_lock(plan['user_id']):
                            self.moderator.reconcile(plan, plan.get('event_time') or plan['created_at'])
                    if time.time() - last_renew >= 3600:
                        self.moderator.renew()
                        last_renew = time.time()
                event = self.store.next_event(fast=fast)
                if not event:
                    self.store.wait_for_event(fast=fast)
                    continue
                outcome = 'execution_failed'
                try:
                    outcome = self.process_event(event, defer=True)
                except Exception as error:
                    self.last_error = type(error).__name__
                    log('moderation_execution_failed', error=self.last_error)
                if outcome is not None:
                    self.finish_event(event, outcome)
            except Exception as error:
                self.last_error = type(error).__name__
                log('worker_error', error=self.last_error)
                time.sleep(5)

    def status(self):
        return {'ok': self.connected and self.model_ready, 'service': 'qq-group-guard', 'mode': self.config.get('mode'),
                'policy': 'strict-recall-permanent-repetition-v8',
                'repeated_message_action': 'recall_and_permanent_mute_without_model',
                'repetition': {'count': REPEAT_COUNT, 'window_seconds': REPEAT_SECONDS,
                               'min_normalized_chars': REPEAT_MIN_CHARS, 'scope': 'same_member_plain_text'},
                'external_share_action': 'recall_and_permanent_mute_without_model',
                'external_share_types': sorted(SHARE_TYPES),
                'member_name_audit': ['sender.card', 'sender.nickname', 'member.card', 'member.nickname'],
                'uncertain_content_action': 'recall_and_permanent_mute',
                'auto_action_confidence': 0,
                'confidence': self.config.get('confidence', 0.55),
                'ban_records_command': 'python service.py --bans',
                'pipeline': 'immediate-text-ocr-visual',
                'policy_effective_at': self.config.get('policy_effective_at', 0),
                'group_id': self.group, 'self_id': self.self_id, 'connected': self.connected, 'model_ready': self.model_ready,
                'last_frame': self.last_frame, 'last_classification': self.last_classification,
                'last_error': self.last_error, **self.store.status(), **self.cleanup.status()}

    def run(self):
        self.preflight()
        threading.Thread(target=self.listen, daemon=True).start()
        threading.Thread(target=self.work, daemon=True).start()
        threading.Thread(target=self.work, kwargs={'fast': True}, daemon=True).start()
        threading.Thread(target=self.model_work, daemon=True).start()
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
    parser.add_argument('--bans', action='store_true', help='Read-only persistent ban and renewal records')
    parser.add_argument('--user-id', type=int, help='Filter --bans by QQ user ID')
    args = parser.parse_args()
    path = os.environ.get('GUARD_CONFIG', '/run/guard/config.json')
    config = json.loads(Path(path).read_text())
    if args.bans:
        print(json.dumps(Store.ban_records(config['state_path'], int(config['group_id']), args.user_id), ensure_ascii=False))
        return
    token = Path(os.environ.get('ONEBOT_TOKEN_FILE', '/run/guard/onebot-token')).read_text().strip()
    if args.status:
        with urllib.request.urlopen('http://127.0.0.1:' + str(config.get('health_port', 17101)) + '/healthz', timeout=5) as response:
            print(response.read().decode())
    else:
        Service(config, token).run()

if __name__ == '__main__':
    main()
