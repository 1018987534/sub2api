import {
  classifyCountry,
  isStandardCloudflareOrigin502,
  isStandardCloudflareOrigin520,
  resolveRoutingNodes,
  selectOrigins,
} from "./responses-dispatcher.mjs";

const SITE = "xiaohondou.com";
const RUNTIME = "https://control-origin.xiaohondou.com/api/v1/gateway-routing/runtime";
const ORIGINS = Object.freeze({
  "vmiss-us-01": "https://gateway-origin.xiaohondou.com",
  "vmiss-us-02": "https://gateway2-origin.xiaohondou.com",
  "ovh-us-01": "https://gateway-ovh-origin.xiaohondou.com",
});
const AUTH = "X-Sub2API-Origin-Auth";
const NONCE = "X-Sub2API-Edge-Capacity-Nonce";
const CLIENT_IP = "X-Sub2API-Client-IP";
const MAX_REPLAY_BYTES = 1024 * 1024;
const OVH_ORIGIN = ORIGINS["ovh-us-01"];
const CONNECTION_FAILURE_STATUSES = new Set([521, 522, 523, 525, 526]);
const RELAY_FAILURE_BACKOFF_MS = 30_000;
const MODE_CONFIRMATION_MAX_AGE_MS = 30_000;
const failedRelays = new Map();

function resetRelayFailures() {
  failedRelays.clear();
}

function retryableRead(request) {
  if (!["GET", "HEAD"].includes(request.method)) return false;
  const path = new URL(request.url).pathname;
  return path === "/" || path === "/api/v1/settings/public" ||
    /^\/(assets|admin|health)(\/|$)/.test(path) ||
    /^\/(v1\/)?models\/?$/.test(path);
}

async function connectionRejected(response) {
  if (response.headers.has("x-request-id") || response.headers.has(NONCE)) return false;
  return CONNECTION_FAILURE_STATUSES.has(response.status) ||
    await isStandardCloudflareOrigin502(response) ||
    await isStandardCloudflareOrigin520(response);
}

function observedResponse(response, origin, fallback) {
  if (response.status === 101) return response;
  const headers = new Headers(response.headers);
  headers.set("X-Sub2API-Edge-Origin", Object.keys(ORIGINS).find((id) => ORIGINS[id] === origin));
  if (fallback) headers.set("X-Sub2API-Edge-Fallback", "ovh");
  return new Response(response.body, { status: response.status, statusText: response.statusText, headers });
}

function unavailable(message) {
  return Response.json({ error: message }, {
    status: 503,
    headers: { "Cache-Control": "no-store", "Retry-After": "1" },
  });
}

function originRequest(request, url, env, nonce, timing, source) {
  const headers = new Headers(request.headers);
  const clientIP = headers.get("CF-Connecting-IP");
  for (const name of [...headers.keys()]) {
    if (name.startsWith("x-sub2api-") || name.startsWith("x-forwarded-") ||
      ["host", "forwarded", "x-real-ip", "true-client-ip", "cf-connecting-ip"].includes(name)) {
      headers.delete(name);
    }
  }
  headers.set(AUTH, env.ORIGIN_AUTH_TOKEN);
  headers.set(NONCE, nonce);
  headers.set("X-Sub2API-Edge-Routing-Ms", String(timing));
  headers.set("X-Sub2API-Edge-Routing-Source", source);
  if (clientIP) {
    headers.set(CLIENT_IP, clientIP);
    // Same-zone Cloudflare subrequests use this value for CF-Connecting-IP.
    headers.set("X-Real-IP", clientIP);
  }
  const upstream = new URL(url);
  const destination = new URL(request.url);
  destination.protocol = upstream.protocol;
  destination.host = upstream.host;
  const forwarded = new Request(destination, request);
  return new Request(forwarded, { headers, redirect: "manual" });
}

function capacityRejected(response, nonce) {
  return response.status === 503 && response.headers.get(NONCE) === nonce &&
    ["node_capacity", "node_capacity_unavailable"].includes(response.headers.get("X-Sub2API-Ingress-Reject"));
}

function canRetainBody(request) {
  if (!request.body) return true;
  const length = request.headers.get("Content-Length") ?? "";
  // Cloning an arbitrarily large or unknown-length upload can buffer its entire body.
  return /^\d{1,7}$/.test(length) && Number(length) <= MAX_REPLAY_BYTES;
}

async function canReplayBody(request) {
  if (canRetainBody(request)) return true;
  // HTTP/2 JSON requests may omit Content-Length. Retain at most one MiB;
  // larger uploads keep streaming on the original branch without replay.
  if (request.headers.has("Content-Length") ||
    !request.headers.get("Content-Type")?.toLowerCase().startsWith("application/json")) return false;
  const reader = request.clone().body.getReader();
  let bytes = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) return true;
      bytes += value.byteLength;
      if (bytes > MAX_REPLAY_BYTES) {
        void reader.cancel().catch(() => {});
        return false;
      }
    }
  } catch {
    void reader.cancel().catch(() => {});
    return false;
  }
}

function validNodes(nodes) {
  return nodes.length > 0 && nodes.length <= Object.keys(ORIGINS).length &&
    new Set(nodes.map((node) => node.id)).size === nodes.length &&
    nodes.every((node) => Object.hasOwn(ORIGINS, node.id) && ORIGINS[node.id] === node.origin);
}

function logOriginFailure(request, origin, source, status, retrying, error) {
  const path = new URL(request.url).pathname;
  const endpoint = /^\/(v1\/|backend-api\/codex\/)?responses\/?$/.test(path) ? "responses" :
    /^\/(v1\/)?chat\/completions\/?$/.test(path) ? "chat_completions" :
    /^\/(v1\/)?(messages|models)\/?$/.test(path) ? path.split("/").filter(Boolean).at(-1) :
    /^\/(v1\/)?images\//.test(path) ? "images" : "site";
  const ray = request.headers.get("CF-Ray") ?? "";
  console.warn("edge_origin_failure", {
    origin_node_id: Object.keys(ORIGINS).find((id) => ORIGINS[id] === origin),
    routing_source: source ?? "unknown",
    endpoint,
    method: ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"].includes(request.method) ? request.method : "OTHER",
    status,
    ray_id: /^[a-zA-Z0-9-]{1,80}$/.test(ray) ? ray : null,
    retrying,
    error_name: error ? (["Error", "TypeError", "AbortError", "TimeoutError"].includes(error.name) ? error.name : "Error") : null,
  });
}

export default {
  async fetch(request, env, context) {
    const url = new URL(request.url);
    if (url.hostname !== SITE) {
      return new Response(null, { status: 421 });
    }
    // Redirect at the public edge before routing, authentication or body reads.
    // 308 preserves the method and body when an API client follows the redirect.
    if (url.protocol === "http:") {
      url.protocol = "https:";
      return Response.redirect(url.href, 308);
    }
    if (!/^[A-Za-z0-9_-]{32,128}$/.test(env.ORIGIN_AUTH_TOKEN ?? "")) {
      return unavailable("Routing configuration is unavailable");
    }

    const start = Date.now();
    const metadata = {};
    let nodes = [];
    try {
      if (env.ROUTING_CONFIG_URL === RUNTIME && env.ROUTING_CONFIG_TOKEN) {
        nodes = resolveRoutingNodes(env, metadata, context, validNodes);
      }
    } catch {
      metadata.source = "ovh_emergency";
    }
    if (!validNodes(nodes)) {
      nodes = [];
      metadata.source = "ovh_emergency";
    } else if (["snapshot_bootstrap", "snapshot_persisted"].includes(metadata.source) ||
      !Number.isFinite(metadata.updatedAt) || Date.now() - metadata.updatedAt > MODE_CONFIRMATION_MAX_AGE_MS) {
      // Deployment and KV copies can predate a mode switch. Until this isolate
      // confirms the live runtime, use the fixed OVH path without waiting for
      // configuration I/O. Idle warm isolates can also retain an old mode, so
      // confirmation ages out while the authenticated OVH path stays available.
      nodes = [];
      metadata.source = "ovh_unconfirmed_snapshot";
    }
    const timing = Math.max(0, Date.now() - start);
    const origins = selectOrigins(env, crypto, nodes.filter((node) =>
      node.origin_ready !== false && (failedRelays.get(node.origin) ?? 0) <= Date.now()), classifyCountry(request.cf));
    const ordinaryOVH = origins[0] === OVH_ORIGIN;
    // OVH is the control application, not a traffic-limited relay. A stale
    // monitor, drained relay pool or missing snapshot must never remove this
    // fixed, authenticated emergency path for any country.
    if (!origins.includes(OVH_ORIGIN)) origins.push(OVH_ORIGIN);

    let pending = request;
    const replayable = origins.length > 1 && await canReplayBody(request);
    for (const [i, origin] of origins.entries()) {
      const next = i + 1 < origins.length && replayable ? pending.clone() : null;
      const nonce = crypto.randomUUID();
      let response;
      try {
        response = await fetch(originRequest(pending, origin, env, nonce, timing, metadata.source ?? "unknown"));
      } catch (error) {
        logOriginFailure(pending, origin, metadata.source, 503, Boolean(next && retryableRead(pending)), error);
        if (origin !== OVH_ORIGIN) failedRelays.set(origin, Date.now() + RELAY_FAILURE_BACKOFF_MS);
        if (next && retryableRead(pending)) {
          pending = next;
          continue;
        }
        // An interrupted write or callback may already have been processed.
        // The relay is bypassed on subsequent requests, without replaying it.
        if (next?.body) void next.body.cancel().catch(() => {});
        return unavailable("Origin request failed");
      }
      const capacity = capacityRejected(response, nonce);
      const connection = await connectionRejected(response);
      const safeReadFailure = retryableRead(pending) && response.status >= 500;
      if (response.status >= 500) {
        logOriginFailure(pending, origin, metadata.source, response.status, Boolean(next && (capacity || connection || safeReadFailure)));
      }
      if (!(capacity || connection || safeReadFailure)) {
        if (next?.body) void next.body.cancel().catch(() => {});
        return observedResponse(response, origin, origin === OVH_ORIGIN && !ordinaryOVH);
      }
      if (origin !== OVH_ORIGIN) failedRelays.set(origin, Date.now() + RELAY_FAILURE_BACKOFF_MS);
      if (!next) return observedResponse(response, origin, origin === OVH_ORIGIN && !ordinaryOVH);
      if (response.body) void response.body.cancel().catch(() => {});
      pending = next;
    }
    return unavailable("No routing origin is available");
  },
};

export { resetRelayFailures };
