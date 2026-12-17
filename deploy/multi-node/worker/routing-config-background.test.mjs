import assert from "node:assert/strict";
import test from "node:test";
import worker from "./whole-site-dispatcher.mjs";
import { fetchRoutingNodes, resetRoutingConfigCache } from "./responses-dispatcher.mjs";

const runtime = "https://control-origin.xiaohondou.com/api/v1/gateway-routing/runtime";
const relay = "https://gateway-origin.xiaohondou.com";
const peer = "https://gateway2-origin.xiaohondou.com";
const ovh = "https://gateway-ovh-origin.xiaohondou.com";
const nodes = [
  { id: "vmiss-us-01", origin: relay, effective_weight: 100, origin_ready: true },
  { id: "vmiss-us-02", origin: peer, effective_weight: 0, origin_ready: true },
];
const snapshot = (items = nodes, updated = 1000, configURL = runtime) => JSON.stringify({
  schema_version: 1, config_url: configURL, updated_at: updated, nodes: items,
});
const env = { ROUTING_CONFIG_URL: runtime, ROUTING_CONFIG_TOKEN: "fixture-runtime-secret",
  ORIGIN_AUTH_TOKEN: "fixture-origin-secret-which-is-long-enough", ROUTING_CONFIG_SNAPSHOT: snapshot() };
function deferred() { let resolve; const promise = new Promise((done) => { resolve = done; }); return { promise, resolve }; }
async function promptly(promise) {
  let timer;
  try { return await Promise.race([promise, new Promise((_, reject) => { timer = setTimeout(() => reject(new Error("business request waited for routing refresh")), 80); })]); }
  finally { clearTimeout(timer); }
}
function setup(t, runtimeFetch, overrides = {}) {
  resetRoutingConfigCache();
  const forwarded = [], tasks = [], puts = [];
  const config = { ...env, ...overrides };
  const context = { waitUntil(task) { tasks.push(task); } };
  t.mock.method(globalThis, "fetch", async (input) => {
    if (input === runtime) return runtimeFetch();
    forwarded.push({ url: input.url, source: input.headers.get("X-Sub2API-Edge-Routing-Source"), body: input.body ? await input.text() : null });
    return new Response("ok", { status: 201 });
  });
  t.after(() => resetRoutingConfigCache());
  const request = (path = "/admin/accounts", method = "GET", country = "CN") => worker.fetch(
    Object.assign(new Request("https://xiaohondou.com" + path, { method, ...(method === "POST" ? { body: "fixture" } : {}) }), { cf: { country } }), config, context);
  return { config, context, forwarded, tasks, puts, request, drain: () => Promise.all(tasks) };
}

test("cold isolate uses OVH while an unconfirmed deployment snapshot waits for runtime", async (t) => {
  const gate = deferred();
  const fixture = setup(t, () => gate.promise);
  try {
    assert.equal((await promptly(fixture.request())).status, 201);
    assert.equal(fixture.tasks.length, 1);
    assert.equal(fixture.forwarded[0].url, ovh + "/admin/accounts");
    assert.equal(fixture.forwarded[0].source, "ovh_unconfirmed_snapshot");
  } finally { gate.resolve(Response.json({ nodes })); await fixture.drain(); }
});

test("aged confirmed memory stays available through OVH during refresh failure", async (t) => {
  let now = 10000; t.mock.method(Date, "now", () => now);
  let calls = 0;
  const gate = deferred();
  const fixture = setup(t, async () => { calls++; if (calls === 1) return Response.json({ nodes }); await gate.promise; return new Response(null, { status: 503 }); });
  await fetchRoutingNodes(fixture.config);
  try {
    now += 180 * 86400000;
    for (const [path, method] of [["/admin/accounts", "GET"], ["/assets/index.js", "GET"],
      ["/api/v1/settings/public", "GET"], ["/api/v1/payment/webhook/easypay", "GET"], ["/v1/responses", "POST"]]) {
      assert.equal((await promptly(fixture.request(path, method))).status, 201);
    }
    assert.equal(calls, 2, "concurrent business calls share one background task");
    assert.equal(fixture.tasks.length, 1);
  } finally { gate.resolve(); await fixture.drain(); }
  assert.equal(calls, 3, "the retry also runs outside business requests");
  assert.equal((await promptly(fixture.request())).status, 201);
  assert.equal(fixture.forwarded.length, 6);
  assert.equal(fixture.forwarded[4].body, "fixture");
  assert.ok(fixture.forwarded.every((r) => r.url.startsWith(ovh)));
});

test("validated background update atomically replaces routes and preserves a newly paused node", async (t) => {
  let now = 10000; t.mock.method(Date, "now", () => now);
  const gate = deferred();
  const updated = nodes.map((n) => ({ ...n, effective_weight: n.id === "vmiss-us-02" ? 100 : 0, auto_disabled: n.id !== "vmiss-us-02" }));
  let calls = 0;
  const fixture = setup(t, async () => { calls++; return calls === 1 ? gate.promise : new Response(null, { status: 503 }); });
  try {
    await promptly(Promise.all([fixture.request("/v1/responses", "POST"), fixture.request("/v1/responses", "POST")]));
    assert.ok(fixture.forwarded.every((r) => r.url.startsWith(ovh)));
  } finally { gate.resolve(Response.json({ nodes: updated })); await fixture.drain(); }
  assert.equal((await fixture.request()).status, 201);
  assert.equal(fixture.forwarded.at(-1).url, peer + "/admin/accounts");
  now += 100000000;
  await fixture.request(); await fixture.drain();
  assert.equal((await fixture.request()).status, 201);
  assert.equal(fixture.forwarded.at(-1).url, ovh + "/admin/accounts");
});

for (const failure of [401, 403, "malformed", "empty", "unexpected origin"]) {
  test(`background ${failure} keeps unconfirmed snapshots on OVH and never persists bad data`, async (t) => {
    const puts = [];
    const fixture = setup(t, () => failure === "malformed" ? new Response("{") :
      failure === "empty" ? Response.json({ nodes: [] }) : failure === "unexpected origin" ?
      Response.json({ nodes: [{ ...nodes[2], origin: "https://unapproved.example" }] }) : new Response(null, { status: failure }),
    { ROUTING_CONFIG_STORE: { get: async () => null, put: async (...args) => { puts.push(args); } } });
    assert.equal((await promptly(fixture.request())).status, 201); await fixture.drain();
    assert.equal((await fixture.request()).status, 201);
    assert.equal(puts.length, 0);
    assert.ok(fixture.forwarded.every((r) => r.url.startsWith(ovh)));
  });
}

test("a persisted regional update cannot enable relays until live confirmation after memory reset", async (t) => {
  let now = 10000; t.mock.method(Date, "now", () => now);
  let saved = null, puts = 0, hold = false; const gate = deferred();
  const updated = nodes.map((n) => ({ ...n, effective_weight: n.id === "vmiss-us-02" ? 100 : 0, auto_disabled: n.id !== "vmiss-us-02" }));
  const store = { get: async () => saved, put: async (key, value, options) => {
    assert.equal(options, undefined, "persistent snapshots must have no expiration or expirationTtl");
    assert.ok(key.includes(runtime)); saved = JSON.parse(value); puts++;
  } };
  const fixture = setup(t, () => hold ? gate.promise : Response.json({ nodes: updated }), { ROUTING_CONFIG_STORE: store });
  await fixture.request(); await fixture.drain(); assert.equal(puts, 1);
  assert.equal(saved.schema_version, 1);
  now += 2000; await fixture.request(); await fixture.drain();
  assert.equal(puts, 1, "unchanged routing does not rewrite KV on each refresh");
  resetRoutingConfigCache(); hold = true;
  try {
    assert.equal((await promptly(fixture.request())).status, 201);
    await new Promise(setImmediate);
    assert.equal((await promptly(fixture.request())).status, 201);
    assert.equal(fixture.forwarded.at(-1).url, ovh + "/admin/accounts");
    assert.equal(fixture.forwarded.at(-1).source, "ovh_unconfirmed_snapshot");
  } finally { gate.resolve(new Response(null, { status: 503 })); await fixture.drain(); }
});

test("KV read and write failures do not block or discard memory snapshots", async (t) => {
  const fixture = setup(t, () => Response.json({ nodes }), { ROUTING_CONFIG_STORE: {
    get: async () => { throw Error("KV unavailable"); }, put: async () => { throw Error("KV unavailable"); },
  } });
  assert.equal((await promptly(fixture.request())).status, 201); await fixture.drain();
  assert.equal((await promptly(fixture.request())).status, 201);
});

test("missing snapshot forwards promptly to fixed OVH while runtime recovers", async (t) => {
  const gate = deferred(); const fixture = setup(t, () => gate.promise, { ROUTING_CONFIG_SNAPSHOT: undefined });
  try {
    const response = await promptly(fixture.request());
    assert.equal(response.status, 201);
    assert.equal(response.headers.get("X-Sub2API-Edge-Fallback"), "ovh");
    assert.equal(fixture.forwarded.length, 1);
    assert.equal(fixture.forwarded[0].url, "https://gateway-ovh-origin.xiaohondou.com/admin/accounts");
  } finally { gate.resolve(Response.json({ nodes })); await fixture.drain(); }
  assert.equal((await fixture.request()).status, 201);
  assert.equal(fixture.forwarded[1].url, relay + "/admin/accounts");
});

test("a hung persistent store cannot prevent runtime refresh or hold a business request", async (t) => {
  const updated = nodes.map((n) => ({ ...n, effective_weight: n.id === "vmiss-us-02" ? 100 : 0, auto_disabled: n.id !== "vmiss-us-02" }));
  const fixture = setup(t, () => Response.json({ nodes: updated }), { ROUTING_CONFIG_STORE: {
    get: () => new Promise(() => {}), put: () => new Promise(() => {}),
  } });
  assert.equal((await promptly(fixture.request())).status, 201);
  await fixture.drain();
  assert.equal((await promptly(fixture.request())).status, 201);
  assert.equal(fixture.forwarded.at(-1).url, peer + "/admin/accounts");
  await fixture.drain();
});

test("unconfirmed recovery snapshots cannot send overseas traffic to relays", async (t) => {
  const gate = deferred();
  const items = [...nodes, { id: "ovh-us-01", origin: "https://gateway-ovh-origin.xiaohondou.com",
    effective_weight: 0, ovh_geo_effective_percent: 100, origin_ready: true, recovering: true }];
  const fixture = setup(t, () => gate.promise, { ROUTING_CONFIG_SNAPSHOT: snapshot(items) });
  try {
    assert.equal((await promptly(fixture.request("/v1/responses", "POST", "US"))).status, 201);
    assert.equal(fixture.forwarded[0].url, ovh + "/v1/responses");
  } finally { gate.resolve(Response.json({ nodes: items })); await fixture.drain(); }
});

for (const savedMode of [undefined, "regional"]) {
  test(`old deployment and persisted mode ${savedMode} never revive relays during OVH-only refresh`, async (t) => {
    const gate = deferred();
    const old = { schema_version: 1, config_url: runtime, updated_at: 2000, routing_mode: savedMode, nodes };
    const fixture = setup(t, () => gate.promise, { ROUTING_CONFIG_SNAPSHOT: JSON.stringify({ ...old, updated_at: 1000 }),
      ROUTING_CONFIG_STORE: { get: async () => old, put: async () => {} },
    });
    try {
      for (const country of ["CN", "US", "XX"]) {
        assert.equal((await promptly(fixture.request("/v1/responses", "POST", country))).status, 201);
        await new Promise(setImmediate);
      }
      assert.ok(fixture.forwarded.every((r) => r.url.startsWith(ovh)));
      assert.ok(fixture.forwarded.every((r) => r.source === "ovh_unconfirmed_snapshot"));
    } finally { gate.resolve(Response.json({ routing_mode: "ovh_only", nodes })); await fixture.drain(); }
    await fixture.request("/v1/responses", "POST");
    assert.equal(fixture.forwarded.at(-1).source, "snapshot");
    assert.ok(fixture.forwarded.every((r) => r.url.startsWith(ovh)));
  });
}

test("idle warm isolates cannot revive a regional mode older than thirty seconds", async (t) => {
  let now = 10000; t.mock.method(Date, "now", () => now);
  let mode = "regional", hold = false; const gate = deferred();
  const fixture = setup(t, () => hold ? gate.promise : Response.json({ routing_mode: mode, nodes }));
  await fetchRoutingNodes(fixture.config);
  await fixture.request();
  assert.equal(fixture.forwarded.at(-1).url, relay + "/admin/accounts");
  mode = "ovh_only"; hold = true; now += 29_999;
  try {
    await promptly(fixture.request());
    assert.equal(fixture.forwarded.at(-1).url, relay + "/admin/accounts", "recent confirmations keep the regional contract");
    now += 2;
    for (const country of ["CN", "US", "XX"]) {
      await promptly(fixture.request("/v1/responses", "POST", country));
      assert.equal(fixture.forwarded.at(-1).url, ovh + "/v1/responses");
      assert.equal(fixture.forwarded.at(-1).source, "ovh_unconfirmed_snapshot");
    }
  } finally { gate.resolve(Response.json({ routing_mode: mode, nodes })); await fixture.drain(); }
  await fixture.request();
  assert.equal(fixture.forwarded.at(-1).url, ovh + "/admin/accounts");
  assert.equal(fixture.forwarded.at(-1).source, "snapshot");
  hold = false; mode = "regional"; now += 2000;
  await fetchRoutingNodes(fixture.config);
  await fixture.request();
  assert.equal(fixture.forwarded.at(-1).url, relay + "/admin/accounts");
});
