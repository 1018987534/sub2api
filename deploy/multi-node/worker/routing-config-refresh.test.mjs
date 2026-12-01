import assert from "node:assert/strict";
import test from "node:test";
import worker from "./whole-site-dispatcher.mjs";
import { fetchRoutingNodes, resetRoutingConfigCache } from "./responses-dispatcher.mjs";

const runtime = "https://control-origin.xiaohondou.com/api/v1/gateway-routing/runtime";
const relay = "https://gateway3-origin.xiaohondou.com";
const env = {
  ROUTING_CONFIG_URL: runtime,
  ROUTING_CONFIG_TOKEN: "fixture-runtime-secret",
  ORIGIN_AUTH_TOKEN: "fixture-origin-secret-long-enough",
};
const nodes = [
  { id: "vmiss-us-01", origin: "https://gateway-origin.xiaohondou.com", effective_weight: 0, auto_disabled: true },
  { id: "dmit-us-01", origin: relay, effective_weight: 100, origin_ready: true },
];
const payload = () => Response.json({ data: { nodes } });

function setup(t, fetch) {
  resetRoutingConfigCache();
  t.mock.method(globalThis, "fetch", fetch);
  t.after(resetRoutingConfigCache);
}

for (const failure of ["network", "timeout", "body disconnect", 429, 502, 503]) {
  test(`routing refresh recovers from one transient ${failure}`, async (t) => {
    let calls = 0;
    setup(t, async (url, options) => {
      assert.equal(url, runtime);
      assert.equal(options.headers["X-Gateway-Routing-Token"], env.ROUTING_CONFIG_TOKEN);
      assert.equal(options.redirect, "manual");
      if (++calls > 1) return payload();
      if (failure === "network") throw new TypeError("connection reset");
      if (failure === "timeout") throw new DOMException("timed out", "TimeoutError");
      if (failure === "body disconnect") {
        return new Response(new ReadableStream({ start(controller) { controller.error(new TypeError("body disconnected")); } }));
      }
      return new Response("temporary failure", { status: failure });
    });
    const metadata = {};
    const result = await fetchRoutingNodes(env, metadata);
    assert.equal(calls, 2);
    assert.equal(metadata.source, "refresh_retry");
    assert.equal(result.find((node) => node.id === "vmiss-us-01").auto_disabled, true);
    assert.equal(result.find((node) => node.id === "dmit-us-01").effective_weight, 100);
    assert.deepEqual(await fetchRoutingNodes(env), result);
    assert.equal(calls, 2, "successful retry is cached for the normal one-second TTL");
  });
}

test("routing refresh gives recovery enough time for the monitor's two five-second stages", async (t) => {
  const budgets = [];
  const signals = [];
  t.mock.method(AbortSignal, "timeout", (milliseconds) => {
    budgets.push(milliseconds);
    return new AbortController().signal;
  });
  setup(t, async (_url, options) => {
    signals.push(options.signal);
    if (signals.length === 1) throw new DOMException("timed out", "TimeoutError");
    return payload();
  });
  await fetchRoutingNodes(env);
  assert.deepEqual(budgets, [2000, 10000]);
  assert.notEqual(signals[0], signals[1]);
});

for (const [path, method] of [
  ["/admin/accounts", "GET"],
  ["/assets/index-fixture.js", "GET"],
  ["/api/v1/settings/public", "GET"],
  ["/api/v1/payment/webhook/easypay", "GET"],
  ["/v1/responses", "POST"],
]) {
  test(`routing recovery forwards ${method} ${path} exactly once`, async (t) => {
    let configCalls = 0;
    const forwarded = [];
    setup(t, async (input) => {
      if (input === runtime) return ++configCalls === 1 ? new Response(null, { status: 503 }) : payload();
      forwarded.push(input);
      if (method === "POST") assert.equal(await input.text(), "fixture");
      return new Response("ok");
    });
    const request = Object.assign(new Request("https://xiaohondou.com" + path, {
      method, ...(method === "POST" ? { body: "fixture" } : {}),
    }), { cf: { country: "CN" } });
    assert.equal((await worker.fetch(request, env)).status, 200);
    assert.equal(configCalls, 2);
    assert.equal(forwarded.length, 1);
    assert.equal(forwarded[0].url, relay + path);
    assert.equal(forwarded[0].headers.get("X-Sub2API-Edge-Routing-Source"), "refresh_retry");
  });
}

test("concurrent expired requests share recovery and observe newly disabled nodes", async (t) => {
  let now = 1000000;
  t.mock.method(Date, "now", () => now);
  let release;
  const gate = new Promise((resolve) => { release = resolve; });
  const forwarded = [];
  let configCalls = 0;
  setup(t, async (input) => {
    if (input !== runtime) { forwarded.push(input.url); return new Response("ok"); }
    configCalls += 1;
    if (configCalls === 1) return Response.json({ nodes: nodes.map((node) => ({
      ...node, effective_weight: node.id === "vmiss-us-01" ? 100 : 0, auto_disabled: false,
    })) });
    if (configCalls === 2) { await gate; throw new TypeError("connection reset"); }
    return payload();
  });
  await fetchRoutingNodes(env);
  now += 1000;
  const request = () => worker.fetch(Object.assign(new Request("https://xiaohondou.com/admin/accounts"), { cf: { country: "CN" } }), env);
  const first = request();
  const second = request();
  assert.deepEqual(forwarded, []);
  release();
  assert.deepEqual((await Promise.all([first, second])).map((response) => response.status), [200, 200]);
  assert.equal(configCalls, 3, "one shared initial refresh and one shared retry");
  assert.deepEqual(forwarded, [relay + "/admin/accounts", relay + "/admin/accounts"]);
});

for (const failure of [401, 403, "malformed JSON", "invalid inventory"]) {
  test(`routing recovery rejects ${failure} without retry or origin traffic`, async (t) => {
    let configCalls = 0;
    setup(t, async (input) => {
      assert.equal(input, runtime, "failed configuration never forwards a user request");
      configCalls += 1;
      if (failure === "malformed JSON") return new Response("{");
      if (failure === "invalid inventory") return Response.json({ nodes: [] });
      return new Response(null, { status: failure });
    });
    const response = await worker.fetch(new Request("https://xiaohondou.com/admin/accounts"), env);
    assert.equal(response.status, 503);
    assert.equal(configCalls, 1);
    assert.equal(response.headers.get("cache-control"), "no-store");
  });
}

test("exhausted routing recovery rejects old positive weights and can recover on the next request", async (t) => {
  let now = 1000000;
  t.mock.method(Date, "now", () => now);
  let configCalls = 0;
  const forwarded = [];
  setup(t, async (input) => {
    if (input !== runtime) { forwarded.push(input.url); return new Response("ok"); }
    configCalls += 1;
    if ([2, 3].includes(configCalls)) return new Response(null, { status: 503 });
    return payload();
  });
  await fetchRoutingNodes(env);
  now += 1000;
  const request = () => worker.fetch(new Request("https://xiaohondou.com/admin/accounts"), env);
  const failed = await request();
  assert.equal(failed.status, 503);
  assert.equal(configCalls, 3);
  assert.deepEqual(forwarded, []);
  assert.equal((await request()).status, 200);
  assert.equal(configCalls, 4);
  assert.deepEqual(forwarded, [relay + "/admin/accounts"]);
});
