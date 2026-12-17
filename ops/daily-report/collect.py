#!/usr/bin/env python3
"""Credential-free projections; runs over pinned SSH, with read-only SQL only."""
import argparse
import base64
from datetime import date, datetime, time, timedelta, timezone
from decimal import Decimal
import hashlib
import gzip
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys
from urllib.request import urlopen
from urllib.parse import urlsplit
from zoneinfo import ZoneInfo

VERSION = 1
USAGE_FIELDS = """id user_id api_key_id account_id request_id upstream_request_id model requested_model
upstream_model upstream_response_model upstream_model_mismatch channel_id group_id
model_mapping_chain billing_tier billing_mode service_tier reasoning_effort billing_type
subscription_id input_tokens output_tokens cache_creation_tokens cache_read_tokens
cache_creation_5m_tokens cache_creation_1h_tokens cache_creation_30m_tokens cache_creation_12h_tokens
image_input_tokens image_output_tokens image_input_cost image_output_cost input_cost
output_cost cache_creation_cost cache_read_cost total_cost actual_cost rate_multiplier
account_rate_multiplier account_stats_cost long_context_billing_applied image_count image_size
image_input_size image_output_size image_size_breakdown media_type video_count video_resolution
video_duration_seconds duration_ms first_token_ms created_at instance_id ingress_node_id""".split()
ERROR_FIELDS = """id request_id client_request_id user_id api_key_id account_id group_id model requested_model
upstream_model error_phase error_type severity status_code upstream_status_code
is_business_limited error_source error_owner provider_error_code provider_error_type
network_error_type duration_ms time_to_first_token_ms auth_latency_ms routing_latency_ms
upstream_latency_ms response_latency_ms is_count_tokens resolved created_at""".split()
ERROR_FIELDS += ["request_path"]
GROUP_FIELDS = """id name platform status deleted_at created_at updated_at rate_multiplier
model_pricing model_allowlist long_context_pricing_enabled fallback_group_id
image_price_1k image_price_2k image_price_4k image_count_billing image_rate_independent
image_rate_multiplier video_rate_independent video_rate_multiplier video_price_480p
video_price_720p video_price_1080p video_model_prices audio_realtime_price_per_min
audio_tts_price_per_million_chars audio_stt_price_per_hour search_price_per_1k
web_search_price_per_call peak_rate_enabled peak_start peak_end peak_rate_multiplier""".split()
GROUP_FIELDS += ["allow_image_generation"]
PRICE_FIELDS = """id channel_id platform models billing_mode input_price output_price
cache_write_price cache_read_price cache_write_1h_price cache_write_12h_price
image_input_price image_output_price per_request_price time_pricing fast_multiplier
flex_multiplier ultrafast_multiplier reasoning_effort_multipliers created_at updated_at""".split()
INTERVAL_FIELDS = """id pricing_id min_tokens max_tokens tier_label input_price output_price
cache_write_price cache_read_price cache_write_1h_price cache_write_12h_price
input_multiplier output_multiplier cache_write_multiplier cache_read_multiplier
per_request_price sort_order created_at updated_at""".split()
ATTEMPT_FIELDS = "at_unix_ms account_id kind upstream_status_code stage scope dropped_earlier_attempts".split()

# Evaluate full text on the production host; only these fixed labels leave it.
DIAGNOSTIC_PATTERNS = {
    "MODEL_UNSUPPORTED": r"model.{0,80}(not found|not supported|does not exist)|unsupported.{0,20}model|模型.{0,30}(不存在|不支持)",
    "AUTH_REJECTED": r"unauthori[sz]ed|invalid.{0,12}(api.?key|token)|token.{0,15}expired|authentication.{0,15}fail|鉴权|认证失败",
    "RATE_LIMIT": r"rate.?limit|too many requests|限流|频率限制",
    "QUOTA_EXHAUSTED": r"insufficient.{0,20}(balance|credit|quota)|quota.{0,15}(exceed|exhaust)|余额不足|额度.{0,10}(不足|耗尽)",
    "TIMEOUT": r"timed? ?out|deadline exceeded|超时",
    "CONNECTION_RESET": r"connection reset|broken pipe|unexpected eof|connection refused|tls handshake|no such host|network is unreachable",
    "STREAM_INCOMPLETE": r"stream.{0,30}(failed|incomplete|closed)|incomplete.{0,20}(stream|response)|断流",
    "EMPTY_IMAGE_OUTPUT": r"no.{0,15}image.{0,20}(output|return|generat)|empty.{0,20}image|未返回.{0,10}图|没有.{0,10}图",
    "CONTENT_POLICY": r"content.?policy|safety.{0,20}(block|filter)|moderation|responsible.?ai|内容.{0,10}(拦截|安全)|blocked.{0,15}safety",
    "IMAGE_CAPABILITY_MISMATCH": r"image.{0,35}(not supported|unsupported|disabled)|unsupported.{0,25}(size|resolution|aspect)|size.{0,20}(invalid|unsupported)|尺寸.{0,10}(不支持|错误)",
    "LOCAL_IMAGE_DISABLED": r"image generation.{0,20}disabled.{0,15}group|batch image.{0,20}disabled.{0,15}group|该分组.{0,15}生图",
    "NO_ELIGIBLE_ACCOUNT": r"no.{0,25}(available|eligible|schedulable|compatible).{0,15}(account|channel)|no available accounts|无可用.{0,10}(账号|账户|渠道)",
    "CONCURRENCY_LIMIT": r"concurren|queue.{0,15}(full|limit|timeout)|并发|排队.{0,10}(超时|满)",
    "IMAGE_OUTCOME_UNKNOWN": r"image_outcome_unknown|previous image request may have run|no new generation was started",
    "CLIENT_CANCELLED": r"client.{0,15}(cancel|disconnect)|context canceled|context cancelled|客户端.{0,10}(取消|断开)",
    "LOCAL_INTERNAL_EXCEPTION": r"panic:|runtime error:|nil pointer|deadlock detected|sqlstate|connection pool.{0,15}exhaust|redis.{0,20}(fail|error|timeout)",
}


def diagnostic_tags(text):
    return sorted(tag for tag, pattern in DIAGNOSTIC_PATTERNS.items() if re.search(pattern, text, re.I))


def pricing_context_queries(columns, where):
    """Read already persisted cost observations, never trigger provider probes."""
    queries = []
    if "extra" in columns.get("accounts", ()):
        numeric = "group_rate_multiplier user_rate_multiplier resolved_rate_multiplier effective_rate_multiplier declared_resolved_rate_multiplier rate_conversion_ratio applied_peak_multiplier".split()
        pairs = ",".join(quote(key) + ",t.extra->'upstream_billing_probe'->'data'->" + quote(key) for key in numeric)
        expressions = [
            "t.extra->'upstream_billing_rate_sync_enabled' AS rate_sync_enabled",
            "t.extra->'upstream_billing_probe'->>'status' AS probe_status",
            "t.extra->'upstream_billing_probe'->>'received_at' AS received_at",
            "t.extra->'upstream_billing_probe'->>'fresh_until' AS fresh_until",
            "jsonb_build_object(" + pairs + ") AS upstream_rates",
            "t.extra->'upstream_model_sync'->>'last_success_at' AS model_sync_at",
            "t.extra->'upstream_model_sync'->'added' AS models_added",
        ]
        used = "WHERE t.id IN (SELECT DISTINCT t.account_id FROM usage_logs t " + where + ")"
        queries.append(section("billing_context", "accounts", ["id", "rate_multiplier", "updated_at"], columns, used, expressions=expressions))
    if "error_message" in columns.get("ops_error_logs", ()):
        # Classify locally; provider text and response bodies never leave host.
        parts = ["t." + field for field in ("error_message", "upstream_error_message", "provider_error_code") if field in columns["ops_error_logs"]]
        text = "lower(concat_ws(' '," + ",".join(parts) + "))"
        unsupported = "(coalesce(t.status_code,0) IN (400,404) AND " + text + " ~ '(model[_ -]?(not[_ -]?(found|supported)|unsupported)|unsupported[_ -]?model|model.{0,100}(does not exist|not supported)|模型.{0,40}(不存在|不支持)|不支持.{0,40}模型)') AS unsupported_model"
        queries.append(section("error_diagnostics", "ops_error_logs", ["id"], columns, where, expressions=(unsupported,)))
    return [query for query in queries if query]


def read_context(args, columns, where):
    raw = sql(args.postgres, "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n" + "\n".join(pricing_context_queries(columns, where)) + "\nCOMMIT;")
    context = {"billing_context_version": 1, "pricing_context_at": datetime.now(timezone.utc).isoformat()}
    for line in raw.splitlines():
        item = json.loads(line, parse_float=str)
        context.setdefault(item["section"], []).append(item["row"])
    return context


def execute(args, data=None, timeout=90):
    result = subprocess.run(args, input=data, capture_output=True, text=True, timeout=timeout)
    if result.returncode:
        error = result.stderr.encode()
        # Retain safe error codes and SQLSTATE, never a Docker environment or row.
        state = re.search(r"(?:ERROR:|FATAL:)\s*([^\n]{0,180})", result.stderr)
        detail = state.group(1) if state else None
        if detail and any(word in detail.lower() for word in ("password", "token", "secret")):
            detail = "sensitive server error (redacted)"
        raise RuntimeError(json.dumps({"stage": args[0], "exit_code": result.returncode,
                                      "error": detail, "stderr_bytes": len(error),
                                      "stderr_sha256": hashlib.sha256(error).hexdigest()}))
    return result.stdout


def sql(container, query):
    return execute(["docker", "exec", "-i", "-e",
                    "PGOPTIONS=-c default_transaction_read_only=on -c statement_timeout=30000 -c timezone=UTC -c max_parallel_workers_per_gather=0",
                    container, "sh", "-ec",
                    'exec psql -XqAt -v ON_ERROR_STOP=1 --no-password -U "$POSTGRES_USER" -d sub2api'], query)


def quote(value):
    return "'" + str(value).replace("'", "''") + "'"


def schema_columns(container):
    raw = sql(container, "BEGIN READ ONLY; SELECT json_build_object('table',table_name,'column',column_name) "
              "FROM information_schema.columns WHERE table_schema='public'; COMMIT;")
    tables = {}
    for line in raw.splitlines():
        row = json.loads(line)
        tables.setdefault(row["table"], set()).add(row["column"])
    return tables


def section(name, table, fields, columns, where="", limit=None, expressions=()):
    selected = ["t." + field for field in fields if field in columns.get(table, ())]
    selected.extend(expressions)
    if not selected:
        return None
    bound = " LIMIT " + str(limit) if limit else ""
    return ("SELECT json_build_object('section'," + quote(name) + ", 'row',row_to_json(q)) FROM (SELECT "
            + ",".join(selected) + " FROM " + table + " t " + where + bound + ") q;")


def runtime(app):
    doc = json.loads(execute(["docker", "container", "inspect", app]))[0]
    env = dict(value.split("=", 1) for value in doc.get("Config", {}).get("Env", []) if "=" in value)
    state = doc.get("State", {})
    result = {"container": app, "image_id": doc.get("Image"), "started_at": state.get("StartedAt"),
              "status": state.get("Status"), "health": state.get("Health", {}).get("Status"),
              "instance_id": env.get("INSTANCE_ID"), "role": env.get("INSTANCE_ROLE")}
    result["version"] = execute(["docker", "exec", app, "/app/sub2api", "--version"], timeout=15).strip()
    try:
        with urlopen("http://127.0.0.1:8080/health/ready", timeout=8) as response:
            health = json.load(response)
        result["ready"] = {key: health.get(key) for key in ("status", "instance_id", "instance_role") if key in health}
    except Exception as error:
        result["ready_error"] = type(error).__name__
    # Catalog files are references, not evidence of historical or in-memory rates.
    workdir = doc.get("Config", {}).get("WorkingDir") or "/app"
    pricing_dir = env.get("PRICING_DATA_DIR") or str(PurePosixPath(workdir) / "data")
    paths = [str(PurePosixPath(pricing_dir) / "model_pricing.json")]
    override = env.get("PRICING_OVERRIDE_FILE")
    if override:
        paths.append(override)
    catalogs = []
    for path in paths:
        probe = subprocess.run(["docker", "exec", app, "cat", path], capture_output=True, text=True, timeout=20)
        if probe.returncode:
            catalogs.append({"source": "override" if path == override else "catalog", "available": False})
            continue
        content = json.loads(probe.stdout, parse_float=str)
        models = {}
        if isinstance(content, dict):
            for model, values in content.items():
                if isinstance(values, dict):
                    models[model] = {key: value for key, value in values.items()
                                     if "cost" in key or key in ("mode", "litellm_provider")}
        catalogs.append({"source": "override" if path == override else "catalog", "available": True,
                         "sha256": hashlib.sha256(probe.stdout.encode()).hexdigest(), "models": models})
    return result, catalogs


def read_cost_tier_logs(log_dir, usage, start, end):
    targets = set()
    for row in usage:
        if row.get("account_stats_cost") is None or row.get("account_rate_multiplier") is None:
            continue
        if Decimal(str(row["account_stats_cost"])) * Decimal(str(row["account_rate_multiplier"])) - Decimal(str(row.get("actual_cost") or 0)) <= Decimal("0.00000001"):
            continue
        request = row.get("request_id") or ""
        if request.startswith(("client:", "local:")):
            namespace, value = request.split(":", 1)
            targets.add((namespace, value, row.get("account_id")))
    events, files, rejected = [], [], 0
    if not targets or not log_dir.is_dir():
        return {"events": events, "files": files, "rejected_lines": rejected}
    paths = []
    for path in log_dir.iterdir():
        if not path.is_file() or path.is_symlink():
            continue
        if path.name == "sub2api.log":
            paths.append(path)
        elif path.name.startswith("sub2api-") and path.name.endswith((".log", ".log.gz")):
            # Rotation name is the end of a segment in the application's timezone.
            day = path.name[len("sub2api-"):len("sub2api-") + 10]
            if start.date().isoformat() <= day <= (end + timedelta(days=1)).date().isoformat():
                paths.append(path)
    safe = "request_id client_request_id account_id requested_tier observed_tier billed_tier account_cost_tier policy".split()
    for path in sorted(paths):
        files.append(path.name)
        opener = gzip.open if path.suffix == ".gz" else open
        with opener(path, "rt", encoding="utf-8", errors="replace") as stream:
            for line in stream:
                if "billing.service_tier_resolution" not in line:
                    continue
                try:
                    if line.lstrip().startswith("{"):
                        event = json.loads(line)
                    else:
                        parts = line.rstrip().split(chr(9))
                        event = json.loads(parts[-1])
                        event.update(ts=parts[0], msg=parts[-2])
                    at = event.get("ts") or event.get("time")
                    instant = datetime.fromisoformat(at.replace("Z", "+00:00"))
                    if instant.tzinfo is None:
                        raise ValueError("Log timestamp requires timezone")
                except (ValueError, TypeError, IndexError, AttributeError):
                    rejected += 1
                    continue
                if event.get("msg", event.get("message")) != "billing.service_tier_resolution" or not start <= instant < end:
                    continue
                if not any((namespace, event.get(field), event.get("account_id")) in targets
                           for namespace, field in (("client", "client_request_id"), ("local", "request_id"))):
                    continue
                events.append({**{key: event[key] for key in safe if key in event},
                               "ts": at, "msg": "billing.service_tier_resolution"})
    return {"events": events, "files": files, "rejected_lines": rejected}


def collect_cost_evidence(args, usage, start, end):
    mounts = json.loads(execute(["docker", "inspect", "--format", "{{json .Mounts}}", args.app]))
    data_mount = next((row["Source"] for row in mounts if row.get("Destination") == "/app/data"), None)
    evidence = read_cost_tier_logs(Path(data_mount) / "logs", usage, start, end) if data_mount else {"events": [], "files": [], "rejected_lines": 0}
    return {"version": 1, "date": args.date, "source": "read-only local billing tier logs", **evidence}


def collection_window(args, now=None):
    day = date.fromisoformat(args.date)
    start = datetime.combine(day, time(), ZoneInfo("Asia/Shanghai"))
    cutoff_hour = getattr(args, "cutoff_hour", None)
    if cutoff_hour not in (None, 20, 24):
        raise ValueError("Unsupported daily cutoff")
    end = start + timedelta(hours=cutoff_hour or 24)
    now = now or datetime.now(timezone.utc)
    if end.astimezone(timezone.utc) > now:
        if cutoff_hour is not None or not getattr(args, "through_now", False) or day != now.astimezone(ZoneInfo("Asia/Shanghai")).date():
            raise ValueError("Only a completed day or explicit current-day partial window can be audited")
        end = now.astimezone(ZoneInfo("Asia/Shanghai"))
    return start, end, now


def collect(args):
    start, end, now = collection_window(args)
    cutoff_hour = getattr(args, "cutoff_hour", None)
    columns = schema_columns(args.postgres)
    for table in ("usage_logs", "ops_error_logs", "users", "groups"):
        if table not in columns:
            raise ValueError("Required report table is missing: " + table)
    for table, fields in {"usage_logs": ("request_id", "api_key_id", "actual_cost", "total_cost", "rate_multiplier", "created_at"),
                          "ops_error_logs": ("request_id", "created_at", "error_type")}.items():
        if set(fields) - columns[table]:
            raise ValueError("Required report columns are missing: " + table)
    where = "WHERE t.created_at >= " + quote(start.isoformat()) + " AND t.created_at < " + quote(end.isoformat())
    if getattr(args,'audit_prices_only',False):
        # Historical persisted components only; no current catalog/configuration
        # is substituted for the price actually stored on the original request.
        fields='id account_id group_id model input_tokens output_tokens cache_read_tokens cache_creation_tokens input_cost output_cost cache_read_cost cache_creation_cost total_cost actual_cost rate_multiplier long_context_billing_applied created_at'.split()
        query=section('usage_price_components','usage_logs',fields,columns,where+' ORDER BY t.id',args.max_rows+1)
        raw=sql(args.postgres,"BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET LOCAL lock_timeout='3s';\n"+query+"\nCOMMIT;")
        rows=[json.loads(line,parse_float=str)['row'] for line in raw.splitlines() if line.strip()]
        if len(rows)>args.max_rows:raise ValueError('Price component row limit exceeded')
        return {'date':args.date,'start':start.isoformat(),'end':end.isoformat(),'version':1,
            'observed_at':now.isoformat(),'usage_price_components':rows,
            'coverage':{'sql_read_only':'on','source':'persisted_usage_logs','historical_price_config':False,
                'missing_columns':sorted(set(fields)-columns['usage_logs'])}}
    core_context_only = args.context_only and getattr(args, "core_errors", False)
    if args.context_only and not core_context_only:
        return {"date": args.date, **read_context(args, columns, where)}
    queries = ["BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET LOCAL lock_timeout='3s';",
               "SELECT json_build_object('section','db_snapshot','row',json_build_object("
               "'captured_at',CURRENT_TIMESTAMP,'database',current_database(),'read_only',current_setting('transaction_read_only'),"
               "'usage_count',(SELECT count(*) FROM usage_logs t " + where + "),"
               "'error_count',(SELECT count(*) FROM ops_error_logs t " + where + ")));" ]
    specs = [
        ("users", "users", "id username status role created_at deleted_at".split(), "WHERE t.created_at < " + quote(end.isoformat()), ()),
        ("groups", "groups", GROUP_FIELDS, "", ()),
        ("accounts", "accounts", "id name platform type status schedulable concurrency priority rate_multiplier rate_limit_reset_at overload_until temp_unschedulable_until expires_at deleted_at updated_at".split(), "", ()),
        ("suppliers", "manual_upstream_suppliers", "id name base_url gateway_urls merged_into_id".split(), "", ()),
        ("account_groups", "account_groups", ["account_id", "group_id", "priority"], "", ()),
        ("channels", "channels", "id name status billing_model_source restrict_models model_mapping updated_at".split(), "", ()),
        ("channel_groups", "channel_groups", ["channel_id", "group_id"], "", ()),
        ("prices", "channel_model_pricing", PRICE_FIELDS, "", ()),
        ("intervals", "channel_pricing_intervals", INTERVAL_FIELDS, "", ()),
        ("usage", "usage_logs", USAGE_FIELDS, where + " ORDER BY t.created_at,t.id", ()),
    ]
    if "credentials" in columns.get("accounts", ()):
        expr = "CASE WHEN jsonb_typeof(t.credentials->'model_mapping')='object' THEN (SELECT jsonb_agg(k) FROM jsonb_object_keys(t.credentials->'model_mapping') k) END AS configured_models"
        supplier = "coalesce(t.extra->>'manual_supplier_id',t.extra->>'upstream_supplier_id') AS supplier_id" if "extra" in columns["accounts"] else "NULL AS supplier_id"
        name, table, fields, filt, _ = specs[2]
        origin = "coalesce(t.credentials->>'base_url',t.credentials->>'api_base') AS base_origin"
        specs[2] = (name, table, fields, filt, (expr, supplier, origin))
    if getattr(args, "audit_only", False):
        retained = {"accounts", "groups", "suppliers", "usage"}
        specs = [entry for entry in specs if entry[0] in retained]
        fields = set("id user_id api_key_id account_id request_id upstream_request_id created_at model requested_model upstream_model upstream_response_model upstream_model_mismatch model_mapping_chain service_tier input_tokens output_tokens cache_creation_tokens cache_read_tokens actual_cost total_cost rate_multiplier account_stats_cost account_rate_multiplier group_id image_count media_type duration_ms first_token_ms".split())
        specs = [(name, table, [field for field in selected if name != "usage" or field in fields], filt, expressions)
                 for name, table, selected, filt, expressions in specs]
        account_filter = "WHERE t.id IN (SELECT DISTINCT t.account_id FROM usage_logs t " + where + ") OR t.id IN (SELECT DISTINCT t.account_id FROM ops_error_logs t " + where + ") OR (t.type='apikey' AND t.deleted_at IS NULL)"
        specs = [(name, table, selected, account_filter if name == "accounts" else filt, expressions)
                 for name, table, selected, filt, expressions in specs]
    attempts = ()
    if "upstream_errors" in columns["ops_error_logs"]:
        pairs = ",".join(quote(field) + ", e->" + quote(field) for field in ATTEMPT_FIELDS)
        attempts = ("(SELECT jsonb_agg(jsonb_build_object(" + pairs + ")) FROM jsonb_array_elements(CASE WHEN jsonb_typeof(t.upstream_errors::jsonb)='array' THEN t.upstream_errors::jsonb ELSE '[]'::jsonb END) e) AS attempts",)
    specs.append(("errors", "ops_error_logs", ERROR_FIELDS, where + " ORDER BY t.created_at,t.id", attempts))
    if getattr(args, "core_errors", False):
        source_fields = [field for field in ("error_message", "upstream_error_message") if field in columns["ops_error_logs"]]
        expressions = tuple("t." + field for field in source_fields)
        if "upstream_errors" in columns["ops_error_logs"]:
            expressions += ("t.upstream_errors AS raw_attempts",)
        specs.append(("core_error_messages", "ops_error_logs", ["id"], where + " ORDER BY t.created_at,t.id", expressions))
    if core_context_only:
        specs = [entry for entry in specs if entry[0] in {"errors", "core_error_messages"}]
    for name, table, fields, filt, expressions in specs:
        query = section(name, table, fields, columns, filt,
                        args.max_rows + 1 if name in ("usage", "errors") else None, expressions)
        if query:
            queries.append(query)
    if not getattr(args, "audit_only", False):
        queries.extend(pricing_context_queries(columns, where))
    queries.append("COMMIT;")
    raw = sql(args.postgres, "\n".join(queries))
    data = {name: [] for name, *_ in specs}
    for line in raw.splitlines():
        item = json.loads(line, parse_float=str)
        data.setdefault(item["section"], []).append(item["row"])
    if getattr(args, "core_errors", False):
        error_by_id = {row["id"]: row for row in data["errors"]}
        for row in data.pop("core_error_messages", []):
            if row["id"] not in error_by_id:
                raise ValueError("Unlinked core error evidence")
            safe = error_by_id[row["id"]]
            text = " ".join(str(row.get(key) or "") for key in ("error_message", "upstream_error_message"))
            safe["diagnostic_tags"] = diagnostic_tags(text)
            safe["message_sha256"] = hashlib.sha256(text.encode()).hexdigest()
            safe["message_summary"] = "; ".join(safe["diagnostic_tags"]) or "UNCLASSIFIED_ERROR_TEXT_RETAINED_ON_HOST"
            attempts = row.get("raw_attempts") or []
            if isinstance(attempts, str):
                try:
                    attempts = json.loads(attempts)
                except ValueError:
                    attempts = []
            if isinstance(attempts, list):
                safe["attempts"] = []
                for event in attempts:
                    if not isinstance(event, dict):
                        continue
                    attempt_text = " ".join(str(event.get(k) or "") for k in ("message", "detail", "error_message"))
                    safe["attempts"].append({**{k: event[k] for k in ATTEMPT_FIELDS if k in event},
                        "diagnostic_tags": diagnostic_tags(attempt_text),
                        "message_sha256": hashlib.sha256(attempt_text.encode()).hexdigest()})
        # Never export arbitrary provider messages, bodies, URLs or prompts.
        data["core_errors_version"] = 2
    def safe_origin(value):
        if not value:
            return None
        parsed = urlsplit(value)
        if parsed.scheme not in ("https", "http") or not parsed.hostname:
            return None
        return parsed.scheme + "://" + parsed.hostname + ((":" + str(parsed.port)) if parsed.port else "")
    for account in data.get("accounts", []):
        account["base_origin"] = safe_origin(account.get("base_origin"))
    safe_endpoints = {"/v1/images/generations", "/v1/images/edits", "/v1/responses", "/v1/chat/completions", "/v1/messages"}
    for error in data.get("errors", []):
        path = urlsplit(error.get("request_path") or "").path
        error["request_path"] = path if path in safe_endpoints else None
    for supplier in data.get("suppliers", []):
        supplier["base_url"] = safe_origin(supplier.get("base_url"))
        supplier["gateway_urls"] = [safe_origin(value) for value in supplier.get("gateway_urls") or [] if safe_origin(value)]
    counts = data["db_snapshot"][0]
    for name in ("usage", "errors"):
        if core_context_only and name == "usage":
            continue
        if len(data[name]) != counts["usage_count" if name == "usage" else "error_count"]:
            raise ValueError("Report row limit reached; refusing partial " + name + " totals")
    if core_context_only:
        return {"date": args.date, "start": start.isoformat(), "end": end.isoformat(),
                "core_errors_version": 2, "errors": data["errors"], "db_snapshot": data["db_snapshot"],
                "coverage": {"sql_read_only": counts["read_only"]}}
    application, catalogs = ({"version": "not-collected-audit-only"}, []) if getattr(args, "audit_only", False) else runtime(args.app)
    data.update(schema_version=VERSION, model_evidence_version=1, date=args.date, timezone="Asia/Shanghai",
                start=start.isoformat(), end=end.isoformat(), collected_at=now.isoformat(),
                window_kind="fixed-00-20" if cutoff_hour == 20 else "partial" if end - start < timedelta(days=1) else "complete",
                runtime=application, catalogs=catalogs,
                coverage={"sql_read_only": counts["read_only"], "tables": sorted(columns),
                          "usage_missing_columns": sorted(set(USAGE_FIELDS) - columns["usage_logs"]),
                          "errors_missing_columns": sorted(set(ERROR_FIELDS) - columns["ops_error_logs"]),
                          "request_price_snapshot": False, "balance_ledger_reconciliation": False,
                          "queue_wait_success_requests": False, "historical_candidate_trace": False})
    data.update(billing_context_version=1, pricing_context_at=now.isoformat())
    if not getattr(args, "audit_only", False):
        data["cost_evidence"] = collect_cost_evidence(args, data["usage"], start, end)
    return data


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--date", required=True)
    parser.add_argument("--postgres", default="sub2api-ovh-postgres")
    parser.add_argument("--app", default="sub2api")
    parser.add_argument("--max-rows", type=int, default=1000000)
    parser.add_argument("--compressed", action="store_true", help="Compress the SSH result before transfer")
    parser.add_argument("--context-only", action="store_true", help="Read lightweight persisted cost context for an existing snapshot")
    parser.add_argument('--audit-prices-only',action='store_true',help='Only persisted usage price components for an immutable audit window')
    parser.add_argument("--through-now", action="store_true", help="Explicitly collect the incomplete current Asia/Shanghai day")
    parser.add_argument("--audit-only", action="store_true", help="Lightweight all-request audit; skip catalogs and historical application logs")
    parser.add_argument("--cutoff-hour", type=int, choices=(20, 24), help="Fixed Beijing cutoff, never through-now")
    parser.add_argument("--core-errors", action="store_true", help="Export allowlisted error root-cause tags, not raw provider text")
    args = parser.parse_args()
    if not 1 <= args.max_rows <= 10000000:
        parser.error("max-rows must be 1..10000000")
    payload = json.dumps(collect(args), ensure_ascii=False, separators=(",", ":")).encode()
    if args.compressed:
        print(json.dumps({"encoding": "gzip+base64", "sha256": hashlib.sha256(payload).hexdigest(),
                          "payload": base64.b64encode(gzip.compress(payload)).decode("ascii")}))
    else:
        print(payload.decode())


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        print(json.dumps({"status": "collection_failed", "stage": "read_only_collection",
                          "error_type": type(error).__name__, "message": str(error)}, ensure_ascii=False), file=sys.stderr)
        sys.exit(2)
