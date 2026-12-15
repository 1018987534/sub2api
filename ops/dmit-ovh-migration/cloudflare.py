"""Scoped Cloudflare changes for the canonical zone and dispatcher only."""

import json
import os
import re
from fnmatch import fnmatchcase
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener


HOST = "xiaohondou.com"
CONTROL = "control-origin.xiaohondou.com"
ORIGIN_HOSTS = (
    "gateway-origin.xiaohondou.com", "gateway2-origin.xiaohondou.com",
    "gateway3-origin.xiaohondou.com", "gateway-ovh-origin.xiaohondou.com", CONTROL,
)
RUNTIME = f"https://{CONTROL}/api/v1/gateway-routing/runtime"
WORKER = "sub2api-responses-dispatcher"
ACCOUNT = "3e1de9bb31a7b222215fcec006ccd468"
ZONE = "82fcd03bdccb2cb99a70d57abf424091"
DMIT = "179.255.105.184"
OVH = "147.135.37.51"
ROUTE = HOST + "/*"
LEGACY = frozenset(HOST + suffix for suffix in (
    "/v1/responses*", "/responses*", "/backend-api/codex/responses*",
    "/v1/chat/completions*", "/chat/completions*",
))
KNOWN = LEGACY | {ROUTE}
UUID = re.compile(r"[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}\Z")


class Stop(RuntimeError):
    pass


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def migrated_dns(baseline):
    return {name: {**record, "content": OVH, "proxied": True} for name, record in baseline.items()}


class Edge:
    def __init__(self):
        self.token = os.environ.get("CLOUDFLARE_API_TOKEN")
        if not self.token:
            raise Stop("no authorized CLOUDFLARE_API_TOKEN; obtain the matching Cloudflare credential before edge operations")
        self.opener = build_opener(NoRedirect())
        self.zone = f"/zones/{ZONE}"
        self.worker = f"/accounts/{ACCOUNT}/workers/scripts/{WORKER}"

    def api(self, method, path, payload=None, *, allow_paginated=False):
        request = Request("https://api.cloudflare.com/client/v4" + path, method=method,
                          data=None if payload is None else json.dumps(payload).encode(),
                          headers={"Authorization": "Bearer " + self.token, "Content-Type": "application/json"})
        try:
            with self.opener.open(request, timeout=15) as response:
                envelope = json.load(response)
        except HTTPError as exc:
            raise Stop(f"Cloudflare {method} {path.split('?')[0]} returned {exc.code}; read back before retrying") from None
        except (OSError, URLError, ValueError):
            raise Stop(f"Cloudflare {method} {path.split('?')[0]} result is unknown; read back before retrying") from None
        if envelope.get("success") is not True:
            raise Stop("Cloudflare API reported an unsuccessful request")
        if not allow_paginated and envelope.get("result_info", {}).get("total_pages", 1) > 1:
            raise Stop("Cloudflare API did not return a complete successful result")
        return envelope["result"]

    def zone_check(self):
        zone = self.api("GET", self.zone)
        if zone["name"] != HOST or zone.get("account", {}).get("id") != ACCOUNT or zone.get("status") != "active":
            raise Stop("Cloudflare account/zone identity check failed")

    def routes(self):
        result = {}
        for row in self.api("GET", self.zone + "/workers/routes"):
            pattern = row["pattern"]
            host = urlsplit(pattern if "://" in pattern else "//" + pattern).hostname or ""
            overlaps = any(fnmatchcase(target, host) for target in (HOST, *ORIGIN_HOSTS))
            if pattern in KNOWN and row.get("script") == WORKER and pattern not in result:
                result[pattern] = row["id"]
            elif overlaps or row.get("script") == WORKER:
                raise Stop("unexpected Cloudflare route overlaps this site, an origin, or this Worker")
        return result

    def active_version(self):
        # Cloudflare returns the deployment actively serving traffic first.
        response = self.api("GET", self.worker + "/deployments?page=1&per_page=1", allow_paginated=True)
        deployments = response["deployments"] if isinstance(response, dict) else response
        if not deployments:
            raise Stop("no active Worker deployment")
        versions = deployments[0]["versions"]
        if len(versions) != 1 or versions[0]["percentage"] != 100 or not UUID.fullmatch(versions[0]["version_id"]):
            raise Stop("Worker is not deployed to one verified version at 100%")
        return versions[0]["version_id"]

    def check_candidate(self, version, expected_snapshot=None):
        if not UUID.fullmatch(version):
            raise Stop("candidate Worker version must be an uploaded UUID")
        candidate = self.api("GET", self.worker + "/versions/" + version)
        if candidate.get("id") != version:
            raise Stop("unexpected candidate Worker identity")
        bindings = {b["name"]: b for b in candidate["resources"]["bindings"]}
        if bindings.get("ROUTING_CONFIG_URL", {}).get("text") != RUNTIME:
            raise Stop("candidate runtime URL does not match the protected origin")
        if not all(bindings.get(key, {}).get("type") == "secret_text" for key in ("ROUTING_CONFIG_TOKEN", "ORIGIN_AUTH_TOKEN")):
            raise Stop("candidate Worker is missing the required secret bindings")
        if bindings.get("ROUTING_CONFIG_STORE", {}).get("type") != "kv_namespace" or not re.fullmatch(
                r"[a-f0-9]{32}", bindings["ROUTING_CONFIG_STORE"].get("namespace_id", "")):
            raise Stop("candidate Worker is missing persistent routing storage")
        try:
            snapshot = json.loads(bindings["ROUTING_CONFIG_SNAPSHOT"]["text"])
            nodes = snapshot["nodes"]
            mode = snapshot.get("routing_mode", nodes[0].get("routing_mode", "regional")) if nodes else "regional"
            allowed = {"vmiss-us-01": "https://" + ORIGIN_HOSTS[0],
                       "vmiss-us-02": "https://" + ORIGIN_HOSTS[1],
                       "ovh-us-01": "https://" + ORIGIN_HOSTS[3]}
            valid = bindings["ROUTING_CONFIG_SNAPSHOT"].get("type") == "plain_text" and \
                type(snapshot.get("schema_version")) is int and snapshot["schema_version"] == 1 and snapshot.get("config_url") == RUNTIME and \
                type(snapshot.get("updated_at")) is int and snapshot["updated_at"] >= 0 and \
                isinstance(nodes, list) and 0 < len(nodes) <= len(allowed) and \
                mode in ("regional", "ovh_only") and \
                len({node["id"] for node in nodes}) == len(nodes) and all(
                    allowed.get(node["id"]) == node["origin"] and type(node["effective_weight"]) is int and
                    0 <= node["effective_weight"] <= 100 and
                    node.get("routing_mode", mode) == mode for node in nodes)
        except (KeyError, TypeError, ValueError):
            valid = False
        if not valid:
            raise Stop("candidate Worker is missing a validated deployment routing snapshot")
        if expected_snapshot is not None:
            fields = ("id", "origin", "target_weight", "effective_weight", "ovh_geo_effective_percent",
                      "auto_disabled", "monitor_stale", "origin_ready", "overflow_fallback")
            def signature(value):
                return sorted(({**{field: node.get(field) for field in fields},
                                "routing_mode": node.get("routing_mode", value.get("routing_mode", "regional"))}
                               for node in value["nodes"]),
                              key=lambda node: node["id"])
            if signature(snapshot) != signature(expected_snapshot):
                raise Stop("candidate routing snapshot differs from the current routing runtime")

    def dns(self):
        result = {}
        for name in (HOST, CONTROL):
            rows = self.api("GET", self.zone + "/dns_records?" + urlencode({"name": name, "per_page": 100}))
            records = [r for r in rows if r["type"] in ("A", "AAAA", "CNAME") and r["name"] == name]
            if len(records) != 1 or records[0]["type"] != "A":
                raise Stop(f"{name}: expected exactly one A and no AAAA/CNAME; review live DNS")
            record = records[0]
            if type(record.get("proxied")) is not bool or (name == HOST and not record["proxied"]):
                raise Stop(f"{name}: unexpected Cloudflare proxy status")
            if record["content"] not in (DMIT, OVH):
                raise Stop(f"{name}: DNS target does not match DMIT or OVH")
            result[name] = {k: record[k] for k in ("id", "content", "proxied")}
        return result

    def snapshot(self):
        self.zone_check()
        return {"version": self.active_version(), "routes": self.routes(), "dns": self.dns()}

    def move_dns(self, baseline):
        target = migrated_dns(baseline)
        for name, expected in target.items():
            current = self.check_dns_ownership(baseline)[name]
            if current != expected:
                # The OVH runtime vhost admits Cloudflare traffic on its dedicated path.
                self.api("PATCH", self.zone + "/dns_records/" + expected["id"],
                         {k: expected[k] for k in ("content", "proxied")})
        if self.dns() != target:
            raise Stop("new Cloudflare DNS target or proxy status not yet observed")

    def restore_dns(self, baseline):
        for name, expected in baseline.items():
            current = self.check_dns_ownership(baseline)[name]
            if current != expected:
                self.api("PATCH", self.zone + "/dns_records/" + expected["id"],
                         {k: expected[k] for k in ("content", "proxied")})
        if self.dns() != baseline:
            raise Stop("old Cloudflare DNS target or proxy status not yet observed")

    def check_dns_ownership(self, baseline):
        current = self.dns()
        target = migrated_dns(baseline)
        if current.keys() != baseline.keys() or any(
                current[name] not in (record, target[name]) for name, record in baseline.items()):
            raise Stop("DNS changed after preflight")
        return current

    def deploy(self, before, after):
        current = self.active_version()
        if current == after:
            return
        if current != before:
            raise Stop("Worker deployment drifted; refusing to replace an unrelated version")
        self.api("POST", self.worker + "/deployments", {"strategy": "percentage", "versions": [{"version_id": after, "percentage": 100}]})
        if self.active_version() != after:
            raise Stop("Worker deployment readback did not match")

    def set_routes(self, desired):
        current = self.routes()
        if not desired or not desired <= KNOWN:
            raise Stop("refusing to update unrelated Worker routes")
        # Put the new match in place before removing the previous matches.
        for pattern in sorted(desired - current.keys()):
            self.api("POST", self.zone + "/workers/routes", {"pattern": pattern, "script": WORKER})
        current = self.routes()
        if not desired <= current.keys():
            raise Stop("new Worker route bindings not observed")
        for pattern in sorted(current.keys() - desired):
            self.api("DELETE", self.zone + "/workers/routes/" + current[pattern])
        if self.routes().keys() != desired:
            raise Stop("Worker route readback did not match")
