import { readFileSync, writeFileSync, realpathSync } from 'node:fs';
import { pathToFileURL } from 'node:url';
import assert from 'node:assert/strict';
import { assertCustomerOffers } from './customer-display.mjs';

const rateFields = { input: 'input_price', output: 'output_price', cache_read: 'cache_read_price', cache_write: 'cache_write_price', cache_write_1h: 'cache_write_1h_price', cache_write_12h: 'cache_write_12h_price' };
const perMillion = value => value == null ? null : Number((value * 1_000_000).toFixed(10));
const clone = value => JSON.parse(JSON.stringify(value));

// Display-only plan from an accepted full catalog and the receiving channel.
// Never derives tool units from the misleading generic per_request storage mode.
export function buildPlazaPlan({ existing, group, channel, verified_models, units = {}, family }) {
  assert.ok(family && group?.id > 0 && channel?.id > 0, 'EXACT_SCOPE_REQUIRED');
  assert.ok(channel.group_ids?.includes(group.id), 'CHANNEL_GROUP_MISMATCH');
  const accepted = new Set(verified_models);
  assert.equal(accepted.size, verified_models?.length, 'UNIQUE_VERIFIED_MODELS_REQUIRED');
  const prices = new Map();
  for (const card of channel.model_pricing ?? []) for (const id of card.models) {
    assert.ok(!prices.has(id), 'DUPLICATE_CHANNEL_MODEL');
    prices.set(id, card);
  }
  assert.deepEqual([...accepted].sort(), [...prices.keys()].sort(), 'FULL_VERIFIED_CHANNEL_CATALOG_REQUIRED');
  const allowed = group.model_allowlist;
  const whitelist = Array.isArray(allowed) ? allowed : allowed?.enabled ? allowed.models : null;
  if (allowed?.enabled) assert.ok(Array.isArray(whitelist), 'INVALID_GROUP_ALLOWLIST');
  if (whitelist?.length || allowed?.enabled) for (const id of accepted) assert.ok(whitelist.includes(id), 'MODEL_NOT_IN_GROUP');
  return [...prices].map(([id, card]) => {
    const current = existing.find(model => model.id === id);
    const unitConfig = units[id] ?? {};
    const offer = { group_id: group.id, group_name: group.name, unit: card.billing_mode === 'token' ? 'tokens' : unitConfig.unit };
    assert.equal(card.intervals?.length ?? 0, 0, 'INTERVAL_PRICES_REQUIRE_EXPLICIT_REVIEW');
    if (card.billing_mode === 'token') {
      assert.ok(card.input_price != null && card.output_price != null, 'TOKEN_QUOTE_REQUIRED');
      offer.tiers = [{ min_tokens: 0, max_tokens: 0, ...Object.fromEntries(Object.entries(rateFields).map(([key, source]) => [key, perMillion(card[source])])) }];
      if (card.time_pricing) offer.time_pricing = clone(card.time_pricing);
    } else {
      assert.ok(['requests', 'pages', 'characters', 'seconds', 'images'].includes(offer.unit), 'EXPLICIT_TOOL_UNIT_REQUIRED');
      assert.ok(card.per_request_price != null && card.per_request_price >= 0, 'UNIT_QUOTE_REQUIRED');
      assert.ok(!card.time_pricing, 'UNIT_TIME_PRICING_REQUIRES_REVIEW');
      offer.unit_price = card.per_request_price;
      if (unitConfig.rounding) offer.rounding = unitConfig.rounding;
    }
    if (unitConfig.note) offer.note = unitConfig.note;
    const offers = (current?.group_offers ?? []).filter(entry => entry.group_id !== group.id);
    offers.push(offer);
    const config = {
      id, family: current?.family ?? family, hidden: false,
      context_limits: current?.context_limits ?? null, tiers: current?.overrides ?? [],
      group_only: current?.group_only ?? (!current || current.hidden), group_offers: offers,
    };
    for (const key of ['fast_multiplier', 'flex_multiplier', 'ultrafast_multiplier']) if (current?.[key] != null) config[key] = current[key];
    assertCustomerOffers(config.group_offers);
    return { method: current ? 'PUT' : 'POST', config };
  });
}

export async function syncPlaza(api, input, execute = false, checkpoint = () => {}) {
  const existing = await api('GET', '/admin/custom-model-plaza');
  const group = await api('GET', '/admin/groups/' + input.group_id);
  const channel = await api('GET', '/admin/channels/' + input.channel_id);
  assert.equal(group.id, input.group_id);
  assert.equal(channel.id, input.channel_id);
  const plan = buildPlazaPlan({ existing, group, channel, ...input });
  const result = { group_id: group.id, channel_id: channel.id, before: existing, plan, executed: false, readbacks: [] };
  checkpoint(result);
  if (!execute) return result;
  for (const item of plan) {
    await api(item.method, '/admin/custom-model-plaza', item.config);
    const saved = await api('GET', '/admin/custom-model-plaza?model=' + encodeURIComponent(item.config.id));
    for (const key of ['group_offers', 'group_only']) assert.deepEqual(saved[key] ?? (key === 'group_offers' ? [] : false), item.config[key], 'SAVED_GROUP_PRICE_MISMATCH');
    assert.equal(saved.hidden, false, 'MODEL_STILL_HIDDEN');
    result.readbacks.push(saved);
    checkpoint(result);
  }
  const published = await api('GET', '/api/v1/custom-model-plaza');
  for (const { config } of plan) {
    const visible = published.find(row => row.id === config.id);
    assert.ok(visible, 'PUBLIC_MODEL_MISSING');
    assert.deepEqual(visible.group_offers, config.group_offers, 'PUBLIC_GROUP_PRICE_MISMATCH');
    assert.equal(visible.group_only ?? false, config.group_only, 'PUBLIC_SCOPE_MISMATCH');
  }
  const affected = new Set(plan.map(item => item.config.id));
  const after = await api('GET', '/admin/custom-model-plaza');
  assert.deepEqual(after.filter(row => !affected.has(row.id)), existing.filter(row => !affected.has(row.id)), 'UNRELATED_DISPLAY_CHANGED');
  for (const before of existing.filter(row => affected.has(row.id))) {
    const saved = after.find(row => row.id === before.id);
    for (const key of ['overrides', 'context_limits', 'fast_multiplier', 'flex_multiplier', 'ultrafast_multiplier']) assert.deepEqual(saved[key], before[key], 'STANDARD_PRICE_CHANGED');
  }
  result.executed = true;
  result.public = published.filter(row => affected.has(row.id));
  result.unrelated_unchanged = true;
  checkpoint(result);
  return result;
}

// Any model ID/family can be managed without adding a seed or rebuilding.
export async function upsertPlaza(api, config, execute = false, checkpoint = () => {}) {
  assert.ok(config?.id && typeof config.id === 'string', 'MODEL_ID_REQUIRED');
  const existing = await api('GET', '/admin/custom-model-plaza');
  const prior = existing.find(row => row.id === config.id);
  assert.ok(prior || config.family, 'FAMILY_REQUIRED_FOR_NEW_MODEL');
  const merged = { id: config.id, family: prior?.family ?? config.family, hidden: prior?.hidden ?? false, context_limits: prior?.context_limits ?? null, tiers: prior?.overrides ?? [], group_offers: prior?.group_offers ?? [], group_only: prior?.group_only ?? false };
  for (const key of ['fast_multiplier', 'flex_multiplier', 'ultrafast_multiplier']) if (prior?.[key] != null) merged[key] = prior[key];
  const result = { before: prior ?? null, method: prior ? 'PUT' : 'POST', config: { ...merged, ...config }, executed: false };
  assertCustomerOffers(result.config.group_offers);
  checkpoint(result);
  if (!execute) return result;
  await api(result.method, '/admin/custom-model-plaza', result.config);
  const saved = await api('GET', '/admin/custom-model-plaza?model=' + encodeURIComponent(config.id));
  for (const key of ['id', 'family', 'hidden', 'context_limits', 'group_offers', 'group_only']) assert.deepEqual(saved[key] ?? (key === 'group_only' ? false : key === 'group_offers' ? [] : null), result.config[key], 'ADMIN_READBACK_MISMATCH');
  const published = await api('GET', '/api/v1/custom-model-plaza');
  const visible = published.find(row => row.id === config.id);
  if (saved.hidden) assert.ok(!visible, 'HIDDEN_MODEL_STILL_PUBLIC');
  else {
    assert.ok(visible, 'NEW_MODEL_NOT_PUBLIC');
    assert.deepEqual(visible.group_offers ?? [], saved.group_offers ?? [], 'PUBLIC_GROUP_PRICE_MISMATCH');
    assert.equal(visible.group_only ?? false, saved.group_only ?? false, 'PUBLIC_SCOPE_MISMATCH');
    const effective = saved.default_tiers.map(tier => {
      const override = saved.overrides.find(row => row.min_tokens === tier.min_tokens && row.max_tokens === tier.max_tokens);
      return { ...tier, ...Object.fromEntries(Object.entries(override ?? {}).filter(([, value]) => value != null)) };
    });
    assert.deepEqual(visible.tiers, effective, 'PUBLIC_TOKEN_PRICE_MISMATCH');
  }
  result.executed = true;
  result.admin = saved;
  result.public = visible ?? null;
  checkpoint(result);
  return result;
}

async function main() {
  const action = process.argv.slice(2).find(arg => !arg.startsWith('--')) ?? 'sync';
  if (process.argv.includes('--help')) {
    console.log('Usage: node plaza.mjs list|get MODEL|upsert|sync|delete MODEL [--execute] [--output=FILE]');
    console.log('upsert and sync read JSON from stdin. Writes require --execute; default is a reviewable plan.');
    console.log('SUB2API_BASE_URL=https://HOST and SUB2API_ADMIN_API_KEY are supplied through the authorized credential flow.');
    return;
  }
  const origin = new URL(process.env.SUB2API_BASE_URL ?? 'https://xiaohondou.com');
  assert.ok(origin.protocol === 'https:' && origin.pathname === '/' && !origin.username && !origin.password && !origin.search && !origin.hash, 'HTTPS_ORIGIN_REQUIRED');
  const key = process.env.SUB2API_ADMIN_API_KEY;
  assert.ok(key, 'ADMIN_KEY_REQUIRED_IN_ENV');
  const output = process.argv.find(arg => arg.startsWith('--output='))?.slice(9);
  const checkpoint = result => { if (output) writeFileSync(output, JSON.stringify(result, null, 2) + String.fromCharCode(10)); };
  const api = async (method, route, body) => {
    const path = route.startsWith('/api/') ? route : '/api/v1' + route;
    const response = await fetch(origin.origin + path, { method, redirect: 'error', signal: AbortSignal.timeout(30000), headers: { 'x-api-key': key, 'Content-Type': 'application/json' }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
    if (!response.ok) throw new Error('PLAZA_HTTP_' + method + '_' + response.status);
    const data = await response.json();
    assert.equal(data.code, 0, 'PLAZA_API_ERROR');
    return data.data;
  };
  let result;
  const id = process.argv[3];
  if (action === 'list') result = await api('GET', '/admin/custom-model-plaza');
  else if (action === 'get') { assert.ok(id && !id.startsWith('--'), 'MODEL_ID_REQUIRED'); result = await api('GET', '/admin/custom-model-plaza?model=' + encodeURIComponent(id)); }
  else if (action === 'sync' || action === 'upsert') {
    const input = JSON.parse(readFileSync(0, 'utf8'));
    result = await (action === 'sync' ? syncPlaza : upsertPlaza)(api, input, process.argv.includes('--execute'), checkpoint);
  } else if (action === 'delete') {
    assert.ok(id && !id.startsWith('--'), 'MODEL_ID_REQUIRED');
    const prior = await api('GET', '/admin/custom-model-plaza?model=' + encodeURIComponent(id));
    result = { before: prior, executed: false };
    checkpoint(result);
    if (process.argv.includes('--execute')) {
      await api('DELETE', '/admin/custom-model-plaza?model=' + encodeURIComponent(id));
      const admin = await api('GET', '/admin/custom-model-plaza');
      const published = await api('GET', '/api/v1/custom-model-plaza');
      assert.ok(!admin.some(row => row.id === id) && !published.some(row => row.id === id), 'DELETION_NOT_CONFIRMED');
      result.executed = true;
    }
  } else throw new Error('UNKNOWN_PLAZA_ACTION');
  checkpoint(result);
  console.log(JSON.stringify(output ? { action, executed: result.executed ?? false, output } : result, null, 2));
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) main().catch(error => { console.error(error.message); process.exitCode = 1; });
