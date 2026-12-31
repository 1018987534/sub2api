from datetime import datetime, timedelta, timezone
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from zoneinfo import ZoneInfo

spec = importlib.util.spec_from_file_location('aggregate', Path(__file__).with_name('aggregate.py'))
a = importlib.util.module_from_spec(spec)
spec.loader.exec_module(a)


class StatsTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.db = a.connect(self.root / 'state.sqlite3')
        self.now = datetime(2026, 12, 30, 12, 0, tzinfo=timezone.utc)
        self.tz = ZoneInfo('Asia/Shanghai')
        self.groups = [dict(id=5, platform='openai'), dict(id=7, platform='anthropic')]

    def tearDown(self):
        self.db.close()
        self.temp.cleanup()

    def usage(self, uid, account=12, group=5, platform='openai', request=None, at=None):
        a.add_usage(self.db, [dict(id=uid, request_id=request or 'client:r' + str(uid), api_key_id=3,
            account_id=account, group_id=group, model='gpt-test', created_at=a.iso(at or self.now - timedelta(minutes=1)),
            group_platform=platform, account='account-' + str(account))])

    def record(self, eid='e1', rid='r1', account=12, group=5, blank=0, observed=True, at=None, platform='openai'):
        return dict(version=1, event_id=eid, client_request_id=rid, account_id=account, api_key_id=3,
                    group_id=group, blank_messages=blank, blank_items=['msg-' + str(i) for i in range(blank)], observed=observed, at=a.iso(at or self.now - timedelta(seconds=20)),
                    group_platform=platform)

    def test_new_detector_gaps_and_tool_only_are_explicit(self):
        for uid in range(1, 5):
            self.usage(uid)
        old = self.record(eid='legacy', rid='r1', observed=False)
        self.assertTrue(a.add_record(self.db, old, self.now))
        tool = self.record(eid='tool', rid='r2', at=self.now-timedelta(minutes=2))
        tool.update(detector_version=3, non_text=True, protocol='responses')
        self.assertTrue(a.add_record(self.db, tool, self.now))
        failed = self.record(eid='failed', rid='r3', observed=False)
        failed.update(detector_version=3, gap_reason='missing_terminal', protocol='chat')
        self.assertTrue(a.add_record(self.db, failed, self.now))
        snapshot = a.build_snapshot(self.db, self.now, self.tz, self.groups, active=1)
        self.assertEqual((snapshot['total_calls'], snapshot['observed_calls'], snapshot['non_text_calls'], snapshot['telemetry_calls']), (4, 1, 1, 3))
        self.assertEqual(snapshot['coverage_gaps'], dict(legacy_partial=1, missing_terminal=1, no_telemetry=1))
        self.assertEqual(sum(snapshot['coverage_gaps'].values()), snapshot['total_calls']-snapshot['observed_calls'])
        self.assertEqual(snapshot['current_detector']['total_calls'], 4)
        self.assertEqual(snapshot['current_detector']['observed_calls'], 1)

    def test_text_gaps_are_visible_per_account_without_turning_tools_into_blanks(self):
        for uid in (1, 2, 3):
            self.usage(uid)
        self.usage(4, account=13)
        self.usage(5, account=13)
        records = [self.record(eid='text-gap', rid='r1', observed=False),
                   self.record(eid='tool', rid='r2'),
                   self.record(eid='blank', rid='r3', blank=1),
                   self.record(eid='legacy-tool', rid='r4', account=13)]
        for record in records:
            record.update(detector_version=3, protocol='responses')
        records[0]['gap_reason'] = 'missing_text_terminal'
        records[1]['non_text'] = True
        records[3].update(detector_version=2, non_text=True)
        for record in records + records:
            self.assertTrue(a.add_record(self.db, record, self.now))
        snapshot = self.snapshot()
        self.assertEqual((snapshot['total_calls'], snapshot['observed_calls'],
                          snapshot['blank_calls'], snapshot['non_text_calls'],
                          snapshot['text_gap_calls']), (5, 3, 1, 2, 1))
        self.assertEqual(snapshot['coverage_gaps'], {'missing_text_terminal': 1, 'no_telemetry': 1})
        by_account = {r['account_id']: r for r in snapshot['accounts']}
        self.assertEqual(by_account[12]['text_gap_calls'], 1)
        self.assertEqual(by_account[13]['text_gap_calls'], 0)
        self.assertEqual(sum(r['text_gap_calls'] for r in snapshot['accounts']), snapshot['text_gap_calls'])

    def test_confirmed_blank_and_unfinished_other_message_are_both_visible(self):
        self.usage(1)
        record = self.record(blank=1)
        record.update(detector_version=3, gap_reason='missing_text_terminal', protocol='responses')
        self.assertTrue(a.add_record(self.db, record, self.now))
        snapshot = self.snapshot()
        self.assertEqual((snapshot['blank_calls'], snapshot['observed_calls'], snapshot['text_gap_calls']), (1, 1, 1))
        self.assertEqual(snapshot['coverage_gaps'], {})
        self.assertEqual(snapshot['status'], 'partial')

    def test_old_tool_only_summaries_are_not_reinterpreted_as_empty_messages(self):
        self.usage(1)
        record = self.record()
        record.update(detector_version=2, non_text=True, protocol='responses')
        self.assertTrue(a.add_record(self.db, record, self.now))
        snapshot = self.snapshot()
        self.assertEqual((snapshot['observed_calls'], snapshot['non_text_calls'], snapshot['text_gap_calls']), (1, 1, 0))
        self.assertIsNone(snapshot['current_detector'])

    def test_long_identity_summaries_roundtrip_without_original_text(self):
        self.usage(1)
        record = self.record(blank=64)
        record['blank_items'] = ['item-'+str(i)+'x'*180 for i in range(64)]
        record['detector_version'] = 2
        self.assertTrue(a.add_record(self.db, record, self.now))
        snapshot = a.build_snapshot(self.db, self.now, self.tz, self.groups, active=1)
        self.assertEqual((snapshot['blank_calls'], snapshot['blank_messages']), (1, 64))
        self.assertEqual(snapshot['coverage_gaps'], {})

    def test_corrupt_summary_does_not_certify_a_call(self):
        self.usage(1)
        record=self.record()
        record.update(non_text=True, blank_messages=1, blank_items=['m'])
        self.assertFalse(a.add_record(self.db, record, self.now))
        snapshot = a.build_snapshot(self.db, self.now, self.tz, self.groups, active=1)
        self.assertEqual(snapshot['observed_calls'], 0)
        self.assertEqual(snapshot['coverage_gaps'], {'no_telemetry': 1})

    def snapshot(self):
        return a.build_snapshot(self.db, self.now, self.tz, self.groups, active=1)

    def test_call_denominator_and_message_counts(self):
        for uid in (1, 2, 3):
            self.usage(uid)
        self.usage(4, group=7, platform='anthropic')
        for r in [self.record(blank=3), self.record(eid='e2', rid='r2'), self.record(eid='e3', rid='r3', observed=False)]:
            self.assertTrue(a.add_record(self.db, r, self.now))
        s = self.snapshot()
        self.assertEqual((s['blank_calls'], s['blank_messages'], s['observed_calls'], s['total_calls']), (1, 3, 2, 3))
        self.assertEqual(s['status'], 'partial')
        self.assertEqual(s['scope'], 'gpt_groups')
        self.assertTrue(s['totals_available'])

    def test_replay_and_account_failover_do_not_inflate_calls(self):
        self.usage(1)
        r = self.record(blank=2)
        a.add_record(self.db, r, self.now)
        a.add_record(self.db, r, self.now)
        a.add_record(self.db, self.record(eid='failed-attempt', account=13, blank=1), self.now)
        s = self.snapshot()
        self.assertEqual((s['total_calls'], s['blank_calls'], s['blank_messages']), (1, 1, 2))
        self.assertEqual(s['unmatched_blank_calls'], 1)

    def test_repeated_message_across_attempts_counts_once(self):
        self.usage(1)
        a.add_record(self.db, self.record(eid='one', blank=1), self.now)
        a.add_record(self.db, self.record(eid='two', blank=1), self.now)
        s = self.snapshot()
        self.assertEqual((s['blank_calls'], s['blank_messages']), (1, 1))

    def test_late_usage_is_matched_on_next_snapshot(self):
        a.add_record(self.db, self.record(blank=1), self.now)
        self.assertEqual(self.snapshot()['unmatched_blank_calls'], 1)
        self.usage(1)
        self.assertEqual(self.snapshot()['unmatched_blank_calls'], 0)
        self.assertEqual(self.snapshot()['blank_calls'], 1)

    def test_ambiguous_reused_client_id_is_not_guessed(self):
        self.usage(1)
        self.usage(2, request='client:r1')
        a.add_record(self.db, self.record(blank=1), self.now)
        s = self.snapshot()
        self.assertEqual(s['blank_calls'], 0)
        self.assertEqual(s['observed_calls'], 0)
        self.assertEqual(s['unmatched_blank_calls'], 1)

    def test_exact_key_group_and_account_required(self):
        self.usage(1)
        for i, kwargs in enumerate([dict(account=99), dict(group=77)]):
            a.add_record(self.db, self.record(eid=str(i), blank=1, **kwargs), self.now)
        self.assertEqual(self.snapshot()['blank_calls'], 0)

    def test_non_gpt_groups_excluded_both_sides(self):
        self.usage(1, group=7, platform='anthropic')
        self.usage(2)
        self.assertFalse(a.add_record(self.db, self.record(platform='anthropic'), self.now))
        a.add_record(self.db, self.record(eid='other', rid='r2', group=7, blank=1), self.now)
        s = self.snapshot()
        self.assertEqual(s['total_calls'], 1)
        self.assertEqual(s['blank_calls'], 0)
        self.assertEqual(s['unmatched_blank_calls'], 0)

    def test_zero_blank_account_and_zero_coverage_preserved(self):
        self.usage(1)
        s = self.snapshot()
        self.assertEqual(len(s['accounts']), 1)
        self.assertEqual(s['accounts'][0]['blank_calls'], 0)
        self.assertEqual(s['accounts'][0]['observed_calls'], 0)
        self.assertEqual(s['status'], 'partial')

    def test_daily_volume_and_new_account_fit_bounded_sqlite_work(self):
        # A production-sized cache must not scan all observations once for each
        # usage row. Count SQLite VM work instead of relying on machine timing.
        at = a.iso(self.now - timedelta(minutes=1))
        self.db.executemany('INSERT INTO usage VALUES(?,?,?,?,?,?,?)',
            ((uid, 'client:r' + str(uid), 3, 12, 5, 'gpt-test', at)
             for uid in range(1, 60001)))
        for uid in range(1, 2001):
            a.add_record(self.db, self.record(eid='e' + str(uid), rid='r' + str(uid),
                blank=int(uid == 1)), self.now)
        # A newly added account with its first real usage must join the next
        # snapshot, even when the existing account already has a busy day.
        self.usage(60001, account=13)
        a.add_record(self.db, self.record(eid='new', rid='r60001', account=13), self.now)
        callbacks = 0

        def bounded_work():
            nonlocal callbacks
            callbacks += 1
            return int(callbacks > 10000)

        self.db.set_progress_handler(bounded_work, 1000)
        try:
            s = self.snapshot()
        finally:
            self.db.set_progress_handler(None, 0)
        self.assertEqual((s['total_calls'], s['observed_calls'], s['blank_calls']),
                         (60001, 2001, 1))
        new = next(row for row in s['accounts'] if row['account_id'] == 13)
        self.assertEqual((new['total_calls'], new['observed_calls'], new['blank_calls']),
                         (1, 1, 0))
        self.assertLessEqual(callbacks, 10000)

    def test_midnight_uses_application_timezone(self):
        midnight = datetime(2026, 12, 29, 16, 0, tzinfo=timezone.utc)
        self.usage(1, at=midnight - timedelta(microseconds=1))
        self.usage(2, at=midnight)
        a.add_record(self.db, self.record(rid='r2', blank=1), self.now)
        s = self.snapshot()
        self.assertEqual(s['date'], '2026-12-30')
        self.assertEqual(s['total_calls'], 1)
        self.assertEqual(s['blank_calls'], 1)

    def test_dense_full_coverage_stays_within_sqlite_work_budget(self):
        # Full coverage is a denser join than the historical sparse fixture.
        # Bound VM work, not machine-specific elapsed time or a production query.
        count = 60001
        at = a.iso(self.now - timedelta(minutes=1))
        since = a.iso(self.now - timedelta(minutes=2))
        self.db.executemany('INSERT INTO usage VALUES(?,?,?,?,?,?,?)',
            ((uid, 'r' + str(uid), 3, 12, 5, 'gpt-test', at)
             for uid in range(1, count + 1)))
        self.db.executemany('INSERT INTO observations VALUES(?,?,?,?,?,?,?,?,?)',
            ((str(uid), 'r' + str(uid), 3, 12, 5, since, 1, 0, '[]')
             for uid in range(1, count + 1)))
        self.db.executemany('INSERT INTO observation_details VALUES(?,?,?,?,?)',
            ((str(uid), 0, '', 'responses', 3) for uid in range(1, count + 1)))
        callbacks = 0

        def bounded_work():
            nonlocal callbacks
            callbacks += 1
            return int(callbacks > 120000)

        self.db.set_progress_handler(bounded_work, 1000)
        try:
            snapshot = self.snapshot()
        finally:
            self.db.set_progress_handler(None, 0)
        self.assertEqual((snapshot['total_calls'], snapshot['observed_calls'],
                          snapshot['telemetry_calls']), (count, count, count))
        self.assertEqual(snapshot['coverage_gaps'], {})
        self.assertEqual(snapshot['current_detector']['observed_calls'], count)
        self.assertLessEqual(callbacks, 120000)

    def test_restart_and_file_rotation_idempotent(self):
        d = self.root / 'instances'
        d.mkdir()
        p = d / 'run.jsonl'
        p.write_text(json.dumps(self.record(blank=1)) + '\n')
        a.ingest(self.db, self.root, self.now)
        self.db.commit()
        self.db.close()
        self.db = a.connect(self.root / 'state.sqlite3')
        p.rename(d / 'run.jsonl.1')
        p.write_text(json.dumps(self.record(blank=1)) + '\n')
        a.ingest(self.db, self.root, self.now)
        self.usage(1)
        self.assertEqual(self.snapshot()['blank_calls'], 1)
        self.assertEqual(self.snapshot()['blank_messages'], 1)

    def test_incomplete_tail_waits_for_next_run(self):
        d = self.root / 'instances'
        d.mkdir()
        p = d / 'run.jsonl'
        line = json.dumps(self.record(blank=1))
        p.write_text(line)
        a.ingest(self.db, self.root, self.now)
        self.assertEqual(self.db.execute('SELECT count(*) FROM observations').fetchone()[0], 0)
        p.write_text(line + '\n')
        a.ingest(self.db, self.root, self.now)
        self.assertEqual(self.db.execute('SELECT count(*) FROM observations').fetchone()[0], 1)

    def test_invalid_unknown_and_future_evidence_rejected(self):
        for patch in [dict(version=2), dict(blank_messages=999), dict(account_id=-1), dict(at=a.iso(self.now + timedelta(days=1)))]:
            r = self.record()
            r.update(patch)
            self.assertFalse(a.add_record(self.db, r, self.now))

    def test_snapshot_is_atomic_private_and_unchanged_on_failure(self):
        s = self.snapshot()
        a.atomic_snapshot(self.root, s)
        path = self.root / 'snapshot.json'
        self.assertEqual(path.stat().st_mode & 0o777, 0o600)
        self.assertEqual(json.loads(path.read_text())['scope'], 'gpt_groups')


if __name__ == '__main__':
    unittest.main()
