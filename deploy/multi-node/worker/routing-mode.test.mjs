import assert from "node:assert/strict";
import test from "node:test";
import worker, { resetRelayFailures } from "./whole-site-dispatcher.mjs";
import { fetchRoutingNodes, normalizeRuntimeNodes, resetRoutingConfigCache, selectOrigins } from "./responses-dispatcher.mjs";

const runtimeURL = "https://control-origin.xiaohondou.com/api/v1/gateway-routing/runtime";
const relay = "https://gateway-origin.xiaohondou.com";
const ovh = "https://gateway-ovh-origin.xiaohondou.com";
const nodes = [
  { id: "vmiss-us-01", origin: relay, effective_weight: 100, origin_ready: true },
  { id: "vmiss-us-02", origin: "https://gateway2-origin.xiaohondou.com", effective_weight: 0, overflow_fallback: true, origin_ready: true },
  { id: "ovh-us-01", origin: ovh, effective_weight: 0, ovh_geo_effective_percent: 0, origin_ready: true },
];
const env = { ROUTING_CONFIG_URL: runtimeURL, ROUTING_CONFIG_TOKEN: "fixture", ORIGIN_AUTH_TOKEN: "f".repeat(40) };
const snapshot = (mode) => JSON.stringify({ schema_version: 1, config_url: runtimeURL, updated_at: 100, routing_mode: mode, nodes });
const rng = { getRandomValues(values) { return values.fill(0); } };

test("mode survives normalization and normalized snapshots; invalid modes are rejected", () => {
  for (const mode of ["regional", "ovh_only"]) {
    const normalized = normalizeRuntimeNodes({ data: { routing_mode: mode, nodes } });
    assert.ok(normalized.every((node) => node.routing_mode === mode));
    assert.deepEqual(normalizeRuntimeNodes({ nodes: normalized }), normalized);
    for (const country of ["CN", "INTL", "UNKNOWN"]) {
      const origins = selectOrigins({}, rng, normalized, country);
      assert.equal(origins[0], mode === "ovh_only" ? ovh : relay);
      if (mode === "ovh_only") assert.deepEqual(origins, [ovh]);
    }
  }
  assert.throws(() => normalizeRuntimeNodes({ routing_mode: "other", nodes }), /invalid mode/);
  assert.throws(() => normalizeRuntimeNodes({ nodes: nodes.map((n, i) => ({ ...n, routing_mode: i ? "regional" : "ovh_only" })) }), /invalid mode/);
});

test("OVH-only routes all paths and countries once, without ordinary-node fallback", async (t) => {
  resetRoutingConfigCache(); resetRelayFailures();
  t.after(() => { resetRoutingConfigCache(); resetRelayFailures(); });
  const calls = [];
  let status = 201;
  t.mock.method(globalThis, "fetch", async (request) => {
    if (typeof request === "string") return Response.json({ routing_mode: "ovh_only", nodes });
    calls.push({ url: request.url, body: await request.text() });
    return new Response("fixture", { status, headers: { "x-request-id": "fixture" } });
  });
  const pending = [];
  const context = { waitUntil(promise) { pending.push(promise); } };
  const config = { ...env, ROUTING_CONFIG_SNAPSHOT: snapshot("ovh_only") };
  for (const country of ["CN", "US", "XX"]) {
    for (const path of ["/", "/admin/settings", "/v1/responses", "/v1/messages", "/v1/images/generations", "/api/v1/payment/webhook/fixture"]) {
      const body = '{"input":"fixture"}';
      const request = Object.assign(new Request("https://xiaohondou.com" + path, { method: "POST", body, headers: { "Content-Type": "application/json" } }), { cf: { country } });
      const before = calls.length;
      const response = await worker.fetch(request, config, context);
      assert.equal(response.status, 201);
      assert.equal(response.headers.get("X-Sub2API-Edge-Origin"), "ovh-us-01");
      assert.equal(calls.length, before + 1);
      assert.deepEqual(calls.at(-1), { url: ovh + path, body });
    }
  }
  for (status of [503, 521]) {
    for (const method of ["GET", "POST"]) {
      const before = calls.length;
      const response = await worker.fetch(new Request("https://xiaohondou.com/v1/responses", { method, ...(method === "POST" ? { body: "{}" } : {}) }), config, context);
      assert.equal(response.status, status);
      assert.equal(calls.length, before + 1);
      assert.ok(calls.at(-1).url.startsWith(ovh));
    }
  }
  await Promise.all(pending);
});

test("mode toggles through runtime refresh, KV restore and switch back", async (t) => {
  resetRoutingConfigCache(); resetRelayFailures();
  t.after(() => { resetRoutingConfigCache(); resetRelayFailures(); });
  let mode = "ovh_only", saved = null, now = 1000;
  t.mock.method(Date, "now", () => now);
  t.mock.method(globalThis, "fetch", async (request) => typeof request === "string" ?
    Response.json({ routing_mode: mode, nodes }) : new Response("ok"));
  const config = { ...env, ROUTING_CONFIG_SNAPSHOT: snapshot("regional"),
    ROUTING_CONFIG_STORE: { get: async () => saved, put: async (_key, value) => { saved = JSON.parse(value); } } };
  let current = await fetchRoutingNodes(config);
  assert.deepEqual(selectOrigins({}, rng, current, "CN"), [ovh]);
  assert.ok(saved.nodes.every((node) => node.routing_mode === "ovh_only"));
  resetRoutingConfigCache();
  const tasks = [];
  const response = await worker.fetch(new Request("https://xiaohondou.com/admin/settings"), config, { waitUntil(p) { tasks.push(p); } });
  await response.text(); await Promise.all(tasks);
  current = await fetchRoutingNodes(config);
  assert.deepEqual(selectOrigins({}, rng, current, "UNKNOWN"), [ovh]);
  mode = "regional"; now += 2000;
  current = await fetchRoutingNodes(config);
  assert.equal(selectOrigins({}, rng, current, "CN")[0], relay);
  assert.ok(saved.nodes.every((node) => node.routing_mode === "regional"));
});
