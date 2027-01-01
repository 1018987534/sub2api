#!/usr/bin/env python3
"""One deterministic daily command: all requests, upstream sessions, bills, reconciliation, report."""
import argparse
from collections import Counter, defaultdict
from datetime import datetime, timedelta
from decimal import Decimal
import fcntl
import gzip
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import uuid
import audit_scope
import general_preference
from types import SimpleNamespace
from urllib.parse import urlsplit
from zoneinfo import ZoneInfo

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("daily_report", HERE / "run.py")
daily = importlib.util.module_from_spec(spec)
spec.loader.exec_module(daily)
stability_spec = importlib.util.spec_from_file_location("daily_report_stability", HERE / "stability.py")
stability = importlib.util.module_from_spec(stability_spec)
stability_spec.loader.exec_module(stability)
pricing_spec=importlib.util.spec_from_file_location('daily_audit_pricing',HERE/'pricing_compare.py')
pricing=importlib.util.module_from_spec(pricing_spec)
pricing_spec.loader.exec_module(pricing)
metering_spec=importlib.util.spec_from_file_location('daily_audit_metering',HERE/'metering_risks.py')
metering=importlib.util.module_from_spec(metering_spec)
metering_spec.loader.exec_module(metering)
brief_spec=importlib.util.spec_from_file_location('daily_audit_brief',HERE/'pricing_brief.py')
brief=importlib.util.module_from_spec(brief_spec)
brief_spec.loader.exec_module(brief)
TZ = ZoneInfo("Asia/Shanghai")
ZERO = Decimal(0)
COMPONENTS = [("input_tokens", "input_cost"), ("output_tokens", "output_cost"),
              ("cache_creation_tokens", "cache_creation_cost"), ("cache_read_tokens", "cache_read_cost")]


def origin(value):
    parsed = urlsplit(value or "")
    if parsed.scheme not in ("http", "https") or not parsed.hostname:
        return None
    return parsed.scheme + "://" + parsed.hostname + ((":" + str(parsed.port)) if parsed.port else "")


def provider_inventory(data, config=None):
    config = config or {}
    if config.get('account_scope') == 'enabled_customer_routable':
        data = audit_scope.view(data, config)
    allowed = set(map(str, config.get("active_supplier_ids", [])))
    excluded = set(config.get("excluded_origins", []))
    suppliers = {str(s["id"]): s for s in data.get("suppliers", [])}
    result = {}
    for s in suppliers.values():
        if s.get("merged_into_id"):
            continue
        if allowed and str(s["id"]) not in allowed:
            continue
        for url in [s.get("base_url")] + (s.get("gateway_urls") or []):
            if origin(url) and origin(url) not in excluded:
                result[origin(url)] = {"origin": origin(url), "supplier_id": str(s["id"]),
                                       "name": s["name"], "local_account_ids": []}
    # Audit-only origins cover retained/unassociated keys without changing any
    # production supplier, account membership or scheduler configuration.
    for source in config.get("audit_sources", []):
        url = origin(source.get("origin"))
        if not url or url in excluded:
            raise ValueError("Invalid audit-only source origin")
        if url not in result:
            result[url] = {"origin": url, "supplier_id": str(source["supplier_id"]),
                           "name": source["name"], "local_account_ids": [], "audit_only": True}
    issues = []
    for a in data.get("accounts", []):
        if a.get("type") != "apikey" or a.get("deleted_at"):
            continue
        url = origin(a.get("base_origin"))
        if url in excluded:
            continue
        sid = str(a.get("supplier_id"))
        s = suppliers.get(sid, {})
        if s.get("merged_into_id"):
            sid = str(s["merged_into_id"])
            s = suppliers.get(sid, {})
        if allowed and sid not in allowed and url not in result:
            continue
        if not url:
            issues.append({"code": "ACCOUNT_ORIGIN_MISSING", "account_id": a["id"]})
            continue
        if url not in result:
            result[url] = {"origin": url, "supplier_id": sid, "name": s.get("name", url), "local_account_ids": []}
        if result[url]["supplier_id"] != sid and not result[url].get("audit_only"):
            issues.append({"code": "SUPPLIER_ASSOCIATION_MISMATCH", "account_id": a["id"],
                           "origin": url, "registered_supplier_id": sid,
                           "gateway_supplier_id": result[url]["supplier_id"]})
        result[url]["local_account_ids"].append(a["id"])
    if config.get('account_scope') == 'enabled_customer_routable':
        result = {k: v for k, v in result.items() if v['local_account_ids']}
    return sorted(result.values(), key=lambda p: p["origin"]), issues


def request_alias(value):
    value = str(value or "")
    for prefix in ("client:", "local:"):
        if value.startswith(prefix):
            return value[len(prefix):]
    return value


def stamp(value):
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.tzinfo is None:
        raise ValueError("Billing timestamp must have a timezone")
    return parsed


def analysis_day(value=None, now=None):
    today = (now or datetime.now(TZ)).astimezone(TZ).date()
    day = datetime.fromisoformat(value).date() if value else today - timedelta(days=1)
    if day >= today:
        raise ValueError("Only completed Asia/Shanghai calendar days are supported")
    return day.isoformat()


def validate_complete_day(data, day):
    validate_snapshot(data)
    if data["date"] != day or stamp(data["end"]) - stamp(data["start"]) != timedelta(days=1):
        raise ValueError("A complete single-day snapshot is required; partial or mixed dates are not accepted")


def analysis_window(value=None, now=None, cutoff_hour=20):
    """Bind the cutoff once; a delayed run never grows past 20:00."""
    now = (now or datetime.now(TZ)).astimezone(TZ)
    if cutoff_hour not in (20, 24):
        raise ValueError("Unsupported daily cutoff")
    day = datetime.fromisoformat(value).date() if value else now.date() - timedelta(days=cutoff_hour == 24)
    start = datetime.combine(day, datetime.min.time(), TZ)
    end = start + timedelta(hours=cutoff_hour)
    if end > now:
        raise ValueError("The requested Beijing 00:00-20:00 window has not ended" if cutoff_hour == 20 else "Only completed days are supported")
    return {"date": day.isoformat(), "start": start.isoformat(), "end": end.isoformat(),
            "timezone": "Asia/Shanghai", "hours": cutoff_hour,
            "mode": "same-day-00-20" if cutoff_hour == 20 else "completed-single-day",
            "cutoff_complete": True}


def validate_analysis_window(data, window):
    validate_snapshot(data)
    if any(data.get(key) != window[key] for key in ("date", "start", "end", "timezone")):
        raise ValueError("Snapshot does not match the fixed analysis window")


def validate_bill_window(bills, start, end):
    if bills.get("start") != start or bills.get("end") != end:
        raise ValueError("Supplier bill window does not match local snapshot")
    if any(not stamp(start) <= stamp(r["created_at"]) < stamp(end)
           for p in bills["providers"] for r in p.get("rows", [])):
        raise ValueError("Supplier bill contains a row outside the complete analysis day")


def validate_snapshot(data):
    if data.get("schema_version") != 1 or data.get("timezone") != "Asia/Shanghai" or data.get("coverage", {}).get("sql_read_only") != "on":
        raise ValueError("Snapshot version, timezone or read-only provenance mismatch")
    start, end = stamp(data["start"]), stamp(data["end"])
    if start.utcoffset() != timedelta(hours=8) or not timedelta(0) < end - start <= timedelta(days=1):
        raise ValueError("Invalid local snapshot window")
    if start.time().isoformat() != "00:00:00" or start.date().isoformat() != data.get("date"):
        raise ValueError("Local snapshot date mismatch")
    for name, count in (("usage", "usage_count"), ("errors", "error_count")):
        rows = data[name]
        if len(rows) != data["db_snapshot"][0][count] or len({r["id"] for r in rows}) != len(rows):
            raise ValueError("Incomplete or duplicate local " + name)
        if any(not start <= stamp(r["created_at"]) < end for r in rows):
            raise ValueError("Out-of-window local " + name)


def standard_prices(rows):
    points = defaultdict(lambda: defaultdict(set))
    for r in rows:
        if r.get("service_tier") not in (None, "", "default", "standard") or r.get("billing_mode") not in (None, "", "token") or r.get("image_count"):
            continue
        key = (r.get("model"), bool(r.get("long_context_billing_applied")))
        for tokens, cost in COMPONENTS:
            if r.get(tokens) and r.get(cost) is not None:
                points[key][cost].add(daily.dec(r[cost]) / daily.dec(r[tokens]))
    return points


def price_findings(provider, config):
    findings = []
    rows = provider.get("rows", [])
    points = standard_prices(rows)
    rules = {(r["group_id"], r["tier"]): r for r in config.get("free_tier_rules", []) if r["origin"] == provider["origin"]}
    for g in provider.get("groups", []):
        if g.get("free_openai_fast") is True:
            for tier in ("priority", "ultrafast"):
                rules.setdefault((g["id"], tier), {"evidence": "上游分组显式免费加速配置"})
    for r in rows:
        if provider.get("adapter") != "sub2api":
            continue
        common = {"origin": provider["origin"], "account_ref": provider.get("account_ref"), "bill_id": r["id"],
                  "request_id": r.get("request_id"), "created_at": r.get("created_at"),
                  "model": r.get("model"), "actual_cost": r.get("actual_cost"),
                  "total_cost": r.get("total_cost"), "rate_multiplier": r.get("rate_multiplier"),
                  "service_tier": r.get("service_tier"), "group_id": r.get("group_id")}
        if r.get("actual_cost") is None or r.get("total_cost") is None or r.get("rate_multiplier") is None:
            findings.append({**common, "code": "BILLING_FIELDS_MISSING"})
            continue
        expected = daily.dec(r["total_cost"]) * daily.dec(r["rate_multiplier"])
        gap = daily.dec(r["actual_cost"]) - expected
        if abs(gap) > daily.money_tolerance(r):
            findings.append({**common, "code": "MULTIPLIER_MISMATCH", "expected": expected, "difference": gap})
        if r.get("billing_mode") in (None, "", "token") and not r.get("image_count"):
            if all(r.get(cost) is not None for _, cost in COMPONENTS):
                total = sum((daily.dec(r[cost]) for _, cost in COMPONENTS), ZERO)
                if abs(total - daily.dec(r["total_cost"])) > Decimal("0.00000002"):
                    findings.append({**common, "code": "COMPONENT_SUM_MISMATCH", "component_sum": total,
                                     "components": {cost: r[cost] for _, cost in COMPONENTS},
                                     "base_difference": daily.dec(r["total_cost"]) - total,
                                     "component_charge_gap": (daily.dec(r["total_cost"]) - total) * daily.dec(r["rate_multiplier"]),
                                     "reason": "分项与基础合计不一致；可能有未拆分费用，不能仅凭此认定多扣"})
        rule = rules.get((r.get("group_id"), r.get("service_tier")))
        if not rule:
            continue
        price = points.get((r.get("model"), bool(r.get("long_context_billing_applied"))), {})
        if not all(len(price.get(cost, set())) == 1 for tokens, cost in COMPONENTS if daily.dec(r.get(tokens)) > 0):
            findings.append({**common, "code": "FREE_TIER_PRICE_UNVERIFIED", "evidence": rule["evidence"]})
            continue
        base = sum((daily.dec(r.get(tokens)) * next(iter(price[cost])) for tokens, cost in COMPONENTS if daily.dec(r.get(tokens)) > 0), ZERO)
        expected_free = base * daily.dec(r["rate_multiplier"])
        excess = daily.dec(r["actual_cost"]) - expected_free
        if excess > daily.money_tolerance(r):
            reference_ids = []
            unit_prices, token_counts = {}, {}
            for tokens, cost in COMPONENTS:
                if daily.dec(r.get(tokens)) <= 0:
                    continue
                unit = next(iter(price[cost]))
                unit_prices[tokens] = unit * 1_000_000
                token_counts[tokens] = r[tokens]
                witness = next(s["id"] for s in rows
                    if s.get("model") == r.get("model")
                    and bool(s.get("long_context_billing_applied")) == bool(r.get("long_context_billing_applied"))
                    and s.get("service_tier") in (None, "", "default", "standard")
                    and s.get("billing_mode") in (None, "", "token") and not s.get("image_count")
                    and daily.dec(s.get(tokens)) > 0 and s.get(cost) is not None
                    and daily.dec(s[cost]) / daily.dec(s[tokens]) == unit)
                if witness not in reference_ids:
                    reference_ids.append(witness)
            findings.append({**common, "code": "FREE_TIER_SURCHARGE_CANDIDATE", "expected_free_tier": expected_free,
                             "difference": excess, "evidence": rule["evidence"], "historical_policy_verified": False,
                             "free_tier_calculation": {"token_counts": token_counts, "ordinary_unit_prices_per_million": unit_prices,
                                 "ordinary_reference_bill_ids": reference_ids, "ordinary_base_cost": base,
                                 "long_context_billing_applied": bool(r.get("long_context_billing_applied"))}})
    return findings


def local_account_analysis(usage, errors, accounts, provider_origins):
    """Account usage is local evidence, never a substitute for supplier debit."""
    grouped = defaultdict(list)
    error_groups = defaultdict(list)
    for row in usage:
        grouped[row.get("account_id")].append(row)
    for row in errors:
        error_groups[row.get("account_id")].append(row)
    successes = {(r.get("api_key_id"), request_alias(r.get("request_id"))) for r in usage if r.get("request_id")}
    ids = set(grouped) | set(error_groups) | {aid for aid, account in accounts.items()
        if account.get("type") == "apikey" and not account.get("deleted_at")
        and origin(account.get("base_origin")) in provider_origins}
    rows = []
    for aid in sorted(ids, key=lambda x: (x is None, x or 0)):
        account = accounts.get(aid, {})
        used, failed = grouped[aid], error_groups[aid]
        estimated = sum(((daily.dec(r.get("account_stats_cost")) if r.get("account_stats_cost") is not None
                          else daily.dec(r.get("total_cost"))) * daily.dec(r.get("account_rate_multiplier")
                          if r.get("account_rate_multiplier") is not None else 1) for r in used), ZERO)
        terminal = {(r.get("api_key_id"), request_alias(r.get("client_request_id") or r.get("request_id")) or 'error:' + str(r.get("id")))
                    for r in failed if daily.is_terminal(r) and not r.get("resolved")} - successes
        charge = sum((daily.dec(r.get("actual_cost")) for r in used), ZERO)
        in_scope = account.get("type") == "apikey" and origin(account.get("base_origin")) in provider_origins
        label = account.get("name") or '账号#' + str(aid)
        rows.append({"account_id": aid, "account_label": label if '@' not in label else '账号#' + str(aid),
                     "type": account.get("type"), "platform": account.get("platform"),
                     "supplier_id": str(account.get("supplier_id")), "origin": origin(account.get("base_origin")),
                     "scope": "现行核账来源" if in_scope else "其他渠道（仅本站用量）",
                     "currently_schedulable": account.get("schedulable"), "usage_rows": len(used),
                     "error_records": len(failed), "unrecovered_terminal_requests": len(terminal),
                     "customer_charge_coins": charge, "estimated_cost_coins": estimated,
                     "estimated_margin_coins": charge - estimated,
                     "models": dict(Counter(r.get("model") or "unknown" for r in used)),
                     "input_tokens": sum(r.get("input_tokens") or 0 for r in used),
                     "output_tokens": sum(r.get("output_tokens") or 0 for r in used),
                     "cache_read_tokens": sum(r.get("cache_read_tokens") or 0 for r in used),
                     "supplier_actual_cost": None,
                     "verdict": "无调用；不推定无上游消费" if not used else "估算成本高于收费；不等于已证实亏损或上游多扣" if estimated > charge else "已统计本站用量；实际成本须按请求号与供应商账单核实"})
    return rows


def upstream_time_alignment(provider, usage, account_map, start, end):
    rows = provider.get("rows", [])
    if provider["status"] != "collected" or not rows:
        return {"alignment_status": "skipped_no_logs" if provider["status"] == "collected" else "unverified_login",
                "alignment_start": None, "alignment_end": None, "aligned_local_usage_rows": 0,
                "aligned_local_charge_coins": ZERO, "aligned_local_estimated_cost_coins": ZERO,
                "alignment_note": "上游无可查日志则跳过，不列扣费异常，不推定没有消费"}
    first = max(stamp(start), min(stamp(r["created_at"]) for r in rows))
    last = min(stamp(end), max(stamp(r["created_at"]) for r in rows) + timedelta(microseconds=1))
    local = [r for r in usage if origin(account_map.get(r.get("account_id"), {}).get("base_origin")) == provider["origin"]
             and first <= stamp(r["created_at"]) < last]
    estimated = sum(((daily.dec(r.get("account_stats_cost")) if r.get("account_stats_cost") is not None
                     else daily.dec(r.get("total_cost"))) * daily.dec(r.get("account_rate_multiplier")
                     if r.get("account_rate_multiplier") is not None else 1) for r in local), ZERO)
    return {"alignment_status": "aligned_available_logs", "alignment_start": first.isoformat(),
            "alignment_end": last.isoformat(), "aligned_local_usage_rows": len(local),
            "aligned_local_charge_coins": sum((daily.dec(r.get("actual_cost")) for r in local), ZERO),
            "aligned_local_estimated_cost_coins": estimated,
            "alignment_note": "同网关按上游首末可查时间对齐；不按时间猜逐笔请求，不代表已确认登录账号与全部Key归属"}


def reconcile(snapshots, bills, config):
    snapshots = [audit_scope.view(data, config) for data in snapshots]
    usage, errors = [], []
    account_map = {}
    for data in snapshots:
        account_map.update({a["id"]: a for a in data.get("accounts", [])})
        usage.extend(data.get("usage", []))
        errors.extend(data.get("errors", []))
    # Deliberately do not apply the business view's exclusions here.
    index = defaultdict(list)
    for kind, rows in (("usage", usage), ("error", errors)):
        for row in rows:
            account = account_map.get(row.get("account_id"), {})
            url = origin(account.get("base_origin"))
            rid = request_alias(row.get("request_id"))
            if url and rid:
                index[(url, rid)].append((kind, row))
            upstream_rid = request_alias(row.get("upstream_request_id"))
            if kind == "usage" and url and upstream_rid and upstream_rid != rid:
                index[(url, upstream_rid)].append((kind, row))
            if kind == "error" and url and row.get("client_request_id"):
                alias = request_alias(row["client_request_id"])
                if alias != rid:
                    index[(url, alias)].append((kind, row))
    matches, findings, summaries = [], [], []
    matched_local = set()
    for p in bills["providers"]:
        summary = {k: p.get(k) for k in ("name", "origin", "supplier_id", "account_ref", "adapter", "status", "reason", "session_action", "auth_state", "currency")}
        summary.update(bills=len(p.get("rows", [])), matched=0, ambiguous=0, unmatched=0,
                       actual_cost=sum((daily.dec(r.get("actual_cost")) for r in p.get("rows", [])), ZERO),
                       balance_ledger_verified=False)
        summary.update(upstream_time_alignment(p, usage, account_map, snapshots[0]["start"], snapshots[-1]["end"]))
        if p["status"] == "collected":
            pricing_findings = price_findings(p, config)
            findings.extend(pricing_findings)
            checked = [r for r in p.get("rows", []) if all(r.get(k) is not None for k in ("actual_cost", "total_cost", "rate_multiplier"))]
            differences = [f for f in pricing_findings if f["code"] == "MULTIPLIER_MISMATCH"]
            summary.update(formula_checked_rows=len(checked), formula_mismatch_rows=len(differences),
                           formula_expected_cost=sum((daily.dec(r["total_cost"]) * daily.dec(r["rate_multiplier"]) for r in checked), ZERO),
                           formula_positive_gap=sum((daily.dec(f["difference"]) for f in differences if daily.dec(f["difference"]) > 0), ZERO),
                           formula_negative_gap=sum((daily.dec(f["difference"]) for f in differences if daily.dec(f["difference"]) < 0), ZERO),
                           findings_by_code=dict(Counter(f["code"] for f in pricing_findings)),
                           model_calls=dict(Counter(r.get("model") or "unknown" for r in p.get("rows", []))))
        repeats = defaultdict(list)
        for bill in p.get("rows", []):
            identity = (request_alias(bill.get("request_id")), bill.get("api_key_id", bill.get("token_id")))
            if identity[0] and daily.dec(bill.get("actual_cost")) > 0:
                repeats[identity].append(bill["id"])
            candidates = index.get((p["origin"], request_alias(bill.get("request_id"))), []) if bill.get("request_id") else []
            candidates = [(kind, row) for kind, row in candidates if abs((stamp(row["created_at"]) - stamp(bill["created_at"])).total_seconds()) <= 600]
            # Multiple attempts within one local request are not different local requests.
            unique_usage = {(row["id"]): row for kind, row in candidates if kind == "usage"}
            unique_errors = {(row.get("api_key_id"), row.get("request_id"), row.get("account_id")): row for kind, row in candidates
                             if kind == "error" and daily.is_terminal(row) and not row.get("resolved")}
            status = "matched" if len(unique_usage) == 1 else "ambiguous" if len(unique_usage) > 1 or len(unique_errors) > 1 else "failed_request" if unique_errors else "unmatched"
            local = next(iter(unique_usage.values())) if len(unique_usage) == 1 else next(iter(unique_errors.values())) if len(unique_errors) == 1 else {}
            summary["matched" if status in ("matched", "failed_request") else status] += 1
            entry = {"origin": p["origin"], "account_ref": p.get("account_ref"), "bill_id": bill["id"], "request_id": bill.get("request_id"),
                     "created_at": bill["created_at"], "supplier_model": bill.get("model"), "supplier_actual_cost": bill.get("actual_cost"),
                     "currency": p.get("currency"), "match_status": status, "local_usage_id": local.get("id") if status == "matched" else None,
                     "local_account_id": local.get("account_id"), "local_model": local.get("upstream_model") or local.get("model"),
                     "local_customer_charge_coins": local.get("actual_cost") if status == "matched" else None,
                     "local_estimated_cost_coins": daily.dec(local["account_stats_cost"]) * daily.dec(local.get("account_rate_multiplier", 1)) if local.get("account_stats_cost") is not None else None,
                     "independent_balance_ledger": "unverified"}
            matches.append(entry)
            if status == "matched":
                matched_local.add(local["id"])
                if p.get("adapter") == "sub2api":
                    for tokens, _ in COMPONENTS:
                        if local.get(tokens) is not None and bill.get(tokens) is not None and local[tokens] != bill[tokens]:
                            findings.append({**entry, "code": "TOKEN_DIFFERENCE", "field": tokens, "local": local[tokens], "supplier": bill[tokens]})
                if entry["local_model"] != bill.get("model"):
                    findings.append({**entry, "code": "MODEL_DIFFERENCE"})
                if local.get("service_tier") and bill.get("service_tier") and local["service_tier"] != bill["service_tier"]:
                    findings.append({**entry, "code": "TIER_DIFFERENCE"})
            if status == "failed_request" and daily.dec(bill.get("actual_cost")) > 0:
                findings.append({**entry, "code": "FAILED_REQUEST_CHARGED_REVIEW", "reason": "本站错误链有记录；仍需核实终态、断流与重试，不能直接认定错扣"})
        for key, ids in repeats.items():
            if len(ids) > 1:
                findings.append({"code": "MULTIPLE_BILLED_ATTEMPTS_REVIEW", "origin": p["origin"], "account_ref": p.get("account_ref"),
                                 "request_id": key[0], "bill_ids": ids, "reason": "相同请求号与上游Key多条计费；可能为重试，尚未证实重复错扣"})
        summaries.append(summary)
    active_origins = {p["origin"] for p in bills["providers"]}
    api_usage = [r for r in usage if account_map.get(r.get("account_id"), {}).get("type") == "apikey" and
                 origin(account_map.get(r.get("account_id"), {}).get("base_origin")) in active_origins]
    account_analysis = local_account_analysis(usage, errors, account_map, active_origins)
    totals = {"all_local_usage_rows": len(usage), "all_local_error_rows": len(errors), "api_key_usage_rows": len(api_usage),
              "local_requests_with_bill_match": len(matched_local), "matched_api_request_percent": (Decimal(len(matched_local)) * 100 / len(api_usage) if api_usage else ZERO),
              "provider_accounts_collected": sum(p["status"] == "collected" for p in summaries), "provider_accounts_unverified": sum(p["status"] != "collected" for p in summaries),
              "bill_rows": len(matches), "findings_by_code": dict(Counter(r["code"] for r in findings)),
              "scope": "所有用户和分组，含自用、测试；OAuth账号及未暴露独立账单的渠道保留覆盖缺口",
              "balance_ledger_verified": False}
    scoped_accounts = [a for a in account_analysis if a["scope"] == "现行核账来源"]
    aligned_api_usage = [r for r in api_usage if any(p["alignment_status"] == "aligned_available_logs"
        and p["origin"] == origin(account_map.get(r.get("account_id"), {}).get("base_origin"))
        and stamp(p["alignment_start"]) <= stamp(r["created_at"]) < stamp(p["alignment_end"]) for p in summaries)]
    totals["aligned_api_key_usage_rows"] = len(aligned_api_usage)
    totals["skipped_no_log_accounts"] = sum(p["alignment_status"] == "skipped_no_logs" for p in summaries)
    totals["matched_api_request_percent"] = Decimal(len(matched_local)) * 100 / len(aligned_api_usage) if aligned_api_usage else ZERO
    totals["time_alignment_policy"] = "本次固定核查时段内，按各上游可查账单首末时间对齐本站；日志空则跳过、不报警；不跨日补凑"
    totals["account_overview"] = {"all_observed_accounts": len(account_analysis), "retained_api_key_accounts": len(scoped_accounts),
                                   "used_api_key_accounts": sum(a["usage_rows"] > 0 for a in scoped_accounts),
                                   "idle_api_key_accounts": sum(a["usage_rows"] == 0 for a in scoped_accounts),
                                   "customer_charge_coins": sum((a["customer_charge_coins"] for a in scoped_accounts), ZERO),
                                   "estimated_cost_coins": sum((a["estimated_cost_coins"] for a in scoped_accounts), ZERO)}
    inversions = [a for a in scoped_accounts if a["usage_rows"] and a["estimated_margin_coins"] < 0]
    totals["account_overview"]["estimated_cost_inversion_accounts"] = len(inversions)
    totals["local_account_risks"] = [{k: a[k] for k in ("account_id", "account_label", "usage_rows", "customer_charge_coins",
                                    "estimated_cost_coins", "estimated_margin_coins", "verdict")}
                                   for a in sorted(inversions, key=lambda a: a["estimated_margin_coins"])[:5]]
    totals["local_daily"] = [{"date": d["date"], "start": d["start"], "end": d["end"], "usage_rows": len(d["usage"]),
                              "error_rows": len(d["errors"]), "customer_charge_coins": sum((daily.dec(r.get("actual_cost")) for r in d["usage"]), ZERO)} for d in snapshots]
    amounts = defaultdict(lambda: {"rows": 0, "difference": ZERO})
    for f in findings:
        if f.get("difference") is not None:
            item = amounts[(f["origin"], f["code"])]
            item["rows"] += 1
            item["difference"] += daily.dec(f["difference"])
    totals["financial_findings"] = [{"origin": key[0], "code": key[1], **value, "unit": "supplier_credits"} for key, value in amounts.items()]
    free_reviews = []
    for rule in config.get("free_tier_rules", []):
        rule_rows = [r for p in bills["providers"] if p["origin"] == rule["origin"] for r in p.get("rows", []) if r.get("group_id") == rule["group_id"]]
        candidates = [f for f in findings if f["origin"] == rule["origin"] and f["code"] == "FREE_TIER_SURCHARGE_CANDIDATE" and f.get("group_id") == rule["group_id"]]
        if rule_rows:
            charged = sum((daily.dec(r.get("actual_cost")) for r in rule_rows), ZERO)
            difference = sum((daily.dec(f["difference"]) for f in candidates), ZERO)
            free_reviews.append({"origin": rule["origin"], "group_id": rule["group_id"], "rows": len(rule_rows),
                                 "charged": charged, "surcharge_candidate_rows": len(candidates), "candidate_difference": difference,
                                 "after_removing_identified_surcharge": charged - difference,
                                 "observed_rate_multipliers": sorted({str(r.get("rate_multiplier")) for r in rule_rows}),
                                 "advertised_rate": rule.get("advertised_rate"), "historical_policy_verified": False,
                                 "conclusion": "免费加速指免加速附加费，不是Token全部免费；历史政策与实际余额扣款仍需上游确认"})
    totals["free_tier_reviews"] = free_reviews
    totals["usage_with_upstream_request_id"] = sum(bool(r.get("upstream_request_id")) for r in api_usage)
    totals["historical_request_id_gap"] = "既有账单未保存上游请求号；不能事后推造关联。未来需核实响应头并获准配置账号的upstream_request_id_header。" if api_usage and not totals["usage_with_upstream_request_id"] else None
    brands = defaultdict(list)
    for p in summaries:
        brands[(p.get("supplier_id"), p["name"])].append(p)
    coverage = []
    for (sid, name), entries in brands.items():
        verified = [p for p in entries if p["status"] == "collected"]
        gaps = [p for p in entries if p["status"] != "collected"]
        amounts = defaultdict(lambda: ZERO)
        for p in verified:
            if p["bills"]:
                amounts[p["currency"]] += p["actual_cost"]
        coverage.append({"supplier_id": sid, "name": name, "gateways": len({p["origin"] for p in entries}),
                         "login_accounts_collected": len(verified), "unverified_items": len(gaps),
                         "bill_rows": sum(p["bills"] for p in entries), "matched": sum(p["matched"] for p in entries),
                         "status": "部分覆盖" if verified and gaps else "已取账单" if any(p["bills"] for p in verified) else "无日志，跳过" if verified else "未核实",
                         "reasons": sorted({p.get("reason") or "UNKNOWN" for p in gaps}), "amounts": dict(amounts)})
        brand_accounts = [a for a in scoped_accounts if a["origin"] in {p["origin"] for p in entries}]
        brand_findings = [f for f in findings if f["origin"] in {p["origin"] for p in entries}]
        aligned_entries = [p for p in entries if p["alignment_status"] == "aligned_available_logs"]
        brand_aligned_usage = [r for r in aligned_api_usage if origin(account_map.get(r.get("account_id"), {}).get("base_origin")) in {p["origin"] for p in entries}]
        coverage[-1].update(local_accounts=len(brand_accounts), used_local_accounts=sum(a["usage_rows"] > 0 for a in brand_accounts),
                            local_usage_rows=sum(a["usage_rows"] for a in brand_accounts),
                            local_customer_charge_coins=sum((a["customer_charge_coins"] for a in brand_accounts), ZERO),
                            local_estimated_cost_coins=sum((a["estimated_cost_coins"] for a in brand_accounts), ZERO),
                            local_error_records=sum(a["error_records"] for a in brand_accounts),
                            formula_checked_rows=sum(p.get("formula_checked_rows", 0) for p in verified),
                            findings_by_code=dict(Counter(f["code"] for f in brand_findings)),
                            alignment_windows=[{k:p[k] for k in ("origin","account_ref","alignment_start","alignment_end")} for p in aligned_entries],
                            aligned_local_usage_rows=len(brand_aligned_usage),
                            aligned_local_customer_charge_coins=sum((daily.dec(r.get("actual_cost")) for r in brand_aligned_usage), ZERO),
                            no_log_accounts_skipped=sum(p["alignment_status"] == "skipped_no_logs" for p in verified),
                            verdict="账单计算存在待核线索" if brand_findings else "当前可查时段未命中核算规则；未覆盖时段跳过" if aligned_entries else "无可查日志，跳过，不列异常" if verified else "登录未核实，不能判断费用")
    blockers = []
    human_reasons = {"HUMAN_AUTH_REQUIRED", "HUMAN_AUTH_OR_FORBIDDEN", "CREDENTIAL_MISSING", "CREDENTIAL_AMBIGUOUS", "CREDENTIAL_REJECTED", "EXACT_ACCOUNT_CREDENTIAL_MISSING"}
    for p in coverage:
        if set(p["reasons"]) & human_reasons:
            blockers.append({"id": "auth-" + str(p["supplier_id"]), "kind": "identity", "name": p["name"],
                             "action": "先用精确凭据恢复登录；实际遇到认证门时只处理受阻账号", "evidence": "、".join(p["reasons"]),
                             "resume": "身份验证通过后加密保存会话，仅补采该来源缺失账单"})
    if totals["historical_request_id_gap"]:
        blockers.append({"id": "confirm-request-id", "kind": "authorization", "name": "未来逐笔关联",
                         "action": "确认是否允许为保留的上游账号配置实际响应头名，保存后续上游请求号",
                         "evidence": "历史请求号保存数为0；当前授权仅只读核账与已指明的供应商范围调整",
                         "resume": "获准后核实各网关响应头并配置，新请求按原样本验收；历史缺口仍明确保留"})
    result = {"version": 2, "totals": totals, "brand_coverage": coverage, "blockers": blockers, "providers": summaries,
              "accounts": account_analysis, "matches": matches, "findings": findings}
    result["conclusions"] = billing_conclusions(result)
    return result


def atomic_json(path, value):
    path = Path(path)
    temp = path.with_name(path.name + ".next")
    temp.write_text(daily.dump(value), encoding="utf-8")
    temp.replace(path)


def collect_snapshot(day, output, skills, ssh, refresh=False, window=None):
    suffix = "-00-20" if window and window["hours"] == 20 else ""
    path = output / ("本站-" + day + suffix + ".json.gz")
    today = datetime.now(TZ).date().isoformat()
    if path.is_file() and not refresh:
        data = daily.load(path)
        age = (datetime.now(TZ) - stamp(data["collected_at"])).total_seconds()
        completed = stamp(data["end"]) - stamp(data["start"]) == timedelta(days=1)
        fixed = window and all(data.get(k) == window[k] for k in ("date", "start", "end")) and data.get("core_errors_version") == 2 and data.get("model_evidence_version") == 1
        if window and all(data.get(k) == window[k] for k in ("date", "start", "end")) and not fixed and data.get("core_errors_version") != 2:
            context = daily.collect_remote(SimpleNamespace(ssh=ssh), skills, day, audit_only=True,
                cutoff_hour=window["hours"], core_errors=True, context_only=True)
            if any(context.get(k) != window[k] for k in ("date", "start", "end")) or context.get("coverage", {}).get("sql_read_only") != "on":
                raise ValueError("Core-error context window/provenance mismatch")
            if {r["id"] for r in context["errors"]} != {r["id"] for r in data["errors"]}:
                raise ValueError("Core-error rows changed; explicitly refresh the same fixed window")
            data.update(errors=context["errors"], core_errors_version=context["core_errors_version"])
            validate_analysis_window(data, window)
            path.write_bytes(gzip.compress(daily.dump(data).encode(), mtime=0))
            return data
        if fixed or (not window and ((day < today and completed) or (day == today and age < 900))):
            return data
    if window:
        data = daily.collect_remote(SimpleNamespace(ssh=ssh), skills, day, audit_only=True,
                                    cutoff_hour=window["hours"], core_errors=True)
        validate_analysis_window(data, window)
    else:
        data = daily.collect_remote(SimpleNamespace(ssh=ssh), skills, day, through_now=day == today, audit_only=True)
    temp = path.with_suffix(".next")
    temp.write_bytes(gzip.compress(daily.dump(data).encode(), mtime=0))
    temp.replace(path)
    return data


def used_identity_proof_covers_window(current, bills, proof):
    """Do not re-login unrelated identities on an already-covered exact window."""
    if not bills or any(proof.get('window',{}).get(k)!=current.get(k) for k in ('date','start','end')):return False
    ids={a['id'] for a in current['accounts'] if a.get('type')=='apikey'}
    used=Counter(r['account_id'] for r in current['usage'] if r.get('account_id') in ids)
    sources={(p['origin'],p.get('account_ref')) for p in bills['providers'] if p['status']=='collected'}
    covered={r['account_id']:r for r in proof.get('identity',[]) if r.get('match') in ('exact_origin_key','registered_gateway_key')}
    return bool(used) and all(aid in covered and covered[aid].get('usage_rows')==count and
        any((p.get('origin'),p.get('account_ref')) in sources for p in covered[aid].get('upstream',[])) for aid,count in used.items())


def billing_conclusions(result):
    """Supplier verdicts and model-level bill arithmetic, not operational metrics."""
    names = {"2": "Qiao", "1": "哈基米", "5": "TNT", "3": "小白", "7": "聪明 AI", "10": "元点", "11": "黄桃（HT）", "6": "CCCX"}
    order = {sid: index for index, sid in enumerate(names)}
    verdicts = {"normal": [], "abnormal": [], "skipped": [], "unverified": [],
                "scope": "正常仅指上游可查账单未发现扣费计算异常；无日志跳过，不等于零消费。",
                "quantity_reporting_policy": {"scope": "supplier_per_day", "tolerance_rows_inclusive": 20,
                    "applies_to": "quantity_residuals_only", "details_retained": True,
                    "instruction": "每家上游当天数量残差合计≤20条不列出、不算问题；金额异常与核心/生图错误不适用。"}}
    providers = result["providers"]
    units = {(p["origin"], p.get("account_ref")): p.get("currency") or "supplier_credits" for p in providers}
    for brand in sorted(result["brand_coverage"], key=lambda b: order.get(str(b.get("supplier_id")), 99)):
        sid = str(brand.get("supplier_id"))
        name = names.get(sid, brand["name"])
        origins = {p["origin"] for p in providers if str(p.get("supplier_id")) == sid and p["name"] == brand["name"]}
        findings = [f for f in result.get("findings", []) if f["origin"] in origins]
        if not findings:
            category = "normal" if brand["bill_rows"] else "skipped" if brand["login_accounts_collected"] else "unverified"
            verdicts[category].append(name)
            continue
        grouped, seen = {}, set()
        bills_to_rules = defaultdict(set)
        reviews = []
        for index, f in enumerate(findings):
            code = f["code"]
            identity = (f["origin"], f.get("account_ref"), str(f["bill_id"]) if f.get("bill_id") is not None else "row:" + str(index))
            unique = (*identity, code)
            if unique in seen:
                continue
            seen.add(unique)
            expected = f.get("expected_free_tier") if code == "FREE_TIER_SURCHARGE_CANDIDATE" else f.get("expected")
            if code not in ("FREE_TIER_SURCHARGE_CANDIDATE", "MULTIPLIER_MISMATCH") or any(v is None or v == "" for v in (expected, f.get("actual_cost"), f.get("difference"))):
                review={k:f.get(k) for k in ('model','code','bill_id','request_id','created_at','total_cost',
                    'rate_multiplier','component_sum','components','base_difference','component_charge_gap','reason')}
                review.update(model=f.get('model') or '未记录模型',currency=units.get((f['origin'],f.get('account_ref')),'supplier_credits'),
                    charged=f.get('actual_cost'),expected=None,difference=None)
                if code=='COMPONENT_SUM_MISMATCH' and all(f.get(k) is not None for k in ('component_sum','total_cost','rate_multiplier','actual_cost')):
                    base,parts,rate=map(daily.dec,(f['total_cost'],f['component_sum'],f['rate_multiplier']))
                    review.update(billed_formula_expected=base*rate,component_formula_expected=parts*rate,
                        billed_formula_difference=daily.dec(f['actual_cost'])-base*rate,
                        calculation=f'账单合计 {base} × 倍率 {rate} = {base*rate}；分项合计 {parts} × 倍率 {rate} = {parts*rate}；分项口径差额 {(base-parts)*rate}。')
                reviews.append(review)
                continue
            charged, expected, difference = map(daily.dec, (f["actual_cost"], expected, f["difference"]))
            if charged - expected != difference:
                raise ValueError("Finding arithmetic inconsistent with supplier bill")
            direction = "overcharge" if difference > 0 else "undercharge" if difference < 0 else "review"
            unit = units.get((f["origin"], f.get("account_ref")), "supplier_credits")
            key = (f.get("model") or "未记录模型", f.get("group_id"), code, direction, unit)
            if key not in grouped:
                grouped[key] = {"model": key[0], "group_id": key[1], "code": code, "direction": direction, "currency": unit,
                                "rows": 0, "charged": ZERO, "expected": ZERO, "difference": ZERO, "sample": None,
                                "policy_verified": code != "FREE_TIER_SURCHARGE_CANDIDATE" or f.get("historical_policy_verified") is True}
            item = grouped[key]
            item["rows"] += 1
            item["charged"] += charged
            item["expected"] += expected
            item["difference"] += difference
            if code == "FREE_TIER_SURCHARGE_CANDIDATE":
                item["policy_verified"] = item["policy_verified"] and f.get("historical_policy_verified") is True
            if item["sample"] is None or abs(difference) > abs(daily.dec(item["sample"]["difference"])):
                item["sample"] = {**f, "expected": expected, "difference": difference}
            bills_to_rules[identity].add(code)
        verdicts["abnormal"].append({"name": name, "supplier_id": brand.get("supplier_id"),
            "models": sorted(grouped.values(), key=lambda x: (x["direction"] != "overcharge", -abs(x["difference"]), x["model"])),
            "reviews": reviews, "overlapping_rules": any(len(codes) > 1 for codes in bills_to_rules.values())})
    # User policy: tolerate <=20 quantity residuals per supplier/day, across
    # all keys, models and gateways. Preserve every detail; never hide money findings.
    quantity_groups = defaultdict(list)
    for review in result.get('followthrough',{}).get('quantity_reviews',[]):
        source=next((p for p in providers if p['origin']==review['origin']),{})
        sid=str(source.get('supplier_id'))
        name=names.get(sid,review.get('name') or review['origin'])
        key=sid if source.get('supplier_id') is not None else review['origin']
        quantity_groups[(key,name,sid)].append(review)
    for (_,name,sid), reviews in quantity_groups.items():
        bill_ids, missing_rows = set(), 0
        for index, review in enumerate(reviews):
            local_only=review.get('direction')=='local_only'
            records=(review.get('local_usage') if local_only else review.get('bills')) or []
            for row_index, bill in enumerate(records):
                identity=str(bill['id']) if bill.get('id') is not None else ('row',index,row_index)
                bill_ids.add(('local' if local_only else review['origin'],identity))
            missing_rows += max(0,int(review.get('rows') or 0)-len(records))
        if len(bill_ids)+missing_rows <= verdicts['quantity_reporting_policy']['tolerance_rows_inclusive']:
            continue
        if name in verdicts['normal']:verdicts['normal'].remove(name)
        supplier=next((x for x in verdicts['abnormal'] if x['name']==name),None)
        if supplier is None:
            supplier={'name':name,'supplier_id':sid,'models':[],'reviews':[],'overlapping_rules':False}
            verdicts['abnormal'].append(supplier)
        for review in reviews:
            supplier['reviews'].append({**review,'code':'LOCAL_USAGE_WITHOUT_SUPPLIER_BILL' if review.get('direction')=='local_only' else 'UNATTRIBUTED_SUPPLIER_BILL',
                'bill_id':review['bills'][0]['id'] if review.get('bills') else None})
    # Token classification changes are monetary risks, never quantity tolerance.
    for risk in result.get('followthrough', {}).get('metering_risks', []):
        sid = str(risk['supplier_id'])
        name = names.get(sid, risk.get('name') or risk['origin'])
        if name in verdicts['normal']:
            verdicts['normal'].remove(name)
        supplier = next((x for x in verdicts['abnormal'] if str(x['supplier_id']) == sid), None)
        if supplier is None:
            supplier = {'name': name, 'supplier_id': sid, 'models': [], 'reviews': [], 'overlapping_rules': False}
            verdicts['abnormal'].append(supplier)
        supplier['reviews'].append(risk)
    return verdicts


def report_html(result, dates, business):
    esc = daily.esc
    conclusions = result.get("conclusions") or billing_conclusions(result)
    money = lambda value: format(daily.dec(value), 'f')
    body = '<header class="masthead"><h1>' + esc(dates[0][:10]) + ' 扣费与稳定性结论</h1><p>北京时间 ' + esc(dates[0]) + ' 至 ' + esc(dates[1]) + '（截止时刻不含）</p></header><main class="report-content">'
    body += '<section id="conclusion"><h2>结论</h2><p><strong>正常供应商：</strong>' + esc('、'.join(conclusions["normal"]) or '无') + '。可查账单未发现扣费计算异常。</p>'
    body += '<p><strong>异常供应商：</strong>' + esc('、'.join(x["name"] for x in conclusions["abnormal"]) or '无') + '。</p>'
    if conclusions["skipped"]:
        body += '<p>' + esc('、'.join(conclusions["skipped"])) + '无可查日志，跳过，不算异常。</p>'
    if conclusions["unverified"]:
        body += '<p>' + esc('、'.join(conclusions["unverified"])) + '尚未取得可查账单，不能判断扣费。</p>'
    transforms = result.get('followthrough',{}).get('model_transformations',[])
    if transforms:
        body += '<h3>模型转换识别</h3>'
        body += daily.table([{'上游':x['origin'],'Key':x['key_id'],'客户请求':x['requested_model'],
            '实际发送':x['sent_model'],'响应型号':x.get('response_model') or '未保存',
            '转换证据':'上游响应型号变化' if x.get('conversion_type')=='upstream_response_model_change' else '本站发送前映射',
            '计量比较型号':x['comparison_model'],'记录数':x['rows']} for x in transforms])
        body += '<p>只使用逐请求已保存的模型链；不设跨供应商全局型号豁免，账单算式仍独立核算。计量对齐不冒充原始请求号匹配。</p>'
    body += '</section><section id="exceptions"><h2>异常模型与证据</h2>'

    if not conclusions["abnormal"]:
        body += '<p>无。</p>'
    displayed_cause_keys=set()
    for supplier in conclusions["abnormal"]:
        body += '<h3>' + esc(supplier["name"]) + '</h3>'
        rows = []
        for item in supplier["models"]:
            is_free = item["code"] == "FREE_TIER_SURCHARGE_CANDIDATE"
            direction = '多扣' if item["direction"] == 'overcharge' else '少扣' if item["direction"] == 'undercharge' else '差异待核'
            label = ('疑似' if is_free and not item["policy_verified"] else '') + direction
            unit = '上游积分' if item["currency"] == 'supplier_credits' else item["currency"]
            rows.append({"模型": item["model"], "结论": label + ('（免费加速）' if is_free else '（账单倍率）'),
                         "实收": money(item["charged"]), "复算应收": money(item["expected"]),
                         "差额": money(abs(item["difference"])) + ' ' + unit})
        if rows:
            body += daily.table(rows)
        if any(x["code"] == "FREE_TIER_SURCHARGE_CANDIDATE" for x in supplier["models"]):
            body += '<p><strong>多扣依据：</strong>按免费加速承诺，使用同模型、同长上下文的普通档实样单价和原Token复算；正常Token费用仍保留。历史免费政策是否适用尚待上游确认，因此标为疑似。</p>'
        if any(x["code"] == "MULTIPLIER_MISMATCH" for x in supplier["models"]):
            body += '<p><strong>倍率差异依据：</strong>账单基础费乘所载倍率，与账单实收比较。少扣仅指低于这条账单算式，不是多扣，也不要求补款。</p>'
        for review in supplier["reviews"]:
            if review['code']=='INPUT_CACHE_REDISTRIBUTION':
                level = '原始请求号已关联' if review['exact_request_attribution'] else '守恒计量候选，非逐笔关联'
                body += '<p><strong>' + esc(review['model']) + '：输入/缓存分类变化金额风险（' + level + '）。</strong> 不适用20条数量容差；不能据此认定已亏损或退款。</p>'
                examples = []
                for side, field, currency in [('本站', 'local_examples', 'site_coins'), ('供应商', 'supplier_examples', review['supplier_currency'])]:
                    for row in review[field][:3]:
                        examples.append({'侧别': side, '记录': row['id'], '普通输入': row['input_tokens'], '缓存读': row['cache_read_tokens'],
                            '输出': row['output_tokens'], '已记实扣': str(row['actual_cost']) + ' ' + currency})
                body += daily.table(examples) + '<p>' + esc(review['warning']) + ' 完整证据见metering-risks.json / metering-risks.csv。</p>'
                continue
            if review['code']=='LOCAL_USAGE_WITHOUT_SUPPLIER_BILL':
                body += '<p><strong>' + esc(review['model']) + '：本站有计量、上游缺对应计量候选' + str(review['rows']) + '笔；该Key净数量差' + str(review.get('net_key_count_difference','未知')) + '。</strong> ' + esc(review['conclusion']) + ' 上游实收、复算应收及多扣/少扣金额均未确认；逐请求明细见unattributed-local-usage.csv。</p>'
                continue
            if review['code']=='UNATTRIBUTED_SUPPLIER_BILL':
                attributed=review.get('status')=='billed_failed_local_attempts'
                body += '<p><strong>' + esc(review['model']) + '：计量残差候选' + str(review['rows']) + '笔（该Key净数量差' + str(review.get('net_key_count_difference','未知')) + '），候选样本实收' + money(review['charged']) + '上游积分；' + ('已关联本站失败尝试，不等于已确认多扣。' if attributed else '归属无法证实，不是已确认多扣。') + '</strong></p>'
                body += '<p>' + ('账单已通过原始请求标识关联失败请求；失败消费不等于计费算式错误。' if attributed else '计费算式未发现异常，但完整保留日志、错误重试链没有可连接两站的原始请求号；无法证明应收为零，所以不捏造多扣金额，也不列为正常。') + '</p>'
                body += '<p>以下仅列最多3笔代表，完整明细见<a href="unattributed-bills.csv">数量残差候选账单CSV</a>；按计量多重集选择，不冒充精确未匹配账单或已确认多扣。</p><details data-report-evidence><summary>查看代表账单</summary><ul>'
                for bill in review.get('bills',[])[:3]:
                    body += '<li>账单#' + esc(bill['id']) + '，北京时间' + esc(str(bill['created_at'])[:19].replace('T',' ')) + '，实收' + money(bill['actual_cost']) + '上游积分；请求号' + esc(bill.get('request_id')) + '。</li>'
                body += '</ul></details>'
                causes = review.get('root_cause_analysis', {})
                labels = {'exact_failed_attempt':'原始请求号关联失败尝试', 'background_activity_candidate':'后台测试/恢复候选',
                          'error_or_retry_candidate':'报错/重试时段候选', 'unexplained':'仍无因果线索'}
                for category,n in causes.get('categories',{}).items():
                    body += '<p>' + esc(labels.get(category,category)) + '：' + str(n) + '笔；按账号、型号与有界时段筛选的候选不是精确账单归属，更不等于已确认多扣。</p>'
                cause_key=(review['origin'],review.get('key_id'))
                if cause_key not in displayed_cause_keys:
                    displayed_cause_keys.add(cause_key)
                    tags={'STREAM_INCOMPLETE':'断流','CONNECTION_RESET':'连接重置','STREAM_AFTER_OUTPUT':'输出后失败',
                          'TIMEOUT':'超时','CONTEXT_CANCELLED':'请求取消','EOF':'提前结束','SHUTDOWN':'退出/排空信号'}
                    clusters=causes.get('error_clusters',[])
                    if clusters:
                        body += '<h4>该Key的代表故障簇线索（最多3簇，完整证据见JSON/CSV）</h4>'
                        body += daily.table([{'北京时间':stamp(c['start']).astimezone(TZ).strftime('%H:%M:%S')+'—'+stamp(c['end']).astimezone(TZ).strftime('%H:%M:%S'),
                            '实际错误':c['error_rows'],'同期账单候选':c['contextual_bill_rows'],
                            '原因标签':'、'.join(tags.get(t,t)+' '+str(n) for t,n in c['cause_tags'].items()) or '见错误尝试状态码',
                            '错误型号分布':daily.dump(c['error_models']),
                            '型号数量吻合':'是（汇总证据）' if c['aggregate_model_counts_equal'] else '否'} for c in sorted(clusters,key=lambda c:c['error_rows'],reverse=True)[:3]])
                        body += '<p>故障簇按本站原始错误建立；同期账单仍为候选，数量吻合不证明逐笔关联或重复扣款。</p>'
                continue
            if review['code']=='COMPONENT_SUM_MISMATCH' and review.get('calculation'):
                body += '<p><strong>' + esc(review['model']) + '</strong>，账单#' + esc(review['bill_id']) + '，北京时间' + esc(str(review.get('created_at') or '')[:19].replace('T',' ')) + '；实收' + money(review['charged']) + ' ' + esc(review['currency']) + '。' + esc(review['calculation']) + ' 分项可能未覆盖独立费用，不能据此确认多扣/少扣；应收及退款差额仍未确认。</p>'
                continue
            reasons = {"COMPONENT_SUM_MISMATCH": "账单分项与基础合计不一致", "FREE_TIER_PRICE_UNVERIFIED": "缺少可复算的普通档单价",
                       "BILLING_FIELDS_MISSING": "账单计费字段不完整", "TOKEN_DIFFERENCE": "账单与本站Token不一致",
                       "MODEL_DIFFERENCE": "计费模型不一致", "MULTIPLE_BILLED_ATTEMPTS_REVIEW": "同请求出现多笔收费"}
            body += '<p>' + esc(review["model"]) + '：' + esc(reasons.get(review["code"], '账单差异待核实')) + '；尚不能确定多扣或少扣金额。</p>'
        if supplier["overlapping_rules"]:
            body += '<p>同一账单命中多条规则，分项金额不直接合计。</p>'
        if supplier["models"]:
            body += '<details data-report-evidence><summary>查看代表性原始账单算式</summary><ol>'
            for item in supplier["models"]:
                sample = item["sample"]
                body += '<li><p><strong>' + esc(item["model"]) + '</strong>，账单#' + esc(sample.get("bill_id")) + '，北京时间' + esc(str(sample.get("created_at") or '')[:19].replace('T', ' ')) + '。</p>'
                calc = sample.get("free_tier_calculation")
                if calc:
                    labels = {"input_tokens": "输入", "output_tokens": "输出", "cache_read_tokens": "缓存读", "cache_creation_tokens": "缓存写"}
                    parts = [labels[k] + str(v) + '×' + money(calc["ordinary_unit_prices_per_million"][k]) for k, v in calc["token_counts"].items()]
                    body += '<p>普通档基础费：（' + esc('＋'.join(parts)) + '）÷1,000,000＝' + money(calc["ordinary_base_cost"]) + '；再×倍率' + money(sample["rate_multiplier"]) + '＝' + money(sample["expected"]) + '。</p>'
                    body += '<p>普通档单价来源账单：' + esc('、'.join('#' + str(v) for v in calc["ordinary_reference_bill_ids"])) + '；同模型、相同长上下文状态。</p>'
                else:
                    body += '<p>基础费' + money(sample["total_cost"]) + '×账单倍率' + money(sample["rate_multiplier"]) + '＝应收' + money(sample["expected"]) + '。</p>'
                body += '<p>账单实收' + money(sample["actual_cost"]) + '；实收－复算应收＝' + money(sample["difference"]) + '。</p></li>'
            body += '</ol></details>'
    body += '</section>'
    if result.get('followthrough',{}).get('pricing_comparison'):
        body += pricing.render(result['followthrough']['pricing_comparison'],daily.table,esc)
    if result.get("stability"):
        body += stability.report_html(result["stability"], result["image_specialist"])
    body += '<details data-report-evidence><summary>核算范围与完整明细</summary><p>正常结论仅限上游可查账单；按其时间范围对齐本站，无日志时段跳过。未登录账号不在正常结论覆盖内。独立余额流水尚未验证，不把候选金额当作已确认退款。</p>'
    body += '<p><a href="findings.csv">异常账单</a> · <a href="accounts.csv">账号明细</a> · <a href="providers.csv">登录账号与时间范围</a> · <a href="summary.json">精确汇总</a></p>'
    if result.get("followthrough"):
        body += '<p><a href="followthrough.json">自动追查结果</a> · <a href="followthrough-evidence.json">Key归属、数量差异、请求号与余额流水证据</a></p>'
        body += '<p><a href="unattributed-bills.csv">上游单边候选账单CSV</a> · <a href="unattributed-local-usage.csv">本站单边计量CSV</a>。上游历史余额流水为管理员接口，普通账号访问结果见证据。现有登录已覆盖本窗口全部已用Key；重新登录不能补出当时未保存的跨站请求号。</p>'
    body += '</details></main>'
    return body


def billing_cache_has_gaps(bills, cache_key, start, end):
    return bool(bills and bills.get("cache_key") == cache_key and bills.get("start") == start and bills.get("end") == end
                and any(p.get("status") != "collected" for p in bills.get("providers", [])))


def plaza_display_outcomes(synced):
    """Report display decisions separately from successful-request coverage."""
    def has_price(value):
        if isinstance(value, dict):
            fields = ('input', 'output', 'cache_read', 'cache_write', 'cache_write_1h', 'cache_write_12h', 'unit_price')
            return any(value.get(k) is not None for k in fields) or any(has_price(v) for v in value.values())
        return isinstance(value, list) and any(has_price(v) for v in value)
    applied = synced.get('applied', [])
    hidden = {r['id'] for r in synced.get('plan', []) if r.get('status') == 'preserved_hidden'}
    changed = {r['id'] for r in applied}
    return {
        'added_models': sorted({r['id'] for r in applied if r.get('method') == 'POST'}),
        'extended_models': sorted({r['id'] for r in applied if r.get('method') == 'PUT'}),
        'preserved_hidden_models': sorted(hidden),
        'unknown_price_models': sorted({r['id'] for r in synced.get('public_after', []) if r['id'] in changed and not has_price(r)}),
        'remaining_models': sorted(set(synced.get('missing_after', [])) - hidden),
        'review_models': sorted({r['id'] for r in synced.get('issues', []) if r.get('id')}),
    }


def autofill_plaza(current, watch, output, skills, *, enabled=False, offline=False):
    """Display-only live action; never trust a checkpoint from an earlier run."""
    if offline or not enabled:
        return watch
    run_id = uuid.uuid4().hex
    result_path = output / 'plaza-autofill.json'
    request = {'current': {'usage': current.get('usage', []), 'suppliers': current.get('suppliers', [])},
               'watch': watch, 'skills': str(skills), 'output': str(result_path), 'run_id': run_id}
    reason = None
    try:
        stage = subprocess.run(['node', str(HERE / 'plaza_auto.mjs'), '--execute'],
            input=daily.dump(request), text=True, capture_output=True, timeout=1800)
        synced = daily.load(result_path) if result_path.is_file() else {}
        if synced.get('run_id') != run_id or not synced.get('finished_at'):
            reason = 'PLAZA_AUTOFILL_NO_COMPLETE_CURRENT_READBACK'
        else:
            watch.setdefault('plaza_before_autofill', watch.get('plaza', {}))
            watch['plaza'] = {'status': 'collected', 'observed_at': synced['finished_at'],
                'url': 'https://xiaohondou.com/api/v1/custom-model-plaza', 'models': synced['public_after']}
            watch['plaza_autofill'] = {'applied_count': len(synced['applied']),
                'before_count': synced['public_before_count'], 'after_count': synced['public_after_count'],
                'missing_models': synced['missing_after'], 'issues': synced['issues'],
                'display_outcomes': plaza_display_outcomes(synced),
                'billing_unchanged': synced['billing_unchanged'], 'finished_at': synced['finished_at']}
        if stage.returncode:
            reason = 'PLAZA_AUTOFILL_EXIT_' + str(stage.returncode)
    except subprocess.TimeoutExpired:
        reason = 'PLAZA_AUTOFILL_TIMEOUT_INSPECT_CHECKPOINT_BEFORE_RETRY'
    except (OSError, ValueError, KeyError, TypeError):
        reason = 'PLAZA_AUTOFILL_INVALID_RESULT'
    if reason:
        watch.setdefault('gaps', []).append({'supplier': '模型广场补录', 'reason': reason})
    atomic_json(output / 'model-watch.json', watch)
    return watch


def execute(args):
    project = Path(args.project_root).expanduser().resolve()
    output = project / "验证产物/Sub2API-每日调度与扣费报告/上游对账"
    output.mkdir(parents=True, exist_ok=True)
    config = daily.load(HERE / "upstreams.json")
    window = analysis_window(args.date, cutoff_hour=getattr(args, "cutoff_hour", 20))
    day = window["date"]
    skills = daily.skills_root(args.skills_root)
    with (output / ".audit.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        current = daily.load(args.local_input) if args.local_input else collect_snapshot(day, output, skills, args.ssh, args.refresh, window=window)
        validate_analysis_window(current, window)
        if args.metadata_input:
            metadata = daily.load(args.metadata_input)
            if metadata.get("source") != "admin-api-and-independent-db-readback":
                raise ValueError("Unverified metadata source")
            suppliers = {str(s["id"]): s for s in current.get("suppliers", [])}
            for sid in metadata["removed_supplier_ids"]:
                suppliers.pop(str(sid), None)
            current = {**current, "suppliers": list(suppliers.values()), "accounts": [dict(a) for a in current["accounts"]],
                       "metadata_as_of": metadata["verified_at"]}
            for a in current["accounts"]:
                if a["id"] in metadata["stopped_account_ids"]:
                    a["supplier_id"], a["schedulable"] = None, False
                if str(a["id"]) in metadata["supplier_reassignments"]:
                    a["supplier_id"] = str(metadata["supplier_reassignments"][str(a["id"])] )
        business = None
        if not args.skip_business and window["hours"] == 24:
            business_result = daily.execute(SimpleNamespace(date=day, refresh=False, input=None,
                output_root=str(project / "验证产物/Sub2API-每日调度与扣费报告"), skills_root=str(skills), ssh=args.ssh))
            business = business_result["report"]
        if config.get('account_scope') == 'enabled_customer_routable':
            scope_input = getattr(args, 'account_scope_input', None)
            if scope_input:
                metadata = daily.load(scope_input)
            elif args.local_input:
                metadata = None
                if any('group_ids' not in a for a in current.get('accounts', [])):
                    raise ValueError('Offline replay needs --account-scope-input; never infer current routing from old bills')
            else:
                stage = subprocess.run(['node', str(HERE / 'account_scope.mjs')],
                    capture_output=True, text=True, timeout=180, env={**os.environ, 'CODEX_SKILLS_ROOT': str(skills)})
                if stage.returncode:
                    raise RuntimeError('Current account scope read failed; ' + stage.stderr.strip()[:300])
                metadata = json.loads(stage.stdout)
            if metadata is not None:
                current = audit_scope.apply_account_metadata(current, metadata)
            current = audit_scope.view(current, config)
        providers, issues = provider_inventory(current, config)
        start, end = current["start"], current["end"]
        window_suffix = "-00-20" if window["hours"] == 20 else ""
        cache = output / (day + window_suffix + "-上游账单.json")
        cache_key = hashlib.sha256(daily.dump({"providers": providers, "start": start, "end": end, "config": config}).encode()).hexdigest()
        source_bills = daily.load(args.bills_input) if args.bills_input else daily.load(cache) if cache.is_file() else None
        retry_unverified = args.retry_unverified or (not args.bills_input and not args.refresh
            and billing_cache_has_gaps(source_bills, cache_key, start, end))
        proof_path=output/day/'followthrough-evidence.json'
        if retry_unverified and not args.retry_unverified and not args.refresh and source_bills and source_bills.get('cache_key')==cache_key and proof_path.is_file():
            try:
                if used_identity_proof_covers_window(current,source_bills,daily.load(proof_path)):retry_unverified=False
            except (ValueError,KeyError,TypeError):pass
        if args.bills_input and not retry_unverified:
            bills = daily.load(args.bills_input)
        elif cache.is_file() and not args.refresh and not retry_unverified and daily.load(cache).get("cache_key") == cache_key:
            bills = daily.load(cache)
        else:
            pending = output / ".upstream-pending.json"
            checkpoint = output / (day + window_suffix + "-采集检查点.jsonl")
            resume = []
            if not args.refresh and source_bills and source_bills.get("start") == start and source_bills.get("end") == end:
                resume.extend([p for p in source_bills["providers"] if p["status"] == "collected"])
            if checkpoint.is_file():
                lines = checkpoint.read_text().splitlines()
                if lines and json.loads(lines[0]).get("cache_key") == cache_key:
                    for line in lines[1:]:
                        try:
                            resume.extend(json.loads(line)["providers"])
                        except (ValueError, KeyError):
                            continue
                else:
                    checkpoint.unlink()
            if not checkpoint.is_file():
                checkpoint.write_text(daily.dump({"cache_key": cache_key}) + chr(10))
            with pending.open("w") as stream, (output / "采集状态.jsonl").open("w") as log:
                p = subprocess.run(["node", str(HERE / "upstream.mjs"), str(checkpoint)], input=daily.dump({"providers": providers, "start": start, "end": end,
                    "login_accounts": config["login_accounts"], "enumerate_exact_vault_accounts": config.get("enumerate_exact_vault_accounts", False), "resume": [p for p in resume if p["origin"] in {s["origin"] for s in providers}]}),
                                   stdout=stream, stderr=log, text=True, timeout=1800, env={**os.environ, "CODEX_SKILLS_ROOT": str(skills)})
            if p.returncode:
                raise RuntimeError("Supplier collector failed; see sanitized collection status")
            bills = daily.load(pending)
            bills["cache_key"] = cache_key
            atomic_json(cache, bills)
            pending.unlink()
            checkpoint.unlink(missing_ok=True)
        validate_bill_window(bills, start, end)
        active_origins = {p["origin"] for p in providers}
        bills = {**bills, "providers": [p for p in bills["providers"] if p["origin"] in active_origins]}
        result = reconcile([current], bills, config)
        # The single entry owns all followthrough; the AI consumes analysis.json only.
        spec = importlib.util.spec_from_file_location("daily_report_fullflow", HERE / "fullflow.py")
        fullflow = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(fullflow)
        followthrough = fullflow.complete_followthrough(project=project, current=current, bills=bills,
            result=result, skills=skills, ssh=args.ssh, output=output / day,
            live=not bool(args.bills_input), evidence_input=getattr(args, "followthrough_input", None))
        updated_bills = followthrough.pop("_updated_bills", None)
        if updated_bills:
            validate_bill_window(updated_bills, start, end)
            result = reconcile([current], updated_bills, config)
        result["followthrough"] = followthrough
        result['conclusions']=billing_conclusions(result)
        price_output=output/day
        components,price_state=pricing.load_components(current,price_output,
            fetch=(lambda:daily.collect_remote(SimpleNamespace(ssh=args.ssh),skills,day,
                audit_only=True,cutoff_hour=window['hours'],audit_prices_only=True)) if not args.local_input else None)
        proof=daily.load(price_output/'followthrough-evidence.json')
        if config.get('account_scope') == 'enabled_customer_routable':
            selected_bills = audit_scope.bills_view(updated_bills or bills, current, proof)
            updated_bills = selected_bills
            result = reconcile([current], selected_bills, config)
            result['followthrough'] = followthrough
        followthrough['metering_risks']=metering.build(current,updated_bills or bills,proof)
        result['conclusions']=billing_conclusions(result)
        atomic_json(price_output/'metering-risks.json',{'version':1,'window':window,'risks':followthrough['metering_risks']})
        daily.csv_write(price_output/'metering-risks.csv',followthrough['metering_risks'])
        comparison=pricing.build(result,current,updated_bills or bills,components,proof)
        followthrough['pricing_comparison']=comparison
        followthrough['pricing_component_evidence']=price_state
        atomic_json(price_output/'pricing-comparison.json',{'version':1,'window':window,'evidence':price_state,'models':comparison})
        atomic_json(price_output/'followthrough.json',followthrough)
        result["inventory_issues"] = issues
        result["window"] = window
        diagnostic = audit_scope.view(current, config)
        errors = stability.analyze(diagnostic, config)
        result.update(stability=errors["stability"], image_specialist=errors["image_specialist"])
        watch_input=getattr(args,'model_watch_input',None)
        watch={}
        if watch_input:
            watch=daily.load(watch_input)
            atomic_json(price_output/'model-watch.json',watch)
        elif not args.bills_input and config.get('model_watch',{}).get('enabled'):
            watch_request={'providers':(updated_bills or bills)['providers'],'identity':proof['identity'],
                'window':proof['window'],'skills':str(skills),'output':str(price_output/'model-watch.json'),
                'actual_bills_only': config.get('pricing_evidence') == 'actual_bills_only',
                'scope_account_ids': [a['id'] for a in current.get('accounts', [])],
                'max_requests':config['model_watch'].get('max_requests_per_day',20)}
            stage=subprocess.run(['node',str(HERE/'model_watch.mjs'),'--execute'],input=daily.dump(watch_request),
                text=True,capture_output=True,timeout=1800)
            if (price_output/'model-watch.json').is_file():
                watch=daily.load(price_output/'model-watch.json')
            if stage.returncode:
                watch.setdefault('gaps',[]).append({'supplier':'目录检查','reason':'MODEL_WATCH_EXIT_'+str(stage.returncode)})
                watch['status']='incomplete'
                atomic_json(price_output/'model-watch.json',watch)
        watch = audit_scope.watch_view(watch, active_origins,
            {a['id'] for a in current.get('accounts', [])} if config.get('account_scope') == 'enabled_customer_routable' else None,
            {g['id'] for g in current.get('groups', [])} if config.get('account_scope') == 'enabled_customer_routable' else None)
        if config.get('pricing_evidence') == 'actual_bills_only':
            watch = audit_scope.bill_only_watch(watch)
        atomic_json(price_output/'model-watch.json',watch)
        watch = autofill_plaza(diagnostic, watch, price_output, skills,
            enabled=config.get('model_watch', {}).get('plaza_autofill', False), offline=bool(args.bills_input))
        historical_window={key:current[key] for key in ('date','start','end')}
        # System detection owns whitespace now. Ignore legacy cached evidence
        # and --refresh-output-quality; neither may trigger another daily scan.
        proof['output_quality']=brief.output_quality.managed_by_system(current)
        atomic_json(price_output/'followthrough-evidence.json',proof)
        pricing_brief=brief.build(diagnostic,updated_bills or bills,proof,components,errors,followthrough['metering_risks'],watch)
        pricing_brief['detection_scope'] = current.get('detection_scope', {})
        preference_path = price_output / 'general-preference-review.json'
        if watch.get('general_preference_inventory'):
            preference = general_preference.build(watch['general_preference_inventory'], diagnostic,
                updated_bills or bills, proof)
            atomic_json(preference_path, preference)
        if preference_path.is_file():
            preference = daily.load(preference_path)
            if preference.get('historical_window') == historical_window:
                preference = brief.model_watch.reconcile_inherited_quotes(preference, watch, diagnostic, components)
                atomic_json(preference_path, preference)
                daily.csv_write(price_output / 'general-preference-review.csv', preference.get('review_rows', []))
                pricing_brief['general_preference_review'] = preference
        pricing_brief['account_capability_review'] = brief.account_capability.load_current(
            price_output / 'account-capability-review.json', pricing_brief['window'])
        result['pricing_brief']=pricing_brief
        dest = output / day
        dest.mkdir(exist_ok=True)
        atomic_json(dest/'pricing-brief.json',pricing_brief)
        atomic_json(dest/'account-capability-review.json',pricing_brief['account_capability_review'])
        atomic_json(dest/'general-price-watch.json',pricing_brief['general_price_watch'])
        daily.csv_write(dest/'general-price-watch.csv',pricing_brief['general_price_watch'].get('results', []))
        atomic_json(dest/'account-review.json',pricing_brief['account_review'])
        daily.csv_write(dest/'account-review.csv',[{k:v for k,v in row.items() if k != 'models'} for row in pricing_brief['account_review']['accounts']])
        daily.csv_write(dest/'account-model-review.csv',pricing_brief['account_review']['account_models'])
        daily.csv_write(dest/'expected-pricing.csv',pricing_brief['expected_pricing_differences'])
        daily.csv_write(dest/'new-models.csv',[{'供应商':r['supplier'],'型号':r['model'],
            '对方分组':r.get('group') or r.get('group_id'),'状态':r['status'],
            '本次真实请求数':len(r.get('checks',[])),'上游实测基础单价':r.get('measured_rates'),
            '本站配置对照':r.get('comparisons'),'首次发现时间':r.get('first_seen')} for r in watch.get('probes',[])])
        daily.csv_write(dest/'model-catalogue.csv',[{'供应商':r['supplier'],'型号':r['model'],
            '对方分组':r.get('group') or r.get('group_id'),'状态':r['status'],
            '发现类别':r.get('novelty'),'已有历史账单':r.get('historical_billed',False),
            '已记录真实请求数':len(r.get('checks',[])),'上游实测基础单价':r.get('measured_rates'),
            '本站配置对照':r.get('comparisons')} for r in watch.get('catalogue_results',[])])
        for name in ("matches", "findings", "providers", "accounts"):
            daily.csv_write(dest / (name + ".csv"), result[name])
        daily.csv_write(dest / "core-errors.csv", errors["error_evidence"])
        daily.csv_write(dest / "image-errors.csv", [row for row in errors["error_evidence"] if row["image"]])
        daily.csv_write(dest / "error-attempts.csv", errors["attempt_evidence"])
        daily.csv_write(dest / 'unattributed-bills.csv',[{'supplier':q['name'],'origin':q['origin'],
            'key_id':q['key_id'],'model':q['model'],'status':q['status'],
            'currency':q['currency'],'expected_cost':None,'overcharge_confirmed':False,'exact_unmatched_bill':False,**bill}
            for q in followthrough.get('quantity_reviews',[]) for bill in q.get('bills',[])])
        daily.csv_write(dest / 'root-causes.csv',[{'supplier':q['name'],'origin':q['origin'],
            'key_id':q['key_id'],'model':q['model'],'net_key_count_difference':q.get('net_key_count_difference'),**row}
            for q in followthrough.get('quantity_reviews',[]) for row in q.get('root_cause_analysis',{}).get('rows',[])])
        daily.csv_write(dest / 'unattributed-local-usage.csv',[{'supplier':q['name'],'origin':q['origin'],
            'key_id':q['key_id'],'model':q['model'],'status':q['status'],'exact_unmatched_request':False,**row}
            for q in followthrough.get('quantity_reviews',[]) if q.get('direction')=='local_only' for row in q.get('local_usage',[])])
        atomic_json(dest / "stability.json", {key: errors[key] for key in ("stability", "image_specialist")})
        atomic_json(dest / "summary.json", {k: v for k, v in result.items() if k not in ("matches", "findings")})
        atomic_json(dest / "findings.json", result["findings"])
        body = dest / "body.html"
        body.write_text(brief.render(pricing_brief), encoding="utf-8")
        candidate = dest / ".index-next.html"
        candidate.unlink(missing_ok=True)
        tool = skills / "html-report/scripts/report.py"
        daily.run_command([sys.executable, str(tool), "render", "--title", brief.REPORT_TITLE, "--body", str(body), "--output", str(candidate), "--kind", "current"])
        candidate.replace(dest / "index.html")
        manifest = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in dest.iterdir() if p.is_file() and p.name != "manifest.json"}
        atomic_json(dest / "manifest.json", manifest)
        for name, digest in manifest.items():
            if hashlib.sha256((dest / name).read_bytes()).hexdigest() != digest:
                raise ValueError("Published artifact integrity failure")
        digest = {"status": "completed_with_coverage_gaps" if result["totals"]["provider_accounts_unverified"] or result["totals"]["matched_api_request_percent"] < 100 else "completed",
                  "report": str(dest / "index.html"), "window": result["window"], "totals": result["totals"], "inventory_issues": issues,
                  "brand_coverage": result["brand_coverage"], "conclusions": result["conclusions"],
                  "stability": {key: value for key, value in errors["stability"].items() if key != "causes"},
                  "image_specialist": {**{key: value for key, value in errors["image_specialist"].items() if key not in ("causes", "by_owner")},
                                       "by_owner": {key: value[:6] for key, value in errors["image_specialist"]["by_owner"].items()}},
                  "followthrough": followthrough,
                  "pricing_brief": pricing_brief,
                  "unverified": [{k: p.get(k) for k in ("name", "origin", "account_ref", "reason", "auth_state")} for p in result["providers"] if p["status"] != "collected"]}
        atomic_json(dest / "analysis.json", digest)
        manifest["analysis.json"] = hashlib.sha256((dest / "analysis.json").read_bytes()).hexdigest()
        atomic_json(dest / "manifest.json", manifest)
        if any(hashlib.sha256((dest / name).read_bytes()).hexdigest() != sha for name, sha in manifest.items()):
            raise ValueError("Final report readback failed")
        return digest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project-root", default=str(daily.ROOT))
    parser.add_argument("--date", help="Beijing analysis date; defaults to today for the 20:00 cutoff")
    parser.add_argument("--cutoff-hour", type=int, choices=(20, 24), default=20, help="Fixed Beijing cutoff (default: today 00:00-20:00; 24 preserves historical full-day replay)")
    parser.add_argument("--skills-root")
    parser.add_argument("--ssh", default="debian@147.135.37.51:22")
    parser.add_argument("--refresh", action="store_true")
    parser.add_argument("--local-input", help="Use a sanitized complete single-day snapshot")
    parser.add_argument("--bills-input", help="Use a sanitized exact-window supplier bill snapshot")
    parser.add_argument('--account-scope-input', help='Verified current production account/group metadata for offline replay')
    parser.add_argument("--skip-business", action="store_true", help="Only reconcile upstream; business report is separate")
    parser.add_argument("--retry-unverified", action="store_true", help="Reuse completed exact-window bills and retry only failed supplier accounts")
    parser.add_argument("--followthrough-input", help="Replay sanitized complete followthrough evidence without external reads")
    parser.add_argument("--metadata-input", help="Apply independently verified current supplier metadata to historical immutable usage")
    parser.add_argument('--model-watch-input', help='Replay a separately timestamped catalogue/plaza/probe snapshot; never charge in offline replay')
    parser.add_argument('--refresh-output-quality', action='store_true', help='Deprecated no-op: whitespace detection is managed by the system, not the daily report')
    result = execute(parser.parse_args())
    # Detailed evidence stays in analysis.json, not a multi-megabyte terminal log.
    print(daily.dump({key: result[key] for key in ('status', 'report', 'window')}))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(daily.dump({"status": "failed", "error_type": type(error).__name__, "message": str(error)}), file=sys.stderr)
        sys.exit(2)
