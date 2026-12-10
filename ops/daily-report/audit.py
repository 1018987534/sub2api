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
from types import SimpleNamespace
from urllib.parse import urlsplit
from zoneinfo import ZoneInfo

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("daily_report", HERE / "run.py")
daily = importlib.util.module_from_spec(spec)
spec.loader.exec_module(daily)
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
        if result[url]["supplier_id"] != sid:
            issues.append({"code": "SUPPLIER_ASSOCIATION_MISMATCH", "account_id": a["id"],
                           "origin": url, "registered_supplier_id": sid,
                           "gateway_supplier_id": result[url]["supplier_id"]})
        result[url]["local_account_ids"].append(a["id"])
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
                  "request_id": r.get("request_id"), "model": r.get("model"), "actual_cost": r.get("actual_cost")}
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
                    findings.append({**common, "code": "COMPONENT_SUM_MISMATCH", "component_sum": total})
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
            findings.append({**common, "code": "FREE_TIER_SURCHARGE_CANDIDATE", "expected_free_tier": expected_free,
                             "difference": excess, "evidence": rule["evidence"], "historical_policy_verified": False})
    return findings


def reconcile(snapshots, bills, config):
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
    matched_local, covered_accounts = set(), set()
    for p in bills["providers"]:
        summary = {k: p.get(k) for k in ("name", "origin", "supplier_id", "account_ref", "adapter", "status", "reason", "session_action", "currency")}
        summary.update(bills=len(p.get("rows", [])), matched=0, ambiguous=0, unmatched=0,
                       actual_cost=sum((daily.dec(r.get("actual_cost")) for r in p.get("rows", [])), ZERO),
                       balance_ledger_verified=False)
        if p["status"] == "collected":
            covered_accounts.update(p.get("local_account_ids", []))
            findings.extend(price_findings(p, config))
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
    totals = {"all_local_usage_rows": len(usage), "all_local_error_rows": len(errors), "api_key_usage_rows": len(api_usage),
              "local_requests_with_bill_match": len(matched_local), "matched_api_request_percent": (Decimal(len(matched_local)) * 100 / len(api_usage) if api_usage else ZERO),
              "provider_accounts_collected": sum(p["status"] == "collected" for p in summaries), "provider_accounts_unverified": sum(p["status"] != "collected" for p in summaries),
              "bill_rows": len(matches), "findings_by_code": dict(Counter(r["code"] for r in findings)),
              "scope": "所有用户和分组，含自用、测试；OAuth账号及未暴露独立账单的渠道保留覆盖缺口",
              "balance_ledger_verified": False}
    totals["local_daily"] = [{"date": d["date"], "start": d["start"], "end": d["end"], "usage_rows": len(d["usage"]),
                              "error_rows": len(d["errors"]), "customer_charge_coins": sum((daily.dec(r.get("actual_cost")) for r in d["usage"]), ZERO)} for d in snapshots]
    amounts = defaultdict(lambda: {"rows": 0, "difference": ZERO})
    for f in findings:
        if f.get("difference") is not None:
            item = amounts[(f["origin"], f["code"])]
            item["rows"] += 1
            item["difference"] += daily.dec(f["difference"])
    totals["financial_findings"] = [{"origin": key[0], "code": key[1], **value, "unit": "supplier_credits"} for key, value in amounts.items()]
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
            amounts[p["currency"]] += p["actual_cost"]
        coverage.append({"supplier_id": sid, "name": name, "gateways": len({p["origin"] for p in entries}),
                         "login_accounts_collected": len(verified), "unverified_items": len(gaps),
                         "bill_rows": sum(p["bills"] for p in entries), "matched": sum(p["matched"] for p in entries),
                         "status": "部分覆盖" if verified and gaps else "已取账单" if verified else "未核实",
                         "reasons": sorted({p.get("reason") or "UNKNOWN" for p in gaps}), "amounts": dict(amounts)})
    blockers = []
    human_reasons = {"HUMAN_AUTH_REQUIRED", "HUMAN_AUTH_OR_FORBIDDEN", "CREDENTIAL_MISSING", "CREDENTIAL_AMBIGUOUS", "CREDENTIAL_REJECTED", "EXACT_ACCOUNT_CREDENTIAL_MISSING"}
    for p in coverage:
        if set(p["reasons"]) & human_reasons:
            blockers.append({"id": "auth-" + str(p["supplier_id"]), "kind": "identity", "name": p["name"],
                             "action": "在该上游完成本人验证，或确认精确登录账号与有效凭据", "evidence": "、".join(p["reasons"]),
                             "resume": "身份验证通过后加密保存会话，仅补采该来源缺失账单"})
    if totals["historical_request_id_gap"]:
        blockers.append({"id": "confirm-request-id", "kind": "authorization", "name": "未来逐笔关联",
                         "action": "确认是否允许为保留的上游账号配置实际响应头名，保存后续上游请求号",
                         "evidence": "历史请求号保存数为0；当前授权仅只读核账与已指明的供应商范围调整",
                         "resume": "获准后核实各网关响应头并配置，新请求按原样本验收；历史缺口仍明确保留"})
    return {"version": 1, "totals": totals, "brand_coverage": coverage, "blockers": blockers, "providers": summaries, "matches": matches, "findings": findings}


def atomic_json(path, value):
    path = Path(path)
    temp = path.with_name(path.name + ".next")
    temp.write_text(daily.dump(value), encoding="utf-8")
    temp.replace(path)


def collect_snapshot(day, output, skills, ssh, refresh=False):
    path = output / ("本站-" + day + ".json.gz")
    today = datetime.now(TZ).date().isoformat()
    if path.is_file() and not refresh:
        data = daily.load(path)
        age = (datetime.now(TZ) - stamp(data["collected_at"])).total_seconds()
        completed = stamp(data["end"]) - stamp(data["start"]) == timedelta(days=1)
        if (day < today and completed) or (day == today and age < 900):
            return data
    data = daily.collect_remote(SimpleNamespace(ssh=ssh), skills, day, through_now=day == today, audit_only=True)
    temp = path.with_suffix(".next")
    temp.write_bytes(gzip.compress(daily.dump(data).encode(), mtime=0))
    temp.replace(path)
    return data


def report_html(result, dates, business):
    esc = daily.esc
    totals = result["totals"]
    collected = [p for p in result["providers"] if p["status"] == "collected"]
    failed = [p for p in result["providers"] if p["status"] != "collected"]
    rows = [{"上游": p["name"], "网关数": p["gateways"], "状态": p["status"], "账单笔数": p["bill_rows"],
             "唯一关联": p["matched"], "金额与单位": " / ".join(str(v) + " " + k for k, v in p["amounts"].items()) or "未核实",
             "覆盖缺口": "、".join(p["reasons"])} for p in result["brand_coverage"]]
    highlighted = [{"异常": code, "数量": count} for code, count in totals["findings_by_code"].items()]
    body = '<header class="masthead"><h1>每日上游扣费对账</h1><p class="lede">' + esc(dates[0]) + ' 至 ' + esc(dates[1]) + '</p></header>'
    state = "blocked" if result["blockers"] else "completed"
    body += '<main class="report-content" data-report-layout="task" data-report-state="' + state + '" data-report-run="' + esc(dates[1]) + '">'
    body += '<section id="task-summary"><h2>任务说明</h2><p>每天北京时间20:00运行。当天账单截至采集时刻，另补核前一天完整请求；20点后请求在下一次补核。全部请求含自用与测试。本站估算成本、供应商计费记录、独立余额流水分别记录，不跨币种相加。</p></section>'
    body += '<section id="task-completed" data-report-scope="current-run"><h2>完成了什么</h2><ol><li><strong>请求与覆盖：</strong>本站用量 ' + str(totals["all_local_usage_rows"]) + ' 笔，上游API Key用量 ' + str(totals["api_key_usage_rows"]) + ' 笔；取到 ' + str(totals["bill_rows"]) + ' 笔账单，唯一关联本站用量 ' + str(totals["local_requests_with_bill_match"]) + ' 笔。请求匹配覆盖率 ' + format(totals["matched_api_request_percent"], '.2f') + '%。能登录、能取账单与完成逐笔验证分别统计。</li>'
    body += '<li><strong>供应商结果：</strong>' + str(len(collected)) + ' 个登录账号已取账单，' + str(len(failed)) + ' 项未核实。' + daily.table(rows) + '</li>'
    body += '<li><strong>异常线索：</strong>' + (daily.table(highlighted) if highlighted else '未命中已配置规则。') + '<p>多条计费、模型/Token差异和免费加速加价均须结合关联证据判断。普通档价只取同模型、相同长上下文的实样；缺样本不统一除倍数。独立余额流水未验证，不将账单费用字段冒充余额扣款证明。</p></li>'
    body += '<li><strong>处理办法：</strong>精确匹配后逐项复算，未匹配和歧义保留明细；上游会话由脚本验证身份、续期或重新登录并加密复用。登录账号歧义需先确定精确账号；本人认证门由账号本人完成。异常证据供供应商核查，脚本不自动改价或退款。'
    if totals["historical_request_id_gap"]:
        body += '<p><strong>请求关联限制：</strong>' + esc(totals["historical_request_id_gap"]) + '</p>'
    body += '</li>'
    body += '<li><strong>完整明细：</strong><a href="matches.csv">逐笔关联</a> · <a href="findings.csv">全部异常</a> · <a href="providers.csv">覆盖与失败原因</a> · <a href="summary.json">精确汇总</a>'
    if business:
        body += ' · <a href="' + esc(os.path.relpath(business, dates[2])) + '">经营调度日报</a>'
    remaining, assistance = '<p>无</p>', '<p>无</p>'
    if result["blockers"]:
        remaining = '<ol>' + ''.join('<li data-report-needs="' + esc(b["id"]) + '">' + esc(b["name"]) + '：' + esc(b["resume"]) + '。</li>' for b in result["blockers"]) + '</ol>'
        assistance = '<ol>' + ''.join('<li id="' + esc(b["id"]) + '" data-report-blocker-kind="' + b["kind"] + '"><span data-report-blocker-who>账号本人</span>：<span data-report-blocker-action>' + esc(b["action"]) + '</span>。<span data-report-blocker-evidence>' + esc(b["evidence"]) + '</span>。<span data-report-blocker-resume>' + esc(b["resume"]) + '</span>。</li>' for b in result["blockers"]) + '</ol>'
    body += '</li></ol></section><section id="task-remaining"><h2>还差什么</h2>' + remaining + '</section><section id="task-assistance"><h2>是否需要人工协助或者确认点</h2>' + assistance + '</section></main>'
    return body


def execute(args):
    project = Path(args.project_root).expanduser().resolve()
    output = project / "验证产物/Sub2API-每日调度与扣费报告/上游对账"
    output.mkdir(parents=True, exist_ok=True)
    config = daily.load(HERE / "upstreams.json")
    day = args.date or datetime.now(TZ).date().isoformat()
    previous = (datetime.fromisoformat(day).date() - timedelta(days=1)).isoformat()
    skills = daily.skills_root(args.skills_root)
    with (output / ".audit.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        current = daily.load(args.local_input) if args.local_input else collect_snapshot(day, output, skills, args.ssh, args.refresh)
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
        old_path = project / "验证产物/Sub2API-每日调度与扣费报告" / previous / "snapshot.json.gz"
        business = None
        if not args.skip_business:
            business_result = daily.execute(SimpleNamespace(date=previous, refresh=False, input=str(old_path) if old_path.is_file() else None,
                output_root=str(project / "验证产物/Sub2API-每日调度与扣费报告"), skills_root=str(skills), ssh=args.ssh))
            business = business_result["report"]
        old = daily.load(old_path) if old_path.is_file() else collect_snapshot(previous, output, skills, args.ssh, args.refresh)
        validate_snapshot(current)
        validate_snapshot(old)
        if current["date"] != day or old["date"] != previous or stamp(old["end"]) != stamp(current["start"]):
            raise ValueError("Current and previous windows do not form contiguous dates")
        # Metadata is current; historical usage bytes and dates remain unchanged.
        old = {**old, "accounts": current["accounts"], "suppliers": current.get("suppliers", [])}
        providers, issues = provider_inventory(current, config)
        start, end = old["start"], current["end"]
        cache = output / (day + "-上游账单.json")
        cache_key = hashlib.sha256(daily.dump({"providers": providers, "start": start, "end": end, "config": config}).encode()).hexdigest()
        source_bills = daily.load(args.bills_input) if args.bills_input else daily.load(cache) if cache.is_file() else None
        if args.bills_input and not args.retry_unverified:
            bills = daily.load(args.bills_input)
        elif cache.is_file() and not args.refresh and not args.retry_unverified and daily.load(cache).get("cache_key") == cache_key:
            bills = daily.load(cache)
        else:
            pending = output / ".upstream-pending.json"
            checkpoint = output / (day + "-采集检查点.jsonl")
            resume = []
            if args.retry_unverified and source_bills and source_bills.get("start") == start and source_bills.get("end") == end:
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
                    "login_accounts": config["login_accounts"], "enumerate_exact_vault_accounts": config.get("enumerate_exact_vault_accounts", False), "resume": resume}),
                                   stdout=stream, stderr=log, text=True, timeout=1800, env={**os.environ, "CODEX_SKILLS_ROOT": str(skills)})
            if p.returncode:
                raise RuntimeError("Supplier collector failed; see sanitized collection status")
            bills = daily.load(pending)
            bills["cache_key"] = cache_key
            atomic_json(cache, bills)
            pending.unlink()
            checkpoint.unlink(missing_ok=True)
        if bills.get("start") != start or bills.get("end") != end:
            raise ValueError("Supplier bill window does not match local snapshots")
        active_origins = {p["origin"] for p in providers}
        bills = {**bills, "providers": [p for p in bills["providers"] if p["origin"] in active_origins]}
        result = reconcile([old, current], bills, config)
        result["inventory_issues"] = issues
        result["window"] = {"start": start, "end": end, "timezone": "Asia/Shanghai", "current_day_complete": current.get("window_kind") != "partial"}
        dest = output / day
        dest.mkdir(exist_ok=True)
        for name in ("matches", "findings", "providers"):
            daily.csv_write(dest / (name + ".csv"), result[name])
        atomic_json(dest / "summary.json", {k: v for k, v in result.items() if k not in ("matches", "findings")})
        atomic_json(dest / "findings.json", result["findings"])
        body = dest / "body.html"
        body.write_text(report_html(result, [previous, day, str(dest)], business), encoding="utf-8")
        candidate = dest / ".index-next.html"
        candidate.unlink(missing_ok=True)
        tool = skills / "html-report/scripts/report.py"
        daily.run_command([sys.executable, str(tool), "render", "--title", "每日上游扣费对账", "--body", str(body), "--output", str(candidate), "--kind", "report"])
        daily.run_command([sys.executable, str(tool), "check", str(candidate)])
        candidate.replace(dest / "index.html")
        manifest = {p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in dest.iterdir() if p.is_file() and p.name != "manifest.json"}
        atomic_json(dest / "manifest.json", manifest)
        for name, digest in manifest.items():
            if hashlib.sha256((dest / name).read_bytes()).hexdigest() != digest:
                raise ValueError("Published artifact integrity failure")
        digest = {"status": "completed_with_coverage_gaps" if result["totals"]["provider_accounts_unverified"] or result["totals"]["matched_api_request_percent"] < 100 else "completed",
                  "report": str(dest / "index.html"), "window": result["window"], "totals": result["totals"], "inventory_issues": issues,
                  "brand_coverage": result["brand_coverage"],
                  "unverified": [{k: p.get(k) for k in ("name", "origin", "reason")} for p in result["providers"] if p["status"] != "collected"]}
        atomic_json(dest / "analysis.json", digest)
        manifest["analysis.json"] = hashlib.sha256((dest / "analysis.json").read_bytes()).hexdigest()
        atomic_json(dest / "manifest.json", manifest)
        if any(hashlib.sha256((dest / name).read_bytes()).hexdigest() != sha for name, sha in manifest.items()):
            raise ValueError("Final report readback failed")
        return digest


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--project-root", default=str(daily.ROOT))
    parser.add_argument("--date")
    parser.add_argument("--skills-root")
    parser.add_argument("--ssh", default="debian@147.135.37.51:22")
    parser.add_argument("--refresh", action="store_true")
    parser.add_argument("--local-input", help="Use a sanitized current-day snapshot")
    parser.add_argument("--bills-input", help="Use a sanitized exact-window supplier bill snapshot")
    parser.add_argument("--skip-business", action="store_true", help="Only reconcile upstream; business report is separate")
    parser.add_argument("--retry-unverified", action="store_true", help="Reuse completed exact-window bills and retry only failed supplier accounts")
    parser.add_argument("--metadata-input", help="Apply independently verified current supplier metadata to historical immutable usage")
    print(daily.dump(execute(parser.parse_args())))


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(daily.dump({"status": "failed", "error_type": type(error).__name__, "message": str(error)}), file=sys.stderr)
        sys.exit(2)
