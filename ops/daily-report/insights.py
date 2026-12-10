"""Small business-risk digest; full accounting evidence stays outside the report."""
from collections import Counter, defaultdict
from datetime import datetime
from decimal import Decimal
import json
import re

PINNED_MODELS = ("gpt-6.1-sol",)
PRICE_FIELDS = "input_price output_price cache_read_price cache_write_price cache_write_1h_price cache_write_12h_price image_input_price image_output_price per_request_price".split()
COMPONENTS = (("input_tokens", "input_cost"), ("output_tokens", "output_cost"),
              ("cache_read_tokens", "cache_read_cost"), ("cache_creation_tokens", "cache_creation_cost"))


def number(value):
    return Decimal(str(value or 0))


def model_name(row):
    return row.get("requested_model") or row.get("model") or "未记录"


def normalized(model):
    # Same spelling normalization as channel_service.go; no arbitrary family match.
    return re.sub(r"(?<=\d)\.(?=\d)", "-", model.strip().lower()) if "claude" in model.lower() else model.strip().lower()


def match_price(entries, model):
    candidates = [normalized(model)]
    if ":" in model and not model.endswith(":"):
        candidates.append(normalized(model.rsplit(":", 1)[0]))
    for candidate in candidates:
        wildcard = None
        for entry in entries:
            for raw in entry.get("models") or []:
                pattern = normalized(raw)
                if candidate == pattern:
                    return entry, "exact"
                if pattern.endswith("*") and candidate.startswith(pattern[:-1]) and wildcard is None:
                    wildcard = entry
        if wildcard is not None:
            return wildcard, "wildcard"
    return None, None


def canonical(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=False, default=str, separators=(",", ":"))


def catalog_prices(data, model):
    # Current process catalog is only a reference, never a supplier invoice.
    result = {}
    for catalog in data.get("catalogs", []):
        for key, value in catalog.get("models", {}).get(model, {}).items():
            if "cost" in key and value is not None and isinstance(value, (str, int, float, Decimal)):
                try:
                    amount = Decimal(str(value))
                except Exception:
                    continue
                if amount.is_finite():
                    result[key] = amount
    return result


def terminal(error):
    return int(error.get("status_code") or 0) >= 400 or error.get("error_type") in {
        "cyber_policy", "stream_failed_after_output", "stream_failed", "billing_error"} or any(
        event.get("kind") == "stream_failed_after_output" for event in error.get("attempts") or [])


def margin_explanation(data, rows):
    def key(row):
        request = row.get("request_id") or ""
        if not request:
            return None
        namespace, value = request.split(":", 1) if request.startswith(("client:", "local:")) else ("client", request)
        return namespace, value, row.get("account_id")
    unique = Counter(key(row) for row in data["usage"])
    evidence = data.get("cost_evidence") or {}
    events = defaultdict(list)
    if evidence.get("version") == 1 and evidence.get("date") == data["date"]:
        for event in evidence.get("events", []):
            if event.get("msg") != "billing.service_tier_resolution":
                continue
            for namespace, field in (("client", "client_request_id"), ("local", "request_id")):
                if event.get(field):
                    events[(namespace, event[field], event.get("account_id"))].append(event)
    matched = {}
    for row in rows:
        identity = key(row)
        if identity is None or unique[identity] != 1:
            continue
        candidates = []
        for event in events.get(identity, []):
            try:
                gap = abs((datetime.fromisoformat(event["ts"].replace("Z", "+00:00")) -
                           datetime.fromisoformat(row["created_at"].replace("Z", "+00:00"))).total_seconds())
            except (ValueError, KeyError, TypeError, AttributeError):
                continue
            if gap <= 5:
                candidates.append(event)
        if len(candidates) != 1:
            continue
        event = candidates[0]
        if (event.get("requested_tier") in ("", "default", "standard") and
            event.get("billed_tier") in ("", "default", "standard") and
            event.get("observed_tier") == "priority" and event.get("account_cost_tier") == "priority" and
            number(row.get("total_cost")) > 0 and
            abs(number(row["account_stats_cost"]) - number(row["total_cost"]) * 2) <= Decimal("0.00000002")):
            matched[row["id"]] = event
    sample = max(rows, key=lambda row: number(row["account_stats_cost"]) * number(row["account_rate_multiplier"]) - number(row["actual_cost"]))
    fields = "id created_at request_id account_id user_id input_tokens output_tokens cache_read_tokens cache_creation_tokens total_cost actual_cost rate_multiplier account_rate_multiplier account_stats_cost long_context_billing_applied".split()
    example = {field: sample.get(field) for field in fields}
    example["components"] = [{"tokens": sample.get(field), "component": field, "base_cost": number(sample.get(cost)),
                              "unit_price_per_million": number(sample.get(cost)) * 1000000 / number(sample[field])}
                             for field, cost in COMPONENTS if number(sample.get(field)) > 0]
    example["estimated_cost"] = number(sample["account_stats_cost"]) * number(sample["account_rate_multiplier"])
    example["gap"] = example["estimated_cost"] - number(sample["actual_cost"])
    example["tier_evidence"] = matched.get(sample["id"])
    return {"confirmed_rows": len(matched), "sample": example,
            "cause_code": "UPSTREAM_PRIORITY_CUSTOMER_STANDARD" if len(matched) == len(rows) else "NEEDS_RECORD_TRACE",
            "cause": "请求未选加速档，上游返回priority；用户按普通档收费，账号按两倍加速档估算。" if len(matched) == len(rows) else
                     "已列出实际记录和计算；档位日志不足，不能仅凭基础费两倍认定原因。"}


def focused_insights(data, requests, previous=None):
    group_names = {row["id"]: row.get("name") for row in data.get("groups", [])}
    called = Counter(model_name(row) for row in data["usage"])
    mainstream = [model for model, count in called.most_common() if count >= 100 and
                  model.startswith(("gpt-", "claude-", "gemini-", "deepseek-")) and
                  not any(word in model for word in ("image", "audio", "video", "tts", "whisper"))]
    selected = list(dict.fromkeys([*PINNED_MODELS, *mainstream]))[:4]
    unsupported = {row["id"] for row in data.get("error_diagnostics", []) if row.get("unsupported_model")}
    scheduling = []
    for model in selected:
        counts = Counter()
        users, groups, accounts = set(), Counter(), Counter()
        for request in requests:
            usage, errors = request["usage"], request["errors"]
            identity = usage[0] if usage else errors[0]
            if model_name(identity) != model:
                continue
            failed = [row for row in errors if terminal(row)]
            if failed and not usage and all(row.get("id") in unsupported for row in failed):
                counts["unsupported_ignored"] += 1
                continue
            counts["requests"] += 1
            counts["success_observed"] += request["outcome"] == "成功观察值"
            counts["recovered"] += bool(request.get("recovered_errors"))
            last = failed[-1] if failed else {}
            status = int(last.get("status_code") or 0)
            phase = last.get("error_phase")
            # Client cancellations/unsupported inputs are not dispatch incidents.
            service_failure = bool(failed) and last.get("id") not in unsupported and (
                phase == "routing" or (phase in ("upstream", "network", "internal") and
                (status >= 500 or status == 429 or status == 200 or last.get("error_type") in ("stream_failed", "stream_failed_after_output"))))
            if service_failure:
                counts["service_failures"] += 1
                counts["routing_failures"] += phase == "routing"
                counts["provider_5xx"] += phase == "upstream" and status >= 500
                counts["rate_limits"] += status == 429
                users.add(identity.get("user_id"))
                groups[last.get("group_id")] += 1
                accounts[last.get("account_id")] += 1
        rows = [row for row in data["usage"] if model_name(row) == model]
        counts["response_model_mismatch"] = sum(bool(row.get("upstream_model_mismatch")) for row in rows)
        scheduling.append({"model": model, "calls": len(rows), **dict(counts),
            "failure_percent": (number(counts["service_failures"]) * 100 / counts["requests"]).quantize(Decimal("0.01")) if counts["requests"] else None,
            "affected_users": len(users), "top_failed_groups": dict(groups.most_common(3)),
            "top_failed_group_names": [{"group": group_names.get(gid) or str(gid), "failures": count} for gid, count in groups.most_common(2)],
            "top_failed_accounts": {str(key): value for key, value in accounts.most_common(3)},
            "verdict": "存在调度或上游终态失败，需排查" if counts["service_failures"] else "未发现已记录的调度终态异常"})

    groups = {row["id"]: row for row in data.get("groups", [])}
    channel_groups = defaultdict(set)
    for row in data.get("channel_groups", []):
        channel_groups[row["group_id"]].add(row["channel_id"])
    catalogs = {model for catalog in data.get("catalogs", []) for model in catalog.get("models", {})}
    grouped = defaultdict(list)
    for row in data["usage"]:
        grouped[(row.get("group_id"), model_name(row))].append(row)
    risks, coverage, state_models = [], [], {}
    for (gid, model), rows in grouped.items():
        group = groups.get(gid, {})
        entries = group.get("model_pricing") or []
        entry, match = match_price(entries, model)
        source = "group" if entry else None
        if entry is None:
            channel_ids = {row.get("channel_id") for row in rows if row.get("channel_id") is not None} or channel_groups[gid]
            prices = [price for price in data.get("prices", []) if price.get("channel_id") in channel_ids]
            entry, match = match_price(prices, model)
            if entry:
                source = "channel"
        custom = entry is not None and any(entry.get(field) is not None for field in PRICE_FIELDS)
        media = any(word in model.lower() for word in ("image", "video")) and any(
            row.get("billing_mode") in ("image", "per_request", "video") for row in rows) and any(
            number(group.get(field)) > 0 for field in ("image_price_1k", "image_price_2k", "image_price_4k", "video_price_480p", "video_price_720p", "video_price_1080p"))
        charge = sum((number(row.get("actual_cost")) for row in rows), Decimal(0))
        key = str(gid) + "|" + model
        price_points = sorted({canonical({field: (number(row.get(cost)) * 1000000 / number(row.get(field))).quantize(Decimal("0.000001"))
                               for field, cost in COMPONENTS if number(row.get(field)) > 0}) for row in rows})
        state_models[key] = {"model": model, "group_id": gid, "custom": custom or media,
            "match": match, "source": source, "config": {field: entry.get(field) for field in PRICE_FIELDS} if entry else None,
            "observed_price_points": price_points}
        info = {"model": model, "group_id": gid, "group_name": group_names.get(gid) or str(gid),
                "calls": len(rows), "charge_coins": charge,
                "custom_price": custom or media, "match": match, "source": source, "price_points": price_points}
        if model.lower().startswith("gemini"):
            info["user_rate_multipliers"] = sorted({number(row["rate_multiplier"]) for row in rows
                                                     if row.get("rate_multiplier") is not None})
            info["effective_price_points"] = sorted({canonical({
                field: (number(row.get(cost)) * number(row["rate_multiplier"]) * 1000000 /
                        number(row[field])).quantize(Decimal("0.000001"))
                for field, cost in COMPONENTS if number(row.get(field)) > 0})
                for row in rows if row.get("rate_multiplier") is not None})
        coverage.append(info)

        def risk(code, severity, reason, action, **extra):
            risks.append({**info, "code": code, "severity": severity, "reason": reason,
                          "next_action": action, "proven_loss": False, **extra})

        if entries and not custom and not media:
            risk("CUSTOM_PRICE_GAP", "P1", "实际已调用，现有自定义价未覆盖该型号原名；需核对别名、目录价或默认价。",
                 "核对供应商该型号成本，确认期望售价后补精确价或限制准入。")
        elif not custom and not media and model not in catalogs and len(rows) <= 25:
            risk("RARE_MODEL_WITHOUT_PRICE", "P1", "低频变体已被调用，当前未找到独立自定义价或目录原名。",
                 "核对变体实际使用的兜底价和供应商成本，不能按相似名字认定同价。")
        zero_rows = [row for row in rows if sum(number(row.get(field)) for field, _ in COMPONENTS) > 0 and
                     number(row.get("rate_multiplier")) > 0 and number(row.get("actual_cost")) == 0]
        if zero_rows:
            risk("ZERO_CHARGE_WITH_USAGE", "P1", "存在非零用量、非零倍率却记零费用的记录。",
                 "核对免费规则、结算失败与漏计价分支，再确认是否少收。", affected_rows=len(zero_rows))
        # account_stats_cost is the pre-account-multiplier pricing basis.
        # It may be the customer base quote, not an upstream invoice.
        inverted = [row for row in rows if row.get("account_stats_cost") is not None and
                    row.get("account_rate_multiplier") is not None and
                    number(row["account_stats_cost"]) * number(row["account_rate_multiplier"]) -
                    number(row.get("actual_cost")) > Decimal("0.00000001")]
        if inverted:
            affected_charge = sum((number(row.get("actual_cost")) for row in inverted), Decimal(0))
            estimated_cost = sum((number(row["account_stats_cost"]) * number(row["account_rate_multiplier"])
                                  for row in inverted), Decimal(0))
            risk("ESTIMATED_MARGIN_INVERSION", "P1", "部分记录的账号统计成本高于用户费用；统计成本尚未与上游账单核实。",
                 "先核对真实成本、订阅结算和适用倍率，再确认是否倒挂。", affected_rows=len(inverted),
                 affected_charge_coins=affected_charge, estimated_cost_coins=estimated_cost,
                 estimated_gap_coins=estimated_cost - affected_charge,
                 user_rate_multipliers=sorted({number(row["rate_multiplier"]) for row in inverted
                                               if row.get("rate_multiplier") is not None}),
                 account_rate_multipliers=sorted({number(row["account_rate_multiplier"]) for row in inverted}),
                 account_ids=sorted({row["account_id"] for row in inverted if row.get("account_id") is not None}),
                 explanation=margin_explanation(data, inverted))
        if previous and key not in previous.get("models", {}) and (not custom or match == "wildcard") and not media and not any(
                risk_row["group_id"] == gid and risk_row["model"] == model for risk_row in risks):
            risk("NEW_MODEL_PRICE_REVIEW", "P2", "相对上一期新增调用，当前使用目录、默认或通配价格。",
                 "确认是否允许按当前默认价格售卖，复核供应商成本。")

    used_accounts = {row.get("account_id") for row in data["usage"]}
    context = {row["id"]: row for row in data.get("billing_context", []) if row["id"] in used_accounts}
    rates = {str(key): row.get("upstream_rates", {}).get("resolved_rate_multiplier") for key, row in context.items()
             if row.get("probe_status") == "ok" and row.get("upstream_rates", {}).get("resolved_rate_multiplier") is not None}
    changes = []
    catalog_state = {model: catalog_prices(data, model) for model in called}
    catalog_changes = []
    config_changes = []
    if previous:
        for aid, rate in rates.items():
            old = previous.get("upstream_rates", {}).get(aid)
            if old is not None and number(rate) > number(old) + Decimal("0.00005"):
                changes.append({"account_id": int(aid), "before": old, "now": rate, "basis": "上游持久化倍率快照；不是逐模型成本价"})
        for model, prices in catalog_state.items():
            before = previous.get("catalog_prices", {}).get(model, {})
            fields = {field: {"before": before[field], "now": value} for field, value in prices.items()
                      if field in before and number(value) > number(before[field])}
            if fields:
                catalog_changes.append({"model": model, "increased_fields": fields,
                                        "basis": "采集时刻参考目录涨价，尚未证实供应商成本同涨"})
        for key, entry in state_models.items():
            before = previous.get("models", {}).get(key)
            if before and canonical(before.get("config")) != canonical(entry["config"]):
                config_changes.append({"model": entry["model"], "group_id": entry["group_id"],
                                       "before": before.get("config"), "now": entry["config"]})
    stale = sum(row.get("probe_status") != "ok" or not row.get("fresh_until") or
                datetime.fromisoformat(row["fresh_until"].replace("Z", "+00:00")) <
                datetime.fromisoformat(data.get("pricing_context_at", data["collected_at"]).replace("Z", "+00:00")) for row in context.values())
    priority = {"CUSTOM_PRICE_GAP": 0, "RARE_MODEL_WITHOUT_PRICE": 1, "ZERO_CHARGE_WITH_USAGE": 2,
                "ESTIMATED_MARGIN_INVERSION": 3, "NEW_MODEL_PRICE_REVIEW": 4}
    risks.sort(key=lambda row: (priority[row["code"]], -row["calls"], row["model"]))
    gemini = [row for row in coverage if row["model"].lower().startswith("gemini")]
    margins = sorted((row for row in risks if row["code"] == "ESTIMATED_MARGIN_INVERSION"),
                     key=lambda row: -row["estimated_gap_coins"])
    margin_fields = ("model", "group_id", "group_name", "affected_rows", "affected_charge_coins",
                     "estimated_cost_coins", "estimated_gap_coins", "user_rate_multipliers",
                     "account_rate_multipliers", "account_ids", "explanation")
    sample_group = next((row for row in margins if row["model"] == "gpt-6.1-sol"), margins[0] if margins else None)
    margin_digest = [{key: ({part: value for part, value in row[key].items()
                             if part != "sample" or row is sample_group} if key == "explanation" else row[key])
                      for key in margin_fields} for row in margins]
    gaps = [row for row in risks if row["code"] == "CUSTOM_PRICE_GAP"]
    risk_digest = [{key: ({part: value for part, value in row[key].items() if part != "sample"}
                         if key == "explanation" else row[key]) for key in row} for row in risks[:5]]
    focus = {"scheduling": scheduling, "pricing": {"risk_count": len(risks), "risks": risk_digest,
        "additional_risks": max(len(risks) - 5, 0), "gemini_calls": sum(row["calls"] for row in gemini),
        "model_price_review_count": sum(row["code"] in ("CUSTOM_PRICE_GAP", "RARE_MODEL_WITHOUT_PRICE", "NEW_MODEL_PRICE_REVIEW") for row in risks),
        "estimated_margin_risk_groups": sum(row["code"] == "ESTIMATED_MARGIN_INVERSION" for row in risks),
        "estimated_margin_groups": margin_digest,
        "estimated_margin_totals": {
            "affected_rows": sum(row["affected_rows"] for row in margins),
            "affected_charge_coins": sum((row["affected_charge_coins"] for row in margins), Decimal(0)),
            "estimated_cost_coins": sum((row["estimated_cost_coins"] for row in margins), Decimal(0)),
            "estimated_gap_coins": sum((row["estimated_gap_coins"] for row in margins), Decimal(0))},
        "gemini_models": sorted(gemini, key=lambda row: (-row["charge_coins"], row["model"], str(row["group_id"]))),
        "gemini_charge_coins": sum((row["charge_coins"] for row in gemini), Decimal(0)),
        "gemini_uncovered_calls": sum(row["calls"] for row in gaps if row["model"].startswith("gemini")),
        "gemini_covered_models": [row["model"] for row in gemini if row["custom_price"]],
        "upstream_rate_increases": changes[:3], "upstream_rate_increase_count": len(changes),
        "reference_catalog_increases": catalog_changes[:3], "reference_catalog_increase_count": len(catalog_changes),
        "custom_price_change_count": len(config_changes),
        "comparison_date": previous.get("date") if previous else None,
        "upstream_model_price_verification": "未取得供应商逐模型成本价；倍率快照不能证明上游未改价，风险不等于已证实亏损。",
        "cost_context": {"at": data.get("pricing_context_at"), "used_accounts": len(used_accounts),
                         "missing_context": len(used_accounts - set(context)), "stale_or_failed": stale}},
        "bug_verdict": "有异常时按调度、供应商和计价配置分别排查；本日报未凭日志计数认定代码 bug。"}
    state = {"version": 1, "date": data["date"], "models": state_models, "upstream_rates": rates,
             "catalog_prices": catalog_state, "config_changes": config_changes,
             "context_at": data.get("pricing_context_at")}
    return focus, state, risks, coverage
