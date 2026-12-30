"""Bounded local OCR/QR extraction; never follow links found inside pictures."""
import base64
import io
import ipaddress
import json
import socket
import urllib.error
import urllib.parse
import urllib.request
from sharing import share_types

MEDIA_SUFFIXES = ('qpic.cn', 'qq.com', 'qq.com.cn', 'gtimg.cn', 'gtimg.com')
MAX_DOWNLOAD = 8 * 1024 * 1024


def allowed_media_url(url):
    value = urllib.parse.urlsplit(url)
    host = (value.hostname or '').lower()
    if value.scheme != 'https' or value.username or value.password or value.port not in (None, 443):
        raise ValueError('media_url_not_https')
    if not any(host == suffix or host.endswith('.' + suffix) for suffix in MEDIA_SUFFIXES):
        raise ValueError('media_host_not_allowed')
    addresses = socket.getaddrinfo(host, 443, type=socket.SOCK_STREAM)
    if not addresses or any(not ipaddress.ip_address(row[4][0]).is_global for row in addresses):
        raise ValueError('media_address_not_public')
    return url


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, msg, headers, newurl):
        return None


def download(url):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())
    for _ in range(4):
        allowed_media_url(url)
        try:
            with opener.open(urllib.request.Request(url, headers={'User-Agent': 'QQGroupGuard/1.0'}), timeout=15) as response:
                if int(response.headers.get('Content-Length', '0')) > MAX_DOWNLOAD:
                    raise ValueError('media_too_large')
                content = response.read(MAX_DOWNLOAD + 1)
                if len(content) > MAX_DOWNLOAD:
                    raise ValueError('media_too_large')
                return content
        except urllib.error.HTTPError as error:
            if error.code not in (301, 302, 303, 307, 308) or not error.headers.get('Location'):
                raise
            url = urllib.parse.urljoin(url, error.headers['Location'])
    raise ValueError('media_redirect_limit')


def collect_segments(segments, depth=0):
    if depth > 3 or not isinstance(segments, list):
        return [], [], True
    texts, images, unsupported = [], [], len(segments) > 80
    for segment in segments[:80]:
        kind, data = segment.get('type'), segment.get('data') or {}
        if kind == 'text':
            texts.append(str(data.get('text', '')))
        elif kind == 'image':
            images.append(data)
        elif kind in ('json', 'xml'):
            value = str(data.get('data', ''))
            texts.append(value[:6000])
            unsupported |= len(value) > 6000
        elif kind == 'node':
            nested = data.get('content', [])
            child_text, child_images, child_unsupported = collect_segments(nested, depth + 1)
            texts.extend(child_text)
            images.extend(child_images)
            unsupported |= child_unsupported
        elif kind in ('video', 'record', 'file', 'forward'):
            unsupported = True
        elif kind not in ('face', 'at', 'reply'):
            # Unknown structured/custom media must not silently become clean.
            unsupported = True
    return texts, images, unsupported


class MediaInspector:
    def __init__(self, api):
        from rapidocr_onnxruntime import RapidOCR
        self.ocr = RapidOCR(intra_op_num_threads=2, inter_op_num_threads=1)
        self.api = api

    def image(self, content):
        import numpy as np
        import zxingcpp
        from PIL import Image
        Image.MAX_IMAGE_PIXELS = 24_000_000
        result = {'ocr': [], 'qr': [], 'images': [], 'incomplete': False}
        with Image.open(io.BytesIO(content)) as opened:
            if opened.width * opened.height > 24_000_000:
                raise ValueError('image_pixel_limit')
            frames = sorted(set([0, max(0, getattr(opened, 'n_frames', 1) // 2), max(0, getattr(opened, 'n_frames', 1) - 1)]))[:3]
            result['incomplete'] = getattr(opened, 'n_frames', 1) > len(frames)
            for frame in frames:
                opened.seek(frame)
                image = opened.convert('RGB')
                image.thumbnail((1600, 1600))
                array = np.asarray(image)
                text_result, _ = self.ocr(array[:, :, ::-1].copy())
                result['ocr'].extend(str(row[1]) for row in (text_result or []) if float(row[2]) >= 0.55)
                for code in zxingcpp.read_barcodes(array):
                    if code.text:
                        result['qr'].append(code.text[:2000])
                        result['incomplete'] |= len(code.text) > 2000
                image.thumbnail((1000, 1000))
                encoded = io.BytesIO()
                image.save(encoded, format='JPEG', quality=85)
                result['images'].append(base64.b64encode(encoded.getvalue()).decode('ascii'))
        return result

    def inspect(self, event, on_progress=None):
        texts, images, unsupported = collect_segments(event.get('message', []))
        joined_text = '\n'.join(texts)
        result = {'text': joined_text[:8000], 'ocr': '', 'qr': [], 'images': [],
                  'share_types': share_types(event.get('message', [])),
                  'incomplete': unsupported or len(images) > 8 or len(joined_text) > 8000,
                  'reply': any(s.get('type') == 'reply' for s in event.get('message', [])), 'image_count': len(images)}
        ocr = []
        for data in images[:8]:
            try:
                url = data.get('url', '')
                if not url:
                    info = self.api('get_image', {'file': str(data.get('file', '')), 'file_id': str(data.get('file_id', ''))})
                    url = info.get('url') or info.get('file') or ''
                extracted = self.image(download(url))
                ocr.extend(extracted['ocr'])
                result['qr'].extend(extracted['qr'])
                result['images'].extend(extracted['images'])
                result['incomplete'] |= extracted.get('incomplete', False)
                result['incomplete'] |= len('\n'.join(dict.fromkeys(ocr))) > 10000
                result['ocr'] = '\n'.join(dict.fromkeys(ocr))[:10000]
                if on_progress:
                    decision = on_progress(result)
                    if decision and decision.get('verdict') == 'ad':
                        result['_quick_decision'] = decision
                        return result
            except Exception:
                result['incomplete'] = True
        result['ocr'] = '\n'.join(dict.fromkeys(ocr))[:10000]
        unique_qr = list(dict.fromkeys(result['qr']))
        result['incomplete'] |= len(unique_qr) > 12
        result['qr'] = unique_qr[:12]
        # Up to eight source images, three sampled animation frames each.
        # Unsampled animation frames and source-image overflow are incomplete;
        # the owner's strict classifier blocks these, never calls them clean.
        return result
