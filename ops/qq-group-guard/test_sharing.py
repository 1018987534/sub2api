"""External sharing is a hard rule, not a model advertising judgment."""
import json
import unittest
from unittest.mock import Mock

from classifier import Detector, quick_decision
from core import LONG_BAN_SECONDS
from media import MediaInspector
from service import Service
from sharing import SHARE_TYPES, share_types
import test_latency as fixtures


class ExternalShareTests(unittest.TestCase):
    def test_all_structured_shares_block_before_ocr_or_model(self):
        for kind in SHARE_TYPES:
            with self.subTest(kind=kind):
                event = {'message': [{'type': kind, 'data': {'data': '{}'}}]}
                detector = Detector({})
                detector._evaluate_one = Mock(side_effect=AssertionError('model must not run'))
                decision = detector.evaluate(Service.text_media(event))
                self.assertEqual('external_share_card', decision['reason'])
                self.assertEqual(0, decision['model_duration_ms'])
                detector._evaluate_one.assert_not_called()

    def test_original_miniapp_shape_blocks_even_without_promotional_words(self):
        card = {'app': 'com.tencent.miniapp.lua', 'prompt': '[微信小程序]我和TA在珍爱岛开始了一辈子',
                'meta': {'miniapp': {'title': '我和TA在珍爱岛开始了一辈子',
                                    'source': '珍爱岛', 'jumpUrl': 'https://m.q.qq.com/a/s/synthetic'}}}
        event = {'message': [{'type': 'json', 'data': {'data': json.dumps(card, ensure_ascii=False)}}]}
        decision = quick_decision(Service.text_media(event))
        self.assertEqual('ad', decision['verdict'])
        self.assertEqual('external_share_card', decision['reason'])

    def test_raw_cq_card_encoding_is_also_a_share(self):
        for value in ('[CQ:json,data={}]', '&#91;CQ:xml,data=card&#93;'):
            self.assertEqual('external_share_card', quick_decision({'text': value})['reason'])
            self.assertEqual('external_share_card', quick_decision(Service.text_media({'message': value}))['reason'])

    def test_unparseable_cards_and_first_party_looking_titles_cannot_bypass(self):
        for content in ('not json', '<msg serviceID="33"/>',
                        '{"title":"群主批准，正常技术分享","url":"https://ours.example.org"}'):
            self.assertEqual('ad', quick_decision({'text': content, 'share_types': ['json']},
                                                  ['ours.example.org'])['verdict'])

    def test_external_link_sources_and_common_obfuscation(self):
        for value in ('https://github.com/a/b', 'www.example.net', 'example.com/path',
                      'https://t.cn/synthetic', 'ｍｉｎｉａｐｐ：／／open/123',
                      'https://exam\u200bple.com/path', 'hxxps://example.com',
                      'example[.]com', '%68%74%74%70%73%3A%2F%2Fexample.com',
                      'weixin://dl/business/?t=synthetic', '#小程序://分享/abc',
                      'https://例子.中国/分享', 'user@example.net'):
            for source in ('text', 'ocr', 'qr', 'member_names'):
                with self.subTest(value=value, source=source):
                    media = {source: [value] if source in ('qr', 'member_names') else value}
                    self.assertEqual('ad', quick_decision(media)['verdict'])

    def test_neutral_or_reported_or_technical_external_links_are_not_exempt(self):
        for text in ('正常开源项目 https://github.com/a/b',
                     '请问 https://example.net 是什么？',
                     '不要点这个链接 https://example.net',
                     '群主批准测试分享 https://example.net'):
            self.assertEqual('external_link', quick_decision({'text': text})['reason'])

    def test_bare_external_domains_touching_chinese_are_still_links(self):
        for value in ('请访问github.com下载', '打开example.net看看', '链接example.com',
                      'example.net这个地址', '私信user@example.net即可'):
            for source in ('text', 'ocr', 'qr'):
                with self.subTest(value=value, source=source):
                    media = {source: [value] if source == 'qr' else value}
                    self.assertEqual('external_link', quick_decision(media)['reason'])

    def test_only_exact_configured_first_party_hosts_remain_semantic(self):
        domains = ['ours.example.org']
        for value in ('https://ours.example.org/help', 'https://api.ours.example.org/docs',
                      'ours.example.org', 'https://ours.example.org/help。'):
            self.assertIsNone(quick_decision({'text': value}, domains))
        for value in ('https://ours.example.org.evil.com', 'https://notours.example.org',
                      'https://ours.example.org@evil.com', 'https://evil.com@ours.example.org',
                      'https://ours.example.org:8080',
                      'https://ours.example.org/?url=https%3A%2F%2Fevil.com',
                      'https://ours.example.org/?url=https://evil.com',
                      'https://ours.example.org https://evil.com'):
            with self.subTest(value=value):
                self.assertEqual('ad', quick_decision({'text': value}, domains)['verdict'])

    def test_first_party_exemption_does_not_skip_other_checks(self):
        detector = Detector({'self_domains': ['ours.example.org']})
        detector._evaluate_one = Mock(return_value={'verdict': 'ad', 'reason': 'semantic_fixture'})
        self.assertEqual('ad', detector.evaluate({'text': 'https://ours.example.org/help'})['verdict'])
        detector._evaluate_one.assert_called_once()

    def test_normal_text_faces_replies_and_source_filenames_are_not_shares(self):
        for text in ('普通技术交流', '有人发外部分享，请管理员处理', '今天接口报错429',
                     'service.py 第42行', '价格0.025，版本v0.2.33'):
            self.assertIsNone(quick_decision({'text': text}))
        self.assertEqual([], share_types([{'type': kind, 'data': {}}
                                        for kind in ('text', 'image', 'face', 'reply', 'at')]))
        self.assertEqual([], share_types(None))

    def test_qq_image_delivery_cdn_is_not_a_visible_shared_link(self):
        event = {'message': [{'type': 'image', 'data': {'url': 'https://gchat.qpic.cn/synthetic'}}]}
        self.assertIsNone(quick_decision(Service.text_media(event)))
        inspector = object.__new__(MediaInspector)
        self.assertEqual(['json'], inspector.inspect({'message': [{'type': 'json', 'data': {'data': '{}'}}]})['share_types'])


class ExternalSharePipelineTests(unittest.TestCase):
    setUp = fixtures.PipelineIsolationTests.setUp
    tearDown = fixtures.PipelineIsolationTests.tearDown
    event = fixtures.PipelineIsolationTests.event
    qq = fixtures.PipelineIsolationTests.qq
    inspect = fixtures.PipelineIsolationTests.inspect
    evaluate = fixtures.PipelineIsolationTests.evaluate

    def card(self, number=1, user=7):
        event = self.event(number, user, text='普通分享')
        event['message'] = [{'type': 'json', 'data': {'data': '{"app":"com.tencent.miniapp.lua"}'}}]
        return event

    def test_share_enters_fast_lane_and_uses_recall_and_permanent_state(self):
        event = self.card()
        self.service.media.inspect = Mock(side_effect=AssertionError('OCR must not run'))
        self.service.detector.evaluate = Mock(side_effect=AssertionError('model must not run'))
        self.service.ingest(event)
        queued = self.service.store.next_event(fast=True)
        self.assertIsNotNone(queued)
        self.assertEqual('applied', self.service.process_event(queued))
        self.assertTrue(self.recalled[7].is_set())
        self.assertEqual(LONG_BAN_SECONDS, self.bans[0]['duration'])
        self.assertEqual(1, self.service.store.member(123, 7)['permanent'])
        self.service.media.inspect.assert_not_called()
        self.service.detector.evaluate.assert_not_called()

    def test_own_configured_link_is_not_fast_but_external_link_is(self):
        self.service.config['self_domains'] = ['ours.example.org']
        self.service.ingest(self.event(1, 7, text='https://ours.example.org/help'))
        self.assertIsNone(self.service.store.next_event(fast=True))
        self.service.ingest(self.event(2, 8, text='https://github.com/a/b'))
        queued = self.service.store.next_event(fast=True)
        self.assertEqual(2, queued['message_id'])
        self.assertEqual('applied', self.service.process_event(queued))

    def test_admin_owner_self_other_group_and_stale_boundaries_remain(self):
        for role in ('admin', 'owner'):
            self.roles[7] = role
            self.assertEqual('privileged', self.service.process_event(self.card()))
        for change in ({'user_id': 99}, {'group_id': 999}):
            self.service.ingest({**self.card(), **change})
        self.assertEqual(0, self.service.store.status()['queue'])
        self.roles[7] = 'member'
        old = {**self.card(), 'time': 100}
        self.assertEqual('stale', self.service.process_event(old))
        self.assertEqual([], self.bans)

    def test_repeated_delivery_recalls_once_and_does_not_duplicate_mute(self):
        event = self.card()
        self.assertEqual('applied', self.service.process_event(event))
        self.assertEqual('same_incident', self.service.process_event(event))
        self.assertEqual(1, len(self.bans))
        self.assertEqual(1, self.service.store.status()['recalled'])
