import os
import tempfile
import unittest
from core import Store, Moderator, LONG_BAN_SECONDS
from classifier import corroborate
from media import allowed_media_url
from unittest.mock import patch


class FakeQQ:
    def __init__(self, now):
        self.now = now
        self.role = 'member'
        self.own_role = 'admin'
        self.until = 0
        self.bans = []
        self.fail_after_apply = False
        self.fail_before_apply = False

    def __call__(self, action, params):
        if action == 'get_group_member_info':
            return {'role': self.own_role if params['user_id'] == 99 else self.role,
                    'shut_up_timestamp': 0 if params['user_id'] == 99 else self.until}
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

    def test_first_one_hour_then_repeat_long_and_persistent(self):
        self.assertEqual('applied', self.guard.apply(self.event, self.ad))
        self.assertEqual(3600, self.qq.bans[0]['duration'])
        self.now[0] += 3601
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

    def test_group_owner_admin_and_self_exempt(self):
        for role in ['owner', 'admin']:
            self.qq.role = role
            self.assertEqual('privileged', self.guard.apply(self.event, self.ad))
        self.assertEqual('out_of_scope', self.guard.apply({**self.event, 'user_id': 99}, self.ad))
        self.assertFalse(self.qq.bans)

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
        self.assertEqual('review', self.guard.reconcile(plan, self.event['time']))
        self.assertEqual(1, len(self.qq.bans))
        self.assertIsNone(self.store.member(123, 7))

    def make_permanent(self):
        self.guard.apply(self.event, self.ad)
        self.now[0] += 3601
        self.qq.until = 0
        self.guard.apply({**self.event, 'message_id': 789, 'time': self.now[0]}, self.ad)

    def test_renew_long_ban_and_respect_manual_unmute(self):
        self.make_permanent()
        self.now[0] = self.qq.until - 300
        self.guard.renew()
        self.assertEqual(3, len(self.qq.bans))
        self.assertEqual(LONG_BAN_SECONDS, self.qq.bans[-1]['duration'])
        self.qq.until = 0
        self.guard.renew()
        self.assertEqual(3, len(self.qq.bans))
        self.assertEqual(0, self.store.member(123, 7)['permanent'])

    def test_promotion_cancels_renewal(self):
        self.make_permanent()
        self.qq.role = 'admin'
        self.guard.renew()
        self.assertEqual(2, len(self.qq.bans))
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

    def test_normal_price_link_or_qr_alone_not_sufficient(self):
        for text in ['这个模型20元包月吗？', '开源项目 https://github.com/a/b', '扫码查看系统错误日志']:
            sample = {**self.media, 'text': text}
            self.assertEqual('review', corroborate({**self.result, 'evidence': [text]}, sample)['verdict'])

    def test_quotes_questions_hallucinated_evidence_and_low_confidence(self):
        for changed in [{'quote_or_question': True}, {'evidence': ['不存在的原文']}, {'confidence': 0.8}, {'confidence': float('nan')}]:
            self.assertEqual('review', corroborate({**self.result, **changed}, self.media)['verdict'])

    def test_incomplete_image_cannot_supply_only_evidence(self):
        sample = {**self.media, 'text': '', 'ocr': self.media['text'], 'incomplete': True}
        self.assertEqual('review', corroborate(self.result, sample)['verdict'])

    def test_malformed_model_booleans_are_never_enforced(self):
        for changed in [{'is_ad': 'false'}, {'is_ad': 1}, {'quote_or_question': None}, {'evidence': '低价代充'}]:
            self.assertEqual('review', corroborate({**self.result, **changed}, self.media)['verdict'])

    def test_private_ip_and_non_qq_image_targets_rejected(self):
        for target in ['http://127.0.0.1/a', 'https://evil.example/image', 'file:///etc/passwd']:
            with self.assertRaises(ValueError):
                allowed_media_url(target)
        addresses = [(2, 1, 6, '', ('127.0.0.1', 443))]
        with patch('socket.getaddrinfo', return_value=addresses):
            with self.assertRaises(ValueError):
                allowed_media_url('https://gchat.qpic.cn/image')


if __name__ == '__main__':
    unittest.main()
