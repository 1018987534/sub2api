import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";

import responsesDispatcher, {
  classifyCountry,
  fetchRoutingNodes,
  normalizeRuntimeNodes,
  resetRoutingConfigCache,
  resolveRoutingNodes,
  selectOrigins,
  staticRoutingNodes,
} from "./responses-dispatcher.mjs";

const env = {
  BWG_US_01_ORIGIN: "https://control.example",
  BWG_US_01_PERCENT: "25",
  VMISS_US_01_ORIGIN: "https://old.example",
  VMISS_US_01_PERCENT: "20",
  YT_US_01_ORIGIN: "https://yt.example",
  YT_US_01_PERCENT: "40",
  VMISS_US_02_ORIGIN: "https://new.example",
  VMISS_US_02_PERCENT: "10",
  DMIT_US_01_ORIGIN: "https://dmit.example",
  DMIT_US_01_PERCENT: "5",
};

for (const path of ["/v1/chat/completions", "/chat/completions"]) {
  test(`Chat Completions routing contract: ${path}`, async () => {
    const config = readFileSync(new URL("./wrangler.toml", import.meta.url), "utf8");
    assert.ok(config.includes(`pattern = "xiaohondou.com${path}*"`));
    const nginx = readFileSync(new URL("../nginx/sub2api-gateway.conf.example", import.meta.url), "utf8");
    const allowed = [...nginx.matchAll(/location ~ (\S+) \{/g)].some((match) => new RegExp(match[1]).test(path));
    assert.ok(allowed, "gateway Nginx must admit the routed endpoint");
    const originalFetch = globalThis.fetch;
    const body = JSON.stringify({ model: "gpt-6-astra", messages: [{ role: "user", content: "fixture" }], stream: true });
    try {
      for (const status of [200, 503]) {
        resetRoutingConfigCache();
        let modelCalls = 0;
        globalThis.fetch = async (input) => {
          if (String(input) === "https://control.example/runtime") {
            return Response.json({ nodes: [
              { id: "dmit", origin: "https://dmit.example", effective_weight: 0 },
              { id: "active", origin: "https://active.example", effective_weight: 100 },
              { id: "peer", origin: "https://peer.example", effective_weight: 0 },
            ] });
          }
          modelCalls++;
          assert.equal(input.url, `https://active.example${path}`);
          assert.equal(input.headers.get("Authorization"), "Bearer fixture-key");
          assert.equal(await input.text(), body);
          return new Response(status === 200 ? "data: [DONE]\n\n" : '{"error":"upstream failure"}', {
            status, headers: { "Content-Type": status === 200 ? "text/event-stream" : "application/json" },
          });
        };
        const response = await responsesDispatcher.fetch(new Request(`https://xiaohondou.com${path}`, {
          method: "POST", headers: { Authorization: "Bearer fixture-key", "Content-Type": "application/json" }, body,
        }), { ROUTING_CONFIG_URL: "https://control.example/runtime" });
        assert.equal(response.status, status);
        assert.equal(modelCalls, 1, "ordinary failures must not replay a billable POST");
        if (status === 200) assert.equal(await response.text(), "data: [DONE]\n\n");
      }
    } finally {
      globalThis.fetch = originalFetch;
      resetRoutingConfigCache();
    }
  });
}

function originsFor(randomValue, nodes = null) {
  return selectOrigins(
    env,
    {
      getRandomValues(target) {
        target[0] = randomValue;
        return target;
      },
    },
    nodes,
  );
}

function assertOriginSelection(randomValue, expectedFirst, expectedOrigins, nodes = null) {
  const origins = originsFor(randomValue, nodes);
  assert.equal(origins[0], expectedFirst);
  assert.deepEqual([...origins].sort(), [...expectedOrigins].sort());
}

test("selects surviving static nodes by relative weight even with obsolete YT bindings", () => {
  const allOrigins = [
    "https://control.example",
    "https://old.example",
    "https://new.example",
    "https://dmit.example",
  ];
  assertOriginSelection(0, "https://control.example", allOrigins);
  assertOriginSelection(25, "https://old.example", allOrigins);
  assertOriginSelection(45, "https://new.example", allOrigins);
  assertOriginSelection(55, "https://dmit.example", allOrigins);
  const config = readFileSync(new URL("./wrangler.toml", import.meta.url), "utf8");
  assert.doesNotMatch(config, /YT_US_01_|gateway154-origin/);
});

test("uses arbitrary runtime ratios and omits zero-weight nodes", () => {
  const nodes = [
    { origin: "https://control.example", effective_weight: 5 },
    { origin: "https://old.example", effective_weight: 0 },
    { origin: "https://yt.example", effective_weight: 3 },
    { origin: "https://new.example", effective_weight: 1 },
  ];
  const activeOrigins = [
    "https://control.example",
    "https://yt.example",
    "https://new.example",
  ];
  assertOriginSelection(5, "https://yt.example", activeOrigins, nodes);
  assertOriginSelection(8, "https://new.example", activeOrigins, nodes);
});

test("tries the configured zero-weight capacity fallback before random peers", () => {
  const nodes = normalizeRuntimeNodes({
    data: {
      overflow_node_id: "fallback",
      nodes: [
        {
          id: "primary",
          origin: "https://primary.example",
          target_weight: 70,
          effective_weight: 70,
        },
        {
          id: "peer",
          origin: "https://peer.example",
          target_weight: 30,
          effective_weight: 30,
        },
        {
          id: "fallback",
          origin: "https://fallback.example",
          target_weight: 0,
          effective_weight: 0,
          auto_disabled: false,
          origin_ready: true,
        },
      ],
    },
  });

  assert.deepEqual(originsFor(0, nodes), [
    "https://primary.example",
    "https://fallback.example",
    "https://peer.example",
  ]);
});

test("packet-loss pauses exclude a node from weighted and capacity fallback routing until restored", () => {
  const payload = {
    overflow_node_id: "yt",
    nodes: [
      { id: "peer", origin: "https://peer.example", target_weight: 30, effective_weight: 30 },
      { id: "yt", origin: "https://yt.example", target_weight: 70, effective_weight: 0, auto_disabled: true, auto_disabled_reason: "packet_loss" },
    ],
  };
  const paused = normalizeRuntimeNodes(payload);
  for (let roll = 0; roll < 100; roll++) {
    assert.deepEqual(originsFor(roll, paused), ["https://peer.example"]);
  }
  payload.nodes[1].effective_weight = 70;
  payload.nodes[1].auto_disabled = false;
  assert.equal(originsFor(30, normalizeRuntimeNodes(payload))[0], "https://yt.example");
});

test("exhausted weighted nodes use only a verified, configured standby", () => {
  const nodes = normalizeRuntimeNodes({overflow_node_id:"standby", nodes: [
    {id:"primary", origin:"https://primary.example", target_weight:100, effective_weight:0, auto_disabled:true},
    {id:"standby", origin:"https://standby.example", target_weight:0, effective_weight:0, origin_ready:true},
    {id:"stale", origin:"https://stale.example", target_weight:0, effective_weight:0, monitor_stale:true},
    {id:"bad", origin:"https://bad.example", target_weight:0, effective_weight:0, auto_disabled:true},
  ]});
  for (let roll=0; roll<100; roll++) {
    assert.deepEqual(originsFor(roll,nodes),["https://standby.example"]);
  }
});

test("all paused nodes remain excluded even during exhaustion", () => {
  const nodes = normalizeRuntimeNodes({nodes: [
    {id:"primary", origin:"https://primary.example", target_weight:100, effective_weight:0, auto_disabled:true},
    {id:"standby", origin:"https://standby.example", target_weight:0, effective_weight:0, auto_disabled:true},
  ]});
  for (let roll=0; roll<100; roll++) {
    assert.deepEqual(originsFor(roll,nodes),[]);
  }
  assert.deepEqual(selectOrigins({}, {getRandomValues(a) {a[0]=0; return a;}}, []), []);
});

test("emergency standby forwards a POST once without changing its body", async () => {
  const originalFetch=globalThis.fetch;
  const calls=[];
  resetRoutingConfigCache();
  try {
    globalThis.fetch=async (input) => {
      if (typeof input === "string") return Response.json({overflow_node_id:"standby",nodes:[
        {id:"primary", origin:"https://primary.example", target_weight:100, effective_weight:0, auto_disabled:true},
        {id:"standby", origin:"https://standby.example", target_weight:0, effective_weight:0, origin_ready:true},
      ]});
      calls.push({url:input.url, body:await input.text()});
      return new Response("data: [DONE]\n\n",{headers:{"Content-Type":"text/event-stream"}});
    };
    const response=await responsesDispatcher.fetch(new Request("https://xiaohondou.com/v1/responses", {
      method:"POST",body:'{"model":"fixture","input":"hello"}',
    }),{ROUTING_CONFIG_URL:"https://control.example/runtime"});
    assert.equal(response.status,200);
    assert.equal(await response.text(),"data: [DONE]\n\n");
    assert.deepEqual(calls,[{url:"https://standby.example/v1/responses",body:'{"model":"fixture","input":"hello"}'}]);
  } finally {
    globalThis.fetch=originalFetch;
    resetRoutingConfigCache();
  }
});

test("default runtime cache observes a pause after one second", async () => {
  const originalFetch=globalThis.fetch;
  const originalNow=Date.now;
  let now=10000, calls=0;
  resetRoutingConfigCache();
  try {
    Date.now=()=>now;
    globalThis.fetch=async ()=> {
      calls++;
      return Response.json({nodes:[{id:"yt",origin:"https://yt.example",target_weight:100,effective_weight:calls===1?100:0,auto_disabled:calls>1}]});
    };
    const runtimeEnv={ROUTING_CONFIG_URL:"https://control.example/runtime"};
    assert.equal((await fetchRoutingNodes(runtimeEnv))[0].effective_weight,100);
    now+=999;
    assert.equal((await fetchRoutingNodes(runtimeEnv))[0].effective_weight,100);
    assert.equal(calls,1);
    now+=2;
    assert.equal((await fetchRoutingNodes(runtimeEnv))[0].effective_weight,0);
    assert.equal(calls,2);
  } finally {
    globalThis.fetch=originalFetch;
    Date.now=originalNow;
    resetRoutingConfigCache();
  }
});

test("exhausted standby admission never retries against a paused node", async () => {
  const originalFetch=globalThis.fetch;
  const calls=[];
  resetRoutingConfigCache();
  try {
    globalThis.fetch=async (input) => {
      if (typeof input === "string") return Response.json({overflow_node_id:"standby",nodes:[
        {id:"primary",origin:"https://primary.example",target_weight:100,effective_weight:0,auto_disabled:true},
        {id:"standby",origin:"https://standby.example",target_weight:0,effective_weight:0,origin_ready:true},
      ]});
      calls.push(input.url);
      if (input.url.startsWith("https://standby.example")) {
        return Response.json({error:"full"},{status:503,headers:{
          "x-sub2api-ingress-reject":"node_capacity",
          "X-Sub2API-Edge-Capacity-Nonce":input.headers.get("X-Sub2API-Edge-Capacity-Nonce"),
        }});
      }
      return new Response("data: [DONE]\n\n");
    };
    const response=await responsesDispatcher.fetch(new Request("https://xiaohondou.com/v1/responses",{method:"POST",body:"fixture"}),{ROUTING_CONFIG_URL:"https://control.example/runtime"});
    assert.equal(response.status,503);
    assert.deepEqual(calls,["https://standby.example/v1/responses"]);
  } finally {
    globalThis.fetch=originalFetch;
    resetRoutingConfigCache();
  }
});

test("only eligible overseas requests use the live OVH share", () => {
  const nodes = normalizeRuntimeNodes({nodes:[
    {id:"ovh-us-01",origin:"https://ovh.example",effective_weight:0,ovh_geo_effective_percent:5,origin_ready:true},
    {id:"yt-us-01",origin:"https://yt.example",effective_weight:100,origin_ready:true},
  ]});
  const choose = (cohort, roll) => selectOrigins({}, {
    getRandomValues(a) { a[0]=roll; return a; },
  }, nodes, cohort);
  assert.deepEqual(choose("CN",0),["https://yt.example"]);
  assert.deepEqual(choose("INTL",4),["https://ovh.example","https://yt.example"]);
  assert.deepEqual(choose("INTL",5),["https://yt.example"]);
  assert.deepEqual(choose("UNKNOWN",0),["https://yt.example"]);
  for (const unavailable of [{origin_ready:null}, {origin_ready:false}, {auto_disabled:true}, {monitor_stale:true}, {recovering:true}]) {
    const original = nodes[0];
    nodes[0] = {...original,...unavailable};
    assert.deepEqual(choose("INTL",0),["https://yt.example"]);
    nodes[0] = original;
  }
  assert.equal(classifyCountry({country:"CN"}),"CN");
  assert.equal(classifyCountry({country:"US",colo:"PEK"}),"INTL");
  for (const country of [undefined,null,"XX","T1","ZZ"]) {
    assert.equal(classifyCountry({country}),"UNKNOWN");
  }
});

test("OVH origin readiness restores overseas routing without a cooldown status", () => {
  const runtime = (ready) => normalizeRuntimeNodes({nodes:[
    {id:"peer",origin:"https://peer.example",effective_weight:100,origin_ready:true},
    {id:"ovh-us-01",origin:"https://ovh.example",effective_weight:0,
     ovh_geo_effective_percent:ready?100:0,origin_ready:ready,auto_disabled:!ready,
     status:ready?"active":"origin_unavailable",protection_cause:ready?undefined:"origin_health"},
  ]});
  const random = { getRandomValues(values) { values.fill(0); return values; } };
  assert.deepEqual(selectOrigins({},random,runtime(false),"INTL"),["https://peer.example"]);
  assert.deepEqual(selectOrigins({},random,runtime(true),"INTL"),["https://ovh.example","https://peer.example"]);
  assert.deepEqual(selectOrigins({},random,runtime(true),"CN"),["https://peer.example"]);
});

test("OVH never enters the ordinary pool or its fallback", () => {
  const onlyOVH = normalizeRuntimeNodes({overflow_node_id:"ovh-us-01", nodes:[
    {id:"ovh-us-01",origin:"https://ovh.example",effective_weight:42,ovh_geo_effective_percent:100,origin_ready:true},
  ]});
  const rng = {getRandomValues(a) {return a.fill(99);}};
  for (const cohort of ["CN", "UNKNOWN"]) {
    assert.deepEqual(selectOrigins({},rng,onlyOVH,cohort),[]);
  }
  assert.deepEqual(selectOrigins({},rng,onlyOVH,"INTL"),["https://ovh.example"]);
});

test("geo routing uses trusted request metadata instead of country headers", async () => {
  const originalFetch = globalThis.fetch;
  const calls = [];
  resetRoutingConfigCache();
  try {
    globalThis.fetch = async (input) => {
      if (typeof input === "string") return Response.json({nodes:[
        {id:"ovh-us-01",origin:"https://ovh.example",effective_weight:0,ovh_geo_effective_percent:100,origin_ready:true},
        {id:"yt-us-01",origin:"https://yt.example",effective_weight:100,origin_ready:true},
      ]});
      calls.push(input.url);
      return new Response(null,{status:401});
    };
    const options = {ROUTING_CONFIG_URL:"https://control.example/runtime"};
    for (const [country,spoof] of [["CN","US"],["US","CN"],[undefined,"US"]]) {
      const request = new Request("https://xiaohondou.com/v1/responses",{headers:{"CF-IPCountry":spoof}});
      Object.defineProperty(request,"cf",{value:{country}});
      assert.equal((await responsesDispatcher.fetch(request,options)).status,401);
    }
    assert.deepEqual(calls,["https://yt.example/v1/responses","https://ovh.example/v1/responses","https://yt.example/v1/responses"]);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("Worker applies updated runtime shares after cache refresh, not old environment flags", async () => {
  const originalFetch = globalThis.fetch;
  const originalNow = Date.now;
  let now = originalNow();
  let geoShare;
  const calls = [];
  resetRoutingConfigCache();
  try {
    Date.now = () => now;
    globalThis.fetch = async (input) => {
      if (typeof input === "string") return Response.json({data:{nodes:[
        {id:"ovh-us-01",origin:"https://ovh.example",effective_weight:1,ovh_geo_effective_percent:geoShare,origin_ready:true},
        {id:"yt-us-01",origin:"https://yt.example",effective_weight:99,origin_ready:true},
      ]}});
      calls.push(input.url);
      return new Response(null,{status:401});
    };
    const workerEnv = {ROUTING_CONFIG_URL:"https://control.example/runtime",OVH_GEO_PERCENT:"100"};
    for (const percent of [undefined, 100, 0, "100", 101, -1, 10.5]) {
      geoShare = percent;
      const request = new Request("https://xiaohondou.com/v1/responses");
      Object.defineProperty(request,"cf",{value:{country:"US"}});
      assert.equal((await responsesDispatcher.fetch(request, workerEnv)).status,401);
      assert.equal(calls.at(-1), `https://${percent === 100 ? "ovh" : "yt"}.example/v1/responses`);
      now += 1001;
    }
  } finally {
    globalThis.fetch = originalFetch;
    Date.now = originalNow;
    resetRoutingConfigCache();
  }
});

test("rejects malformed runtime nodes", () => {
  assert.throws(
    () => normalizeRuntimeNodes({ data: { nodes: [] } }),
    /no nodes/,
  );
  assert.throws(
    () =>
      normalizeRuntimeNodes({
        data: {
          nodes: [{ id: "bad", origin: "http://bad.example", effective_weight: 1 }],
        },
      }),
    /invalid origin/,
  );
  assert.throws(
    () =>
      normalizeRuntimeNodes({
        data: {
          nodes: [
            {
              id: "bad",
              origin: "https://user:pass@bad.example",
              effective_weight: 1,
            },
          ],
        },
      }),
    /invalid origin/,
  );
});

test("fetches runtime weights and rejects refresh failure instead of using stale values", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const originalDateNow = Date.now;
  let calls = 0;
  let now = 1_000_000;
  Date.now = () => now;
  globalThis.fetch = async (_url, options) => {
    calls += 1;
    if (calls > 1) {
      throw new Error("temporary failure");
    }
    assert.equal(
      options.headers["X-Gateway-Routing-Token"],
      "runtime-secret",
    );
    assert.equal(options.redirect, "manual");
    return Response.json({
      data: {
        nodes: [
          { id: "bwg-us-01", origin: "https://control.example", effective_weight: 5 },
          { id: "vmiss-us-02", origin: "https://new.example", effective_weight: 1 },
        ],
      },
    });
  };

  try {
    const runtimeEnv = {
      ...env,
      ROUTING_CONFIG_URL: "https://control.example/api/v1/gateway-routing/runtime",
      ROUTING_CONFIG_TOKEN: "runtime-secret",
      ROUTING_CONFIG_TTL_SECONDS: "5",
    };
    const first = await fetchRoutingNodes(runtimeEnv);
    assert.equal(first.length, 2);
    // Fresh cache avoids a network call.
    assert.deepEqual(await fetchRoutingNodes(runtimeEnv), first);
    assert.equal(calls, 1);
    // Once expired, a temporary fetch failure must not route with old nodes.
    now += 6000;
    await assert.rejects(fetchRoutingNodes(runtimeEnv), /temporary failure/);
    assert.equal(calls, 3, "transient failures get one retry before failing closed");
  } finally {
    globalThis.fetch = originalFetch;
    Date.now = originalDateNow;
    resetRoutingConfigCache();
  }
});

test("falls back to static nodes when no runtime endpoint is configured", async () => {
  resetRoutingConfigCache();
  assert.deepEqual(await fetchRoutingNodes(env), staticRoutingNodes(env));
});

test("cold routing cache waits for runtime config instead of using static nodes", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  let finishRefresh;
  const refreshResponse = new Promise((resolve) => {
    finishRefresh = resolve;
  });
  globalThis.fetch = async () => refreshResponse;
  const metadata = {};
  const runtimeEnv = {
    ...env,
    ROUTING_CONFIG_URL: "https://control.example/api/v1/gateway-routing/runtime",
    ROUTING_CONFIG_TOKEN: "runtime-secret",
  };

  try {
    const pending = resolveRoutingNodes(runtimeEnv, metadata);
    assert.equal(metadata.source, undefined);

    finishRefresh(
      Response.json({
        data: {
          nodes: [
            { id: "bwg-us-01", origin: "https://control.example", effective_weight: 5 },
            { id: "vmiss-us-02", origin: "https://new.example", effective_weight: 1 },
          ],
        },
      }),
    );
    assert.deepEqual((await pending).map((node) => node.origin), [
      "https://control.example",
      "https://new.example",
    ]);
    assert.equal(metadata.source, "refresh");

    const cachedMetadata = {};
    assert.equal((await resolveRoutingNodes(runtimeEnv, cachedMetadata)).length, 2);
    assert.equal(cachedMetadata.source, "cache");
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("expired routing cache waits for refresh instead of serving stale nodes", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const originalDateNow = Date.now;
  let now = 1_000_000;
  let calls = 0;
  let finishRefresh;
  const runtimeEnv = {
    ...env,
    ROUTING_CONFIG_URL: "https://control.example/api/v1/gateway-routing/runtime",
    ROUTING_CONFIG_TOKEN: "runtime-secret",
    ROUTING_CONFIG_TTL_SECONDS: "5",
  };
  Date.now = () => now;
  globalThis.fetch = async () => {
    calls += 1;
    if (calls === 1) {
      return Response.json({
        data: {
          nodes: [
            { id: "bwg-us-01", origin: "https://control.example", effective_weight: 5 },
            { id: "vmiss-us-02", origin: "https://new.example", effective_weight: 1 },
          ],
        },
      });
    }
    return new Promise((resolve) => {
      finishRefresh = resolve;
    });
  };

  try {
    await fetchRoutingNodes(runtimeEnv);
    now += 6000;
    const metadata = {};
    const pending = resolveRoutingNodes(runtimeEnv, metadata);
    const pendingSecond = resolveRoutingNodes(runtimeEnv);
    assert.equal(calls, 2);

    finishRefresh(
      Response.json({
        data: {
          nodes: [
            { id: "bwg-us-01", origin: "https://control.example", effective_weight: 4 },
          ],
        },
      }),
    );
    assert.deepEqual((await pending).map((node) => node.origin), [
      "https://control.example",
    ]);
    assert.deepEqual((await pendingSecond).map((node) => node.origin), [
      "https://control.example",
    ]);
    assert.equal(metadata.source, "refresh");
  } finally {
    globalThis.fetch = originalFetch;
    Date.now = originalDateNow;
    resetRoutingConfigCache();
  }
});

test("waits for authoritative zero YT weight before the first POST", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const runtimeURL = "https://control.example/api/v1/gateway-routing/runtime";
  globalThis.fetch = async (request) => {
    const url = typeof request === "string" ? request : request.url;
    if (url === runtimeURL) {
      return Response.json({
        data: {
          nodes: [
            { id: "bwg-us-01", origin: "https://control.example", effective_weight: 100 },
            { id: "yt-us-01", origin: "https://yt.example", effective_weight: 0, auto_disabled: true },
          ],
        },
      });
    }
    forwarded.push(url);
    return new Response("ok");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        body: "{}",
      }),
      {
        ...env,
        BWG_US_01_PERCENT: "0",
        VMISS_US_01_PERCENT: "0",
        YT_US_01_PERCENT: "100",
        VMISS_US_02_PERCENT: "0",
        DMIT_US_01_PERCENT: "0",
        ROUTING_CONFIG_URL: runtimeURL,
        ROUTING_CONFIG_TOKEN: "runtime-secret",
      },
    );
    assert.equal(response.status, 200);
    assert.deepEqual(forwarded, ["https://control.example/v1/responses"]);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("returns 503 without an origin POST when runtime routing is unavailable", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const runtimeURL = "https://control.example/api/v1/gateway-routing/runtime";
  globalThis.fetch = async (request) => {
    const url = typeof request === "string" ? request : request.url;
    if (url === runtimeURL) {
      throw new Error("runtime unavailable");
    }
    forwarded.push(url);
    return new Response("unexpected");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        body: "{}",
      }),
      {
        ...env,
        ROUTING_CONFIG_URL: runtimeURL,
        ROUTING_CONFIG_TOKEN: "runtime-secret",
      },
    );
    assert.equal(response.status, 503);
    assert.deepEqual(forwarded, []);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

for (const refreshFails of [false, true]) {
  test(`expired positive YT cache ${refreshFails ? "fails closed and recovers on next request" : "waits before sending concurrent POSTs"}`, async () => {
    resetRoutingConfigCache();
    const originalFetch = globalThis.fetch;
    const originalDateNow = Date.now;
    const forwarded = [];
    let now = 1_000_000;
    let configCalls = 0;
    let finishRefresh;
    const gate = new Promise((resolve) => { finishRefresh = resolve; });
    const runtimeEnv = {
      ...env,
      ROUTING_CONFIG_URL: "https://control.example/api/v1/gateway-routing/runtime",
      ROUTING_CONFIG_TTL_SECONDS: "5",
    };
    Date.now = () => now;
    globalThis.fetch = async (request) => {
      if (request === runtimeEnv.ROUTING_CONFIG_URL) {
        configCalls += 1;
        if (configCalls === 2) {
          await gate;
        }
        if (refreshFails && [2, 3].includes(configCalls)) throw new Error("runtime refresh unavailable");
        return Response.json({ nodes: [
          { id: "bwg-us-01", origin: env.BWG_US_01_ORIGIN, effective_weight: configCalls === 1 ? 0 : 100 },
          { id: "yt-us-01", origin: env.YT_US_01_ORIGIN, effective_weight: configCalls === 1 ? 100 : 0, auto_disabled: configCalls !== 1 },
        ] });
      }
      forwarded.push({ url: request.url, body: await request.text() });
      return new Response("ok");
    };
    const post = () => responsesDispatcher.fetch(new Request("https://public.example/v1/responses", {
      method: "POST", body: '{"input":"fixture"}',
    }), runtimeEnv);
    try {
      await fetchRoutingNodes(runtimeEnv);
      now += 5000;
      const first = post();
      const second = post();
      await Promise.resolve();
      assert.equal(configCalls, 2);
      assert.deepEqual(forwarded, [], "no origin request while config is pending");
      finishRefresh();
      const responses = await Promise.all([first, second]);
      assert.deepEqual(responses.map((response) => response.status), refreshFails ? [503, 503] : [200, 200]);
      if (refreshFails) {
        assert.deepEqual(forwarded, []);
        assert.equal(responses[0].headers.get("retry-after"), "1");
        assert.equal(responses[0].headers.get("cache-control"), "no-store");
        assert.equal((await post()).status, 200);
        assert.equal(configCalls, 4);
      }
      assert.equal(forwarded.length, refreshFails ? 1 : 2);
      for (const request of forwarded) {
        assert.equal(request.url, "https://control.example/v1/responses");
        assert.equal(request.body, '{"input":"fixture"}');
      }
    } finally {
      finishRefresh();
      globalThis.fetch = originalFetch;
      Date.now = originalDateNow;
      resetRoutingConfigCache();
    }
  });
}

test("POST forwarding overwrites and sends edge routing trace headers", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const originalDateNow = Date.now;
  let nowCall = 0;
  let forwardedRequest;
  Date.now = () => (nowCall++ === 0 ? 1_000 : 1_023);
  globalThis.fetch = async (request) => {
    forwardedRequest = request;
    return new Response("ok");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: {
          "X-Sub2API-Edge-Routing-Ms": "99999",
          "X-Sub2API-Edge-Routing-Source": "spoofed",
        },
        body: "{}",
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "100",
      },
      { waitUntil() {} },
    );

    assert.equal(await response.text(), "ok");
    assert.equal(forwardedRequest.url, "https://control.example/v1/responses");
    assert.equal(forwardedRequest.headers.get("X-Sub2API-Edge-Routing-Ms"), "23");
    assert.equal(
      forwardedRequest.headers.get("X-Sub2API-Edge-Routing-Source"),
      "static",
    );
  } finally {
    globalThis.fetch = originalFetch;
    Date.now = originalDateNow;
    resetRoutingConfigCache();
  }
});

test("forwards large JSON POST bodies without edge recompression", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  let forwardedRequest;
  const body = JSON.stringify({ input: "x".repeat(100_000) });
  globalThis.fetch = async (request) => {
    forwardedRequest = request;
    return new Response("ok");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Length": String(new TextEncoder().encode(body).byteLength),
        },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "100",
      },
    );

    assert.equal(await response.text(), "ok");
    assert.equal(forwardedRequest.headers.get("content-encoding"), null);
    assert.equal(await forwardedRequest.text(), body);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("preserves existing content encoding and request signatures", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  globalThis.fetch = async (request) => {
    forwarded.push(request);
    return new Response("ok");
  };
  const body = "x".repeat(100_000);

  try {
    await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Encoding": "gzip",
          "Content-Length": String(body.length),
        },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "100",
      },
    );
    await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "Content-Length": String(body.length),
          Digest: "sha-256=signature",
        },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "100",
      },
    );
    assert.equal(forwarded[0].headers.get("content-encoding"), "gzip");
    assert.equal(forwarded[1].headers.get("content-encoding"), null);
    assert.equal(forwarded[1].headers.get("digest"), "sha-256=signature");
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("retries a POST after an origin Nginx request-read 400", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const body = JSON.stringify({ model: "gpt-5", input: "hello" });
  globalThis.fetch = async (request) => {
    forwarded.push({ url: request.url, body: await request.text() });
    if (forwarded.length === 1) {
      return new Response(
        `<html>
<head><title>400 Bad Request</title></head>
<body>
<center><h1>400 Bad Request</h1></center>
<hr><center>nginx/1.22.1</center>
</body>
</html>`,
        { status: 400, headers: { "Content-Type": "text/html" } },
      );
    }
    return new Response("recovered");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(await response.text(), "recovered");
    assert.equal(forwarded.length, 2);
    assert.notEqual(new URL(forwarded[0].url).origin, new URL(forwarded[1].url).origin);
    assert.deepEqual(
      forwarded.map((request) => request.body),
      [body, body],
    );
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("retries a POST after Sub2API rejects the unreadable request body", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async (request) => {
    calls += 1;
    await request.text();
    if (calls === 1) {
      return Response.json(
        {
          error: {
            message: "Failed to read request body",
            type: "invalid_request_error",
          },
        },
        { status: 400, headers: { "X-Request-ID": "request-read-failure" } },
      );
    }
    return new Response("recovered");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: '{"model":"gpt-5","input":"hello"}',
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(await response.text(), "recovered");
    assert.equal(calls, 2);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("retries a POST on explicit node capacity rejection using the configured fallback", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const runtimeEnv = {
    ROUTING_CONFIG_URL: "https://config.example/api/v1/gateway-routing/runtime",
    ROUTING_CONFIG_TOKEN: "runtime-secret",
  };
  globalThis.fetch = async (input) => {
    const url = typeof input === "string" ? input : input.url;
    if (url === runtimeEnv.ROUTING_CONFIG_URL) {
      return Response.json({
        data: {
          overflow_node_id: "fallback",
          nodes: [
            {
              id: "primary",
              origin: "https://primary.example",
              target_weight: 100,
              effective_weight: 100,
            },
            {
              id: "fallback",
              origin: "https://fallback.example",
              target_weight: 0,
              effective_weight: 0,
              auto_disabled: false,
              origin_ready: true,
            },
          ],
        },
      });
    }
    forwarded.push(url);
    if (forwarded.length === 1) {
      const capacityNonce = input.headers.get("X-Sub2API-Edge-Capacity-Nonce");
      return Response.json(
        { error: { code: "node_capacity", type: "server_error" } },
        {
          status: 503,
          headers: {
            "X-Sub2API-Edge-Capacity-Nonce": capacityNonce,
            "X-Sub2API-Ingress-Reject": "node_capacity",
          },
        },
      );
    }
    return new Response("recovered");
  };

  try {
    await fetchRoutingNodes(runtimeEnv);
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: '{"model":"gpt-5","input":"hello"}',
      }),
      runtimeEnv,
    );

    assert.equal(await response.text(), "recovered");
    assert.deepEqual(forwarded, [
      "https://primary.example/v1/responses",
      "https://fallback.example/v1/responses",
    ]);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

for (const nonceCase of ["missing", "wrong"]) {
  test(`does not retry a POST capacity response with ${nonceCase} nonce proof`, async () => {
    resetRoutingConfigCache();
    const originalFetch = globalThis.fetch;
    let calls = 0;
    globalThis.fetch = async (request) => {
      calls += 1;
      const headers = { "X-Sub2API-Ingress-Reject": "node_capacity" };
      if (nonceCase === "wrong") {
        headers["X-Sub2API-Edge-Capacity-Nonce"] = `${request.headers.get("X-Sub2API-Edge-Capacity-Nonce")}-wrong`;
      }
      return Response.json(
        { error: { code: "node_capacity", type: "server_error" } },
        { status: 503, headers },
      );
    };

    try {
      const response = await responsesDispatcher.fetch(
        new Request("https://public.example/v1/responses", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: '{"model":"gpt-5","input":"hello"}',
        }),
        {
          BWG_US_01_ORIGIN: "https://control.example",
          BWG_US_01_PERCENT: "50",
          VMISS_US_01_ORIGIN: "https://gateway.example",
          VMISS_US_01_PERCENT: "50",
        },
      );

      assert.equal(response.status, 503);
      assert.equal(calls, 1);
    } finally {
      globalThis.fetch = originalFetch;
      resetRoutingConfigCache();
    }
  });
}

test("retries a POST after an edge-to-origin TLS handshake failure", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const body = '{"model":"gpt-5","input":"hello"}';
  globalThis.fetch = async (request) => {
    forwarded.push({ url: request.url, body: await request.text() });
    if (forwarded.length === 1) {
      return new Response("edge TLS handshake failed", { status: 525 });
    }
    return new Response("recovered");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(await response.text(), "recovered");
    assert.equal(forwarded.length, 2);
    assert.notEqual(new URL(forwarded[0].url).origin, new URL(forwarded[1].url).origin);
    assert.deepEqual(
      forwarded.map((request) => request.body),
      [body, body],
    );
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("retries a POST after a standard Cloudflare origin 520 page", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const body = '{"model":"gpt-5","input":"hello"}';
  globalThis.fetch = async (request) => {
    forwarded.push({ url: request.url, body: await request.text() });
    if (forwarded.length === 1) {
      return new Response(
        [
          "<!DOCTYPE html>",
          "<html><head><title>gateway.example | 520: Web server is returning an unknown error</title></head>",
          "<body><span>Web server is returning an unknown error</span>",
          "<span>Error code 520</span>",
          '<a href="https://www.cloudflare.com/5xx-error-landing?utm_campaign=gateway.example">cloudflare.com</a>',
          "</body></html>",
        ].join(""),
        { status: 520, headers: { "Content-Type": "text/html; charset=UTF-8" } },
      );
    }
    return new Response("recovered");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(await response.text(), "recovered");
    assert.equal(forwarded.length, 2);
    assert.notEqual(new URL(forwarded[0].url).origin, new URL(forwarded[1].url).origin);
    assert.deepEqual(
      forwarded.map((request) => request.body),
      [body, body],
    );
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("retries a POST after a standard Cloudflare origin 502 page", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const forwarded = [];
  const body = '{"model":"gpt-5","input":"hello"}';
  globalThis.fetch = async (request) => {
    forwarded.push({ url: request.url, body: await request.text() });
    if (forwarded.length === 1) {
      return new Response(
        [
          "<!DOCTYPE html>",
          '<html><head><title>xiaohondou.com | 502: Bad gateway</title></head>',
          '<body><span>Bad gateway</span>',
          '<span class="code-label">Error code 502</span>',
          '<a href="https://www.cloudflare.com/5xx-error-landing?utm_source=errorcode_502">cloudflare.com</a>',
          "</body></html>",
        ].join(""),
        { status: 502, headers: { "Content-Type": "text/html; charset=UTF-8" } },
      );
    }
    return new Response("recovered");
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body,
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(await response.text(), "recovered");
    assert.equal(forwarded.length, 2);
    assert.notEqual(new URL(forwarded[0].url).origin, new URL(forwarded[1].url).origin);
    assert.deepEqual(
      forwarded.map((request) => request.body),
      [body, body],
    );
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("does not retry ordinary application 400 or upstream 5xx responses", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  const responses = [
    Response.json(
      { error: { message: "model is required", type: "invalid_request_error" } },
      { status: 400 },
    ),
    Response.json(
      {
        error: {
          message: "Failed to read request body",
          type: "invalid_request_error",
        },
      },
      { status: 400 },
    ),
    Response.json(
      { error: { message: "upstream unavailable", type: "server_error" } },
      { status: 502 },
    ),
    Response.json(
      { error: { message: "application-specific 520", type: "server_error" } },
      { status: 520 },
    ),
  ];

  try {
    for (const expected of responses) {
      let calls = 0;
      globalThis.fetch = async () => {
        calls += 1;
        return expected.clone();
      };
      const response = await responsesDispatcher.fetch(
        new Request("https://public.example/v1/responses", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: '{"model":"gpt-5","input":"hello"}',
        }),
        {
          BWG_US_01_ORIGIN: "https://control.example",
          BWG_US_01_PERCENT: "50",
          VMISS_US_01_ORIGIN: "https://gateway.example",
          VMISS_US_01_PERCENT: "50",
        },
      );

      assert.equal(response.status, expected.status);
      assert.equal(calls, 1);
    }
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("does not retry a request-body 400 for an encoded client body", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async () => {
    calls += 1;
    return Response.json(
      {
        error: {
          message: "Failed to read request body",
          type: "invalid_request_error",
        },
      },
      { status: 400, headers: { "X-Request-ID": "request-read-failure" } },
    );
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: {
          "Content-Encoding": "gzip",
          "Content-Type": "application/json",
        },
        body: "client-encoded-body",
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(response.status, 400);
    assert.equal(calls, 1);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("turns repeated safe ingress rejections into a client-retryable 503", async () => {
  resetRoutingConfigCache();
  const originalFetch = globalThis.fetch;
  let calls = 0;
  globalThis.fetch = async (request) => {
    calls += 1;
    await request.text();
    return Response.json(
      {
        error: {
          message: "Failed to read request body",
          type: "invalid_request_error",
        },
      },
      { status: 400, headers: { "X-Request-ID": "request-read-failure" } },
    );
  };

  try {
    const response = await responsesDispatcher.fetch(
      new Request("https://public.example/v1/responses", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: '{"model":"gpt-5","input":"hello"}',
      }),
      {
        BWG_US_01_ORIGIN: "https://control.example",
        BWG_US_01_PERCENT: "50",
        VMISS_US_01_ORIGIN: "https://gateway.example",
        VMISS_US_01_PERCENT: "50",
      },
    );

    assert.equal(response.status, 503);
    assert.equal(response.headers.get("retry-after"), "1");
    assert.deepEqual(await response.json(), {
      error: {
        code: "server_error",
        message: "Temporary ingress failure. Please retry the request.",
        type: "server_error",
      },
    });
    assert.equal(calls, 2);
  } finally {
    globalThis.fetch = originalFetch;
    resetRoutingConfigCache();
  }
});

test("reads surviving legacy static variables but ignores the retired YT alias", () => {
  const legacyEnv = {
    CONTROL_ORIGIN: "https://control.example",
    GATEWAY_ORIGIN: "https://old.example",
    GATEWAY_PERCENT: "10",
    GATEWAY154_ORIGIN: "https://yt.example",
    GATEWAY154_PERCENT: "30",
    GATEWAY2_ORIGIN: "https://new.example",
    GATEWAY2_PERCENT: "10",
  };
  assert.deepEqual(staticRoutingNodes(legacyEnv), [
    { id: "bwg-us-01", origin: "https://control.example", effective_weight: 80 },
    { id: "vmiss-us-01", origin: "https://old.example", effective_weight: 10 },
    { id: "vmiss-us-02", origin: "https://new.example", effective_weight: 10 },
  ]);
});
