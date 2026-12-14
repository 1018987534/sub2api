"""Deterministic, evidence-bound core and image failure analysis (no model calls)."""
from collections import Counter, defaultdict
from datetime import datetime
import html
import re
from zoneinfo import ZoneInfo


def canonical(value, namespace="local"):
    if not value:
        return None
    return value if value.startswith(("client:", "local:")) else namespace + ":" + value


def request_groups(data):
    """Only exact IDs scoped to the API key; never join time/token similarity."""
    requests = {}
    for row in data.get("usage", []):
        key = (row.get("api_key_id"), canonical(row.get("request_id")) or ("usage", row["id"]))
        requests.setdefault(key, {"usage": [], "errors": []})["usage"].append(row)
    aliases = {}
    for row in data.get("errors", []):
        if row.get("is_count_tokens"):
            continue
        key_id = row.get("api_key_id")
        client = (key_id, canonical(row.get("client_request_id"), "client"))
        local = (key_id, canonical(row.get("request_id")))
        candidates = [k for k in (client, local) if k[1] is not None]
        key = next((k for k in candidates if k in requests), None)
        if key is None:
            key = next((aliases[k] for k in candidates if k in aliases), None)
        if key is None:
            key = local if local[1] else client if client[1] else ("error", row["id"])
        requests.setdefault(key, {"usage": [], "errors": []})["errors"].append(row)
        for alias in candidates:
            aliases[alias] = key
    return list(requests.values())


def terminal(row):
    return (int(row.get("status_code") or 0) >= 400 or
            row.get("error_type") in {"stream_failed_after_output", "stream_failed", "billing_error", "cyber_policy"} or
            any(e.get("kind") == "stream_failed_after_output" for e in row.get("attempts") or []))


def image_request(request, groups, config):
    explicit = set(config.get("image_group_ids", []))
    for row in request["usage"] + request["errors"]:
        group = groups.get(row.get("group_id"), {})
        if row.get("group_id") in explicit or re.search(r"生图|图像|绘图|image", group.get("name", ""), re.I):
            return True
        if any(re.search(r"gpt-image|(?:^|[-_])image(?:[-_]|$)|dall-e|flux", str(row.get(k) or ""), re.I)
               for k in ("requested_model", "model", "upstream_model")):
            return True
        if row.get("image_count") or row.get("media_type") == "image" or "/images/" in str(row.get("request_path") or ""):
            return True
    return False


def cause(row):
    """Observed proximate cause is not proof of an ultimate code defect."""
    tags = set(row.get("diagnostic_tags") or [])
    owner = str(row.get("error_owner") or "").lower()
    source = str(row.get("error_source") or "").lower()
    phase = str(row.get("error_phase") or "").lower()
    status = int(row.get("status_code") or 0)
    upstream = int(row.get("upstream_status_code") or 0)
    provider = owner in {"provider", "upstream"} or source.startswith("upstream") or upstream >= 400
    platform = owner in {"platform", "internal", "gateway", "server", "sub2api"}

    def result(code, ownership, reason, action, bug="not_established", expected=False):
        return {"code": code, "owner": ownership, "reason": reason, "next_action": action,
                "bug_assessment": bug, "expected_rejection": expected}

    if status == 499 or "CLIENT_CANCELLED" in tags:
        return result("CLIENT_CANCELLED", "client", "客户端取消或连接断开", "核对客户端取消/超时，不把取消直接算成平台故障。", expected=True)
    if "LOCAL_IMAGE_DISABLED" in tags:
        return result("IMAGE_DISABLED", "local", "本站分组禁用生图，准入保护拒绝", "核对该分组的实际生图开关及客户请求；保护拒绝不等于程序Bug。", expected=True)
    if "IMAGE_OUTCOME_UNKNOWN" in tags or row.get("error_type") == "image_outcome_unknown":
        return result("IMAGE_OUTCOME_UNKNOWN", "local", "本站未能确定上次出图结果，幂等保护阻止重复提交", "以原任务号核查上游是否已出图/收费；不要自动重发可能收费的请求。", "needs_causal_trace", expected=True)
    if "LOCAL_INTERNAL_EXCEPTION" in tags and not provider:
        return result("LOCAL_EXCEPTION", "local", "本站内部异常或依赖异常，需同请求栈/依赖状态定位", "只读定位同请求堆栈、数据库/Redis状态，复现后区分代码缺陷与依赖故障。", "suspected")
    if "NO_ELIGIBLE_ACCOUNT" in tags and provider and phase != "routing":
        return result("UPSTREAM_NO_ELIGIBLE_ACCOUNT", "upstream", "上游返回无可用账号/渠道；并非本站候选过滤的证据", "由上游按原请求号核查其渠道容量、模型支持及调度状态；不能把上游原文归为本站调度Bug。", "not_established")
    if "NO_ELIGIBLE_ACCOUNT" in tags or phase == "routing":
        return result("NO_ELIGIBLE_ACCOUNT", "local", "本站路由阶段无可用候选；具体过滤门尚未由历史轨迹证实", "按同请求核对分组、模型/图片尺寸能力、额度、并发、暂停/限流与候选过滤；不能用当前账号状态倒推历史误过滤。", "needs_candidate_trace")
    if "CONCURRENCY_LIMIT" in tags:
        return result("CONCURRENCY_LIMIT", "local" if not provider else "upstream", "并发/队列容量限制", "核对同请求的并发占用、排队时长与释放；只有复现占用泄漏才认定Bug。")
    if "MODEL_UNSUPPORTED" in tags:
        return result("MODEL_UNSUPPORTED", "upstream" if provider else "client", "请求型号不受对应网关/账号支持", "核对当时模型映射、白名单和上游能力，不把已识别无效型号混入平台稳定性失败率。", expected=True)
    if "IMAGE_CAPABILITY_MISMATCH" in tags:
        return result("IMAGE_CAPABILITY_MISMATCH", "upstream" if provider else "local", "图片尺寸/分辨率或生图能力不匹配", "对照原请求尺寸与账号能力、模型映射；若本站错误宣称可用并路由，再作为疑似调度缺陷定位。", "needs_capability_trace", expected=True)
    if "CONTENT_POLICY" in tags or row.get("error_type") == "cyber_policy":
        return result("CONTENT_POLICY", "upstream" if provider else "local", "内容安全策略拒绝", "区分上游安全拦截和本站策略，不重发规避，不当平台程序故障。", expected=True)
    if "QUOTA_EXHAUSTED" in tags:
        return result("QUOTA_EXHAUSTED", "upstream" if provider else "local", "额度/余额不足", "核对对应账号或用户的额度与同步状态；缺额度不自动判代码Bug。", expected=True)
    if "AUTH_REJECTED" in tags or status == 401 or upstream == 401:
        return result("AUTH_REJECTED", "upstream" if provider else "client", "上游鉴权拒绝/过期" if provider else "客户端身份/权限被拒绝", "核对精确账号和错误码；正常刷新失败再定位权限或配置，不泄露凭据。", expected=not provider)
    if status == 403 or upstream == 403:
        return result("ACCESS_DENIED", "upstream" if provider else "client", "上游访问拒绝（403），具体权限/策略原因待核实" if provider else "本站准入/客户端权限拒绝", "核对原请求错误码与权限/安全策略；不能仅凭403认定密钥过期。", expected=not provider)
    if "RATE_LIMIT" in tags or status == 429 or upstream == 429:
        return result("RATE_LIMIT", "upstream" if provider else "local", "上游限流" if provider else "本站限流/容量限制", "核对限制窗口、重试退避及换号轨迹；有记录才判断是否错误重试。")
    if "EMPTY_IMAGE_OUTPUT" in tags:
        return result("EMPTY_IMAGE_OUTPUT", "upstream" if provider else "unknown", "响应未包含完整图片输出", "对照上游终态、内容安全标志和解析路径；没有原终态不能区分上游空图与本站解析Bug。", "needs_response_trace")
    if "TIMEOUT" in tags or row.get("network_error_type") == "timeout":
        return result("TIMEOUT", "upstream" if provider else "local" if platform else "unknown", "请求/上游等待超时", "核对同请求各阶段耗时、上游终态与图片耗时上限；不能把超时本身当Bug。")
    if "STREAM_INCOMPLETE" in tags or row.get("error_type") in {"stream_failed", "stream_failed_after_output"} or any(e.get("kind") == "stream_failed_after_output" for e in row.get("attempts") or []):
        return result("STREAM_INCOMPLETE", "upstream" if provider else "unknown", "响应中断或输出后断流，HTTP200也可能最终失败", "核对上游终止帧、代理连接及本站转发终态；只有同请求证据才能归责。", "needs_stream_trace")
    if "CONNECTION_RESET" in tags or phase == "network":
        return result("NETWORK_FAILURE", "upstream" if provider else "unknown", "连接/网络或TLS/DNS链路失败", "按同请求网络错误类型定位故障段；无链路证据不把所有网络错误归上游或代码。")
    if 400 <= status < 500 and not provider:
        return result("INVALID_REQUEST", "client", "请求参数/权限或业务准入拒绝", "核对实际错误码和参数；将预期拒绝单列，不混作服务器故障。", expected=True)
    if provider and (upstream >= 500 or status >= 500):
        return result("UPSTREAM_HTTP_FAILURE", "upstream", "上游返回服务错误；更深根因尚未给出", "以原请求号、上游状态与尝试链向供应商定位，不直接认定本站Bug。")
    if provider and 400 <= upstream < 500:
        return result("UPSTREAM_REQUEST_REJECTED", "upstream", "上游拒绝请求；具体参数/能力/策略原因尚未定位", "按代表请求读取主机原始错误固定诊断；不能把所有上游400都算客户端错误或本站Bug。", "unverified")
    if platform or phase in {"internal", "billing"}:
        return result("LOCAL_INTERNAL_FAILURE", "local", "本站内部/计费阶段失败，具体异常待日志定位", "按同请求内部日志与堆栈定位；没有复现或因果证据不宣称Bug已确认。", "suspected")
    return result("UNCLASSIFIED", "unknown", "现有结构化日志不足以确认根因", "按代表请求只读核对生产原始错误与阶段日志；不以状态码猜原因。", "unverified")


def analyze(data, config=None):
    config = config or {}
    groups = {r["id"]: r for r in data.get("groups", [])}
    accounts = {r["id"]: r for r in data.get("accounts", [])}
    suppliers = {str(r["id"]): r["name"] for r in data.get("suppliers", [])}
    requests = request_groups(data)
    counts, image_counts, reasons, image_reasons = Counter(), Counter(), {}, {}
    evidence, attempt_evidence = [], []

    def add(target, item, row, outcome):
        account = accounts.get(row.get("account_id"), {})
        sid = account.get("supplier_id")
        key = (item["owner"], item["code"], row.get("requested_model") or row.get("model"), row.get("group_id"), outcome, sid)
        group = target.setdefault(key, {**item, "model": key[2], "group_id": key[3],
            "group": groups.get(key[3], {}).get("name"), "supplier_id": sid, "supplier": suppliers.get(str(sid)),
            "outcome": outcome, "requests": 0, "samples": []})
        group["requests"] += 1
        if len(group["samples"]) < 2:
            group["samples"].append({k: row.get(k) for k in ("id", "request_id", "client_request_id", "created_at", "account_id", "status_code", "upstream_status_code", "error_phase", "error_type", "provider_error_code", "provider_error_type", "diagnostic_tags", "message_sha256", "message_summary", "attempts")})

    for request in requests:
        errors = sorted(request["errors"], key=lambda r: (r.get("created_at") or "", r["id"]))
        finals = [r for r in errors if terminal(r)]
        row = finals[-1] if finals else errors[-1] if errors else None
        item = cause(row) if row else None
        if finals and item["code"] == "CLIENT_CANCELLED":
            outcome = "client_cancelled"
        elif finals and item["expected_rejection"]:
            outcome = "expected_rejection"
        elif finals:
            outcome = "final_failure"
        elif request["usage"] and errors:
            outcome = "recovered"
        elif request["usage"]:
            outcome = "success_observed"
        else:
            outcome = "unconfirmed"
        is_image = image_request(request, groups, config)
        counts[outcome] += 1
        if is_image:
            image_counts[outcome] += 1
        if row:
            add(reasons, item, row, outcome)
            if is_image:
                add(image_reasons, item, row, outcome)
            account = accounts.get(row.get("account_id"), {})
            evidence.append({**{k: row.get(k) for k in ("id", "request_id", "client_request_id", "created_at", "account_id", "api_key_id", "group_id", "model", "requested_model", "status_code", "upstream_status_code", "error_type", "error_phase", "error_owner", "error_source", "provider_error_code", "network_error_type", "diagnostic_tags", "message_sha256", "message_summary", "attempts")},
                **item, "outcome": outcome, "image": is_image, "supplier_id": account.get("supplier_id"),
                "group": groups.get(row.get("group_id"), {}).get("name")})
        seen_attempts = set()
        for error in errors:
            for event in error.get("attempts") or []:
                if event.get("kind") not in {"http_error", "request_error", "stream_error", "stream_failed_after_output", "failover"}:
                    continue
                if event.get("kind") == "failover" and not event.get("upstream_status_code"):
                    continue
                identity = (event.get("at_unix_ms"), event.get("account_id"), event.get("kind"), event.get("upstream_status_code"))
                if identity in seen_attempts:
                    continue
                seen_attempts.add(identity)
                observed = {**error, "diagnostic_tags": event.get("diagnostic_tags") or [],
                    "status_code": event.get("upstream_status_code") or 0,
                    "upstream_status_code": event.get("upstream_status_code"), "error_owner": "provider",
                    "error_source": "upstream_attempt", "error_phase": "upstream", "attempts": [event]}
                attempt_evidence.append({**cause(observed), "request_id": error.get("request_id"),
                    "client_request_id": error.get("client_request_id"), "api_key_id": error.get("api_key_id"),
                    "created_at": error.get("created_at"), "model": error.get("model"), "group_id": error.get("group_id"),
                    "group": groups.get(error.get("group_id"), {}).get("name"), "outcome": outcome, "image": is_image,
                    "attempt": event})

    def summary(histogram, categories, total, records):
        rank = {"final_failure": 0, "unconfirmed": 1, "recovered": 2, "expected_rejection": 3, "client_cancelled": 4}
        ordered = sorted(categories.values(), key=lambda r: (rank.get(r["outcome"], 9), -r["requests"], r["code"], str(r["model"])))
        # Each retained category represents disjoint exact-request groups, not attempts.
        classes = {}
        for entry in ordered:
            key = (entry["code"], entry["owner"], entry["outcome"])
            item = classes.setdefault(key, {k: entry[k] for k in
                ("code", "owner", "outcome", "reason", "next_action", "bug_assessment")})
            item.setdefault("requests", 0)
            item["requests"] += entry["requests"]
            item.setdefault("affected", []).append({k: entry[k] for k in
                ("model", "group_id", "group", "supplier", "requests")})
            if not item.get("samples"):
                item["samples"] = entry["samples"][:1]
        expected_codes = Counter()
        cause_counts = Counter()
        for entry in ordered:
            cause_counts[entry["code"]] += entry["requests"]
            if entry["outcome"] == "expected_rejection":
                expected_codes[entry["code"]] += entry["requests"]
        classifications = {key: histogram.get(key, 0) for key in
            ("final_failure", "recovered", "client_cancelled", "unconfirmed")}
        classifications.update(invalid_request=expected_codes["INVALID_REQUEST"],
            model_unsupported=expected_codes["MODEL_UNSUPPORTED"],
            other_expected_rejection=histogram.get("expected_rejection", 0) -
                expected_codes["INVALID_REQUEST"] - expected_codes["MODEL_UNSUPPORTED"])
        failed_after_output = sum(1 for row in records if row["outcome"] == "final_failure" and
            (row.get("error_type") == "stream_failed_after_output" or
             any(event.get("kind") == "stream_failed_after_output" for event in row.get("attempts") or [])))
        return {"observed_requests": total, "outcomes": dict(histogram), "causes": ordered,
                "request_classification_counts": classifications,
                "error_classes": list(classes.values()), "cause_counts": dict(cause_counts),
                "phase_counts": {"explicit_failure_after_output": failed_after_output,
                    "image_outcome_unknown_protection": cause_counts["IMAGE_OUTCOME_UNKNOWN"],
                    "proof_scope": "Only explicit same-request output-started failure flags; zero does not prove image content or upstream task outcomes."},
                "core_conclusions": ordered[:4], "confirmed_bugs": [],
                "bug_verdict": "未确认程序Bug；疑似项须结合代表请求的因果日志/复现继续定位。",
                "scope": "全部用户，含自用与测试；只看固定时间窗；不等同09:00经营日报排除口径。",
                "exclusion_policy": "重试恢复、客户端取消、已识别无效请求/模型与预期业务拒绝分别列出，不计平台最终失败；HTTP200输出后断流计失败。",
                "coverage": {"core_error_tags_available": data.get("core_errors_version", 0) >= 1,
                             "exact_request_ids_only": True, "candidate_filter_history_verified": False,
                             "root_cause_proof": "结构化字段与主机原错误固定标签；未知错误不猜根因。"}}

    core = summary(counts, reasons, len(requests), evidence)
    images = summary(image_counts, image_reasons, sum(image_counts.values()), [r for r in evidence if r["image"]])
    images["by_owner"] = {owner: [r for r in images["causes"] if r["owner"] == owner] for owner in ("upstream", "local", "client", "unknown")}
    images["selection"] = "显式生图分组/分组名、实际图片型号/端点或图片用量；不以Gemini品牌或允许列表推定正在生图。"
    images["upstream_attempt_causes"] = dict(Counter(e["code"] for e in attempt_evidence if e["image"]))
    images["upstream_attempt_samples"] = [e for e in attempt_evidence if e["image"]][:6]
    return {"stability": core, "image_specialist": images, "error_evidence": evidence, "attempt_evidence": attempt_evidence}


def report_html(core, images):
    esc = lambda value: html.escape(str(value if value is not None else "未记录"))
    owner_names = {"upstream": "上游", "local": "本站", "client": "客户端", "unknown": "归属待定位"}
    outcomes = {"final_failure": "最终失败", "unconfirmed": "结果未确认", "recovered": "重试后恢复", "expected_rejection": "预期拒绝", "client_cancelled": "客户端取消"}
    def time(value):
        return datetime.fromisoformat(value.replace("Z", "+00:00")).astimezone(ZoneInfo("Asia/Shanghai")).strftime("%Y-%m-%d %H:%M:%S") if value else "未记录"
    body = '<section id="stability"><h2>核心错误与稳定性</h2>'
    details = core["request_classification_counts"]
    body += '<p>最终失败' + esc(details["final_failure"]) + '；重试恢复' + esc(details["recovered"]) + '；客户端取消' + esc(details["client_cancelled"]) + '；无效请求' + esc(details["invalid_request"]) + '；模型不支持' + esc(details["model_unsupported"]) + '；其他预期拒绝' + esc(details["other_expected_rejection"]) + '；未确认结果' + esc(details["unconfirmed"]) + '。</p>'
    body += '<details data-report-evidence><summary>全部错误类别与代表因果链</summary>'
    for item in core["error_classes"]:
        sample = item["samples"][0]
        body += '<p><strong>' + esc(item["code"]) + ' / ' + esc(owner_names[item["owner"]]) + ' / ' + esc(outcomes.get(item["outcome"], item["outcome"])) + ' / ' + esc(item["requests"]) + '：</strong>' + esc(item["reason"]) + '。影响' + esc(item["affected"]) + '。代表请求' + esc(sample.get("request_id") or sample.get("client_request_id")) + '，北京时间' + esc(time(sample.get("created_at"))) + '，错误' + esc(sample.get("error_type")) + '，本站/上游状态' + esc(sample.get("status_code")) + '/' + esc(sample.get("upstream_status_code")) + '；链' + esc(sample.get("attempts")) + '。' + esc(item["next_action"]) + '</p>'
    body += '</details>'
    if not core["causes"]:
        body += '<p>该时段未观察到已记录核心错误；不把日志缺失当作绝对无故障。</p>'
    for item in core["core_conclusions"]:
        sample = item["samples"][0]
        body += '<p><strong>' + esc(owner_names[item["owner"]]) + ' / ' + esc(outcomes.get(item["outcome"], item["outcome"])) + '：</strong>' + esc(item["reason"]) + '；影响' + esc(item["model"]) + '，分组' + esc(item["group"]) + '，供应商' + esc(item.get("supplier")) + '。' + esc(item["next_action"]) + '</p>'
        body += '<p>代表错误#' + esc(sample["id"]) + '，请求' + esc(sample.get("request_id") or sample.get("client_request_id")) + '，北京时间' + esc(time(sample.get("created_at"))) + '，错误' + esc(sample.get("error_type")) + '，本站/上游状态' + esc(sample.get("status_code")) + '/' + esc(sample.get("upstream_status_code")) + '。</p>'
    body += '<p>' + esc(core["bug_verdict"]) + '</p><details data-report-evidence><summary>稳定性计数及排除口径</summary><p>' + esc(core["outcomes"]) + '</p><p>' + esc(core["exclusion_policy"]) + '</p></details></section>'
    body += '<section id="image-specialist"><h2>生图分组调度专项</h2>'
    body += '<p>明确标记出图后失败' + esc(images["phase_counts"]["explicit_failure_after_output"]) + '；图片结果未知幂等保护' + esc(images["phase_counts"]["image_outcome_unknown_protection"]) + '。仅代表已记录信号，不证明上游已出图或未收费；不自动重发。</p>'
    for owner in ("upstream", "local", "client", "unknown"):
        items = images["by_owner"][owner]
        body += '<h3>' + esc(owner_names[owner]) + '</h3>'
        if not items:
            body += '<p>该时段未观察到可归入此类的生图错误。</p>'
        for item in items[:3]:
            sample = item["samples"][0]
            body += '<p><strong>' + esc(item["model"]) + ' / ' + esc(item["group"]) + ' / ' + esc(item.get("supplier")) + '：</strong>' + esc(item["reason"]) + '（' + esc(outcomes.get(item["outcome"], item["outcome"])) + '）。' + esc(item["next_action"]) + '</p>'
            body += '<p>代表错误#' + esc(sample["id"]) + '，请求' + esc(sample.get("request_id") or sample.get("client_request_id")) + '，北京时间' + esc(time(sample.get("created_at"))) + '，本站/上游状态' + esc(sample.get("status_code")) + '/' + esc(sample.get("upstream_status_code")) + '。</p>'
    if images["upstream_attempt_causes"]:
        body += '<details data-report-evidence><summary>生图请求中已观察到的上游失败/换号事件</summary><p>' + esc(images["upstream_attempt_causes"]) + '。事件数不代表实际HTTP调用数，与最终失败请求数分开；恢复后的失败事件仍保留。</p></details>'
    body += '<p>' + esc(images["bug_verdict"]) + '</p><p><a href="core-errors.csv">完整核心错误与归因</a> · <a href="image-errors.csv">生图错误明细</a> · <a href="stability.json">稳定性完整结论</a></p></section>'
    return body
