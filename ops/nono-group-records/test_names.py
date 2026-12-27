import json
import sqlite3
import tempfile
import unittest
from pathlib import Path
from records import Archive
from service import Collector, READ_ACTIONS, REMOTE_READER
from test_records import GROUP, notice, message


class NamesTest(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory()
        self.root=Path(self.tmp.name)
        self.store=Archive(self.root/'a.db',GROUP)
    def tearDown(self):
        self.store.close();self.tmp.cleanup()

    def test_group_card_priority(self):
        self.store.remember_name(10001, card='群名片', nickname='QQ昵称', historical='历史名称', at=200)
        self.assertEqual(self.store.identity(10001),{'name':'群名片','name_type':'group_card'})

    def test_qq_fallback_is_distinguished(self):
        self.store.remember_name(10001,nickname='QQ昵称')
        self.assertEqual(self.store.identity(10001),{'name':'QQ昵称','name_type':'qq_nickname'})
        self.assertEqual(self.store.identity(10002)['name_type'],'unknown')

    def test_message_name_fills_earlier_departure(self):
        self.store.ingest(notice('group_decrease',at=200))
        self.store.ingest({**message(at=100),'sender':{'card':'群内称呼','nickname':'账号昵称'}})
        row=self.store.events('leave')['list'][0]
        self.assertEqual((row['name'],row['name_type']),('群内称呼','group_card'))

    def test_operator_gets_name(self):
        self.store.remember_name(20001,card='群管理员')
        self.store.ingest(notice('group_recall',message_id='42',operator_id=20001))
        row=self.store.events('recall')['list'][0]
        self.assertEqual((row['operator_name'],row['operator_name_type']),('群管理员','group_card'))

    def test_empty_departed_fallback_keeps_old_card(self):
        self.store.remember_name(10001,card='离群前名片',at=100)
        self.store.remember_name(10001,card='',nickname='',at=200)
        self.assertEqual(self.store.identity(10001)['name'],'离群前名片')

    def test_older_history_cannot_overwrite_current_card(self):
        self.store.remember_name(10001,card='最新群名片',at=200)
        self.store.remember_name(10001,card='旧群名片',at=100)
        self.assertEqual(self.store.identity(10001)['name'],'最新群名片')

    def test_explicit_cleared_group_card_uses_nickname(self):
        self.store.remember_name(10001,card='旧群名片',at=100)
        self.store.roster([{'user_id':10001,'card':'','nickname':'账号昵称'}],observed_at=200)
        row=self.store.members()['list'][0]
        self.assertEqual((row['name'],row['name_type']),('账号昵称','qq_nickname'))

    def test_left_name_survives_roster_refresh_and_restart(self):
        self.store.roster([{'user_id':10001,'card':'离群前名片','join_time':50}],observed_at=100)
        self.store.ingest(notice('group_decrease',at=200))
        self.store.roster([],observed_at=300)
        self.store.close();self.store=Archive(self.root/'a.db',GROUP)
        self.assertEqual(self.store.events('leave')['list'][0]['name'],'离群前名片')

    def test_operator_log_name_is_cached(self):
        log=self.root/'notrainmeow-2026-12-27.log'
        log.write_text('21:22:28 INFO  [2311475757] [Event] 群撤回 [测试群(1104882094)] | 10001 被 [历史管理员(20001)] 撤回\n')
        self.store.import_logs(self.root)
        row=self.store.events('recall_unlinked')['list'][0]
        self.assertEqual((row['operator_name'],row['operator_name_type']),('历史管理员','historical'))

    def test_ban_list_and_history_both_include_name(self):
        guard=self.root/'guard.db'
        db=sqlite3.connect(guard)
        db.executescript('CREATE TABLE strikes(group_id,user_id,count,muted_until,permanent,last_at);'
                        'CREATE TABLE ban_events(id,group_id,user_id,kind,at,previous_until,muted_until);')
        db.execute('INSERT INTO strikes VALUES(?,?,?,?,?,?)',(GROUP,10001,1,300,1,100))
        db.execute('INSERT INTO ban_events VALUES(?,?,?,?,?,?,?)',(1,GROUP,10001,'renewed',200,250,300))
        db.commit();db.close()
        self.store.remember_name(10001,card='群成员')
        result=self.store.bans(guard)
        self.assertEqual(result['list'][0]['name'],'群成员')
        self.assertEqual(result['history'][0]['name'],'群成员')

    def test_cross_group_message_cannot_pollute_name_cache(self):
        self.store.ingest({**message(group=42),'sender':{'card':'不相干群名称'}})
        self.assertEqual(self.store.identity(10001)['name_type'],'unknown')

    def test_legacy_name_migration_does_not_invent_card(self):
        self.store.db.execute('INSERT INTO members VALUES(?,?,?,?,?)',(10001,'旧记录名字',50,0,100))
        self.store.db.execute("DELETE FROM meta WHERE key='identity_cache_v1'")
        self.store.db.commit();self.store.close()
        self.store=Archive(self.root/'a.db',GROUP)
        self.assertEqual(self.store.identity(10001),{'name':'旧记录名字','name_type':'historical'})

    def test_unknown_member_lookup_does_not_revive_membership(self):
        self.store.ingest(notice('group_decrease',at=200))
        class API:
            def call(self,action,params):
                if action=='get_group_member_info':
                    return {'user_id':params['user_id'],'group_id':GROUP,'join_time':0,'card':'','nickname':''}
                return {'user_id':params['user_id'],'nickname':'可取得的QQ昵称'}
        collector=Collector(self.store,API(),{'guard_db':str(self.root/'missing')})
        collector.refresh_names_once()
        self.assertEqual(self.store.identity(10001)['name_type'],'qq_nickname')
        self.assertEqual(self.store.members()['total'],0)
        self.assertIsNone(self.store.events('leave')['list'][0]['join_at'])

    def test_profile_identity_mismatch_is_rejected(self):
        self.store.ingest(notice('group_decrease',at=200))
        class API:
            def call(self,action,params):
                return {'user_id':99999,'group_id':GROUP,'nickname':'错误账号','card':'错误群成员'}
        collector=Collector(self.store,API(),{'guard_db':str(self.root/'missing')})
        collector.refresh_names_once()
        self.assertEqual(self.store.identity(10001)['name_type'],'unknown')

    def test_group_lookup_failure_still_tries_qq_nickname(self):
        self.store.ingest(notice('group_decrease',at=200))
        class API:
            def call(self,action,params):
                if action=='get_group_member_info':
                    raise RuntimeError('member_unavailable')
                return {'user_id':params['user_id'],'nickname':'QQ昵称回退'}
        collector=Collector(self.store,API(),{'guard_db':str(self.root/'missing')})
        collector.refresh_names_once()
        self.assertEqual(self.store.identity(10001),{'name':'QQ昵称回退','name_type':'qq_nickname'})

    def test_legacy_log_cursor_replays_operator_names_once(self):
        log=self.root/'notrainmeow-2026-12-27.log'
        log.write_text('21:22:28 INFO  [2311475757] [Event] 群撤回 [测试群(1104882094)] | 10001 被 [历史管理员(20001)] 撤回\n')
        self.store.import_logs(self.root)
        self.store.db.execute('DELETE FROM identities WHERE user_id=20001')
        self.store.db.execute("DELETE FROM meta WHERE key='identity_cache_v1'")
        self.store.db.commit();self.store.close()
        self.store=Archive(self.root/'a.db',GROUP)
        self.store.import_logs(self.root)
        self.assertEqual(self.store.events('recall_unlinked')['total'],1)
        self.assertEqual(self.store.identity(20001)['name'],'历史管理员')

    def test_only_read_profile_actions_added(self):
        self.assertIn('get_group_member_info',READ_ACTIONS)
        self.assertIn('get_stranger_info',READ_ACTIONS)
        self.assertIn('/get_stranger_info',REMOTE_READER)
        self.assertNotIn('set_group_card',READ_ACTIONS)


if __name__=='__main__':unittest.main()
