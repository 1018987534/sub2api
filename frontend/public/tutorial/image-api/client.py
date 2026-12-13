#!/usr/bin/env python3
"""小红豆生图示例：密钥从环境读取，POST 不自动重试，验证成品真实像素。"""
from __future__ import annotations

import argparse
import base64
import binascii
from datetime import datetime, timezone
import hashlib
import io
import json
import os
from pathlib import Path
import re
import sys
from contextlib import ExitStack
from urllib.parse import urlsplit
import uuid
import warnings

import requests
from PIL import Image

DEFAULT_BASE_URL = "https://zl.xiaohondou.com/v1"
MAX_PART_BYTES = 20 * 1024 * 1024
MAX_REQUEST_BYTES = 128 * 1024 * 1024
MAX_OUTPUT_BYTES = 128 * 1024 * 1024
TIMEOUT = (15, 600)  # 连接超时、读取空闲超时；不是整个任务的总截止时间。
FORMATS = {"PNG": ("png", "image/png"), "JPEG": ("jpg", "image/jpeg"), "WEBP": ("webp", "image/webp")}


class ClientError(Exception):
    def __init__(self, message: str, request_id: str | None = None):
        super().__init__(message)
        self.request_id = request_id


def request_id_from(response) -> str | None:
    value = response.headers.get("X-Request-ID") or response.headers.get("X-Client-Request-ID")
    return value if isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9_.:-]{1,200}", value) else None


def checked_json(response) -> tuple[dict, str | None]:
    """不输出服务端原始错误，避免错误回显请求、提示词或凭据。"""
    request_id = request_id_from(response)
    if not 200 <= response.status_code < 300:
        raise ClientError(f"HTTP {response.status_code}；请保留请求编号，在平台核对结果后再决定是否重试。", request_id)
    try:
        payload = response.json()  # 兼容响应开头的空白心跳。
    except (ValueError, requests.exceptions.JSONDecodeError):
        raise ClientError("响应不是有效 JSON；不能据此判断任务是否完成或是否扣费。", request_id) from None
    if not isinstance(payload, dict):
        raise ClientError("响应 JSON 格式不符合图片接口约定。", request_id)
    if payload.get("error") is not None:
        raise ClientError("接口返回错误对象（即使 HTTP 为 200，也不能视为生图成功）。请在平台核对请求记录。", request_id)
    return payload, request_id


def normalize_base_url(value: str) -> str:
    parsed = urlsplit(value)
    if parsed.scheme != "https" or not parsed.hostname or parsed.username or parsed.password or parsed.query or parsed.fragment:
        raise ClientError("XIAOHONDOU_BASE_URL 必须是无用户名、密码、查询参数的 HTTPS 接口基础地址。")
    return value.rstrip("/")


def parse_size(value: str) -> tuple[int, int]:
    match = re.fullmatch(r"([1-9][0-9]{0,4})x([1-9][0-9]{0,4})", value)
    if not match:
        raise ClientError("size 请使用像素格式，例如 2048x1152；不要写 16:9、2K 或乘号 ×。")
    return int(match.group(1)), int(match.group(2))


def inspect_image(raw: bytes) -> dict:
    if not raw or len(raw) > MAX_OUTPUT_BYTES:
        raise ClientError("图片为空或超过示例客户端的单张文件大小限制。")
    try:
        with warnings.catch_warnings():
            warnings.simplefilter("error", Image.DecompressionBombWarning)
            with Image.open(io.BytesIO(raw)) as image:
                image_format = image.format
                if image_format not in FORMATS:
                    raise ClientError("图片实际格式不是 PNG、JPEG 或 WebP。")
                width, height = image.size
                image.verify()
            with Image.open(io.BytesIO(raw)) as image:
                image.load()  # 验证不仅有头部，图像数据也确实可解码。
    except ClientError:
        raise
    except Exception:
        raise ClientError("返回内容无法完整解码为图片。") from None
    extension, mime_type = FORMATS[image_format]
    return {"width": width, "height": height, "format": image_format, "extension": extension, "mime_type": mime_type}


def validate_reference_files(paths: list[Path], prompt: str) -> list[tuple[Path, str]]:
    total = len(prompt.encode("utf-8")) + 1024 * 1024  # 为 multipart 边界及其他字段预留空间。
    validated = []
    for path in paths:
        if not path.is_file():
            raise ClientError("某张参考图不存在或不是普通文件。")
        size = path.stat().st_size
        if size <= 0 or size >= MAX_PART_BYTES:
            raise ClientError("每张参考图必须非空且小于 20 MiB；请先压缩或缩小图片。")
        total += size
        if total >= MAX_REQUEST_BYTES:
            raise ClientError("参考图与请求内容合计过大；请减少图片或压缩后再提交。")
        info = inspect_image(path.read_bytes())
        validated.append((path, info["mime_type"]))
    if total >= MAX_REQUEST_BYTES:
        raise ClientError("请求内容过大。")
    return validated


def get_models(session, base_url: str, api_key: str) -> dict:
    try:
        response = session.get(base_url + "/models", headers={"Authorization": "Bearer " + api_key}, timeout=TIMEOUT, allow_redirects=False)
    except requests.RequestException:
        raise ClientError("模型目录查询连接失败；未发送生图请求。") from None
    payload, request_id = checked_json(response)
    data = payload.get("data")
    if not isinstance(data, list):
        raise ClientError("模型目录缺少 data 数组。", request_id)
    return {"models": [item["id"] for item in data if isinstance(item, dict) and isinstance(item.get("id"), str)], "request_id": request_id}


def create_images(session, base_url: str, api_key: str, model: str, prompt: str, size: str,
                  reference_files: list[tuple[Path, str]], client_request_id: str) -> tuple[dict, str | None]:
    headers = {"Authorization": "Bearer " + api_key, "X-Client-Request-ID": client_request_id}
    fields = {"model": model, "prompt": prompt, "size": size, "n": 1, "response_format": "b64_json"}
    try:
        if reference_files:
            with ExitStack() as stack:
                # 相同字段 image 重复上传；Content-Type 与 boundary 由 requests 自动生成。
                files = [("image", (f"reference-{i + 1}{path.suffix}", stack.enter_context(path.open("rb")), mime))
                         for i, (path, mime) in enumerate(reference_files)]
                response = session.post(base_url + "/images/edits", headers=headers, data=fields, files=files, timeout=TIMEOUT, allow_redirects=False)
        else:
            response = session.post(base_url + "/images/generations", headers=headers, json={**fields, "stream": False}, timeout=TIMEOUT, allow_redirects=False)
    except requests.Timeout:
        raise ClientError("请求超时；服务端仍可能完成并产生扣款。请核对平台记录，不要立即自动重发。") from None
    except requests.RequestException:
        raise ClientError("连接中断；任务是否完成未知，请核对平台记录后再决定是否重新提交。") from None
    # 本程序没有自动重试 POST，也没有把请求编号当作幂等重试保证。
    payload, request_id = checked_json(response)
    if not isinstance(payload.get("data"), list) or not payload["data"]:
        raise ClientError("响应未包含非空 data 图片数组；不能视为生图成功。", request_id)
    return payload, request_id


def decode_item(item: dict) -> bytes | str:
    if not isinstance(item, dict):
        raise ClientError("图片条目格式错误。")
    encoded = item.get("b64_json")
    if not encoded:
        url = item.get("url")
        if isinstance(url, str) and url.startswith("data:"):
            header, separator, encoded = url.partition(",")
            if not separator or not header.startswith("data:image/") or not header.endswith(";base64"):
                raise ClientError("图片 data URI 格式错误。")
        elif isinstance(url, str):
            parsed = urlsplit(url)
            if parsed.scheme != "https" or not parsed.hostname or parsed.username or parsed.password:
                raise ClientError("返回的图片下载地址不是有效 HTTPS URL。")
            return url  # 不自动下载任意外部 URL，更不会向图片地址转发 API Key。
    if not isinstance(encoded, str) or not encoded:
        raise ClientError("图片条目没有可用的 b64_json 或 url。")
    if len(encoded) > (MAX_OUTPUT_BYTES + 2) // 3 * 4:
        raise ClientError("图片编码超过示例客户端的大小限制。")
    try:
        return base64.b64decode(encoded, validate=True)
    except (ValueError, binascii.Error):
        raise ClientError("图片 Base64 编码无效。") from None


def save_images(payload: dict, directory: Path, model: str, size: str, request_id: str | None,
                client_request_id: str) -> dict:
    expected_width, expected_height = parse_size(size)
    metadata = {"model": model, "requested_size": size, "request_id": request_id,
                "client_request_id": client_request_id, "images": [], "errors": []}
    for index, item in enumerate(payload["data"], start=1):
        try:
            decoded = decode_item(item)
            if isinstance(decoded, str):
                metadata["images"].append({"index": index, "download_url": decoded, "downloaded": False,
                                           "note": "请由受控下载器获取并验证图片；此示例未请求该地址，也未向它发送 API Key。"})
                continue
            info = inspect_image(decoded)
            filename = f"image-{index:02d}.{info.pop('extension')}"
            (directory / filename).write_bytes(decoded)
            metadata["images"].append({"index": index, "file": filename, **info, "bytes": len(decoded),
                                       "sha256": hashlib.sha256(decoded).hexdigest(),
                                       "size_mismatch": (info["width"], info["height"]) != (expected_width, expected_height)})
        except (ClientError, OSError):
            metadata["errors"].append({"index": index, "message": "该条图片无法验证或保存；同批已经保存的文件仍予保留。"})
    if metadata["errors"]:
        metadata["status"] = "partial" if metadata["images"] else "failed"
    elif any(not image.get("file") for image in metadata["images"]):
        metadata["status"] = "download_required"
    else:
        metadata["status"] = "complete"
    return metadata


def write_metadata(directory: Path, metadata: dict, api_key: str) -> None:
    serialized = json.dumps(metadata, ensure_ascii=False, indent=2)
    if api_key:
        serialized = serialized.replace(api_key, "[REDACTED]")
    (directory / "metadata.json").write_text(serialized + "\n", encoding="utf-8")


def main(argv=None) -> int:
    parser = argparse.ArgumentParser(description=__doc__, epilog="每次仅请求 1 张。读取超时不是总截止时间；POST 不自动重试。")
    parser.add_argument("--models", action="store_true", help="只查询当前 Key 可见模型，不生图")
    parser.add_argument("--prompt", help="文生图或参考图编辑的文字要求")
    parser.add_argument("--model", default="gpt-image-2.5-sunburst")
    parser.add_argument("--size", default="1024x1024", help="请求像素，例如 2048x1152；不保证服务端原生输出同等尺寸")
    parser.add_argument("--image", action="append", default=[], type=Path, help="参考图；可重复传入，每张小于 20 MiB")
    parser.add_argument("--output-dir", default="output", type=Path, help="每次生成会在其中建立独立子目录")
    args = parser.parse_args(argv)
    key = os.environ.get("XIAOHONDOU_API_KEY", "").strip()
    directory = None
    client_request_id = "xiaohondou-example-" + uuid.uuid4().hex
    try:
        if not key:
            raise ClientError("请先设置 XIAOHONDOU_API_KEY 环境变量。")
        base_url = normalize_base_url(os.environ.get("XIAOHONDOU_BASE_URL", DEFAULT_BASE_URL))
        with requests.Session() as session:
            # requests 默认不重试；显式关闭适配器重试，以保持示例行为明确。
            session.mount("https://", requests.adapters.HTTPAdapter(max_retries=0))
            if args.models:
                if args.prompt or args.image:
                    raise ClientError("--models 不能与 --prompt 或 --image 同时使用。")
                output = json.dumps(get_models(session, base_url, key), ensure_ascii=False, indent=2)
                print(output.replace(key, "[REDACTED]"))
                return 0
            if not args.prompt or not args.prompt.strip():
                raise ClientError("请填写 --prompt；查询目录则使用 --models。")
            parse_size(args.size)
            reference_files = validate_reference_files(args.image, args.prompt)
            stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%SZ")
            directory = args.output_dir / (stamp + "-" + uuid.uuid4().hex[:12])
            directory.mkdir(parents=True, exist_ok=False)
            payload, request_id = create_images(session, base_url, key, args.model, args.prompt, args.size, reference_files, client_request_id)
            metadata = save_images(payload, directory, args.model, args.size, request_id, client_request_id)
            write_metadata(directory, metadata, key)
            print(f"结果目录：{directory}\n状态：{metadata['status']}；请查看 metadata.json 中的真实尺寸、文件校验值和请求编号。")
            if any(image.get("size_mismatch") for image in metadata["images"]):
                print("注意：至少一张成品的真实像素与请求 size 不同。")
            if metadata["status"] == "download_required":
                print("服务端返回 HTTPS 图片地址；地址已保存，但本示例没有自动下载或验证该远程图片。")
            return 1 if metadata["errors"] else 0
    except ClientError as exc:
        message = str(exc).replace(key, "[REDACTED]") if key else str(exc)
        if directory is not None:
            write_metadata(directory, {"status": "failed_or_unknown", "model": args.model, "requested_size": args.size,
                                       "client_request_id": client_request_id, "request_id": exc.request_id, "error": message}, key)
        print("未确认完整成功：" + message, file=sys.stderr)
        print("客户端请求编号：" + client_request_id, file=sys.stderr)
        if exc.request_id:
            print("服务端请求编号：" + exc.request_id.replace(key, "[REDACTED]"), file=sys.stderr)
        return 1
    except OSError:
        print("本地文件读写失败；如果请求已发出，请先核对平台记录，不要立即重发。", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
