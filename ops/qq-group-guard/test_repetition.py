"""Repeated-message behavior, with isolated state and fake QQ writes only."""
import os
import tempfile
import unittest
from unittest.mock import Mock, patch
from concurrent.futures import ThreadPoolExecutor

from cleanup import Cleanup
from core import Moderator, Store, LONG_BAN_SECONDS
from service import Service
from test_cleanup import FakeHistory


class RepetitionTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.path = os.path.join(self.directory.name, 'state.db')
        self.now = [10000]
        self.clock = patch('service.time.time', side_effect=lambda: self.now[0])
        self.nanoclock = patch('core.time.time_ns', side_effect=lambda: self.now[0] * 10**9)
        self.clock.start()
        self.nanoclock.start()
        self.addCleanup(self.clock.stop)
        self.addCleanup(self.nanoclock.stop)
        self.qq = FakeHistory(self.now)
        self.store = Store(self.path, activated_at=9000)
        self.wire()

    def tearDown(self):
        self.store.db.close()
        self.directory.cleanup()

    def wire(self, mode='enforce'):
        self.guard = Moderator(self.store, self.qq, 123, 99, lambda: self.now[0])
        self.cleanup = Cleanup(self.guard, seed=mode == 'enforce')
        if mode == 'enforce':
            self.guard.cleanup = self.cleanup
        self.service = object.__new__(Service)
        self.service.init_pipeline()
        self.service.config = {'mode': mode, 'policy_effective_at': 9900}
        self.service.group, self.service.self_id = 123, 99
        self.service.store, self.service.api = self.store, self.qq
        self.service.moderator, self.service.cleanup = self.guard, self.cleanup
        self.service.media = Mock()
        self.service.media.inspect.return_value = {'text': '普通讨论内容', 'images': [], 'incomplete': False}
        self.service.detector = Mock()
        self.service.detector.evaluate.return_value = {'verdict': 'clean', 'reason': 'fixture'}

    def receive(self, number, text='为什么中国人不会打麻将', when=None, user=7, **extra):
        event = {'post_type': 'message', 'message_type': 'group', 'group_id': 123,
                 'user_id': user, 'message_id': number, 'time': self.now[0] if when is None else when,
                 'sender': {'user_id': user}, 'message': [{'type': 'text', 'data': {'text': text}}], **extra}
        self.qq.messages[number] = event
        self.service.ingest(event)
        return event

    def trigger(self):
        event = self.store.next_event(fast=True)
        self.assertIsNotNone(event, 'third distinct repeat must enter the fast queue')
        result = self.service.process_event(event)
        self.service.finish_event(event, result)
        return event, result

    def flush(self):
        for _ in range(12):
            self.cleanup.tick()
            self.now[0] += 1

    def test_original_three_messages_bypass_clean_model_and_recall_whole_burst(self):
        self.receive(11, when=9996)
        self.receive(12)
        self.receive(13)
        event, result = self.trigger()
        self.assertEqual(13, event['message_id'])
        self.assertEqual('applied', result)
        self.service.detector.evaluate.assert_not_called()
        self.service.media.inspect.assert_not_called()
        self.flush()
        self.assertEqual([11, 12, 13], sorted(self.qq.deleted))
        self.assertEqual([LONG_BAN_SECONDS], [ban['duration'] for ban in self.qq.bans])
        self.assertEqual((1, 1), (self.store.member(123, 7)['count'], self.store.member(123, 7)['permanent']))

    def test_cleaned_payloads_and_restart_do_not_forget_first_two(self):
        for number in (11, 12):
            self.receive(number)
            event = self.store.next_event()
            result = self.service.process_event(event)
            self.service.finish_event(event, result)
        self.store.db.close()
        self.store = Store(self.path)
        self.wire()
        self.receive(13)
        self.assertEqual('applied', self.trigger()[1])

    def test_duplicate_delivery_and_two_repeats_do_not_trigger(self):
        for number in (11, 11, 11, 12, 12):
            self.receive(number)
        self.assertIsNone(self.store.next_event(fast=True))
        self.assertFalse(self.qq.bans)

    def test_concurrent_redelivery_still_creates_only_one_incident(self):
        with ThreadPoolExecutor(max_workers=6) as workers:
            list(workers.map(self.receive, [11, 12, 13] * 5))
        self.assertEqual('applied', self.trigger()[1])
        self.assertIsNone(self.store.next_event(fast=True))
        self.flush()
        self.assertEqual([11, 12, 13], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))

    def test_queued_trigger_survives_restart(self):
        for number in (11, 12, 13):
            self.receive(number)
        self.store.db.close()
        self.store = Store(self.path)
        self.wire()
        self.assertEqual('applied', self.trigger()[1])

    def test_large_prefixes_and_mixed_media_are_not_plain_text_duplicates(self):
        for number in (11, 12, 13):
            self.receive(number, text='a' * 8001 + str(number))
        for number in (21, 22, 23):
            self.receive(number, message=[{'type': 'text', 'data': {'text': '正常讨论附图内容'}},
                                         {'type': 'image', 'data': {'url': 'synthetic'}}])
        self.assertIsNone(self.store.next_event(fast=True))
        self.assertFalse(self.qq.bans)

    def test_window_different_senders_and_small_chat_do_not_accumulate(self):
        for offset, text in enumerate(('谢谢老板', '好', '666')):
            for number in range(101 + offset * 10, 104 + offset * 10):
                self.receive(number, text=text)
            self.assertIsNone(self.store.next_event(fast=True))
        for number, when in ((21, 9989), (22, 9990), (23, 10000)):
            self.receive(number, when=when)
        self.assertIsNone(self.store.next_event(fast=True))
        for number, user in ((31, 17), (32, 18), (33, 19)):
            self.receive(number, user=user)
        self.assertIsNone(self.store.next_event(fast=True))

    def test_normalization_and_out_of_order_messages_still_trigger(self):
        self.receive(11, text='Ｔｅｓｔ 重复文字', when=9996)
        self.receive(12, text='test重复文字', when=10000)
        self.receive(13, text='te​st 重复文字', when=9998)
        self.assertEqual('applied', self.trigger()[1])

    def test_external_recall_and_full_ban_are_adopted_without_duplicate_writes(self):
        for number in (11, 12, 13):
            self.receive(number)
        self.cleanup.notice({'post_type': 'notice', 'notice_type': 'group_recall',
                             'group_id': 123, 'user_id': 7, 'message_id': 13, 'operator_id': 88})
        self.qq.until = self.now[0] + LONG_BAN_SECONDS - 60
        self.assertEqual('applied', self.trigger()[1])
        self.flush()
        self.assertEqual([11, 12], sorted(self.qq.deleted))
        self.assertFalse(self.qq.bans)
        self.assertEqual(1, self.store.member(123, 7)['permanent'])

    def test_current_admin_owner_and_self_remain_exempt(self):
        for user, role in ((7, 'admin'), (8, 'owner'), (99, 'admin')):
            self.qq.roles[user] = role
            for number in (user * 10 + 1, user * 10 + 2, user * 10 + 3):
                self.receive(number, user=user)
            event = self.store.next_event(fast=True)
            if user != 99:
                self.assertIsNotNone(event)
                self.assertEqual('privileged', self.service.process_event(event))
            else:
                self.assertIsNone(event)
        self.assertFalse(self.qq.deleted)
        self.assertFalse(self.qq.bans)

    def test_observe_wrong_group_stale_and_before_policy_never_punish(self):
        self.wire(mode='observe')
        for number in (11, 12, 13):
            self.receive(number)
        self.assertEqual('ad', self.trigger()[1])
        self.assertFalse(self.qq.bans)
        self.wire()
        for number in (21, 22, 23):
            self.receive(number, group_id=321)
        for number in (31, 32, 33):
            self.receive(number, when=9300)
        for number in (41, 42, 43):
            self.receive(number, when=9899)
        self.assertIsNone(self.store.next_event(fast=True))

    def test_manual_unmute_clears_old_repeat_evidence(self):
        for number in (11, 12, 13):
            self.receive(number)
        self.trigger()
        for number in (11, 12):
            self.store.finish(123, number)
        self.now[0] += 1
        self.qq.until = 0
        self.service.ingest({'post_type': 'notice', 'notice_type': 'group_ban',
                             'group_id': 123, 'user_id': 7, 'operator_id': 99, 'duration': 0})
        self.receive(14)
        self.assertIsNone(self.store.next_event(fast=True))
        event = self.store.next_event()
        self.assertEqual('clean', self.service.process_event(event))
        self.assertEqual(0, self.store.member(123, 7)['permanent'])
        self.assertEqual(1, len(self.qq.bans))

    def test_departed_sender_is_enrolled_and_rejoin_renews_once(self):
        for number in (11, 12, 13):
            self.receive(number)
        def departed(action, params):
            if action == 'get_group_member_info' and params['user_id'] == 7:
                return {'user_id': 7, 'role': 'member', 'join_time': 0, 'shut_up_timestamp': 0}
            if action == 'get_group_member_list':
                return [{'user_id': 99, 'role': 'admin'}]
            return self.qq(action, params)
        self.guard.api = self.cleanup.api = self.service.api = departed
        self.assertEqual('member_absent', self.trigger()[1])
        self.assertFalse(self.qq.bans)
        self.assertEqual((1, 0), (self.store.member(123, 7)['permanent'], self.store.member(123, 7)['muted_until']))
        self.flush()
        self.assertEqual([11, 12, 13], sorted(self.qq.deleted))
        self.guard.api = self.cleanup.api = self.service.api = self.qq
        self.service.ingest({'post_type': 'notice', 'notice_type': 'group_increase', 'group_id': 123, 'user_id': 7})
        self.service.ingest({'post_type': 'notice', 'notice_type': 'group_increase', 'group_id': 123, 'user_id': 7})
        self.assertEqual(1, len(self.qq.bans))
        self.assertGreater(self.store.member(123, 7)['muted_until'], self.now[0])


if __name__ == '__main__':
    unittest.main()
