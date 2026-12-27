from contextlib import closing
import hashlib
import json
import sqlite3
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from pathlib import Path
from unittest.mock import patch
from http.server import ThreadingHTTPServer
from records import Archive, message_content
from service import OneBot, check_auth, handler_for

GROUP = 1104882094


def notice(kind, user=10001, at=100, **extra):
    return {'group_id': GROUP, 'post_type': 'notice', 'notice_type': kind,
            'user_id': user, 'time': at, **extra}


def message(mid='42', group=GROUP, text='原消息', at=100):
    return {'group_id': group, 'post_type': 'message', 'message_type': 'group',
            'message_id': mid, 'user_id': 10001, 'time': at, 'message': [{'type': 'text', 'data': {'text': text}}]}


class RecordsTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        self.archive = Archive(self.root / 'state.db', GROUP)

    def tearDown(self):
        self.archive.close()
        self.tmp.cleanup()

    def test_known_short_membership(self):
        self.archive.ingest(notice('group_increase', at=100))
        self.archive.ingest(notice('group_decrease', at=204))
        row = self.archive.events('leave')['list'][0]
        self.assertEqual((row['join_at'], row['duration_seconds']), (100, 104))

    def test_missing_join_is_not_zero_days(self):
        self.archive.ingest(notice('group_decrease'))
        row = self.archive.events('leave')['list'][0]
        self.assertIsNone(row['join_at']); self.assertIsNone(row['duration_seconds'])

    def test_rejoin_pairs_latest_session(self):
        for kind, at in [('group_increase', 100), ('group_decrease', 150), ('group_increase', 200), ('group_decrease', 220)]:
            self.archive.ingest(notice(kind, at=at))
        self.assertEqual([r['duration_seconds'] for r in self.archive.events('leave')['list']], [20, 50])

    def test_late_join_fills_history(self):
        self.archive.ingest(notice('group_decrease', at=204))
        self.archive.ingest(notice('group_increase', at=100))
        self.assertEqual(self.archive.events('leave')['list'][0]['duration_seconds'], 104)
        self.assertEqual(self.archive.members()['total'], 0)

    def test_leave_consumes_join(self):
        self.archive.ingest(notice('group_increase', at=100))
        self.archive.ingest(notice('group_decrease', at=120))
        self.archive.ingest(notice('group_decrease', at=140))
        self.assertIsNone(self.archive.events('leave')['list'][0]['duration_seconds'])

    def test_deduplicate_event(self):
        event = notice('group_decrease', at=200)
        for _ in range(5): self.archive.ingest(event)
        self.assertEqual(self.archive.events('leave')['total'], 1)

    def test_group_isolation_messages_and_notices(self):
        self.assertFalse(self.archive.ingest(message(group=42)))
        self.assertFalse(self.archive.ingest({**notice('group_increase'), 'group_id': 42}))
        self.archive.ingest(notice('group_recall', message_id='42'))
        self.assertIsNone(self.archive.events('recall')['list'][0]['content'])
        self.assertEqual(self.archive.summary()['messages'], 0)

    def test_database_group_cannot_change(self):
        with self.assertRaisesRegex(ValueError, 'archive_group_mismatch'):
            Archive(self.root / 'state.db', 42)

    def test_recall_exact_original(self):
        self.archive.ingest(message(text='<img src=x onerror=alert(1)>'))
        self.archive.ingest(notice('group_recall', at=200, message_id=42, operator_id=77))
        row = self.archive.events('recall')['list'][0]
        self.assertEqual(row['content'], '<img src=x onerror=alert(1)>')
        self.assertEqual(row['content_status'], 'captured')
        self.assertEqual(row['operator_id'], 77)

    def test_recall_before_message(self):
        self.archive.ingest(notice('group_recall', message_id='42'))
        self.assertEqual(self.archive.events('recall')['list'][0]['content_status'], 'not_retained')
        self.archive.ingest(message())
        self.assertEqual(self.archive.events('recall')['list'][0]['content'], '原消息')

    def test_no_guess_by_same_sender(self):
        self.archive.ingest(message(mid='43'))
        self.archive.ingest(notice('group_recall', message_id='42'))
        self.assertEqual(self.archive.events('recall')['list'][0]['content_status'], 'not_retained')

    def test_roster_presence_and_unknown_join(self):
        self.archive.roster([{'user_id': 10001, 'join_time': 0}], observed_at=500)
        self.assertIsNone(self.archive.members()['list'][0]['join_at'])
        self.archive.roster([], observed_at=600)
        self.assertEqual(self.archive.members()['total'], 0)

    def test_stale_roster_cannot_revive_departed_member(self):
        self.archive.ingest(notice('group_decrease', at=600))
        self.archive.roster([{'user_id': 10001, 'join_time': 100}], observed_at=500)
        self.assertEqual(self.archive.members()['total'], 0)

    def test_roster_known_join_matches_leave(self):
        self.archive.roster([{'user_id':10001,'join_time':100}], observed_at=150)
        self.archive.ingest(notice('group_decrease', at=204))
        self.assertEqual(self.archive.events('leave')['list'][0]['duration_seconds'],104)

    def test_log_backfill_chinese_names_and_unknown_recall(self):
        path = self.root / 'notrainmeow-2026-12-27.log'
        path.write_text('21:19:44 INFO  [2311475757] [Event] 入群 10001 加入 [测试群(1104882094)]\n'
                        '21:21:28 WARN  [2311475757] [Event] 退群 [测试成员(10001)] 退出 [测试群(1104882094)]\n'
                        '21:22:28 INFO  [2311475757] [Event] 群撤回 [测试群(1104882094)] | 10001 被 [管理(20001)] 撤回\n')
        self.archive.import_logs(self.root); self.archive.import_logs(self.root)
        row = self.archive.events('leave')['list'][0]
        self.assertEqual(row['duration_seconds'],104)
        self.assertEqual(row['name'],'测试成员')
        row = self.archive.events('recall_unlinked')['list'][0]
        self.assertEqual(row['content_status'],'no_message_id')
        self.assertEqual(self.archive.events('recall_unlinked')['total'],1)

    def test_log_group_is_not_inferred_from_member_id(self):
        path = self.root / 'notrainmeow-2026-12-27.log'
        path.write_text('21:19:44 INFO  [2311475757] [Event] 入群 1104882094 加入 [另一群(123456789)]\n')
        self.archive.import_logs(self.root)
        self.assertEqual(self.archive.events('join')['total'], 0)

    def test_missing_log_directory_is_reported(self):
        with self.assertRaises(FileNotFoundError):
            self.archive.import_logs(self.root/'missing')

    def test_log_partial_lines(self):
        path = self.root / 'notrainmeow-2026-12-27.log'
        text = '21:19:44 INFO  [2311475757] [Event] 入群 10001 加入 [测试群(1104882094)]'
        path.write_text(text);self.archive.import_logs(self.root)
        self.assertEqual(self.archive.events('join')['total'],0)
        with path.open('a') as stream:stream.write('\n')
        self.archive.import_logs(self.root)
        self.assertEqual(self.archive.events('join')['total'],1)

    def test_media_not_fetched_or_claimed_saved(self):
        content,kinds=message_content([{'type':'image','data':{'url':'https://untrusted.invalid/image'}}])
        self.assertIn('媒体原件未留存',content);self.assertNotIn('https',content)
        self.assertEqual(kinds,'image')

    def test_long_text_marked(self):
        self.archive.ingest(message(text='x'*262145))
        self.archive.ingest(notice('group_recall', message_id='42'))
        row=self.archive.events('recall')['list'][0]
        self.assertEqual(row['content_status'],'truncated');self.assertEqual(len(row['content']),262144)

    def test_guard_readonly_import_confirmed_only(self):
        path=self.root/'guard.db'
        with closing(sqlite3.connect(path)) as db:
            db.execute('CREATE TABLE recalls(group_id,message_id,user_id,created_at,state)')
            db.executemany('INSERT INTO recalls VALUES(?,?,?,?,?)',[(GROUP,'42',10001,100,'applied'),(GROUP,'43',10001,101,'failed'),(1,'44',10001,102,'applied')])
            db.commit()
        before=hashlib.sha256(path.read_bytes()).hexdigest()
        self.assertEqual(self.archive.import_guard(path),['42'])
        self.assertEqual(self.archive.events('recall')['total'],1)
        self.assertEqual(before,hashlib.sha256(path.read_bytes()).hexdigest())

    def test_restart_keeps_original(self):
        self.archive.ingest(message());self.archive.close()
        self.archive=Archive(self.root/'state.db',GROUP)
        self.archive.ingest(notice('group_recall', message_id='42'))
        self.assertEqual(self.archive.events('recall')['list'][0]['content'],'原消息')

    def test_pagination_filter(self):
        self.archive.ingest(notice('group_decrease',user=10001))
        self.archive.ingest(notice('group_decrease',user=10002))
        self.assertEqual(self.archive.events('leave',10001)['total'],1)
        self.assertEqual(len(self.archive.events(limit=1)['list']),1)


class WebTest(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.archive=Archive(Path(self.tmp.name)/'a.db',GROUP)
        self.server=ThreadingHTTPServer(('127.0.0.1',0),handler_for(self.archive,{'guard_db':'/nonexistent'},authenticate=lambda token:200 if token=='synthetic-test' else 401))
        self.thread=threading.Thread(target=self.server.serve_forever,daemon=True);self.thread.start()
        self.base='http://127.0.0.1:'+str(self.server.server_port)

    def tearDown(self):
        self.server.shutdown();self.server.server_close();self.thread.join();self.archive.close();self.tmp.cleanup()

    def get(self,path,token='',method='GET'):
        request=urllib.request.Request(self.base+path,headers={'x-notrainmeow-token':token},method=method)
        try:response=urllib.request.urlopen(request)
        except urllib.error.HTTPError as error:response=error
        with response:return response.status,response.headers,response.read()

    def test_all_private_routes_require_login(self):
        for path in ['summary','events','members','bans']:
            self.assertEqual(self.get('/api/group-records/'+path)[0],401)
            self.assertEqual(self.get('/api/group-records/'+path, 'wrong')[0],401)

    def test_authenticated_summary(self):
        status,headers,body=self.get('/api/group-records/summary','synthetic-test')
        self.assertEqual(status,200);self.assertEqual(json.loads(body)['group_id'],GROUP)
        self.assertEqual(headers['Cache-Control'],'no-store')

    def test_public_shell_has_no_records(self):
        self.archive.ingest(message(text='private-fixture'))
        status,headers,body=self.get('/group-records')
        self.assertEqual(status,200);self.assertNotIn(b'private-fixture',body)
        self.assertIn("default-src 'self'",headers['Content-Security-Policy'])

    def test_non_read_methods_rejected(self):
        self.assertEqual(self.get('/api/group-records/events','synthetic-test','POST')[0],405)

    def test_invalid_parameters(self):
        for query in ['limit=1000','offset=-1','user=a','kind=bad']:
            self.assertEqual(self.get('/api/group-records/events?'+query,'synthetic-test')[0],400)

    def test_path_not_traversable(self):
        self.assertEqual(self.get('/group-records-assets/../records.py')[0],404)

    def test_auth_no_header_rejected_without_request(self):
        with patch('service.NO_PROXY.open') as upstream:
            self.assertEqual(check_auth(''),401);upstream.assert_not_called()

    def test_auth_upstream_failure_closed(self):
        with patch('service.NO_PROXY.open',side_effect=OSError()):
            self.assertEqual(check_auth('synthetic-test'),503)

    def test_write_actions_unavailable(self):
        api=OneBot('http://127.0.0.1:1','/nonexistent')
        for action in ['delete_msg','set_group_ban','send_group_msg']:
            with self.assertRaisesRegex(ValueError,'read_only'):api.call(action,{})

    def test_renderer_uses_text_nodes(self):
        source=(Path(__file__).parent/'static/app.js').read_text()
        self.assertIn('textContent',source);self.assertNotIn('innerHTML',source)
        self.assertNotIn('insertAdjacentHTML',source)


if __name__=='__main__': unittest.main()
