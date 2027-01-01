import os
import tempfile
import threading
import unittest
from core import Store, Moderator, LONG_BAN_SECONDS
from classifier import corroborate, Detector
from media import allowed_media_url, MediaInspector
from unittest.mock import patch


class FakeQQ:
    def __init__(self, now):
        self.now = now
        self.role = 'member'
        self.own_role = 'admin'
        self.until = 0
        self.joined = now[0] - 500
        self.bans = []
        self.deletes = []
        self.recall_error = None
        self.fail_after_apply = False
        self.fail_before_apply = False

    def __call__(self, action, params):
        if action == 'delete_msg':
            self.deletes.append(params['message_id'])
            if self.recall_error:
                raise self.recall_error
            return None
        if action == 'get_group_member_info':
            return {'role': self.own_role if params['user_id'] == 99 else self.role,
                    'user_id': params['user_id'], 'join_time': self.joined,
                    'shut_up_timestamp': 0 if params['user_id'] == 99 else self.until}
        if action == 'get_group_member_list':
            return [{'user_id': 99, 'role': self.own_role}]
        if action == 'set_group_ban':
            self.bans.append(dict(params))
            if self.fail_before_apply:
                raise TimeoutError()
            self.until = self.now[0] + params['duration']
            if self.fail_after_apply:
                raise TimeoutError()
            return None
        raise AssertionError(action)


class ModerationTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.path = os.path.join(self.directory.name, 'state.db')
        self.store = Store(self.path, activated_at=9000)
        self.now = [10000]
        self.qq = FakeQQ(self.now)
        self.guard = Moderator(self.store, self.qq, 123, 99, lambda: self.now[0])
        self.event = {'post_type': 'message', 'message_type': 'group', 'group_id': 123,
                      'user_id': 7, 'message_id': -876, 'time': 10000, 'message': []}
        self.ad = {'verdict': 'ad', 'reason': 'test', 'evidence': ['代充']}

    def tearDown(self):
        self.store.db.close()
        self.directory.cleanup()

    def test_first_recalled_and_permanent_then_repeat_persistent(self):
        self.assertEqual('applied', self.guard.apply(self.event, self.ad))
        self.assertEqual(LONG_BAN_SECONDS, self.qq.bans[0]['duration'])
        self.assertEqual([-876], self.qq.deletes)
        self.assertEqual(1, self.store.member(123, 7)['permanent'])
        self.now[0] += LONG_BAN_SECONDS + 1
        self.qq.until = 0
        event = {**self.event, 'message_id': -875, 'time': self.now[0]}
        self.assertEqual('applied', self.guard.apply(event, self.ad))
        self.assertEqual(LONG_BAN_SECONDS, self.qq.bans[1]['duration'])
        self.store.db.close()
        self.store = Store(self.path, activated_at=999999)
        self.assertEqual(9000, self.store.activated_at)
        state = self.store.member(123, 7)
        self.assertEqual(2, state['count'])
        self.assertEqual(1, state['permanent'])

    def test_duplicate_and_queued_burst_do_not_count_twice(self):
        self.guard.apply(self.event, self.ad)
        self.assertEqual('same_incident', self.guard.apply(self.event, self.ad))
        self.now[0] += 20
        burst = {**self.event, 'message_id': 234, 'time': 10001}
        self.assertEqual('same_incident', self.guard.apply(burst, self.ad))
        self.assertEqual(1, len(self.qq.bans))
        self.assertEqual(1, self.store.member(123, 7)['count'])
        self.assertEqual([-876, 234], self.qq.deletes)

    def test_departure_is_not_manual_unmute_and_rejoin_restores_once(self):
        self.guard.apply(self.event, self.ad)
        self.qq.until = self.qq.joined = 0
        self.guard.renew()
        self.guard.renew()
        state = self.store.member(123, 7)
        self.assertEqual((1, 0), (state['permanent'], state['muted_until']))
        self.assertEqual(1, self.store.status()['awaiting_rejoin'])
        self.assertEqual(1, len(self.qq.bans))
        self.now[0] += 100
        self.qq.joined = self.now[0]
        self.guard.renew()
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
        self.assertEqual(0, self.store.status()['awaiting_rejoin'])
        self.assertEqual(1, self.store.member(123, 7)['count'])
        self.assertEqual(self.now[0] + LONG_BAN_SECONDS, self.store.member(123, 7)['muted_until'])
        self.qq.until = 0
        self.guard.renew()
        self.assertEqual(0, self.store.member(123, 7)['permanent'])
        self.assertEqual(2, len(self.qq.bans))

    def test_departure_before_classification_keeps_pending_policy_not_a_fake_mute(self):
        self.qq.joined = 0
        self.assertEqual('member_absent', self.guard.apply(self.event, self.ad))
        self.assertEqual('same_incident', self.guard.apply({**self.event, 'message_id': 123}, self.ad))
        self.assertFalse(self.qq.bans)
        self.assertEqual(0, self.store.status()['applied'])
        self.assertEqual(1, self.store.status()['awaiting_rejoin'])
        self.assertEqual([-876, 123], self.qq.deletes)
        self.store.db.close()
        self.store = Store(self.path)
        guard = Moderator(self.store, self.qq, 123, 99, lambda: self.now[0])
        self.qq.joined = self.now[0]
        self.qq.role = 'admin'
        guard.renew()
        self.assertFalse(self.qq.bans)
        self.assertFalse(self.store.member(123, 7)['permanent'])

    def test_join_time_recovers_missed_leave_and_join_notices(self):
        self.guard.apply(self.event, self.ad)
        self.now[0] += 200
        self.qq.joined = self.now[0] - 10
        self.qq.until = 0
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
        self.qq.until = 0
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
        self.assertFalse(self.store.member(123, 7)['permanent'])

    def test_existing_full_qq_mute_is_adopted_after_verification(self):
        self.qq.until = self.now[0] + LONG_BAN_SECONDS - 60
        self.assertEqual('applied', self.guard.apply(self.event, self.ad))
        self.assertFalse(self.qq.bans)
        self.assertEqual(self.qq.until, self.store.member(123, 7)['muted_until'])
        self.assertEqual(1, self.store.member(123, 7)['permanent'])

    def test_roster_fallback_requires_verified_group_access(self):
        self.guard.apply(self.event, self.ad)
        self.qq.joined = self.qq.until = 0
        self.guard.api = lambda action, params: [] if action == 'get_group_member_list' else self.qq(action, params)
        self.guard.renew()
        self.assertEqual('renewal_failed', Store.ban_records(self.path, 123)['renewal_events'][0]['kind'])
        self.assertTrue(self.store.member(123, 7)['permanent'])
        self.assertEqual(1, len(self.qq.bans))

    def test_independent_connections_confirm_one_plan_only_once(self):
        other = Store(self.path)
        attempted, result, errors = threading.Event(), [], []
        plan, _ = self.store.plan(self.event, LONG_BAN_SECONDS, self.ad, self.now[0])
        until = self.now[0] + LONG_BAN_SECONDS
        other.db.set_trace_callback(lambda sql: attempted.set() if sql.startswith('UPDATE actions') else None)
        self.store.db.execute('BEGIN IMMEDIATE')
        def reconcile_from_other_connection():
            try:
                result.append(other.confirm(plan, self.event['time'], until, self.now[0]))
            except Exception as error:
                errors.append(error)
        worker = threading.Thread(target=reconcile_from_other_connection)
        worker.start()
        try:
            self.assertTrue(attempted.wait(2))
            self.assertTrue(self.store.confirm(plan, self.event['time'], until, self.now[0]))
        finally:
            self.store.db.commit()
            worker.join(5)
            other.db.close()
        self.assertFalse(worker.is_alive())
        self.assertEqual([], errors)
        self.assertEqual([False], result)
        self.assertEqual(1, self.store.db.execute('SELECT COUNT(*) FROM ban_events').fetchone()[0])
        self.assertEqual(1, self.store.member(123, 7)['count'])

    def test_group_owner_admin_and_self_exempt(self):
        for role in ['owner', 'admin']:
            self.qq.role = role
            self.assertEqual('privileged', self.guard.apply(self.event, self.ad))
        self.assertEqual('out_of_scope', self.guard.apply({**self.event, 'user_id': 99}, self.ad))
        self.assertFalse(self.qq.bans)
        self.assertFalse(self.qq.deletes)

    def test_bot_permission_and_unknown_role_fail_closed(self):
        self.qq.own_role = 'member'
        with self.assertRaises(PermissionError):
            self.guard.apply(self.event, self.ad)
        self.qq.own_role, self.qq.role = 'admin', 'unknown'
        with self.assertRaises(PermissionError):
            self.guard.apply(self.event, self.ad)
        self.assertFalse(self.qq.bans)

    def test_other_group_stale_and_non_ad_never_muted(self):
        self.assertEqual('out_of_scope', self.guard.apply({**self.event, 'group_id': 321}, self.ad))
        self.assertEqual('stale', self.guard.apply({**self.event, 'time': 8000}, self.ad))
        self.assertEqual('clean', self.guard.apply(self.event, {'verdict': 'clean'}))
        self.assertFalse(self.qq.bans)

    def test_timeout_after_success_readback_counts_once(self):
        self.qq.fail_after_apply = True
        self.assertEqual('applied', self.guard.apply(self.event, self.ad))
        self.assertEqual(1, self.store.member(123, 7)['count'])
        self.guard.apply(self.event, self.ad)
        self.assertEqual(1, len(self.qq.bans))

    def test_timeout_without_success_never_replays_mutation(self):
        self.qq.fail_before_apply = True
        self.assertEqual('unconfirmed', self.guard.apply(self.event, self.ad))
        self.assertIsNone(self.store.member(123, 7))
        plan = self.store.pending()[0]
        self.now[0] += 95
        self.assertEqual('execution_unconfirmed', self.guard.reconcile(plan, self.event['time']))
        self.assertEqual(1, len(self.qq.bans))
        self.assertIsNone(self.store.member(123, 7))

    def test_recall_failure_does_not_skip_permanent_mute(self):
        self.qq.recall_error = RuntimeError('onebot_delete_msg_retcode_1')
        self.assertEqual('muted_recall_failed', self.guard.apply(self.event, self.ad))
        self.assertEqual(1, self.store.member(123, 7)['permanent'])
        self.assertEqual(1, self.store.status()['recall_failed'])
        self.assertEqual('same_incident', self.guard.apply(self.event, self.ad))
        self.assertEqual(1, len(self.qq.deletes))

    def test_unknown_recall_never_replayed_after_restart(self):
        self.qq.recall_error = TimeoutError()
        self.assertEqual('muted_recall_unknown', self.guard.apply(self.event, self.ad))
        self.store.db.close()
        self.store = Store(self.path)
        self.guard.store = self.store
        self.assertEqual('same_incident', self.guard.apply(self.event, self.ad))
        self.assertEqual(1, len(self.qq.deletes))
        self.assertEqual(1, len(self.qq.bans))
        self.assertEqual(1, self.store.status()['recall_unknown'])

    def test_recall_is_attempted_before_mute(self):
        calls = []
        original = self.guard.api
        def api(action, params):
            calls.append(action)
            return original(action, params)
        self.guard.api = api
        self.guard.apply(self.event, self.ad)
        self.assertLess(calls.index('delete_msg'), calls.index('set_group_ban'))

    def make_permanent(self):
        self.guard.apply(self.event, self.ad)

    def test_renew_long_ban_and_respect_manual_unmute(self):
        self.make_permanent()
        self.now[0] = self.qq.until - 300
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
        self.assertEqual(LONG_BAN_SECONDS, self.qq.bans[-1]['duration'])
        self.qq.until = 0
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
        self.assertEqual(0, self.store.member(123, 7)['permanent'])

    def test_promotion_cancels_renewal(self):
        self.make_permanent()
        self.qq.role = 'admin'
        self.guard.renew()
        self.assertEqual(1, len(self.qq.bans))
        self.assertEqual(0, self.store.member(123, 7)['permanent'])

    def test_durable_inbox_scoped_and_deduplicated(self):
        self.assertTrue(self.store.put(self.event, 123, 99))
        self.assertFalse(self.store.put(self.event, 123, 99))
        self.assertFalse(self.store.put({**self.event, 'group_id': 321}, 123, 99))
        self.assertFalse(self.store.put({**self.event, 'message_id': 12, 'time': 8000}, 123, 99))
        self.assertEqual(-876, self.store.next_event()['message_id'])
        self.store.finish(123, -876)
        self.assertIsNone(self.store.next_event())


class EvidenceTests(unittest.TestCase):
    def setUp(self):
        self.result = {'is_ad': True, 'confidence': 0.99, 'intent': 'sale', 'quote_or_question': False, 'evidence': ['低价代充', '加我微信']}
        self.media = {'text': '长期低价代充，20元包月，加我微信spam123下单', 'ocr': '', 'qr': [], 'images': [], 'incomplete': False}

    def test_grounded_solicitation_and_image_ocr(self):
        self.assertEqual('ad', corroborate(self.result, self.media)['verdict'])
        image = {**self.media, 'text': '', 'ocr': self.media['text']}
        self.assertEqual('ad', corroborate(self.result, image)['verdict'])

    def test_model_sale_label_for_questions_is_marked_uncertain(self):
        for text in ['这个模型20元包月吗？', '开源项目怎么安装？', '扫码查看系统错误日志吗？']:
            sample = {**self.media, 'text': text}
            self.assertEqual('uncertain', corroborate({**self.result, 'evidence': [text]}, sample)['verdict'])

    def test_missing_evidence_and_low_confidence_are_marked_uncertain(self):
        for changed in [{'evidence': ['不存在的原文']}, {'confidence': 0.2}, {'confidence': float('nan')}]:
            self.assertEqual('uncertain', corroborate({**self.result, **changed}, self.media)['verdict'])

    def test_strict_ad_content_cannot_be_exempted_by_a_quote_label(self):
        self.assertEqual('ad', corroborate({**self.result, 'quote_or_question': True}, self.media)['verdict'])

    def test_comma_joined_observed_facts_are_individually_grounded(self):
        result = {**self.result, 'evidence': ['低价、代充、包月、下单、20元', '加我、微信、https://ads.example.org']}
        self.assertEqual('ad', corroborate(result, self.media)['verdict'])
        self.assertEqual('uncertain', corroborate({**result, 'evidence': ['伪造证据、原文没有']}, self.media)['verdict'])

    def test_incomplete_image_blocks_conservatively(self):
        sample = {**self.media, 'text': '', 'ocr': self.media['text'], 'incomplete': True}
        self.assertEqual('ad', corroborate(self.result, sample)['verdict'])

    def test_malformed_model_booleans_block_conservatively(self):
        for changed in [{'is_ad': 'false'}, {'is_ad': 1}, {'quote_or_question': None}, {'evidence': '低价代充'}]:
            self.assertEqual('uncertain', corroborate({**self.result, **changed}, self.media)['verdict'])

    def test_private_ip_and_non_qq_image_targets_rejected(self):
        for target in ['http://127.0.0.1/a', 'https://evil.example/image', 'file:///etc/passwd']:
            with self.assertRaises(ValueError):
                allowed_media_url(target)
        addresses = [(2, 1, 6, '', ('127.0.0.1', 443))]
        with patch('socket.getaddrinfo', return_value=addresses):
            with self.assertRaises(ValueError):
                allowed_media_url('https://gchat.qpic.cn/image')

    def test_only_suspected_promotion_is_distinguished_from_grounded_ads(self):
        sample = {**self.media, 'text': '限时特价 免费试用'}
        result = {**self.result, 'is_ad': False, 'suspected_ad': True,
                  'confidence': 0.6, 'evidence': ['限时特价']}
        self.assertEqual('uncertain', corroborate(result, sample)['verdict'])

    def test_sexual_text_without_any_commercial_or_contact_evidence(self):
        result = {**self.result, 'is_ad': False, 'is_sexual': True,
                  'intent': 'adult', 'confidence': 0.9, 'evidence': ['裸聊']}
        self.assertEqual('ad', corroborate(result, {**self.media, 'text': '裸聊'})['verdict'])

    def test_visual_only_ad_and_sexual_paths_do_not_require_ocr(self):
        sample = {'text': '', 'ocr': '', 'qr': [], 'images': ['synthetic-placeholder'], 'incomplete': False}
        for sexual in (False, True):
            result = {**self.result, 'is_ad': not sexual, 'is_sexual': sexual,
                      'evidence': [], 'visual_evidence': '合成视觉审核结果占位，不是真实色情图片',
                      'intent': 'adult' if sexual else 'sale'}
            self.assertEqual('ad', corroborate(result, sample)['verdict'])
            self.assertEqual('uncertain', corroborate(result, {**sample, 'images': []})['verdict'])

    def test_invalid_flags_and_out_of_range_confidence_block_conservatively(self):
        for changed in [{'is_sexual': 'true'}, {'suspected_ad': 1},
                        {'visual_evidence': ['bad']}, {'confidence': 1.1}]:
            self.assertEqual('uncertain', corroborate({**self.result, **changed}, self.media)['verdict'])

    def test_fifth_image_is_still_classified_and_hit_returns_immediately(self):
        detector = Detector({})
        seen = []
        def evaluate(sample):
            seen.extend(sample['images'])
            return {'verdict': 'ad' if sample['images'] == ['hit'] else 'clean', 'reason': 'mock'}
        detector._evaluate_one = evaluate
        result = detector.evaluate({'images': ['a', 'b', 'c', 'd', 'hit', 'unused']})
        self.assertEqual('ad', result['verdict'])
        self.assertEqual(4, result['image_index'])
        self.assertEqual(['a', 'b', 'c', 'd', 'hit'], seen)

    def test_unreadable_content_is_marked_uncertain(self):
        detector = Detector({})
        detector._evaluate_one = lambda media: {'verdict': 'clean', 'reason': 'mock'}
        self.assertEqual('uncertain', detector.evaluate({'images': [], 'incomplete': True})['verdict'])

    def test_media_no_longer_silently_discards_frames_after_first_four(self):
        inspector = object.__new__(MediaInspector)
        inspector.image = lambda content: {'ocr': [], 'qr': [], 'images': ['frame'] * 3}
        event = {'message': [{'type': 'image', 'data': {'url': 'https://gchat.qpic.cn/test'}}] * 8}
        with patch('media.download', return_value=b'synthetic'):
            result = inspector.inspect(event)
        self.assertEqual(24, len(result['images']))
        self.assertFalse(result['incomplete'])


if __name__ == '__main__':
    unittest.main()
