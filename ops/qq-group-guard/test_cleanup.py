import os
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest.mock import Mock, patch

from core import Store, Moderator
from cleanup import Cleanup
from service import Service


class FakeHistory:
    def __init__(self, now):
        self.now, self.until = now, 0
        self.roles, self.messages = {99: 'admin'}, {}
        self.deleted, self.bans, self.reads, self.pages = [], [], [], []
        self.history = lambda params: {'messages': []}
        self.delete_error, self.read_error = {}, {}
        self.after_read = lambda: None
        self.fail_ban = False

    def __call__(self, action, params):
        if action == 'get_group_member_info':
            return {'role': self.roles.get(params['user_id'], 'member'), 'shut_up_timestamp': self.until}
        if action == 'get_msg':
            message = int(params['message_id'])
            self.reads.append(message)
            if message in self.read_error:
                raise self.read_error[message]
            result = self.messages[message]
            self.after_read()
            return result
        if action == 'delete_msg':
            message = int(params['message_id'])
            self.deleted.append(message)
            if message in self.delete_error:
                raise self.delete_error[message]
            return
        if action == 'set_group_ban':
            self.bans.append(dict(params))
            if self.fail_ban:
                raise TimeoutError()
            self.until = self.now[0] + params['duration']
            return
        if action == 'get_group_msg_history':
            self.pages.append(dict(params))
            return self.history(params)
        raise AssertionError(action)


class CleanupTests(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.path = os.path.join(self.directory.name, 'state.db')
        self.now = [10000]
        self.qq = FakeHistory(self.now)
        self.store = Store(self.path, activated_at=9000)
        self.wire()
        self.trigger = self.message(13)

    def tearDown(self):
        self.store.db.close()
        self.directory.cleanup()

    def wire(self):
        self.guard = Moderator(self.store, self.qq, 123, 99, lambda: self.now[0])
        self.cleanup = Cleanup(self.guard)
        self.guard.cleanup = self.cleanup

    def message(self, number, user=7, group=123, when=None):
        message = {'post_type': 'message', 'message_type': 'group', 'group_id': group,
                   'user_id': user, 'message_id': number, 'time': self.now[0] if when is None else when,
                   'message_seq': abs(number), 'sender': {'user_id': user}, 'message': []}
        self.qq.messages[number] = message
        return message

    def test_reversed_false_positive_never_resumes_cleanup_after_restart_or_reindex(self):
        self.punish()
        self.qq.deleted.clear()
        with self.store.db:
            self.store.db.execute("UPDATE actions SET state='reversed_false_positive'")
            self.store.db.execute("UPDATE strikes SET permanent=0,muted_until=0,count=0")
            self.store.db.execute("UPDATE cleanup_jobs SET state='cancelled_false_positive'")
            self.store.db.execute("UPDATE cleanup_cursors SET state='cancelled'")
        self.wire()
        self.cleanup.index(self.message(14, when=9999))
        self.assertEqual('cancelled_false_positive', self.cleanup.job(7)['state'])
        self.assertIsNone(self.cleanup.for_event(self.message(15, when=9999)))
        self.assertIsNone(self.cleanup.tick())
        self.assertFalse(self.qq.deleted)
        self.assertEqual(1, len(self.qq.bans))

    def punish(self):
        self.store.put(self.trigger, 123, 99)
        return self.guard.apply(self.trigger, {'verdict': 'ad', 'reason': 'fixture'})

    def flush(self, iterations=12):
        for _ in range(iterations):
            self.cleanup.tick()
            self.now[0] += 2

    def restart(self):
        self.store.db.close()
        self.store = Store(self.path)
        self.wire()

    def service(self, mode='enforce'):
        service = object.__new__(Service)
        service.init_pipeline()
        service.config = {'mode': mode, 'policy_effective_at': 9900}
        service.store, service.moderator, service.cleanup = self.store, self.guard, self.cleanup
        service.group, service.self_id, service.api = 123, 99, self.qq
        service.detector = Mock()
        service.detector.evaluate.return_value = {'verdict': 'clean', 'reason': 'fixture'}
        service.media = Mock()
        service.media.inspect.return_value = {'text': '', 'ocr': '', 'qr': [], 'images': [], 'incomplete': False}
        return service

    def test_existing_clean_review_inbox_metadata_fills_missing_history(self):
        for number, state in [(11, 'done'), (12, 'review')]:
            self.store.put(self.message(number, when=9100), 123, 99)
            self.store.finish(123, number, state)
        self.wire()  # Backfill after the old code cleared message payloads.
        self.punish()
        self.flush()
        self.assertEqual([11, 12, 13], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))

    def test_queued_normal_burst_bypasses_model_and_policy_staleness(self):
        self.punish()
        service = self.service()
        for number, when in [(11, 9100), (12, 9800), (14, 10001)]:
            event = self.message(number, when=when)
            with patch('service.time.time', return_value=20000):
                self.assertEqual('member_cleanup_applied', service.process_event(event))
        service.media.inspect.assert_not_called()
        service.detector.evaluate.assert_not_called()
        self.assertEqual([11, 12, 13, 14], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))

    def test_unconfirmed_ban_never_schedules_user_wide_cleanup(self):
        self.qq.fail_ban = True
        self.assertEqual('unconfirmed', self.punish())
        self.assertIsNone(self.cleanup.job(7))
        self.cleanup.index(self.message(11))
        self.flush()
        self.assertEqual([13], self.qq.deleted)

    def test_resale_cleans_prior_picture_after_other_admin_recalls_text(self):
        service = self.service()
        image = self.message(11, when=9997)
        image['message'] = [{'type': 'image', 'data': {}}]
        text = self.message(12, when=9999)
        text['message'] = [{'type': 'text', 'data': {
            'text': '闲置几台电脑，打印机，平板，有需要的加：seller_123'}}]
        notice = {'post_type': 'notice', 'notice_type': 'group_recall',
                  'group_id': 123, 'message_id': 12, 'user_id': 7,
                  'operator_id': 88, 'time': 10000}
        with patch('service.time.time', return_value=self.now[0]):
            service.ingest(image)
            service.ingest(text)
            service.ingest(notice)
            self.assertIsNone(self.store.member(123, 7))
            self.assertIsNone(self.cleanup.job(7))
            self.assertIsNone(service.process_event(image, defer=True))
            self.assertEqual('applied', service.process_event(text))
        self.flush()
        self.assertEqual([11], self.qq.deleted)
        self.assertEqual(1, len(self.qq.bans))
        self.assertEqual(1, self.store.member(123, 7)['permanent'])
        self.assertEqual('applied', self.store.recall_state(image))
        self.assertEqual('applied', self.store.recall_state(text))
        service.detector.evaluate.assert_not_called()

    def test_external_recall_notice_is_durable_without_triggering_punishment(self):
        event = self.message(11)
        notice = {'post_type': 'notice', 'notice_type': 'group_recall',
                  'group_id': 123, 'message_id': 11, 'user_id': 7, 'time': 10000}
        for change in ({'group_id': 321}, {'message_id': None}, {'message_id': 0},
                       {'user_id': -1}, {'time': 'invalid'}):
            self.cleanup.notice({**notice, **change})
        self.assertIsNone(self.store.recall_state(event))
        self.cleanup.notice(notice)
        self.cleanup.notice(notice)
        self.restart()
        self.assertEqual('applied', self.store.recall_state(event))
        self.assertIsNone(self.store.member(123, 7))
        self.assertIsNone(self.cleanup.job(7))
        self.assertFalse(self.qq.deleted)
        self.assertFalse(self.qq.bans)

    def test_old_confirmed_action_seeds_once_without_another_ban(self):
        self.guard.cleanup = None
        self.punish()
        self.store.put(self.message(11, when=9100), 123, 99)
        self.store.finish(123, 11)
        self.restart()
        self.flush()
        self.assertEqual([11, 13], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))
        self.restart()
        self.assertEqual(3, self.cleanup.status()['cleanup_streams'])
        self.flush()
        self.assertEqual([11, 13], sorted(self.qq.deleted))

    def test_more_than_100_overlapping_short_pages_and_opaque_ids(self):
        records = [self.message((-1 if n % 2 else 1) * (7000 + n * 17),
                   user=7 if n % 3 else 8, when=9700 + n) for n in range(1, 206)]
        self.trigger = records[-1]
        sequence = {r['message_id']: i for i, r in enumerate(records)}
        def history(params):
            cursor = params['message_id']
            if not cursor:
                return {'messages': records[-3:]}  # Short is NOT the end.
            i = sequence[cursor]
            if params['reverse_order']:
                return {'messages': records[max(0, i - 99):i + 1] if i else []}
            return {'messages': records[i:min(len(records), i + 100)] if i < 204 else []}
        self.qq.history = history
        self.punish()
        self.flush(40)
        wanted = {r['message_id'] for r in records if r['user_id'] == 7}
        self.assertEqual(wanted, set(self.qq.deleted))
        self.assertEqual(len(wanted), len(self.qq.deleted))
        self.assertTrue(all(p['message_id'] == 0 or p['message_id'] in sequence for p in self.qq.pages))
        self.assertTrue(any(not p['reverse_order'] for p in self.qq.pages))
        self.assertEqual('scanned', self.cleanup.job(7)['state'])
        self.assertEqual('available_history_only', self.cleanup.status()['cleanup_coverage'])

    def test_pages_after_original_anchor_find_queued_missing_message(self):
        self.punish()
        later = self.message(-541, when=9999)
        def history(params):
            rows = [later] if params['message_id'] == 13 and not params['reverse_order'] else []
            return {'messages': rows}
        self.qq.history = history
        self.flush()
        self.assertEqual([-541, 13], sorted(self.qq.deleted))

    def test_message_older_than_activation_is_cleaned_not_repunished(self):
        old = self.message(11, when=1000)
        self.assertFalse(self.store.put(old, 123, 99))
        self.punish()
        self.qq.history = lambda params: {'messages': [old] if not params['message_id'] else []}
        self.flush()
        self.assertIn(11, self.qq.deleted)
        self.assertEqual(1, len(self.qq.bans))

    def test_restart_resumes_persisted_cursor_and_remaining_index(self):
        for n in (11, 12, 14):
            self.cleanup.index(self.message(n, when=9100))
        self.punish()
        self.cleanup.tick(batch=1)
        self.assertEqual(2, len(self.qq.deleted))
        self.restart()
        self.flush()
        self.assertEqual([11, 12, 13, 14], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))

    def test_failed_unknown_and_crash_planned_writes_never_replay(self):
        self.punish()
        for n in (11, 12, 14):
            self.cleanup.index(self.message(n, when=9100))
        self.qq.delete_error[11] = RuntimeError('onebot_failure')
        self.qq.delete_error[12] = TimeoutError()
        self.store.claim_recall(self.qq.messages[14], self.now[0])
        self.restart()
        self.flush()
        self.restart()
        self.flush()
        self.assertEqual([11, 12, 13], sorted(self.qq.deleted))
        self.assertEqual('failed', self.store.recall_state(self.qq.messages[11]))
        self.assertEqual('unknown', self.store.recall_state(self.qq.messages[12]))
        self.assertEqual('unknown', self.store.recall_state(self.qq.messages[14]))
        self.assertEqual('partial', self.cleanup.job(7)['state'])

    def test_matching_server_notice_resolves_unknown_without_resending(self):
        self.punish()
        message = self.message(11, when=9100)
        self.cleanup.index(message)
        self.qq.delete_error[11] = TimeoutError()
        self.cleanup.recall(message)
        notice = {'post_type': 'notice', 'notice_type': 'group_recall',
                  'group_id': 123, 'message_id': 11, 'user_id': 7}
        for wrong in [{'group_id': 321}, {'user_id': 8}, {'message_id': 999}]:
            self.cleanup.notice({**notice, **wrong})
            self.assertEqual('unknown', self.store.recall_state(message))
        self.service().ingest(notice)
        self.assertEqual('applied', self.store.recall_state(message))
        self.flush()
        self.assertEqual(1, self.qq.deleted.count(11))

    def test_server_confirmation_cannot_be_downgraded_by_timeout_race(self):
        self.punish()
        event = self.message(11, when=9100)
        self.cleanup.index(event)
        self.store.claim_recall(event, self.now[0])
        self.cleanup.notice({'post_type': 'notice', 'notice_type': 'group_recall',
                             'group_id': 123, 'message_id': 11, 'user_id': 7})
        self.store.finish_recall(event, 'unknown', 'TimeoutError')
        self.assertEqual('applied', self.store.recall_state(event))
        self.cleanup.recall(event)
        self.assertNotIn(11, self.qq.deleted)

    def test_read_failures_are_bounded_and_do_not_delete_or_reban(self):
        self.punish()
        self.cleanup.index(self.message(11, when=9100))
        self.qq.read_error[11] = TimeoutError()
        self.flush(40)
        self.assertEqual(3, self.qq.reads.count(11))
        self.assertEqual(1, self.cleanup.status()['cleanup_unreadable'])
        self.assertEqual([13], self.qq.deleted)
        self.assertEqual('partial', self.cleanup.job(7)['state'])

    def test_read_identity_mismatch_never_deleted(self):
        self.punish()
        for n, change in [(11, {'group_id': 321}), (12, {'user_id': 8}),
                          (14, {'sender': {'user_id': 8}}), (15, {'message_id': 999})]:
            event = self.message(n, when=9100)
            self.cleanup.index(event)
            self.qq.messages[n] = {**event, **change}
        self.flush()
        self.assertEqual([13], self.qq.deleted)
        self.assertEqual(4, self.cleanup.status()['cleanup_unreadable'])

    def test_other_group_member_self_and_private_messages_never_cleaned(self):
        self.punish()
        rows = [self.message(11, group=321), self.message(12, user=8),
                self.message(14, user=99), {**self.message(15), 'message_type': 'private'}]
        self.qq.history = lambda params: {'messages': rows}
        for event in rows:
            self.cleanup.index(event)
            self.assertIsNone(self.cleanup.for_event(event))
        self.flush()
        self.assertEqual([13], self.qq.deleted)
        self.assertEqual(1, len(self.qq.bans))

    def test_admin_owner_and_bot_permission_checked_at_execution(self):
        self.punish()
        self.cleanup.index(self.message(11, when=9100))
        for role in ('admin', 'owner'):
            with self.store.lock, self.store.db:
                self.store.db.execute("UPDATE cleanup_jobs SET state='pending',next_run=0")
            self.qq.roles[7] = role
            self.assertEqual('privileged', self.cleanup.tick())
            self.assertNotIn(11, self.qq.deleted)
            self.qq.roles[7] = 'member'
        self.qq.roles[99] = 'member'
        with self.assertRaises(PermissionError):
            self.cleanup.recall(self.qq.messages[11])
        self.assertNotIn(11, self.qq.deleted)

    def test_promotion_during_message_identity_read_stops_delete(self):
        self.punish()
        event = self.message(11, when=9100)
        self.cleanup.index(event)
        self.qq.after_read = lambda: self.qq.roles.update({7: 'admin'})
        self.assertEqual('privileged', self.cleanup.recall(event))
        self.assertNotIn(11, self.qq.deleted)

    def test_new_speech_after_manual_unmute_not_cleaned_by_old_action(self):
        self.punish()
        self.qq.until = 0
        self.store.suspend(123, 7)
        self.now[0] += 5
        event = self.message(14)
        with patch('service.time.time', return_value=self.now[0]):
            self.assertEqual('clean', self.service().process_event(event))
        self.assertNotIn(14, self.qq.deleted)
        self.assertEqual(1, len(self.qq.bans))

    def test_manual_unmute_still_allows_requested_historic_cleanup(self):
        self.punish()
        self.qq.until = 0
        self.store.suspend(123, 7)
        self.cleanup.index(self.message(11, when=9100))
        self.flush()
        self.assertEqual([11, 13], sorted(self.qq.deleted))
        self.assertEqual(1, len(self.qq.bans))

    def test_observe_mode_does_not_run_mutation_shortcut(self):
        self.punish()
        event = self.message(11)
        with patch('service.time.time', return_value=self.now[0]):
            self.assertEqual('clean', self.service('observe').process_event(event))
        self.assertEqual([13], self.qq.deleted)

    def test_repeated_history_page_stops_without_false_full_coverage(self):
        self.punish()
        event = self.message(11, when=9100)
        self.qq.history = lambda params: {'messages': [event]}
        self.flush(30)
        self.assertLessEqual(len(self.qq.pages), 6)
        self.assertEqual([11, 13], sorted(self.qq.deleted))
        self.assertEqual('partial', self.cleanup.job(7)['state'])

    def test_history_read_failure_retries_bounded_without_writes(self):
        self.punish()
        def history(params):
            raise TimeoutError()
        self.qq.history = history
        self.flush(120)
        self.assertEqual(9, len(self.qq.pages))
        self.assertEqual('partial', self.cleanup.job(7)['state'])
        self.assertEqual([13], self.qq.deleted)

    def test_parallel_event_and_cleanup_claim_only_one_delete(self):
        self.punish()
        event = self.message(11, when=9100)
        self.cleanup.index(event)
        with ThreadPoolExecutor(max_workers=6) as pool:
            list(pool.map(lambda _: self.cleanup.recall(event), range(12)))
        self.assertEqual(1, self.qq.deleted.count(11))

    def test_late_indexed_historic_message_reopens_scanned_job(self):
        self.punish()
        self.flush()
        self.assertEqual('scanned', self.cleanup.job(7)['state'])
        self.service().ingest(self.message(11, when=9100))
        self.assertEqual('pending', self.cleanup.job(7)['state'])
        self.flush()
        self.assertEqual([11, 13], sorted(self.qq.deleted))

    def test_restart_reuses_actual_history_cursor(self):
        self.punish()
        first = self.message(-93501, when=9100)
        second = self.message(38404, when=8100)
        def history(params):
            rows = [first] if params['message_id'] == 0 else ([second] if params['message_id'] == -93501 else [])
            return {'messages': rows}
        self.qq.history = history
        self.cleanup.tick()
        self.restart()
        self.now[0] += 2
        self.cleanup.tick()
        self.assertEqual(-93501, self.qq.pages[1]['message_id'])
        self.flush()
        self.assertEqual([-93501, 13, 38404], sorted(self.qq.deleted))

    def test_self_only_page_is_cursor_not_cleanup_target(self):
        self.punish()
        own = self.message(18, user=99, when=9200)
        old = self.message(11, when=9100)
        def history(params):
            rows = [own] if not params['message_id'] else ([old] if params['message_id'] == 18 else [])
            return {'messages': rows}
        self.qq.history = history
        self.flush()
        self.assertEqual([11, 13], sorted(self.qq.deleted))


if __name__ == '__main__':
    unittest.main()
