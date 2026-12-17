const DEFAULT_VMISS_US_01_PERCENT = 61;
const DEFAULT_VMISS_US_02_PERCENT = 18;
const DEFAULT_DMIT_US_01_PERCENT = 21;
const DEFAULT_ROUTING_CONFIG_REFRESH_SECONDS = 1;
// A runtime rebuild can spend five seconds fetching monitor nodes, followed
// by another five seconds fetching their records. Keep the fast first read,
// then allow that rebuild to finish on one bounded, shared retry.
const ROUTING_CONFIG_TIMEOUTS_MS = [2000, 10000];
const OVH_NODE_ID = "ovh-us-01";
const MAX_INGRESS_ERROR_BODY_BYTES = 8 * 1024;
const MAX_CLOUDFLARE_520_BODY_BYTES = 32 * 1024;
const MAX_CLOUDFLARE_502_BODY_BYTES = 32 * 1024;
const SAFE_EDGE_CONNECTION_FAILURE_STATUSES = new Set([521, 522, 523, 525, 526]);
const SAFE_CAPACITY_REJECTION_TYPES = new Set([
  "node_capacity",
  "node_capacity_unavailable",
]);
const EDGE_CAPACITY_NONCE_HEADER = "X-Sub2API-Edge-Capacity-Nonce";
const NGINX_BAD_REQUEST_HTML = new RegExp(
  [
    "^\\s*<html>\\s*<head><title>400 Bad Request</title></head>",
    "\\s*<body>\\s*<center><h1>400 Bad Request</h1></center>",
    "\\s*<hr><center>nginx(?:/[0-9.]+)?</center>",
    "\\s*</body>\\s*</html>\\s*$",
  ].join(""),
  "i",
);

let routingConfigCache = null;
let routingConfigPromise = null;
let routingConfigURL = null;
let routingConfigGeneration = 0;
let routingConfigRefreshAfter = 0;
let routingConfigStoreLoaded = false;
let routingConfigStoredNodes = null;

function integer(env, key, fallback, min = 0, max = 100) {
  const parsed = Number.parseInt(env[key] ?? "", 10);
  if (!Number.isFinite(parsed)) {
    return fallback;
  }
  return Math.min(max, Math.max(min, parsed));
}

function environmentValue(env, key, legacyKey = "") {
  const value = String(env[key] ?? "").trim();
  if (value) return value;
  return legacyKey ? String(env[legacyKey] ?? "").trim() : "";
}

function environmentInteger(env, key, fallback, legacyKey = "") {
  const raw = environmentValue(env, key, legacyKey);
  const parsed = Number.parseInt(raw, 10);
  if (!Number.isFinite(parsed)) {
    return fallback;
  }
  return Math.min(100, Math.max(0, parsed));
}

function appendUnique(origins, origin) {
  if (origin && !origins.includes(origin)) {
    origins.push(origin);
  }
}

function staticRoutingNodes(env) {
  const gateways = [
    {
      id: "vmiss-us-01",
      origin: environmentValue(env, "VMISS_US_01_ORIGIN", "GATEWAY_ORIGIN"),
      effective_weight: environmentInteger(
        env,
        "VMISS_US_01_PERCENT",
        DEFAULT_VMISS_US_01_PERCENT,
        "GATEWAY_PERCENT",
      ),
    },
    {
      id: "vmiss-us-02",
      origin: environmentValue(env, "VMISS_US_02_ORIGIN", "GATEWAY2_ORIGIN"),
      effective_weight: environmentInteger(
        env,
        "VMISS_US_02_PERCENT",
        DEFAULT_VMISS_US_02_PERCENT,
        "GATEWAY2_PERCENT",
      ),
    },
    {
      id: "dmit-us-01",
      origin: environmentValue(env, "DMIT_US_01_ORIGIN"),
      effective_weight: environmentInteger(
        env,
        "DMIT_US_01_PERCENT",
        DEFAULT_DMIT_US_01_PERCENT,
      ),
    },
  ].filter((node) => node.origin);
  const gatewayWeight = gateways.reduce(
    (total, node) => total + node.effective_weight,
    0,
  );
  return [
    {
      id: "bwg-us-01",
      origin: environmentValue(env, "BWG_US_01_ORIGIN", "CONTROL_ORIGIN"),
      effective_weight:
        environmentValue(env, "BWG_US_01_PERCENT") === ""
          ? Math.max(0, 100 - gatewayWeight)
          : environmentInteger(env, "BWG_US_01_PERCENT", 0),
    },
    ...gateways,
  ].filter((node) => node.origin);
}

function normalizeRuntimeNodes(payload) {
  const nodes = payload?.data?.nodes ?? payload?.nodes;
  const overflowNodeID = String(
    payload?.data?.overflow_node_id ?? payload?.overflow_node_id ?? "",
  );
  if (!Array.isArray(nodes) || nodes.length === 0) {
    throw new Error("routing runtime returned no nodes");
  }
  // Persist the mode on each normalized node so both KV and bootstrap snapshots
  // retain it without changing the existing last-good snapshot contract.
  const mode = payload?.data?.routing_mode ?? payload?.routing_mode ?? nodes[0]?.routing_mode ?? "regional";
  if (!["regional", "ovh_only"].includes(mode) ||
      nodes.some((node) => node?.routing_mode != null && node.routing_mode !== mode)) {
    throw new Error("routing runtime returned an invalid mode");
  }
  const seenOrigins = new Set();
  return nodes.map((node) => {
    const origin = String(node?.origin ?? "").replace(/\/$/, "");
    const parsedOrigin = new URL(origin);
    if (
      parsedOrigin.protocol !== "https:" ||
      parsedOrigin.pathname !== "/" ||
      parsedOrigin.username !== "" ||
      parsedOrigin.password !== "" ||
      parsedOrigin.search !== "" ||
      parsedOrigin.hash !== ""
    ) {
      throw new Error("routing runtime returned an invalid origin");
    }
    if (seenOrigins.has(origin)) {
      throw new Error("routing runtime returned a duplicate origin");
    }
    seenOrigins.add(origin);
    const weight = Number.parseInt(node?.effective_weight ?? "", 10);
    if (!Number.isFinite(weight) || weight < 0 || weight > 100) {
      throw new Error("routing runtime returned an invalid weight");
    }
    return {
      id: String(node?.id ?? ""),
      routing_mode: mode,
      origin,
      effective_weight: weight,
      target_weight: Number.parseInt(node?.target_weight ?? weight, 10),
      ovh_geo_effective_percent:
        Number.isInteger(node?.ovh_geo_effective_percent) &&
        node.ovh_geo_effective_percent >= 0 && node.ovh_geo_effective_percent <= 100
          ? node.ovh_geo_effective_percent : 0,
      auto_disabled: node?.auto_disabled === true,
      monitor_stale: node?.monitor_stale === true,
      origin_ready: node?.origin_ready === true ? true : node?.origin_ready === false ? false : null,
      recovering: node?.packet_loss_state === "recovering" || node?.recovering === true,
      overflow_fallback:
        node?.overflow_fallback === true || String(node?.id ?? "") === overflowNodeID,
    };
  });
}

async function refreshRoutingNodes(env, configURL) {
  const fetchConfig = fetch;
  for (const [attempt, timeout] of ROUTING_CONFIG_TIMEOUTS_MS.entries()) {
    let retryable = true;
    try {
      const response = await fetchConfig(configURL, {
        headers: {
          Accept: "application/json",
          "X-Gateway-Routing-Token": String(env.ROUTING_CONFIG_TOKEN ?? ""),
        },
        redirect: "manual",
        signal: AbortSignal.timeout(timeout),
      });
      if (!response.ok) {
        retryable = response.status === 429 || response.status >= 500;
        if (response.body) void response.body.cancel().catch(() => {});
        throw new Error(`routing runtime returned ${response.status}`);
      }
      retryable = false;
      let payload;
      try {
        payload = await response.json();
      } catch (error) {
        retryable = ["AbortError", "TimeoutError", "TypeError"].includes(error?.name);
        throw error;
      }
      return { nodes: normalizeRuntimeNodes(payload), retried: attempt > 0 };
    } catch (error) {
      if (!retryable || attempt + 1 === ROUTING_CONFIG_TIMEOUTS_MS.length) throw error;
      console.warn(
        "retrying routing config refresh",
        error instanceof Error ? error.message : String(error),
      );
    }
  }
}

function routingRefreshInterval(env) {
  return integer({ ROUTING_CONFIG_REFRESH_SECONDS: env.ROUTING_CONFIG_REFRESH_SECONDS ?? env.ROUTING_CONFIG_TTL_SECONDS },
    "ROUTING_CONFIG_REFRESH_SECONDS", DEFAULT_ROUTING_CONFIG_REFRESH_SECONDS, 1, 300) * 1000;
}

function prepareRoutingState(configURL) {
  if (routingConfigURL !== configURL) {
    resetRoutingConfigCache();
    routingConfigURL = configURL;
  }
}

function parseRoutingSnapshot(value, configURL, validate) {
  const snapshot = typeof value === "string" ? JSON.parse(value) : value;
  if (snapshot?.schema_version !== 1 || snapshot.config_url !== configURL ||
    !Number.isSafeInteger(snapshot.updated_at) || snapshot.updated_at < 0) {
    throw new Error("routing snapshot identity is invalid");
  }
  const nodes = normalizeRuntimeNodes(snapshot);
  if (!validate(nodes)) throw new Error("Unexpected routing inventory");
  return { configURL, nodes, updatedAt: snapshot.updated_at };
}

function routingSnapshotKey(configURL) {
  return "routing-snapshot-v1:" + configURL;
}

async function routingStoreOperation(operation) {
  let timer;
  try {
    return await Promise.race([operation, new Promise((_, reject) => {
      timer = setTimeout(() => reject(new Error("routing snapshot store timed out")), 1500);
    })]);
  } finally {
    clearTimeout(timer);
  }
}

async function restoreRoutingSnapshot(env, configURL, generation, validate) {
  if (!env.ROUTING_CONFIG_STORE || routingConfigStoreLoaded) return;
  try {
    const value = await routingStoreOperation(env.ROUTING_CONFIG_STORE.get(routingSnapshotKey(configURL), "json"));
    if (generation !== routingConfigGeneration) return;
    routingConfigStoreLoaded = true;
    if (!value) return;
    const restored = parseRoutingSnapshot(value, configURL, validate);
    routingConfigStoredNodes = JSON.stringify(restored.nodes);
    if (!routingConfigCache || restored.updatedAt > routingConfigCache.updatedAt) {
      routingConfigCache = { ...restored, source: "snapshot_persisted" };
    }
  } catch {
    console.warn("routing snapshot restore failed; retaining local snapshot");
  }
}

// Explicit refresh for operational probes and fixture initialization. Customer
// requests use resolveRoutingNodes, which never awaits this network operation.
async function fetchRoutingNodes(env, metadata = null, validate = () => true, restore = false) {
  const configURL = String(env.ROUTING_CONFIG_URL ?? "").trim();
  if (!configURL) {
    if (metadata) metadata.source = "static";
    return staticRoutingNodes(env);
  }
  prepareRoutingState(configURL);
  if (routingConfigCache && Date.now() < routingConfigRefreshAfter) {
    if (metadata) metadata.source = "cache";
    return routingConfigCache.nodes;
  }
  if (routingConfigPromise) {
    if (metadata) metadata.source = "shared_refresh";
    return routingConfigPromise;
  }
  const generation = routingConfigGeneration;
  const promise = (async () => {
    try {
      if (restore) await restoreRoutingSnapshot(env, configURL, generation, validate);
      const { nodes, retried } = await refreshRoutingNodes(env, configURL);
      if (!validate(nodes)) throw new Error("Unexpected routing inventory");
      if (generation !== routingConfigGeneration) return nodes;
      routingConfigCache = { configURL, nodes, updatedAt: Date.now(), source: "snapshot" };
      routingConfigRefreshAfter = Date.now() + routingRefreshInterval(env);
      if (metadata) metadata.source = retried ? "refresh_retry" : "refresh";
      const serializedNodes = JSON.stringify(nodes);
      if (env.ROUTING_CONFIG_STORE && serializedNodes !== routingConfigStoredNodes) {
        try {
          // No expiration or expirationTtl: this is a durable last-good copy.
          await routingStoreOperation(env.ROUTING_CONFIG_STORE.put(routingSnapshotKey(configURL), JSON.stringify({
            schema_version: 1, config_url: configURL, updated_at: routingConfigCache.updatedAt, nodes,
          })));
          if (generation === routingConfigGeneration) routingConfigStoredNodes = serializedNodes;
        } catch {
          console.warn("routing snapshot persistence failed; retaining memory snapshot");
        }
      }
      return nodes;
    } catch (error) {
      if (generation === routingConfigGeneration) routingConfigRefreshAfter = Date.now() + routingRefreshInterval(env);
      if (metadata) metadata.source = "unavailable";
      throw error;
    } finally {
      if (routingConfigPromise === promise) routingConfigPromise = null;
    }
  })();
  routingConfigPromise = promise;
  return promise;
}

function resolveRoutingNodes(env, metadata = null, context = null, validate = () => true) {
  const configURL = String(env.ROUTING_CONFIG_URL ?? "").trim();
  if (!configURL) {
    if (metadata) metadata.source = "static";
    return staticRoutingNodes(env);
  }
  prepareRoutingState(configURL);
  if (!routingConfigCache && env.ROUTING_CONFIG_SNAPSHOT) {
    try {
      routingConfigCache = { ...parseRoutingSnapshot(env.ROUTING_CONFIG_SNAPSHOT, configURL, validate), source: "snapshot_bootstrap" };
    } catch {
      console.warn("routing bootstrap snapshot is invalid");
    }
  }
  // Snapshot age schedules a background refresh; it NEVER invalidates routes.
  // Cloudflare keeps this task alive after the response through waitUntil.
  if (!routingConfigPromise && Date.now() >= routingConfigRefreshAfter) {
    const task = fetchRoutingNodes(env, null, validate, true).catch((error) => {
      console.warn("routing config background refresh failed; retaining snapshot", error?.name ?? "Error");
    });
    context?.waitUntil(task);
  }
  if (!routingConfigCache) {
    if (metadata) metadata.source = "unavailable";
    throw new Error("routing snapshot is unavailable");
  }
  if (metadata) {
    metadata.source = routingConfigCache.source;
    metadata.updatedAt = routingConfigCache.updatedAt;
  }
  return routingConfigCache.nodes;
}

function randomIndex(randomSource, length) {
  return randomSource.getRandomValues(new Uint32Array(1))[0] % length;
}

function weightedNode(nodes, randomSource) {
  const totalWeight = nodes.reduce(
    (total, node) => total + node.effective_weight,
    0,
  );
  if (totalWeight <= 0) {
    return null;
  }

  const roll = randomIndex(randomSource, totalWeight);
  let cumulativeWeight = 0;
  for (const node of nodes) {
    cumulativeWeight += node.effective_weight;
    if (roll < cumulativeWeight) {
      return node;
    }
  }
  return nodes.at(-1) ?? null;
}

function classifyCountry(cf) {
  const country = cf?.country;
  if (country === "CN") return "CN";
  if (typeof country !== "string" || !/^[A-Z]{2}$/.test(country) || ["XX", "ZZ"].includes(country)) return "UNKNOWN";
  return "INTL";
}

function selectOrigins(env, randomSource = crypto, runtimeNodes = null, cohort = "UNKNOWN") {
  if (runtimeNodes?.some((node) => node.routing_mode === "ovh_only")) {
    // Strict mode never spends traffic on ordinary relays, including retries.
    const ovh = runtimeNodes.find((node) => node.id === OVH_NODE_ID);
    return ovh?.origin ? [ovh.origin] : [];
  }
  const eligible = (runtimeNodes ?? staticRoutingNodes(env)).filter((node) => node.origin && !node.auto_disabled);
  const nodes = eligible.filter((node) => node.id !== OVH_NODE_ID);
  const weightedNodes = nodes.filter((node) => node.effective_weight > 0);
  const fallbackNode = nodes.find((node) => node.overflow_fallback && !node.monitor_stale && !node.recovering && node.origin_ready === true);
  const origins = [];
  if (runtimeNodes !== null && cohort === "INTL") {
    const ovh = eligible.find((node) => node.id === OVH_NODE_ID && node.origin_ready === true && !node.monitor_stale && !node.recovering);
    const percent = ovh?.ovh_geo_effective_percent ?? 0;
    if (ovh && percent > 0 && randomIndex(randomSource, 100) < percent) {
      appendUnique(origins, ovh.origin);
    }
  }

  const selectedNode = weightedNode(weightedNodes, randomSource);
  appendUnique(origins, selectedNode?.origin);
  if (fallbackNode) {
    appendUnique(origins, fallbackNode.origin);
  }
  const remaining = weightedNodes.filter(
    (node) => node.origin !== selectedNode?.origin && node.origin !== fallbackNode?.origin,
  );
  while (remaining.length > 0) {
    const next = weightedNode(remaining, randomSource);
    appendUnique(origins, next.origin);
    remaining.splice(remaining.indexOf(next), 1);
  }
  return origins;
}

async function fetchWithFailover(request, origins) {
  let retryRequest = request;

  for (let i = 0; i < origins.length; i += 1) {
    if (i < origins.length - 1) {
      retryRequest = request.clone();
    }

    try {
      const response = await fetch(originRequest(request, origins[i]), {
        redirect: "manual",
      });
      if (!shouldFailOver(response) || i === origins.length - 1) {
        return response;
      }
    } catch (error) {
      if (i === origins.length - 1) {
        throw error;
      }
    }

    request = retryRequest;
  }

  return fetch(originRequest(request, origins[origins.length - 1]), {
    redirect: "manual",
  });
}

function originRequest(request, originBase) {
  const incomingURL = new URL(request.url);
  const originURL = new URL(originBase);
  incomingURL.protocol = originURL.protocol;
  incomingURL.hostname = originURL.hostname;
  incomingURL.port = originURL.port;
  return new Request(incomingURL, request);
}

async function isStandardCloudflareOrigin520(response) {
  if (
    response.status !== 520 ||
    response.headers.has("x-request-id") ||
    response.headers.has(EDGE_CAPACITY_NONCE_HEADER)
  ) {
    return false;
  }
  const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
  if (!contentType.startsWith("text/html")) {
    return false;
  }
  const contentLength = Number.parseInt(response.headers.get("content-length") ?? "", 10);
  if (Number.isFinite(contentLength) && contentLength > MAX_CLOUDFLARE_520_BODY_BYTES) {
    return false;
  }

  let body;
  try {
    body = await response.clone().text();
  } catch {
    return false;
  }
  if (new TextEncoder().encode(body).byteLength > MAX_CLOUDFLARE_520_BODY_BYTES) {
    return false;
  }
  return (
    body.includes("520: Web server is returning an unknown error") &&
    body.includes("Error code 520") &&
    body.includes("cloudflare.com/5xx-error-landing")
  );
}

async function isStandardCloudflareOrigin502(response) {
  if (
    response.status !== 502 ||
    response.headers.has("x-request-id") ||
    response.headers.has(EDGE_CAPACITY_NONCE_HEADER)
  ) {
    return false;
  }
  const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
  if (!contentType.startsWith("text/html")) {
    return false;
  }
  const contentLength = Number.parseInt(response.headers.get("content-length") ?? "", 10);
  if (Number.isFinite(contentLength) && contentLength > MAX_CLOUDFLARE_502_BODY_BYTES) {
    return false;
  }

  let body;
  try {
    body = await response.clone().text();
  } catch {
    return false;
  }
  if (new TextEncoder().encode(body).byteLength > MAX_CLOUDFLARE_502_BODY_BYTES) {
    return false;
  }
  return (
    body.includes("Bad gateway") &&
    body.includes("Error code 502") &&
    body.includes("cloudflare.com/5xx-error-landing")
  );
}

async function safeIngressFailureType(request, response, capacityNonce = "") {
  if (request.method !== "POST") {
    return "";
  }
  const capacityRejection = response.headers
    .get("x-sub2api-ingress-reject")
    ?.trim()
    .toLowerCase();
  if (
    response.status === 503 &&
    capacityRejection &&
    SAFE_CAPACITY_REJECTION_TYPES.has(capacityRejection) &&
    capacityNonce &&
    response.headers.get(EDGE_CAPACITY_NONCE_HEADER) === capacityNonce
  ) {
    return capacityRejection;
  }
  // A standard Cloudflare-generated 520 has no Sub2API request marker. Keep
  // arbitrary application 520 responses terminal instead of replaying them.
  if (await isStandardCloudflareOrigin520(response)) {
    return "edge_connection_520";
  }
  // A standard Cloudflare-generated 502 means the request did not reach the
  // origin application. Keep application JSON 502 responses terminal.
  if (await isStandardCloudflareOrigin502(response)) {
    return "edge_connection_502";
  }
  if (SAFE_EDGE_CONNECTION_FAILURE_STATUSES.has(response.status)) {
    return `edge_connection_${response.status}`;
  }
  const contentEncoding = request.headers.get("content-encoding")?.trim().toLowerCase() ?? "";
  if (contentEncoding && contentEncoding !== "identity") {
    return "";
  }
  if (response.status !== 400) {
    return "";
  }
  const contentLength = Number.parseInt(response.headers.get("content-length") ?? "", 10);
  if (Number.isFinite(contentLength) && contentLength > MAX_INGRESS_ERROR_BODY_BYTES) {
    return "";
  }

  let body;
  try {
    body = await response.clone().text();
  } catch {
    return "";
  }
  if (new TextEncoder().encode(body).byteLength > MAX_INGRESS_ERROR_BODY_BYTES) {
    return "";
  }

  const contentType = response.headers.get("content-type")?.toLowerCase() ?? "";
  if (contentType.startsWith("text/html") && NGINX_BAD_REQUEST_HTML.test(body)) {
    return "nginx_bad_request";
  }
  if (!contentType.startsWith("application/json") || !response.headers.has("x-request-id")) {
    return "";
  }
  try {
    const payload = JSON.parse(body);
    if (
      payload?.error?.type === "invalid_request_error" &&
      payload?.error?.message === "Failed to read request body"
    ) {
      return "sub2api_request_body_read";
    }
  } catch {
    return "";
  }
  return "";
}

function retryableIngressFailureResponse() {
  return Response.json(
    {
      error: {
        code: "server_error",
        message: "Temporary ingress failure. Please retry the request.",
        type: "server_error",
      },
    },
    {
      status: 503,
      headers: {
        "Cache-Control": "no-store",
        "Retry-After": "1",
      },
    },
  );
}

async function fetchWithSafeIngressRecovery(
  request,
  origins,
  routingWaitMs,
  routingSource,
) {
  let attemptRequest = request;

  for (let i = 0; i < origins.length; i += 1) {
    const replayRequest = i < origins.length - 1 ? attemptRequest.clone() : null;
    const forwarded = originRequest(attemptRequest, origins[i]);
    const capacityNonce = crypto.randomUUID();
    forwarded.headers.set("X-Sub2API-Edge-Routing-Ms", String(routingWaitMs));
    forwarded.headers.set("X-Sub2API-Edge-Routing-Source", routingSource);
    forwarded.headers.set(EDGE_CAPACITY_NONCE_HEADER, capacityNonce);
    const response = await fetch(forwarded, { redirect: "manual" });
    const failureType = await safeIngressFailureType(
      attemptRequest,
      response,
      capacityNonce,
    );
    if (!failureType) {
      return response;
    }

    console.warn("retrying safe Responses ingress rejection", {
      attempt: i + 1,
      failureType,
      origin: origins[i],
    });
    if (!replayRequest) {
      return retryableIngressFailureResponse();
    }
    attemptRequest = replayRequest;
  }

  return retryableIngressFailureResponse();
}

function shouldFailOver(response) {
  return response.status >= 500 && response.status <= 599;
}

function canRetry(request) {
  return request.method === "GET" || request.method === "HEAD";
}

export default {
  async fetch(request, env, context) {
    const routingMetadata = {};
    const routingStart = Date.now();
    let routingNodes;
    try {
      routingNodes = resolveRoutingNodes(env, routingMetadata, context);
    } catch {
      return Response.json(
        { error: "Routing configuration is temporarily unavailable" },
        { status: 503, headers: { "Retry-After": "1", "Cache-Control": "no-store" } },
      );
    }
    const routingWaitMs = Math.max(0, Date.now() - routingStart);
    const cohort = classifyCountry(request.cf);
    const origins = selectOrigins(env, crypto, routingNodes, cohort);
    if (origins.length === 0) {
      return Response.json(
        { error: "No routing origin is available" },
        { status: 503, headers: { "Retry-After": "1", "Cache-Control": "no-store" } },
      );
    }

    // Creating a Response is not idempotent. Once a POST is sent to an origin,
    // only replay a narrowly classified ingress rejection that proves the body
    // was not accepted. Network failures, 5xx responses, and ordinary 4xx
    // responses may have reached the model and remain terminal at this layer.
    if (!canRetry(request)) {
      return fetchWithSafeIngressRecovery(
        request,
        origins,
        routingWaitMs,
        String(routingMetadata.source ?? "unknown"),
      );
    }

    return fetchWithFailover(request, origins);
  },
};

function resetRoutingConfigCache() {
  routingConfigGeneration += 1;
  routingConfigCache = null;
  routingConfigPromise = null;
  routingConfigURL = null;
  routingConfigRefreshAfter = 0;
  routingConfigStoreLoaded = false;
  routingConfigStoredNodes = null;
}

export {
  classifyCountry,
  fetchRoutingNodes,
  isStandardCloudflareOrigin502,
  isStandardCloudflareOrigin520,
  normalizeRuntimeNodes,
  resetRoutingConfigCache,
  resolveRoutingNodes,
  selectOrigins,
  staticRoutingNodes,
};
