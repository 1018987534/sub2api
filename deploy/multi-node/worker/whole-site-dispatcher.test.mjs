import assert from "node:assert/strict";
import test from "node:test";
import worker, { resetRelayFailures } from "./whole-site-dispatcher.mjs";
import { fetchRoutingNodes, resetRoutingConfigCache } from "./responses-dispatcher.mjs";

const runtime = "https://control-origin.xiaohondou.com/api/v1/gateway-routing/runtime";
const ordinary = "https://gateway-origin.xiaohondou.com";
const overseas = "https://gateway-ovh-origin.xiaohondou.com";
const env = {
  ROUTING_CONFIG_URL: runtime,
  ROUTING_CONFIG_TOKEN: "test-runtime-token",
  ORIGIN_AUTH_TOKEN: "test-origin-token-which-is-long-enough",
};
const nodes = [
  { id: "vmiss-us-01", origin: ordinary, effective_weight: 40, origin_ready: true },
  { id: "vmiss-us-02", origin: "https://gateway2-origin.xiaohondou.com", effective_weight: 0, origin_ready: true },
  { id: "ovh-us-01", origin: overseas, effective_weight: 0, ovh_geo_effective_percent: 100, origin_ready: true },
];

function request(path, country, init) {
  return Object.assign(new Request(`https://xiaohondou.com${path}`, init), { cf: { country } });
}

async function setup(t, fetchOrigin, payload = nodes, warm = true) {
  resetRoutingConfigCache();
  resetRelayFailures();
  env.ROUTING_CONFIG_SNAPSHOT = JSON.stringify({ schema_version: 1, config_url: runtime, updated_at: 0, nodes: payload });
  const old = globalThis.fetch;
  t.after(() => { globalThis.fetch = old; resetRoutingConfigCache(); resetRelayFailures(); });
  const calls = [];
  globalThis.fetch = async (req, init) => {
    if (req === runtime) {
      assert.equal(init.headers["X-Gateway-Routing-Token"], env.ROUTING_CONFIG_TOKEN);
      return Response.json({ data: { nodes: payload } });
    }
    assert.ok(req instanceof Request);
    calls.push(req);
    return fetchOrigin(req, calls.length);
  };
  if (warm) await fetchRoutingNodes(env);
  return calls;
}

test("HTTP redirects every site path to the same HTTPS URL before any routing or body access", async (t) => {
  const original = globalThis.fetch;
  t.after(() => { globalThis.fetch = original; });
  globalThis.fetch = async () => { throw new Error("HTTP must not reach configuration or origin"); };
  const paths = ["/", "/login", "/register", "/redeem", "/admin/welfare", "/assets/index.js",
    "/api/v1/settings/public", "/v1/models", "/v1/responses",
    "/api/v1/payment/webhook/easypay?signature=fixture%2Bsig&x=1&x=2",
    "/brand-new/%E5%85%91%E6%8D%A2%2Ffile?next=%2Fredeem%3Fcode%3Dx"];
  for (const method of ["GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"]) {
    for (const path of paths) {
      const req = new Request("http://xiaohondou.com" + path, { method,
        ...(!["GET", "HEAD"].includes(method) ? { body: "fixture-body" } : {}),
        headers: { Authorization: "Bearer fixture-secret", Cookie: "session=fixture-secret",
          Host: "other.example", "X-Forwarded-Host": "other.example", "X-Forwarded-Proto": "https" },
      });
      const result = await worker.fetch(req, {}, { waitUntil() { throw new Error("no background work"); } });
      assert.equal(result.status, 308);
      assert.equal(result.headers.get("location"), "https://xiaohondou.com" + path);
      assert.equal(result.headers.get("set-cookie"), null);
      assert.equal(result.headers.get("authorization"), null);
      assert.equal(await result.text(), "");
      assert.equal(req.bodyUsed, false);
      if (req.body) assert.equal(await req.text(), "fixture-body");
    }
  }
});

test("HTTP redirects never accept another hostname and HTTPS does not loop on spoofed protocol headers", async (t) => {
  assert.equal((await worker.fetch(new Request("http://other.example/redeem"), {})).status, 421);
  const calls = await setup(t, () => new Response("ok"));
  const response = await worker.fetch(request("/redeem", "US", { headers: { "X-Forwarded-Proto": "http" } }), env);
  assert.equal(response.status, 200);
  assert.equal(response.headers.get("location"), null);
  assert.equal(calls.length, 1);
});

test("retired DMIT never receives a cold request from deployment or persisted snapshots", async (t) => {
  for (const persisted of [false, true]) {
    await t.test(`persisted=${persisted}`, async (sub) => {
      const calls = await setup(sub, () => new Response("ok"), nodes, false);
      const stale = { schema_version: 1, config_url: runtime, updated_at: Date.now(),
        nodes: [{ id: "dmit-us-01", origin: "https://gateway3-origin.xiaohondou.com",
          effective_weight: 100, origin_ready: true }] };
      env.ROUTING_CONFIG_SNAPSHOT = JSON.stringify(stale);
      if (persisted) env.ROUTING_CONFIG_STORE = { get: async () => stale, put: async () => {} };
      sub.after(() => { delete env.ROUTING_CONFIG_STORE; });
      globalThis.fetch = async (req) => {
        if (req === runtime) return new Promise(() => {});
        calls.push(req);
        return new Response("ok");
      };
      const context = { waitUntil() {} };
      for (let i = 0; i < 2; i++) {
        const result = await worker.fetch(request("/v1/responses", "CN", {
          method: "POST", body: "{}", headers: { "Content-Length": "2" },
        }), env, context);
        assert.equal(result.status, 200);
        assert.equal(new URL(calls.at(-1).url).origin, overseas);
        await new Promise((resolve) => setImmediate(resolve));
      }
      assert.equal(calls.length, 2);
    });
  }
});

test("all paths, including new paths and callbacks, use the same country rule", async (t) => {
  const calls = await setup(t, () => new Response("ok"));
  const paths = ["/", "/admin/settings", "/assets/index-e3d2.js", "/api/v1/auth/login",
    "/v1/responses", "/v1/messages", "/v1/models", "/v1/images/generations",
    "/api/v1/payment/webhook/easypay?signature=fixture%2Bsig", "/brand-new/path%2Ffile?x=1&x=2"];
  for (const [country, expected] of [["CN", ordinary], ["XX", ordinary], ["US", overseas]]) {
    for (const path of paths) {
      assert.equal((await worker.fetch(request(path, country), env)).status, 200);
      assert.equal(calls.at(-1).url, expected + path);
    }
  }
  assert.equal(calls.length, 3 * paths.length);
});

test("preserves the body, authentication, cookies and redirect, overwrites spoofed metadata", async (t) => {
  const headers = new Headers({ Location: "/admin", "Set-Cookie": "auth=fixture; Secure" });
  const calls = await setup(t, () => new Response(null, { status: 303, headers }));
  const body = '{"value":19}';
  const resp = await worker.fetch(request("/api/v1/admin/settings", "CN", {
    method: "PUT", body,
    headers: {
      Authorization: "Bearer fixture", Cookie: "session=fixture",
      "CF-Connecting-IP": "203.0.113.20", "X-Forwarded-For": "203.0.113.99",
      "X-Real-IP": "203.0.113.99", "X-Sub2API-Origin-Auth": "fake",
      "X-Sub2API-Client-IP": "203.0.113.99", "X-Sub2API-Node-ID": "fake",
      "X-Intelligence-Request": "one-use-untrusted-receipt",
    },
  }), env);
  // Consume in the fetch stub in production; a clone held by the test may be inspected here.
  assert.equal(calls.length, 1);
  assert.equal(calls[0].method, "PUT");
  assert.equal(await calls[0].text(), body);
  assert.equal(calls[0].headers.get("authorization"), "Bearer fixture");
  assert.equal(calls[0].headers.get("cookie"), "session=fixture");
  assert.equal(calls[0].headers.get("x-sub2api-origin-auth"), env.ORIGIN_AUTH_TOKEN);
  assert.equal(calls[0].headers.get("x-sub2api-client-ip"), "203.0.113.20");
  assert.equal(calls[0].headers.get("x-real-ip"), "203.0.113.20");
  assert.equal(calls[0].headers.get("x-forwarded-for"), null);
  assert.equal(calls[0].headers.get("x-sub2api-node-id"), null);
  assert.equal(calls[0].headers.get("x-intelligence-request"), "one-use-untrusted-receipt");
  assert.equal(calls[0].redirect, "manual");
  assert.equal(resp.headers.get("location"), "/admin");
  assert.equal(resp.headers.get("set-cookie"), "auth=fixture; Secure");
});

test("limited admission may retry; ambiguous POST and side-effectful GET never retry", async (t) => {
  for (const kind of ["nonce-match", "nonce-wrong", "ambiguous", "disconnect"]) {
    await t.test(kind, async (sub) => {
      const calls = await setup(sub, async (req, n) => {
        if (req.body) assert.equal(await req.text(), "fixture");
        if (n > 1) return new Response("processed");
        if (kind === "disconnect") throw new Error("disconnect");
        if (kind === "ambiguous") return new Response("bad gateway", { status: 502 });
        return new Response(null, { status: 503, headers: {
          "X-Sub2API-Ingress-Reject": "node_capacity",
          "X-Sub2API-Edge-Capacity-Nonce": kind === "nonce-match" ? req.headers.get("X-Sub2API-Edge-Capacity-Nonce") : "other",
        } });
      }, nodes.map((n) => n.id === "vmiss-us-02" ? { ...n, effective_weight: 60 } : n));
      const write = request("/v1/responses", "CN", { method: "POST", body: "fixture", headers: { "Content-Length": "7" } });
      const actual = await worker.fetch(kind === "ambiguous" ? request("/api/v1/payment/webhook/easypay", "CN") : write, env);
      assert.equal(calls.length, kind === "nonce-match" ? 2 : 1);
      assert.equal(actual.status, { "nonce-match": 200, "nonce-wrong": 503, ambiguous: 502, disconnect: 503 }[kind]);
      if (calls.length > 1) assert.notEqual(calls[0].url, calls[1].url);
    });
  }
});

test("unknown-length and large uploads are streamed without retention for failover", async (t) => {
  for (const length of [null, "2097152"]) {
    await t.test(String(length), async (sub) => {
      const calls = await setup(sub, (req) => new Response(null, { status: 503, headers: {
        "X-Sub2API-Ingress-Reject": "node_capacity", "X-Sub2API-Edge-Capacity-Nonce": req.headers.get("X-Sub2API-Edge-Capacity-Nonce"),
      } }), nodes.map((n) => n.id === "vmiss-us-02" ? { ...n, effective_weight: 60 } : n));
      const headers = length === null ? {} : { "Content-Length": length };
      assert.equal((await worker.fetch(request("/upload", "CN", { method: "POST", body: "fixture", headers }), env)).status, 503);
      assert.equal(calls.length, 1);
    });
  }
});

test("OVH covers unavailable, drained and invalid routing pools without trusting unexpected origins", async (t) => {
  for (const payload of [nodes.map((node) => ({ ...node, auto_disabled: node.id !== "ovh-us-01" })),
    nodes.map((node) => ({ ...node, origin_ready: node.id === "ovh-us-01" })),
    nodes.map((node) => ({ ...node, effective_weight: 0, monitor_stale: true, auto_disabled: true })),
    nodes.map((node) => node.id === "vmiss-us-01" ? { ...node, origin: "https://other.example" } : node)]) {
    await t.test("invalid or unavailable pool", async (sub) => {
      const calls = await setup(sub, () => new Response("ok"), payload);
      for (const country of ["CN", "XX", "US"]) {
        const result = await worker.fetch(request("/", country), env);
        assert.equal(result.status, 200);
        assert.equal(calls.at(-1).url, overseas + "/");
        if (country !== "US" || payload.some((n) => n.auto_disabled || n.monitor_stale)) {
          assert.equal(result.headers.get("X-Sub2API-Edge-Origin"), "ovh-us-01");
        }
      }
      assert.equal(calls.length, 3);
    });
  }
});

test("OVH handles an unavailable startup snapshot without waiting for runtime", async (t) => {
  const calls = await setup(t, () => new Response("ok"), nodes, false);
  delete env.ROUTING_CONFIG_SNAPSHOT;
  const result = await worker.fetch(request("/v1/responses", "CN", {
    method: "POST", body: "fixture", headers: { "Content-Length": "7" },
  }), env);
  assert.equal(result.status, 200);
  assert.equal(calls.length, 1);
  assert.equal(calls[0].url, overseas + "/v1/responses");
  assert.equal(result.headers.get("X-Sub2API-Edge-Fallback"), "ovh");
});

test("relays rejecting admission or Cloudflare connections fall through to OVH", async (t) => {
  for (const kind of ["capacity", "connection"]) {
    await t.test(kind, async (sub) => {
      const bodies = [];
      const calls = await setup(sub, async (req) => {
        bodies.push(await req.text());
        if (new URL(req.url).origin === overseas) return new Response("processed");
        return new Response(null, kind === "capacity" ? { status: 503, headers: {
          "X-Sub2API-Ingress-Reject": "node_capacity",
          "X-Sub2API-Edge-Capacity-Nonce": req.headers.get("X-Sub2API-Edge-Capacity-Nonce"),
        } } : { status: 521 });
      });
      const result = await worker.fetch(request("/v1/responses", "CN", {
        method: "POST", body: "fixture", headers: { "Content-Length": "7", Authorization: "Bearer fixture" },
      }), env);
      assert.equal(result.status, 200);
      assert.deepEqual(calls.map((r) => new URL(r.url).origin), [ordinary, overseas]);
      assert.deepEqual(bodies, ["fixture", "fixture"]);
      assert.equal(calls[1].headers.get("Authorization"), "Bearer fixture");
      assert.equal(result.headers.get("X-Sub2API-Edge-Fallback"), "ovh");
    });
  }
});

test("a disconnected relay falls back for reads and is bypassed for the next write", async (t) => {
  const calls = await setup(t, (req) => {
    if (new URL(req.url).origin !== overseas) throw new Error("connection lost");
    return new Response("ok");
  });
  assert.equal((await worker.fetch(request("/admin/dashboard", "CN"), env)).status, 200);
  assert.deepEqual(calls.map((r) => new URL(r.url).origin), [ordinary, overseas]);
  const result = await worker.fetch(request("/v1/responses", "CN", { method: "POST", body: "fixture" }), env);
  assert.equal(result.status, 200);
  assert.equal(calls.length, 3);
  assert.equal(calls.at(-1).url, overseas + "/v1/responses");
});

test("unknown-length JSON bodies within the bound can fail over without changing bytes", async (t) => {
  const bodies = [];
  const calls = await setup(t, async (req) => {
    bodies.push(await req.text());
    return new URL(req.url).origin === overseas ? new Response("ok") : new Response(null, { status: 521 });
  });
  const body = JSON.stringify({ input: "fixture", stream: true });
  const result = await worker.fetch(request("/v1/responses", "CN", {
    method: "POST", body, headers: { "Content-Type": "application/json" },
  }), env);
  assert.equal(result.status, 200);
  assert.equal(calls.length, 2);
  assert.deepEqual(bodies, [body, body]);
});

test("application model errors are returned once without treating them as relay failures", async (t) => {
  const calls = await setup(t, () => Response.json({ error: "provider failed" }, {
    status: 503, headers: { "X-Request-ID": "fixture" },
  }));
  for (let i = 0; i < 2; i++) {
    const result = await worker.fetch(request("/v1/responses", "CN", {
      method: "POST", body: "fixture", headers: { "Content-Length": "7" },
    }), env);
    assert.equal(result.status, 503);
    assert.equal(calls.at(-1).url, ordinary + "/v1/responses");
  }
  assert.equal(calls.length, 2);
});

test("a node removed from the authoritative runtime does not break the remaining routes", async (t) => {
  const calls = await setup(t, () => new Response("ok"), nodes.filter((node) => node.id !== "vmiss-us-02"));
  assert.equal((await worker.fetch(request("/admin/settings", "CN"), env)).status, 200);
  assert.equal(calls[0].url, ordinary + "/admin/settings");
});

test("confirmed runtime with pending readiness still permits an otherwise eligible relay", async (t) => {
  const calls = await setup(t, () => new Response("ok"), nodes.map((node) => ({ ...node, origin_ready: undefined })));
  assert.equal((await worker.fetch(request("/admin/settings", "CN"), env)).status, 200);
  assert.equal(calls[0].url, ordinary + "/admin/settings");
});

for (const kind of ["http", "exception"]) {
  test(`internal ${kind} diagnostics identify the origin without recording request secrets`, async (t) => {
    const warnings = [];
    t.mock.method(console, "warn", (...args) => warnings.push(args));
    const calls = await setup(t, () => {
      if (kind === "exception") throw new TypeError("PRIVATE-ERROR-MESSAGE");
      return new Response("PRIVATE-RESPONSE-BODY", { status: 520, headers: { "X-Request-ID": "fixture" } });
    });
    const result = await worker.fetch(request("/v1/responses?secret=PRIVATE-QUERY", "CN", {
      method: "POST", body: "PRIVATE-BODY", headers: { Authorization: "Bearer PRIVATE-TOKEN",
        Cookie: "session=PRIVATE-COOKIE", "CF-Ray": "abc123-HKG", "Content-Length": "12" },
    }), env);
    assert.equal(result.status, kind === "http" ? 520 : 503);
    assert.equal(calls.length, 1, "diagnostics must not replay an ambiguous write");
    assert.deepEqual(warnings, [["edge_origin_failure", {
      origin_node_id: "vmiss-us-01", routing_source: "snapshot", endpoint: "responses", method: "POST",
      status: kind === "http" ? 520 : 503, ray_id: "abc123-HKG", retrying: false,
      error_name: kind === "http" ? null : "TypeError",
    }]]);
    assert.ok(!JSON.stringify(warnings).includes("PRIVATE-"));
  });
}

test("failure diagnostics classify private paths without recording them", async (t) => {
  const warnings = []; t.mock.method(console, "warn", (...args) => warnings.push(args));
  await setup(t, () => new Response(null, { status: 503, headers: { "X-Request-ID": "fixture" } }));
  await worker.fetch(request("/api/v1/payment/PRIVATE-ID?token=PRIVATE-QUERY", "CN", {
    method: "POST", body: "PRIVATE-BODY", headers: { "CF-Ray": "bad ray PRIVATE-HEADER" },
  }), env);
  assert.equal(warnings[0][1].endpoint, "site");
  assert.equal(warnings[0][1].ray_id, null);
  assert.ok(!JSON.stringify(warnings).includes("PRIVATE-"));
});
