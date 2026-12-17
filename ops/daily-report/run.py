#!/usr/bin/env python3
"""One command collects yesterday's production data and publishes a checked report."""
import argparse
import base64
from collections import Counter, defaultdict
import csv
from datetime import date, datetime, timedelta
from decimal import Decimal, ROUND_HALF_UP
import fcntl
import fnmatch
import hashlib
import gzip
import html
import importlib.util
import json
import os
from pathlib import Path
import re
import signal
import shutil
import subprocess
import sys
import tempfile
from zoneinfo import ZoneInfo

ROOT = Path(__file__).resolve().parents[2]
VERSION = 1
SOURCE_FILES = ("run.py", "collect.py", "insights.py", "scope.json")
LOADED_SOURCE_SHA = hashlib.sha256(b"".join(Path(__file__).with_name(name).read_bytes() for name in SOURCE_FILES)).hexdigest()
INSIGHTS_SPEC = importlib.util.spec_from_file_location("daily_report_insights", Path(__file__).with_name("insights.py"))
INSIGHTS = importlib.util.module_from_spec(INSIGHTS_SPEC)
INSIGHTS_SPEC.loader.exec_module(INSIGHTS)
ZERO = Decimal(0)
MILLION = Decimal(1000000)
COSTS = "input_cost image_input_cost output_cost image_output_cost cache_creation_cost cache_read_cost".split()
TOKENS = "input_tokens output_tokens cache_creation_tokens cache_read_tokens cache_creation_5m_tokens cache_creation_1h_tokens cache_creation_30m_tokens cache_creation_12h_tokens image_input_tokens image_output_tokens image_count video_count video_duration_seconds".split()
LIMITATIONS = [
    "单价由当日费用和非零用量反推，标为成交推算价；当前配置价另表展示。历史请求没有完整单价快照，不能据此独立证明原始定价正确。",
    "用量记录不等于成功响应。成功观察值按有用量且无终态错误记录计算；错误日志缺失、延迟及保留期限可能影响成功率。",
    "成功请求没有完整等待、候选过滤和重试历史。错误链只覆盖已记录事件；不能从当前账号状态倒推昨日候选资格或认定并发泄漏。",
    "余额、充值、退款、手调和订阅流水未逐笔核对。用户费用、账号统计成本分别列示，账号统计成本不等于上游真实账单。",
    "当前配置和目录文件属于采集时刻参考，目录文件不证明进程内有效价格。混合缓存 TTL 仅能反推加权单价，无法拆出各 TTL 的历史实价。",
    "可用模型目录按当前账号白名单、分组允许列表和价格配置列示。通配及动态模型没有完整准入轨迹，候选清单不等于已通过所有实时调度条件。",
]


def dec(value):
    if value is None or value == "":
        return ZERO
    result = Decimal(str(value))
    if not result.is_finite():
        raise ValueError("Non-finite numeric report input")
    return result


def fmt(value):
    if isinstance(value, Decimal):
        return format(value, "f")
    return "" if value is None else str(value)


def dump(value):
    return json.dumps(value, ensure_ascii=False, default=fmt, separators=(",", ":"))


def load(path):
    path = Path(path)
    raw = gzip.decompress(path.read_bytes()).decode() if path.suffix == ".gz" else path.read_text()
    return json.loads(raw, parse_float=Decimal)


def request_key(row, prefix):
    rid = row.get("request_id")
    # Never merge two missing identifiers into one request.
    return (row.get("api_key_id"), rid) if rid else (prefix, row.get("id"))


def percentile(values, percent):
    values = sorted(dec(v) for v in values if v is not None)
    if not values:
        return None
    position = Decimal(len(values) - 1) * Decimal(str(percent))
    lower = int(position)
    upper = min(lower + 1, len(values) - 1)
    return (values[lower] + (values[upper] - values[lower]) * (position - lower)).quantize(Decimal("0.01"))


def is_terminal(error):
    return int(error.get("status_code") or 0) >= 400 or any(event.get("kind") == "stream_failed_after_output" for event in error.get("attempts") or []) or error.get("error_type") in {
        "cyber_policy", "stream_failed_after_output", "stream_failed", "billing_error"}


def observed_prices(row):
    mode = row.get("billing_mode") or "token"
    pairs = {
        "输入单价_每百万": ("input_cost", max(dec(row.get("input_tokens")) - dec(row.get("image_input_tokens")), ZERO)),
        "输出单价_每百万": ("output_cost", max(dec(row.get("output_tokens")) - dec(row.get("image_output_tokens")), ZERO)),
        "缓存读单价_每百万": ("cache_read_cost", dec(row.get("cache_read_tokens"))),
        "缓存写加权单价_每百万": ("cache_creation_cost", dec(row.get("cache_creation_tokens"))),
        "图片输入单价_每百万": ("image_input_cost", dec(row.get("image_input_tokens"))),
        "图片输出单价_每百万": ("image_output_cost", dec(row.get("image_output_tokens"))),
    }
    prices = {}
    for key, (cost, quantity) in pairs.items():
        prices[key] = (dec(row.get(cost)) / quantity * MILLION).quantize(Decimal("0.000001")) if quantity > 0 and mode == "token" and row.get(cost) is not None else None
    prices["按次成交单价"] = dec(row.get("total_cost")) if mode == "per_request" else None
    prices["按张成交单价"] = dec(row.get("total_cost")) / dec(row["image_count"]) if mode == "image" and dec(row.get("image_count")) > 0 else None
    prices["按秒成交综合价"] = dec(row.get("total_cost")) / dec(row["video_duration_seconds"]) if dec(row.get("video_duration_seconds")) > 0 else None
    return prices


def money_tolerance(row):
    # Recorded prices have 10 decimal places; multiplier snapshot has 4.
    # Payment commands quantize to 8. This accounts for projection precision,
    # rather than inventing a percentage tolerance that masks real mismatches.
    return Decimal("0.00000001") + abs(dec(row.get("rate_multiplier"))) * Decimal("0.00000000005") + abs(dec(row.get("total_cost"))) * Decimal("0.00005")


def safe_snapshot(data):
    if data.get("schema_version") != VERSION or data.get("timezone") != "Asia/Shanghai":
        raise ValueError("Unsupported snapshot version or timezone")
    if data.get("coverage", {}).get("sql_read_only") != "on":
        raise ValueError("Snapshot does not confirm a read-only SQL transaction")
    start, end = (datetime.fromisoformat(data[key]) for key in ("start", "end"))
    if start.utcoffset() != timedelta(hours=8) or end - start != timedelta(days=1):
        raise ValueError("Snapshot must cover exactly one Asia/Shanghai calendar day")
    if start.date().isoformat() != data.get("date") or start.time().isoformat() != "00:00:00":
        raise ValueError("Snapshot date/window mismatch")
    counts = data["db_snapshot"][0]
    for name, count in (("usage", "usage_count"), ("errors", "error_count")):
        if not isinstance(data.get(name), list) or len(data[name]) != counts[count]:
            raise ValueError("Incomplete snapshot: " + name)
        ids = [row["id"] for row in data[name]]
        if len(ids) != len(set(ids)):
            raise ValueError("Repeated database row in snapshot: " + name)
        for row in data[name]:
            created = datetime.fromisoformat(row["created_at"])
            if not start <= created < end:
                raise ValueError("Out-of-window snapshot row: " + name)
    return data


def report_scope(data):
    policy = load(Path(__file__).with_name("scope.json"))
    if policy.get("version") != 1:
        raise ValueError("Unsupported report-scope policy version")
    excluded_users = set(policy["excluded_user_ids"])
    excluded_groups = set(policy["excluded_group_ids"])
    excluded_names = set(policy["excluded_group_names"])
    excluded_groups.update(group["id"] for group in data.get("groups", [])
                           if group.get("name") in excluded_names)
    all_rows = data["usage"] + data["errors"]
    owned_keys = {row["api_key_id"] for row in all_rows
                  if row.get("user_id") in excluded_users and row.get("api_key_id") is not None}

    def excluded(row):
        return (row.get("user_id") in excluded_users or row.get("api_key_id") in owned_keys or
                row.get("group_id") in excluded_groups)

    def identities(row):
        keys = set()
        if row.get("api_key_id") is None:
            return keys
        if row.get("request_id"):
            keys.add((row["api_key_id"], row["request_id"]))
        if row.get("client_request_id"):
            keys.add((row.get("api_key_id"), "client:" + row["client_request_id"]))
        if row.get("request_id") and not row["request_id"].startswith(("client:", "local:")):
            keys.add((row.get("api_key_id"), "local:" + row["request_id"]))
        return keys

    excluded_requests = set().union(*(identities(row) for row in all_rows if excluded(row)))
    scoped = dict(data)
    removed = {}
    for name in ("usage", "errors"):
        scoped[name] = [row for row in data[name]
                        if not excluded(row) and not identities(row).intersection(excluded_requests)]
        removed[name] = len(data[name]) - len(scoped[name])
    scoped["users"] = [row for row in data["users"] if row["id"] not in excluded_users]
    for name in ("groups", "account_groups", "channel_groups"):
        scoped[name] = [row for row in data.get(name, [])
                        if row.get("id" if name == "groups" else "group_id") not in excluded_groups]
    scoped["db_snapshot"] = [{**data["db_snapshot"][0], "usage_count": len(scoped["usage"]),
                              "error_count": len(scoped["errors"])}]
    scope = {"excluded_user_ids": sorted(excluded_users), "excluded_group_ids": sorted(excluded_groups),
             "excluded_group_names": sorted(excluded_names),
             "excluded_usage_rows": removed["usage"], "excluded_error_rows": removed["errors"],
             "excluded_charge_coins": sum((dec(row.get("actual_cost")) for row in data["usage"]), ZERO) -
                                      sum((dec(row.get("actual_cost")) for row in scoped["usage"]), ZERO),
             "raw_usage_rows": len(data["usage"]), "raw_error_rows": len(data["errors"])}
    return scoped, scope


def configuration_prices(data):
    """Full configured price rows; keep explicit null distinct from zero."""
    group_by_channel = defaultdict(list)
    for link in data.get("channel_groups", []):
        group_by_channel[link["channel_id"]].append(link["group_id"])
    intervals = defaultdict(list)
    for interval in data.get("intervals", []):
        intervals[interval["pricing_id"]].append(interval)
    rows = []
    for price in data.get("prices", []):
        for model in price.get("models") or []:
            for interval in [None] + intervals[price["id"]]:
                values = dict(price)
                if interval:
                    values.update({key: value for key, value in interval.items() if value is not None and key not in ("id", "created_at", "updated_at")})
                row = {"来源": "渠道配置", "模型或模式": model, "分组ID": group_by_channel[price["channel_id"]],
                       "渠道ID": price["channel_id"], "平台": price.get("platform"), "计费模式": price.get("billing_mode"),
                       "档位": interval.get("tier_label") if interval else "基础",
                       "区间下限": interval.get("min_tokens") if interval else None,
                       "区间上限": interval.get("max_tokens") if interval else None,
                       "更新时间": price.get("updated_at"), "适用时点": "采集时刻，非历史快照", "单位": "coins"}
                for field in ("input_price", "output_price", "cache_write_price", "cache_read_price", "cache_write_1h_price", "cache_write_12h_price", "image_input_price", "image_output_price", "per_request_price"):
                    row[field + ("_每百万" if field not in ("per_request_price",) else "_每次")] = dec(values[field]) * (1 if field == "per_request_price" else MILLION) if values.get(field) is not None else None
                for field in ("input_multiplier", "output_multiplier", "cache_write_multiplier", "cache_read_multiplier", "fast_multiplier", "flex_multiplier", "ultrafast_multiplier", "reasoning_effort_multipliers", "time_pricing"):
                    row[field] = values.get(field)
                rows.append(row)
    for group in data.get("groups", []):
        for price in group.get("model_pricing") or []:
            if not isinstance(price, dict):
                continue
            for model in price.get("models") or []:
                row = {"来源": "分组覆盖", "模型或模式": model, "分组ID": [group["id"]], "计费模式": price.get("billing_mode"),
                       "更新时间": group.get("updated_at"), "单位": "coins", "配置原值": price}
                for field in ("input_price", "output_price", "cache_read_price", "cache_write_price", "cache_write_1h_price", "cache_write_12h_price", "per_request_price"):
                    row[field + ("_每次" if field == "per_request_price" else "_每百万")] = dec(price[field]) * (1 if field == "per_request_price" else MILLION) if price.get(field) is not None else None
                rows.append(row)
        for key in ("image_price_1k", "image_price_2k", "image_price_4k", "video_price_480p", "video_price_720p", "video_price_1080p", "audio_realtime_price_per_min", "audio_tts_price_per_million_chars", "audio_stt_price_per_hour", "search_price_per_1k", "web_search_price_per_call"):
            if group.get(key) is not None:
                rows.append({"来源": "分组媒体或工具价", "模型或模式": key, "分组ID": [group["id"]], "配置原值": group[key],
                             "更新时间": group.get("updated_at"), "单位": "coins，按字段计量单位", "适用时点": "采集时刻"})
    return rows


def model_inventory(data):
    groups = {row["id"]: row for row in data.get("groups", [])}
    accounts = {row["id"]: row for row in data.get("accounts", [])}
    called = Counter(row.get("requested_model") or row.get("model") for row in data["usage"])
    rows = {}

    def add(gid, model, source, aid=None):
        if not isinstance(model, str):
            return
        row = rows.setdefault((gid, model), {"分组ID": gid, "分组": groups.get(gid, {}).get("name"), "模型或模式": model,
                    "来源": [], "候选账号ID_采集时刻": [], "当日模型用量记录_全组": called[model],
                    "当天无调用_全组": called[model] == 0, "实时可调度": "未独立验证全部过滤条件", "当前目录参考价": None,
                    "当前配置价位置": "configuration_prices.csv"})
        if source not in row["来源"]:
            row["来源"].append(source)
        if aid is not None and aid not in row["候选账号ID_采集时刻"]:
            row["候选账号ID_采集时刻"].append(aid)

    for link in data.get("account_groups", []):
        account = accounts.get(link["account_id"], {})
        if account.get("status") == "active" and account.get("schedulable") and not account.get("deleted_at"):
            for model in account.get("configured_models") or []:
                add(link["group_id"], model, "账号白名单", account.get("id"))
    for group in groups.values():
        for model in group.get("model_allowlist") or []:
            add(group["id"], model, "分组允许列表")
    for item in configuration_prices(data):
        for gid in item.get("分组ID") or []:
            if item["来源"] != "分组媒体或工具价":
                add(gid, item["模型或模式"], item["来源"])
    for usage in data["usage"]:
        add(usage.get("group_id"), usage.get("requested_model") or usage.get("model"), "当天用量")
    for row in rows.values():
        for catalog in data.get("catalogs", []):
            price = catalog.get("models", {}).get(row["模型或模式"])
            if price:
                row["当前目录参考价"] = {"来源": catalog["source"], "文件摘要": catalog["sha256"], "每百万token参考价": {
                    key: dec(value) * MILLION for key, value in price.items() if isinstance(value, (str, int, float, Decimal)) and
                    (key.endswith("per_token") or "input_token_cost" in key or "output_token_cost" in key) and value is not None}}
    return list(rows.values())


def analyze(data, previous_state=None):
    safe_snapshot(data)
    data, scope = report_scope(data)
    users = {row["id"]: dict(row) for row in data.get("users", [])}
    for uid, user in users.items():
        user["username"] = user.get("username") or "用户#" + str(uid)
    accounts = {row["id"]: row for row in data.get("accounts", [])}
    groups = {row["id"]: row for row in data.get("groups", [])}
    requests = defaultdict(lambda: {"usage": [], "errors": []})
    for row in data["usage"]:
        requests[request_key(row, "usage")]["usage"].append(row)
    for row in data["errors"]:
        if not row.get("is_count_tokens"):
            # Billing IDs prefer client:<client-id>, then local:<request-id>.
            # Ops stores those context identifiers separately without prefixes.
            # Only join a prefixed identifier when a matching usage actually
            # exists; unmatched failed HTTP calls retain their local identity.
            candidates = []
            if row.get("client_request_id"):
                candidates.append((row.get("api_key_id"), "client:" + row["client_request_id"]))
            if row.get("request_id"):
                candidates.extend([(row.get("api_key_id"), "local:" + row["request_id"]), request_key(row, "error")])
            matched = next((key for key in candidates if key in requests and requests[key]["usage"]), None)
            requests[matched if matched is not None else request_key(row, "error")]["errors"].append(row)
    user_requests = defaultdict(list)
    findings = {}
    routes = Counter()
    price_groups = {}
    user_models = {}
    ledger = []
    error_categories = Counter()
    hourly = defaultdict(lambda: {"usage_rows": 0, "charge": ZERO})

    def finding(code, severity, text, row, source, action):
        key = (code, row.get("user_id"), row.get("requested_model") or row.get("model"), row.get("account_id"))
        item = findings.setdefault(key, {"code": code, "severity": severity, "finding": text,
                "user_id": row.get("user_id"), "model": key[2], "account_id": row.get("account_id"),
                "count": 0, "first": row.get("created_at"), "last": row.get("created_at"),
                "sample_request_ids": [], "source": source, "next_action": action})
        item["count"] += 1
        item["first"] = min(item["first"], row.get("created_at"))
        item["last"] = max(item["last"], row.get("created_at"))
        rid = row.get("request_id") or "未记录"
        if rid not in item["sample_request_ids"] and len(item["sample_request_ids"]) < 3:
            item["sample_request_ids"].append(rid)

    for request in requests.values():
        rows, errors = request["usage"], request["errors"]
        identity = rows[0] if rows else errors[0]
        uid = identity.get("user_id")
        users.setdefault(uid, {"id": uid, "username": "匿名或历史用户" if uid is None else "历史用户#" + str(uid)})
        terminal = [error for error in errors if is_terminal(error)]
        request["outcome"] = "终态错误" if terminal else "成功观察值" if rows else "结果未确认"
        request["recovered_errors"] = len(errors) if rows and not terminal else 0
        user_requests[uid].append(request)
        if len(rows) > 1:
            finding("DUPLICATE_USAGE", "P1", "同一请求和API Key存在多条用量，需核对幂等账务；不等于已证明重复扣账。", identity,
                    "backend/internal/service/usage_billing.go", "核对同幂等键、扣账指纹和原请求，保留重复记录后再决定修法。")
        for error in terminal:
            error_categories[(uid, error.get("error_phase"), error.get("error_type"), error.get("status_code"))] += 1
        last_error = terminal[-1] if terminal else None
        if last_error and last_error.get("error_phase") in ("upstream", "network", "internal"):
            finding("TERMINAL_PROVIDER_OR_NETWORK_FAILURE", "P1" if int(last_error.get("status_code") or 0) >= 500 else "P2",
                    "请求最终失败；需结合错误分类、上游状态和尝试链区分供应商故障、限流及平台问题。", last_error,
                    "backend/internal/service/ops_service.go", "按账号和模型汇总终态错误，对照失败尝试与是否换号；未经同请求因果核验不认定代码缺陷。")
        if last_error and last_error.get("error_phase") == "routing":
            finding("ROUTING_FAILURE", "P1", "请求在调度阶段终止；是否存在合格候选尚需同请求过滤证据。", last_error,
                    "backend/internal/service/openai_account_scheduler.go", "按请求时间核对模型、分组、额度、限流与熔断候选，复现误过滤条件后修共同判断。")
        events = {}
        for error in errors:
            for event in error.get("attempts") or []:
                # failover/exhausted are control events, not extra HTTP calls.
                if event.get("kind") not in ("http_error", "request_error", "stream_error", "stream_failed_after_output"):
                    continue
                key = (event.get("at_unix_ms"), event.get("account_id"), event.get("kind"), event.get("upstream_status_code"))
                events[key] = event
        request["failed_attempt_events"] = len(events)
        request["switches_observed"] = sum(a != b for a, b in zip([v.get("account_id") for v in events.values()], [v.get("account_id") for v in list(events.values())[1:]]))
        repeated = Counter(v.get("account_id") for v in events.values() if v.get("account_id") is not None)
        if repeated and max(repeated.values()) > 1:
            finding("REPEATED_FAILED_ACCOUNT", "P2", "同请求观察到同账号多次失败事件，需区分允许的有限重试与错误选回。", identity,
                    "backend/internal/service/openai_account_scheduler.go", "对照事件先后、失败分类及换号分支；仅在排除正常重试后提出代码修复。")
        for event in events.values():
            routes[(uid, identity.get("group_id"), event.get("account_id"), "失败尝试事件", None)] += 1

    for row in data["usage"]:
        uid, gid, aid = row.get("user_id"), row.get("group_id"), row.get("account_id")
        routes[(uid, gid, aid, "用量记录", row.get("ingress_node_id"))] += 1
        total, actual, rate = (dec(row.get(key)) for key in ("total_cost", "actual_cost", "rate_multiplier"))
        expected = (total * rate).quantize(Decimal("0.00000001"), rounding=ROUND_HALF_UP)
        difference = actual - expected
        tolerance = money_tolerance(row)
        component_sum = sum((dec(row.get(key)) for key in COSTS), ZERO)
        gap = total - component_sum
        fixed_fee = gap if row.get("billing_mode") in ("per_request", "image", "video") else ZERO
        unitemized = gap - fixed_fee
        mismatch = abs(difference) > tolerance
        if mismatch:
            finding("MULTIPLIER_DIFFERENCE", "P1", "实际费用与基础费用乘已记录倍率的差额超出存储精度容差，需核对结算结果。", row,
                    "backend/internal/service/gateway_usage_billing.go", "核对是否结算失败后记录零费用、倍率快照精度和原扣账命令；同输入复算后决定修正。")
        if any(dec(row.get(key)) < 0 for key in COSTS + ["total_cost", "actual_cost", "rate_multiplier"]):
            finding("NEGATIVE_BILLING", "P1", "用量记录含负费用或负倍率。", row,
                    "backend/internal/service/usage_billing.go", "定位负值来源，按正常零价与退款业务边界验证；不直接改历史账单。")
        if gap < -Decimal("0.000000001"):
            finding("COMPONENT_SUM_EXCEEDS_TOTAL", "P1", "费用分项之和大于基础总额，需核对分项重叠或落库错误。", row,
                    "backend/internal/service/billing_service.go", "对照文本、图片、缓存分项与总额计算，使用原用量验证是否重复计价。")
        if row.get("upstream_model_mismatch"):
            finding("RESPONSE_MODEL_MISMATCH", "P2", "上游返回的模型与发出的模型不符，可能是供应商别名或错误路由。", row,
                    "backend/internal/service/gateway_usage_billing.go", "核对允许的模型别名和上游证据，再判断调度或计费模型是否选错。")
        if dec(row.get("first_token_ms")) > 60000:
            finding("SLOW_FIRST_TOKEN", "P2", "首输出超过60秒。", row,
                    "backend/internal/service/openai_account_scheduler.go", "按账号、模型、同请求尝试与上游耗时拆分，避免把慢请求直接认定为槽位泄漏。")
        price = observed_prices(row)
        dimensions = {"请求模型": row.get("requested_model") or row.get("model"), "用量记录模型": row.get("model"),
                      "上游模型": row.get("upstream_model"), "上游返回模型": row.get("upstream_response_model"),
                      "实际计费模型": "未独立留存，不能仅由映射链确定",
                      "分组ID": gid, "分组": groups.get(gid, {}).get("name"), "渠道ID": row.get("channel_id"),
                      "计费模式": row.get("billing_mode") or "token", "档位": row.get("billing_tier"),
                      "服务档位": row.get("service_tier"), "推理档位": row.get("reasoning_effort"),
                      "长上下文": row.get("long_context_billing_applied"), "倍率": rate,
                      "账号倍率": row.get("account_rate_multiplier"), "图片尺寸": row.get("image_size"),
                      "视频分辨率": row.get("video_resolution"), "单价依据": "成交推算价，非历史配置快照", "单位": "coins", **price}
        signature = dump(dimensions)
        for target, key, extra in ((price_groups, signature, {}), (user_models, (uid, signature), {"用户ID": uid, "用户": users[uid].get("username")})):
            item = target.setdefault(key, {**dimensions, **extra, "记录数": 0, "基础费用": ZERO, "实际费用": ZERO,
                     "倍率期望费用": ZERO, "差额": ZERO, "超容差笔数": 0, "固定计价基础费": ZERO, "未拆分费用": ZERO, "账号统计成本": ZERO,
                     "首笔": row["created_at"], "末笔": row["created_at"], **{field: ZERO for field in TOKENS + COSTS}})
            item["记录数"] += 1
            for field in TOKENS + COSTS:
                item[field] += dec(row.get(field))
            for field, value in (("基础费用", total), ("实际费用", actual), ("倍率期望费用", expected), ("差额", difference),
                                 ("超容差笔数", int(mismatch)), ("固定计价基础费", fixed_fee), ("未拆分费用", unitemized),
                                 ("账号统计成本", dec(row.get("account_stats_cost")) if row.get("account_stats_cost") is not None else total * dec(row.get("account_rate_multiplier") if row.get("account_rate_multiplier") is not None else 1))):
                item[field] += value
            item["首笔"] = min(item["首笔"], row["created_at"])
            item["末笔"] = max(item["末笔"], row["created_at"])
        ledger.append({"用量ID": row["id"], "用户ID": uid, "请求ID": row.get("request_id"), "API_Key_ID": row.get("api_key_id"),
                       "请求模型": dimensions["请求模型"], "基础费用": total, "倍率": rate, "期望费用": expected, "实际费用": actual,
                       "差额": difference, "容差": tolerance, "超容差": mismatch, "分项之和": component_sum,
                       "固定计价基础费": fixed_fee, "未拆分费用": unitemized})
        hour = datetime.fromisoformat(row["created_at"]).astimezone(ZoneInfo("Asia/Shanghai")).hour
        hourly[hour]["usage_rows"] += 1
        hourly[hour]["charge"] += actual

    user_rows = []
    for uid, user in users.items():
        reqs = user_requests[uid]
        usage = [row for req in reqs for row in req["usage"]]
        errors = [row for req in reqs for row in req["errors"]]
        statuses = Counter(req["outcome"] for req in reqs)
        model_counts = Counter(row.get("requested_model") or row.get("model") for row in usage)
        row = {"用户ID": uid, "用户": user.get("username"), "用户状态_采集时刻": user.get("status"), "请求数_观测": len(reqs),
               "成功观察值": statuses["成功观察值"], "终态错误请求": statuses["终态错误"], "结果未确认": statuses["结果未确认"],
               "成功率_观测百分比": (Decimal(statuses["成功观察值"]) * 100 / len(reqs)).quantize(Decimal("0.01")) if reqs else None,
               "用量记录数": len(usage), "模型次数": dict(model_counts), "恢复后上游错误记录数": sum(req["recovered_errors"] for req in reqs),
               "失败尝试事件": sum(req["failed_attempt_events"] for req in reqs), "换号次数_部分观测": sum(req["switches_observed"] for req in reqs),
               "首输出P50_ms": percentile([r.get("first_token_ms") for r in usage], .5), "首输出P95_ms": percentile([r.get("first_token_ms") for r in usage], .95),
               "总耗时P50_ms": percentile([r.get("duration_ms") for r in usage], .5), "总耗时P95_ms": percentile([r.get("duration_ms") for r in usage], .95),
               "排队等待": "成功请求未记录，错误请求路由耗时不可等同排队", "基础费用": sum((dec(r.get("total_cost")) for r in usage), ZERO),
               "实际费用_coins": sum((dec(r.get("actual_cost")) for r in usage), ZERO), "无调用": not bool(reqs)}
        user_rows.append(row)
    user_rows.sort(key=lambda r: (r["用户ID"] is None, r["用户ID"] or 0))
    route_rows = []
    totals_by_user_kind = Counter()
    for (uid, gid, aid, kind, node), count in routes.items():
        totals_by_user_kind[uid, kind] += count
    for (uid, gid, aid, kind, node), count in routes.items():
        account = accounts.get(aid, {})
        route_rows.append({"用户ID": uid, "分组ID": gid, "分组": groups.get(gid, {}).get("name"), "账号ID": aid,
                           "账号": account.get("name"), "供应商ID": account.get("supplier_id"), "平台": account.get("platform"),
                           "记录类型": kind, "入口节点": node, "次数": count,
                           "占用户同类记录百分比": (Decimal(count) * 100 / totals_by_user_kind[uid, kind]).quantize(Decimal("0.01"))})
    findings_list = sorted(findings.values(), key=lambda r: (r["severity"], -r["count"], str(r["user_id"])))
    sums = {"usage": sum((dec(r.get("actual_cost")) for r in data["usage"]), ZERO),
            "users": sum((r["实际费用_coins"] for r in user_rows), ZERO),
            "models": sum((r["实际费用"] for r in price_groups.values()), ZERO),
            "user_models": sum((r["实际费用"] for r in user_models.values()), ZERO)}
    if len(set(sums.values())) != 1:
        raise ValueError("User/model/usage charge totals do not reconcile")
    all_status = Counter(req["outcome"] for req in requests.values())
    summary = {"date": data["date"], "window": [data["start"], data["end"]], "collected_at": data["collected_at"],
               "scope": scope,
               "registered_users": len(data["users"]), "active_users_observed": sum(not r["无调用"] for r in user_rows),
               "observed_requests": len(requests), "usage_rows": len(data["usage"]), "error_rows": len(data["errors"]),
               "outcomes": dict(all_status), "charge_coins": sums["usage"], "reconciliation": sums,
               "model_price_rows": len(price_groups), "requested_models": len({r.get("requested_model") or r["model"] for r in data["usage"]}),
               "multiplier_mismatch_rows": sum(r["超容差"] for r in ledger),
               "fixed_mode_base_cost_coins": sum((r["固定计价基础费"] for r in ledger), ZERO),
               "unitemized_base_cost_coins": sum((r["未拆分费用"] for r in ledger), ZERO),
               "unitemized_rows": sum(abs(r["未拆分费用"]) > Decimal("0.000000001") for r in ledger),
               "findings_by_code": dict(Counter({code: sum(f["count"] for f in findings_list if f["code"] == code) for code in {f["code"] for f in findings_list}})),
               "historical_price_verification": "未能独立验证：没有完整请求单价快照", "runtime": data["runtime"],
               "coverage": data["coverage"], "limitations": LIMITATIONS}
    insights, pricing_state, pricing_risks, pricing_coverage = INSIGHTS.focused_insights(data, list(requests.values()), previous_state)
    insights["scope"] = scope
    return {"summary": summary, "insights": insights, "pricing_state": pricing_state, "pricing_risks": pricing_risks,
            "pricing_coverage": pricing_coverage, "users": user_rows, "model_prices": list(price_groups.values()), "user_models": list(user_models.values()),
            "routes": route_rows, "ledger": ledger, "findings": findings_list, "configuration_prices": configuration_prices(data), "model_inventory": model_inventory(data),
            "errors": [{"用户ID": k[0], "阶段": k[1], "错误类型": k[2], "状态码": k[3], "错误记录数": v} for k, v in error_categories.items()],
            "hourly": [{"hour": hour, **hourly[hour]} for hour in range(24)]}


def csv_write(path, rows):
    columns = list(dict.fromkeys(key for row in rows for key in row)) or ["无记录"]
    with path.open("w", encoding="utf-8-sig", newline="") as handle:
        writer = csv.DictWriter(handle, fieldnames=columns)
        writer.writeheader()
        for row in rows:
            values = {}
            for key, value in row.items():
                value = dump(value) if isinstance(value, (dict, list)) else fmt(value)
                if isinstance(row[key], str) and value.startswith(("=", "+", "-", "@", "\t", "\r")):
                    value = "'" + value
                values[key] = value
            writer.writerow(values)


def esc(value):
    return html.escape(dump(value) if isinstance(value, (dict, list)) else fmt(value))


def table(rows, columns=None):
    if not rows:
        return "<p>无记录。</p>"
    columns = columns or list(dict.fromkeys(k for row in rows for k in row))
    def cell(value):
        if isinstance(value, (dict, list)):
            return "<details><summary>查看明细</summary><pre>" + esc(value) + "</pre></details>"
        return "未记录或不适用" if value is None else esc(value)
    return "<table><thead><tr>" + "".join("<th>" + esc(k) + "</th>" for k in columns) + "</tr></thead><tbody>" + "".join(
        "<tr>" + "".join("<td>" + cell(row.get(k)) + "</td>" for k in columns) + "</tr>" for row in rows) + "</tbody></table>"


def unit_price_summary(risk, field="price_points"):
    points = [json.loads(value) for value in risk.get(field, [])]
    labels = (("input_tokens", "输入"), ("output_tokens", "输出"),
              ("cache_read_tokens", "缓存读"), ("cache_creation_tokens", "缓存写"))
    parts = []
    for key, label in labels:
        values = sorted({dec(point[key]) for point in points if key in point})
        if values:
            text = format(values[0].normalize(), "f")
            if values[-1] != values[0]:
                text += "～" + format(values[-1].normalize(), "f")
            parts.append(label + text)
    return " / ".join(parts) or "无非零用量可反推"


def amount(value):
    return format(dec(value).quantize(Decimal("0.00000001"), rounding=ROUND_HALF_UP), "f")


def multipliers(values):
    return "、".join(format(dec(value).normalize(), "f") for value in values) or "未记录"


def margin_example_html(pricing, data):
    margins = pricing["estimated_margin_groups"]
    if not margins:
        return ""
    row = next((row for row in margins if row["model"] == "gpt-6.1-sol"), margins[0])
    explanation = row["explanation"]
    sample = explanation["sample"]
    names = {account["id"]: account.get("name", "") for account in data.get("accounts", [])}
    confirmed = sum(item["explanation"]["confirmed_rows"] for item in margins)
    total = sum(item["affected_rows"] for item in margins)
    cause = ("共 " + str(confirmed) + "/" + str(total) + " 笔由请求号、账号和时间匹配日志确认：" +
             "请求未选加速档，上游却返回 priority（加速档）；用户按普通档收费，账号成本按两倍加速档估算。不是模型漏价或用户倍率乘错。") if confirmed == total else (
             "共 " + str(confirmed) + "/" + str(total) + " 笔确认存在普通档收费与上游加速档成本不一致；其余记录仍需档位日志查因。")
    labels = {"input_tokens": "普通输入", "output_tokens": "输出", "cache_read_tokens": "缓存读取", "cache_creation_tokens": "缓存写入"}
    components = [{"项目": labels[item["component"]], "token数": item["tokens"],
                   "用户基础单价/百万": fmt(item["unit_price_per_million"]),
                   "基础费用": amount(item["base_cost"])} for item in sample["components"]]
    at = datetime.fromisoformat(sample["created_at"].replace("Z", "+00:00")).astimezone(ZoneInfo("Asia/Shanghai")).strftime("%m月%d日 %H:%M:%S")
    result = '<p><strong>差额原因：</strong>' + esc(cause) + '</p><p><strong>一笔真实账单</strong></p><p>' + esc(
        at + '，记录 ' + str(sample["id"]) + '，' + row["model"] + ' / ' + row["group_name"] +
        '，上游账号 ' + str(sample["account_id"]) + '（' + names.get(sample["account_id"], '') + '）。') + '</p>' + table(components)
    result += '<p>基础费用 ' + amount(sample["total_cost"]) + ' × 用户倍率 ' + multipliers([sample["rate_multiplier"]]) + ' ＝实际收费 <strong>' + amount(sample["actual_cost"]) + '</strong> coins。' + \
              '账号统计基础费用 ' + amount(sample["account_stats_cost"]) + ' × 账号倍率 ' + multipliers([sample["account_rate_multiplier"]]) + ' ＝估算成本 <strong>' + amount(sample["estimated_cost"]) + '</strong>；差额 <strong>' + amount(sample["gap"]) + '</strong> coins。</p>'
    evidence = sample.get("tier_evidence")
    if evidence:
        result += '<p>这笔请求的结算日志：请求没有选择加速档；上游返回加速档；用户按普通档计费；账号成本按加速档估算。账号统计基础费 ' + amount(sample["total_cost"]) + ' × 2 ＝ ' + amount(sample["account_stats_cost"]) + '。</p>'
    result += '<p><strong>处理决定：</strong>先核对供应商该请求是否真按加速档扣款。若仍收普通档，是账号成本统计高估，应调整成本档位依据；若真收加速档，应阻止普通请求被按加速价结算或重配售价。现有倍率接口不提供逐笔账单，不能把上游返回的档位标签直接当成实际扣款，也不应为消除告警直接调低成本倍率。</p>'
    return result


def report_body(result, data, navigation):
    summary, focus = result["summary"], result["insights"]
    pricing, models = focus["pricing"], focus["scheduling"]
    nav = navigation([{ "label": title, "href": "#" + anchor} for title, anchor in
                      (("任务说明", "task-summary"), ("完成了什么", "task-completed"),
                       ("还差什么", "task-remaining"), ("是否需要人工协助或者确认点", "task-assistance"))])
    main = models[0]
    routing_text = (main["model"] + "：" + str(main.get("service_failures", 0)) + " 个调度或上游终态失败请求，" +
                    "其中调度阶段失败 " + str(main.get("routing_failures", 0)) + " 个，影响 " + str(main["affected_users"]) + " 位用户。")
    pricing_text = ("有 " + str(pricing["model_price_review_count"]) + " 项型号核价线索；Gemini 有 " + str(pricing["gemini_uncovered_calls"]) +
                    " 次调用的原名未被自定义价覆盖。" if pricing["model_price_review_count"] else "未发现型号漏配价；上游逐模型改价尚不能独立验证。")
    model_rows = [{"模型": row["model"], "请求": row.get("requests", 0),
                   "调度/上游失败": str(row.get("service_failures", 0)) + "（" + fmt(row["failure_percent"]) + "%）",
                   "其中调度失败": row.get("routing_failures", 0), "影响用户": row["affected_users"]} for row in models]
    price_reviews = [row for row in result["pricing_risks"] if row["code"] != "ESTIMATED_MARGIN_INVERSION"]
    risk_rows = [{"模型 / 分组": row["model"] + " / " + row["group_name"], "调用": row["calls"],
                  "基础单价/百万token": unit_price_summary(row),
                  "风险与下一步": row["reason"] + row["next_action"]} for row in price_reviews[:3]]
    margin_rows = [{"模型": row["model"], "分组": row["group_name"], "异常笔数": row["affected_rows"],
                    "用户费用": amount(row["affected_charge_coins"]), "估算成本": amount(row["estimated_cost_coins"]),
                    "高出金额": amount(row["estimated_gap_coins"])} for row in pricing["estimated_margin_groups"]]
    margin_total = pricing["estimated_margin_totals"]
    gemini_rows = [{"模型 / 分组": row["model"] + " / " + row["group_name"], "调用": row["calls"],
                    "用户倍率": multipliers(row["user_rate_multipliers"]), "基础单价/百万token": unit_price_summary(row),
                    "折后单价/百万token": unit_price_summary(row, "effective_price_points"),
                    "实际扣费": amount(row["charge_coins"]), "自定义价覆盖": "是" if row["custom_price"] else "否"}
                   for row in pricing["gemini_models"]]
    parts = [nav, '<header class="masthead"><h1>每日调度与定价摘要</h1><p class="lede">' + esc(summary["date"]) + ' · 北京时间全天</p></header>',
             '<main class="report-content" data-report-layout="task" data-report-state="completed" data-report-purpose="investigation" data-report-run="' + esc(summary["date"]) + '">',
             '<section id="task-summary"><h2>任务说明</h2><p>总结本日正常用户的主流模型调度、定价风险和实际扣费。本次只读核查，不自动改价或发布。</p>',
             '<p>统计范围：已排除自用用户 ' + esc('、'.join(map(str, focus["scope"]["excluded_user_ids"]))) +
             ' 的所有分组调用，以及“' + esc('、'.join(focus["scope"]["excluded_group_names"])) +
             '”分组。调度、费用、定价风险和 Gemini 扣费均使用同一范围。</p></section>',
             '<section id="task-completed" data-report-scope="current-run"><h2>完成了什么</h2><ol><li><p><strong>主流模型调度</strong></p>',
             '<p><strong>调度：</strong>' + esc(routing_text) + '</p><p><strong>定价：</strong>' + esc(pricing_text) +
             '</p>' + table(model_rows),
             '<p>失败已排除恢复成功的中间错误、已识别的不支持模型和客户端取消。失败率以观测请求为分母，不代表代码 bug 已确认。</p>',
             '</li><li><p><strong>定价与亏损风险</strong></p><p><strong>估算成本高于收费</strong></p>',
             '<p>这里提示的是估算成本比向用户收的费用高。下表仅统计发生差额的记录，收费、成本和差额均对应同一批记录；金额单位为 coins。</p>']
    if margin_rows:
        parts.extend([
            '<p>共 ' + str(len(margin_rows)) + ' 组、' + str(margin_total["affected_rows"]) + ' 笔。用户费用 ' +
            amount(margin_total["affected_charge_coins"]) + '，估算成本 ' + amount(margin_total["estimated_cost_coins"]) +
            '，成本比收费高 ' + amount(margin_total["estimated_gap_coins"]) + '。</p>', table(margin_rows),
            '<p>估算成本＝账号统计基础费用×该笔记录的账号倍率。差额＝估算成本－用户费用；这是需核账的金额，尚未证实实际亏损。</p>'])
        parts.append(margin_example_html(pricing, data))
    else:
        parts.append('<p>未发现估算成本高于用户费用的记录。</p>')
    parts.extend(['<p><strong>Gemini 单价与扣费</strong></p><p>共 ' + str(pricing["gemini_calls"]) + ' 次调用，实际扣费合计 ' +
                  amount(pricing["gemini_charge_coins"]) + ' coins。</p>',
                  table(gemini_rows) if gemini_rows else '<p>本期没有 Gemini 调用。</p>',
                  '<p>单价单位为 coins/百万 token。基础单价由费用分项和用量反推，折后单价再乘该笔用户倍率；实际扣费直接汇总用量记录，不是估算成本。</p>',
                  '<p>无非零用量的分项无法反推单价；范围表示存在多个实价。自定义价覆盖检查以采集时刻为准。</p>',
                  '<p><strong>其他需要核价的型号</strong></p>' + (table(risk_rows) if risk_rows else '<p>未发现其他型号核价线索。</p>'),
                  '<p>' + esc(pricing["upstream_model_price_verification"]) + '</p>'])
    if pricing["upstream_rate_increase_count"]:
        changes = '；'.join('账号 ' + str(row["account_id"]) + '：' + fmt(row["before"]) + ' → ' + fmt(row["now"])
                           for row in pricing["upstream_rate_increases"])
        parts.append('<p><strong>上游倍率上涨：</strong>' + esc(changes) + '。需对照售价复核毛利。</p>')
    if pricing["reference_catalog_increase_count"]:
        parts.append('<p><strong>参考目录涨价：</strong>' + str(pricing["reference_catalog_increase_count"]) + ' 个调用型号，需复核供应商成本与本地售价。</p>')
    parts.append('<p>' + ('已与 ' + esc(pricing["comparison_date"]) + ' 的价格记录比较。' if pricing["comparison_date"] else '本期建立对比基线，后续自动提示新增调用及上游倍率上涨。') + '</p>')
    parts.append('<p>查证明细：正文只列重点。' +
                 '<a href="pricing-risks.json">完整价格风险</a> · <a href="model_prices.csv" download>模型单价</a> · ' +
                 '<a href="users.csv" download>用户调度</a> · <a href="model_inventory.csv" download>模型目录</a>' +
                 '</p></li>')
    parts.append('<li data-report-solution data-report-solution-state="proposed"><p><strong>处理建议（尚未实施）</strong></p>' +
                 '<p data-report-solution-action>怎么处理：有调度阶段失败时，按同一请求核对候选过滤和换号；只有上游服务错误时，先核对供应商故障。成本差额按真实请求对账，区分本站估算与供应商扣款，不直接调低成本倍率。</p>' +
                 '<p data-report-solution-owner>负责角色：本站调度与计费维护方；供应商扣款由相应上游服务方核实。</p>' +
                 '<p data-report-solution-validation>怎样验收：同一请求的最终状态、换号记录与用量一致；收费、成本基础价、倍率和供应商账单能逐笔对应。缺日志或账单的部分继续标为未验证。</p>' +
                 '<p data-report-solution-status>实施状态：本次完成只读核查并给出建议，未执行生产配置、数据或发布变更。</p></li></ol></section>' +
                 '<section id="task-remaining"><h2>还差什么</h2><p>无</p></section>' +
                 '<section id="task-assistance"><h2>是否需要人工协助或者确认点</h2><p>无</p></section></main>')
    return "".join(parts)


def landing_body(dates):
    latest = esc(dates[-1])
    links = ''.join('<li><a href="' + esc(value) + '/index.html">' + esc(value) + '</a></li>' for value in reversed(dates))
    return ('<header class="masthead"><h1>调度与扣费日报</h1></header>' +
            '<main class="report-content" data-report-layout="task" data-report-state="completed" data-report-run="' + latest + '">' +
            '<section id="task-summary"><h2>任务说明</h2><p>查看最新一期调度与扣费摘要，按日期查阅历史报告。</p></section>' +
            '<section id="task-completed" data-report-scope="current-run"><h2>完成了什么</h2><ol><li>最新一期：<a href="' + latest + '/index.html">' + latest + '</a></li>' +
            '<li>可查阅日期：<ul>' + links + '</ul></li></ol></section>' +
            '<section id="task-remaining"><h2>还差什么</h2><p>无</p></section>' +
            '<section id="task-assistance"><h2>是否需要人工协助或者确认点</h2><p>无</p></section></main>')


FILES = {"users": "全部用户调度", "model_prices": "逐模型成交单价扣费", "user_models": "用户模型费用明细", "routes": "调度账号与入口分布", "ledger": "逐笔倍率复核", "findings": "异常及修复线索", "configuration_prices": "当前配置价格", "model_inventory": "当前模型目录及无调用模型", "errors": "终态错误分类"}


def run_command(args, **kwargs):
    result = subprocess.run(args, capture_output=True, text=True, **kwargs)
    if result.returncode:
        raise RuntimeError("Command failed (exit " + str(result.returncode) + "): " + (result.stderr or result.stdout)[-1400:])
    return result


def skills_root(explicit=None):
    if explicit:
        return Path(explicit).expanduser().resolve()
    return Path(os.environ.get("CODEX_SKILLS_ROOT") or str(Path.home() / ".agents" / "skills"))


def render(result, data, out, skills):
    report = skills / "html-report" / "scripts" / "report.py"
    nav_file = skills / "html-report" / "scripts" / "navigation.py"
    if not report.is_file() or not nav_file.is_file():
        raise ValueError("html-report skill is required; pass --skills-root with the installed skills directory")
    spec = importlib.util.spec_from_file_location("daily_report_navigation", nav_file)
    module = importlib.util.module_from_spec(spec)
    sys.path.insert(0, str(nav_file.parent))
    try:
        spec.loader.exec_module(module)
    finally:
        sys.path.pop(0)
    body = out / "body.html"
    body.write_text(report_body(result, data, module.build_navigation))
    run_command([sys.executable, str(report), "render", "--title", data["date"] + " 调度与扣费", "--body", str(body), "--output", str(out / "index.html"), "--kind", "report"])
    run_command([sys.executable, str(report), "check", str(out / "index.html")])


def hourly_chart(rows, output):
    maximum = max((dec(row["charge"]) for row in rows), default=ZERO) or Decimal(1)
    svg = ['<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1120 300" role="img" aria-label="每小时实际扣费 coins">',
           '<rect width="1120" height="300" fill="white"/>',
           '<g font-family="system-ui,sans-serif" font-size="15" font-weight="700" fill="#172331">',
           '<text x="14" y="24">实际扣费 / coins</text>',
           '<path d="M54 40 L54 250 L1100 250 M56 40 L55 249 L1100 251" fill="none" stroke="#172331" stroke-width="1.7"/>']
    for index in range(5):
        value = maximum * index / 4
        y = 250 - 190 * index / 4
        svg.append('<text x="2" y="' + str(y + 4) + '">' + format(value, ".2f") + '</text>')
    for row in rows:
        height = float(dec(row["charge"]) / maximum) * 190
        x = 65 + row["hour"] * 43
        svg.append('<rect x="' + str(x) + '" y="' + str(250 - max(height, .3)) + '" width="29" height="' + str(max(height, .3)) + '" rx="2" fill="#6741d9" stroke="#172331" stroke-width="1.2"/>')
        svg.append('<text x="' + str(x + 4) + '" y="274">' + str(row["hour"]).zfill(2) + '</text>')
    svg.append('</g></svg>')
    output.write_text("".join(svg))


def script_sha():
    return LOADED_SOURCE_SHA


def collect_remote(args, skills, target_date, context_only=False, through_now=False, audit_only=False, cutoff_hour=None, core_errors=False, audit_prices_only=False):
    ssh_tool = skills / "pwd-xiaofanqie-login" / "scripts" / "ssh-login.mjs"
    if not ssh_tool.is_file():
        raise ValueError("Installed pwd-xiaofanqie-login skill is required")
    remote = "sudo -n python3 - --date " + target_date + " --compressed"
    if context_only:
        remote += " --context-only"
    if through_now:
        remote += " --through-now"
    if audit_only:
        remote += " --audit-only"
    if cutoff_hour is not None:
        remote += " --cutoff-hour " + str(int(cutoff_hour))
    if core_errors:
        remote += " --core-errors"
    if audit_prices_only:
        remote += ' --audit-prices-only'
    # The vault launcher hands inherited descriptors to synchronous SSH. Regular
    # temporary files avoid a nested pipe filling while the launcher is blocked.
    # Files are private, unlinked, and contain only the sanitized projection.
    with tempfile.TemporaryFile(mode="w+b") as out, tempfile.TemporaryFile(mode="w+b") as err:
        process = subprocess.Popen(["node", str(ssh_tool), "run", args.ssh, remote],
            stdin=subprocess.PIPE, stdout=out, stderr=err, text=True, start_new_session=True)
        try:
            process.communicate(Path(__file__).with_name("collect.py").read_text(), timeout=1800)
        except subprocess.TimeoutExpired:
            os.killpg(process.pid, signal.SIGTERM)
            process.communicate(timeout=15)
            raise RuntimeError("Production read-only collection exceeded 1800s; its owned SSH group was stopped")
        if out.tell() > 200 * 1024 * 1024:
            raise ValueError("Collector output exceeds the bounded projection size")
        out.seek(0)
        err.seek(0)
        stdout, stderr = out.read().decode("utf-8"), err.read().decode("utf-8")
    if process.returncode:
        raise RuntimeError("Production collection failed (exit " + str(process.returncode) + "): " + stderr.strip()[-1800:])
    envelope = json.loads(stdout)
    if envelope.get("encoding") != "gzip+base64":
        raise ValueError("Unrecognized collector transport")
    raw = gzip.decompress(base64.b64decode(envelope["payload"], validate=True))
    if hashlib.sha256(raw).hexdigest() != envelope["sha256"]:
        raise ValueError("Collector payload checksum mismatch")
    return json.loads(raw, parse_float=Decimal)


def execute(args):
    target_date = args.date or (datetime.now(ZoneInfo("Asia/Shanghai")).date() - timedelta(days=1)).isoformat()
    day = date.fromisoformat(target_date)
    if day >= datetime.now(ZoneInfo("Asia/Shanghai")).date():
        raise ValueError("Only completed Asia/Shanghai calendar days are supported")
    output = Path(args.output_root or ROOT / "验证产物" / "Sub2API-每日调度与扣费报告").expanduser().resolve()
    output.mkdir(parents=True, exist_ok=True)
    day_dir = output / target_date
    skills = skills_root(args.skills_root)
    with (output / ".run.lock").open("a") as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError("A daily-report run is already active; no duplicate collection started")
        existing = day_dir / "manifest.json"
        if existing.is_file() and not args.refresh and not args.input:
            manifest = load(existing)
            evidence_covered = not (day_dir / "cost-evidence.json").is_file() or "cost-evidence.json" in manifest.get("sha256", {})
            if evidence_covered and (output / "index.html").is_file() and manifest.get("script_sha256") == script_sha() and all((day_dir / name).is_file() and hashlib.sha256((day_dir / name).read_bytes()).hexdigest() == checksum for name, checksum in manifest["sha256"].items()):
                digest = load(day_dir / "analysis.json")
                digest["reused_existing"] = True
                return digest
        stage = Path(tempfile.mkdtemp(prefix=".daily-report-", dir=output))
        pending_snapshot = output / (".snapshot-" + target_date + ".json.gz")
        try:
            if args.input:
                data = load(args.input)
            elif pending_snapshot.is_file() and not args.refresh:
                data = load(pending_snapshot)
            elif (day_dir / "snapshot.json.gz").is_file() and not args.refresh:
                data = load(day_dir / "snapshot.json.gz")
            else:
                data = collect_remote(args, skills, target_date)
            if data.get("date") != target_date:
                raise ValueError("Input snapshot date does not match --date")
            safe_snapshot(data)
            if not args.input and data.get("billing_context_version") != 1:
                context = collect_remote(args, skills, target_date, context_only=True)
                if context.get("date") != target_date or context.get("billing_context_version") != 1:
                    raise ValueError("Pricing context date or version mismatch")
                for key in ("billing_context_version", "pricing_context_at", "billing_context", "error_diagnostics"):
                    data[key] = context.get(key, [] if key in ("billing_context", "error_diagnostics") else None)
            compressed_snapshot = gzip.compress(dump(data).encode(), mtime=0)
            pending_next = pending_snapshot.with_suffix(".next")
            pending_next.write_bytes(compressed_snapshot)
            pending_next.replace(pending_snapshot)
            earlier = sorted(path for path in output.glob("????-??-??/pricing-state.json") if path.parent.name < target_date)
            previous_state = load(earlier[-1]) if earlier else None
            analysis_data = data
            cost_evidence = day_dir / "cost-evidence.json"
            if cost_evidence.is_file():
                evidence = load(cost_evidence)
                if (evidence.get("version") != 1 or evidence.get("date") != target_date or
                    evidence.get("snapshot_sha256") != hashlib.sha256(compressed_snapshot).hexdigest()):
                    raise ValueError("Cost evidence does not match this exact snapshot and date")
                analysis_data = {**data, "cost_evidence": evidence}
                shutil.copy2(cost_evidence, stage / cost_evidence.name)
            result = analyze(analysis_data, previous_state)
            (stage / "snapshot.json.gz").write_bytes(compressed_snapshot)
            (stage / "summary.json").write_text(dump(result["summary"]))
            (stage / "findings.json").write_text(dump(result["findings"]))
            (stage / "pricing-state.json").write_text(dump(result["pricing_state"]))
            (stage / "pricing-risks.json").write_text(dump(result["pricing_risks"]))
            for name in FILES:
                csv_write(stage / (name + ".csv"), result[name])
            render(result, analysis_data, stage, skills)
            digest = {"status": "completed", "date": target_date, "report": str(day_dir / "index.html"),
                      "summary_file": str(day_dir / "summary.json"), "findings_file": str(day_dir / "findings.json"),
                      "metrics": {key: result["summary"][key] for key in ("usage_rows", "charge_coins", "multiplier_mismatch_rows")},
                      "insights": result["insights"], "pricing_risks_file": str(day_dir / "pricing-risks.json"),
                      "reused_existing": False}
            (stage / "analysis.json").write_text(dump(digest))
            manifest = {"schema_version": VERSION, "script_sha256": script_sha(), "date": target_date,
                        "sha256": {path.name: hashlib.sha256(path.read_bytes()).hexdigest() for path in stage.iterdir() if path.is_file()}}
            (stage / "manifest.json").write_text(dump(manifest))
            # Publish only a fully checked set. Keep prior report if any stage fails.
            previous = output / (".previous-" + target_date)
            if previous.exists():
                raise RuntimeError("Previous publication recovery is pending: " + str(previous))
            if day_dir.exists():
                day_dir.rename(previous)
            try:
                stage.rename(day_dir)
            except Exception:
                if previous.exists():
                    previous.rename(day_dir)
                raise
            if previous.exists():
                shutil.rmtree(previous)
            # A tiny stable landing report always chooses the newest date, even
            # when a historical date is regenerated.
            dates = sorted(path.name for path in output.iterdir() if path.is_dir() and re.fullmatch(r"[0-9]{4}-[0-9]{2}-[0-9]{2}", path.name) and (path / "index.html").is_file())
            index_body = output / ".index-body.html"
            index_body.write_text(landing_body(dates))
            candidate = output / ".index-next.html"
            if candidate.exists():
                candidate.unlink()
            report = skills / "html-report" / "scripts" / "report.py"
            run_command([sys.executable, str(report), "render", "--title", "调度与扣费日报", "--body", str(index_body), "--output", str(candidate), "--kind", "report"])
            run_command([sys.executable, str(report), "check", str(candidate)])
            candidate.replace(output / "index.html")
            index_body.unlink()
            pending_snapshot.unlink(missing_ok=True)
            return digest
        finally:
            if stage.exists():
                shutil.rmtree(stage)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--date", help="Asia/Shanghai calendar day; defaults to yesterday")
    parser.add_argument("--refresh", action="store_true", help="Explicitly recollect even if this date is already complete")
    parser.add_argument("--input", help="Reanalyze an existing sanitized snapshot without any SSH or database query")
    parser.add_argument("--output-root", help="Report directory; defaults to this project's verification directory")
    parser.add_argument("--skills-root", help="Installed skills root, e.g. ~/.agents/skills")
    parser.add_argument("--ssh", default="debian@147.135.37.51:22", help="Exact authorized, vault-pinned production endpoint")
    args = parser.parse_args()
    print(dump(execute(args)))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(dump({"status": "failed", "error_type": type(error).__name__, "message": str(error)}), file=sys.stderr)
        sys.exit(2)
