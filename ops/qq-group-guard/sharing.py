"""Deterministic external-share policy. Never resolve or open a shared URL."""
import html
import re
import unicodedata
from urllib.parse import unquote, urlsplit


SHARE_TYPES = frozenset(('json', 'xml', 'share', 'contact', 'music', 'forward',
                         'node', 'miniapp', 'lightapp', 'ark'))
SCHEME = re.compile(r'(?<![a-z0-9+.-])[a-z][a-z0-9+.-]{1,24}://', re.I)
# Bare links need no scheme, including common shorteners. Do not mistake
# ordinary source filenames (service.py, app.vue) or decimal prices for links.
BARE_LINK = re.compile(
    r'(?<![a-z0-9_.-])(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+'
    r'(?:com|cn|net|org|io|ai|xyz|top|cc|vip|shop|dev|app|me|link|site|online|'
    r'info|co|edu|gov|cloud|tech|fun|icu|lol|one|live|tv|run|ws|de|ru|us|uk|'
    r'pro|club|wiki|moe|biz|store|space|work|win|click|pw|mobi|zip|mov|'
    r'xn--[a-z0-9-]+)(?![a-z0-9_.-])', re.I)
TOKEN = re.compile(r'[^\s<>"{}，。！？；（）【】《》]+')
MINIAPP = re.compile(r'#?小程序://[^\s]+')
CQ_SHARE = re.compile(r'\[CQ:(' + '|'.join(sorted(SHARE_TYPES)) + r')(?:,|\])', re.I)


def share_types(segments):
    if isinstance(segments, str):
        return sorted({match.group(1).lower() for match in CQ_SHARE.finditer(html.unescape(segments[:16000]))})
    if not isinstance(segments, list):
        return []
    # A node is itself a forwarded share; never trust its declared author.
    return sorted({part.get('type') for part in segments[:80]
                   if isinstance(part, dict) and isinstance(part.get('type'), str)
                   and part['type'] in SHARE_TYPES})


def _internal_link(value, self_domains):
    try:
        url = urlsplit(value if '://' in value else 'https://' + value)
        if (url.scheme.lower() not in ('http', 'https') or url.username
                or url.password or url.port not in (None, 80, 443)):
            return False
        host = (url.hostname or '').rstrip('.').encode('idna').decode('ascii').lower()
        for domain in self_domains:
            allowed = str(domain).strip().rstrip('.').encode('idna').decode('ascii').lower()
            if allowed and (host == allowed or host.endswith('.' + allowed)):
                return True
    except (ValueError, UnicodeError):
        pass
    return False


def external_share_decision(media, self_domains=()):
    def blocked(reason, evidence):
        return {'verdict': 'ad', 'intent': 'referral', 'reason': reason,
                'evidence': [evidence[:160]], 'modality': 'external_share_rule',
                'model_duration_ms': 0}

    kinds = media.get('share_types') or []
    if kinds:
        # All rich cards/miniapps/forwarded shares are blocked, regardless of
        # title, source claims, model opinion or first-party-looking metadata.
        return blocked('external_share_card', ','.join(str(kind) for kind in kinds))
    values = [('text', media.get('text', '')), ('ocr', media.get('ocr', ''))]
    values += [('qr', value) for value in media.get('qr', [])]
    if isinstance(media.get('member_names', []), list):
        values += [('member_name', value) for value in media.get('member_names', [])
                   if isinstance(value, str)]
    for _, value in values:
        text = unicodedata.normalize('NFKC', html.unescape(str(value)))
        text = re.sub(r'[\u200b-\u200f\u202a-\u202e\u2060\ufeff]', '', text)
        for _ in range(2):
            text = unquote(text)
        cq = CQ_SHARE.search(text)
        if cq:
            return blocked('external_share_card', cq.group(1).lower())
        text = re.sub(r'\[\.\]|\(\.\)', '.', text)
        text = re.sub(r'\bhxxp(s?)://', r'http\1://', text, flags=re.I)
        mini = MINIAPP.search(text)
        if mini:
            return blocked('external_app_share', mini.group())
        # Consume only each scheme marker, not its URL: nested URLs inside
        # first-party redirect/query links must be checked independently.
        for marker in SCHEME.finditer(text):
            token = TOKEN.match(text, marker.start())
            target = token.group().rstrip('.,;!?)]}') if token else marker.group()
            if not _internal_link(target, self_domains):
                return blocked('external_link', target)
        for match in BARE_LINK.finditer(text):
            if not _internal_link(match.group(), self_domains):
                return blocked('external_link', match.group())
    return None
