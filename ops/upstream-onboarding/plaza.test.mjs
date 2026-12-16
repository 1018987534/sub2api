import test from 'node:test';
import assert from 'node:assert/strict';
import { mkdtempSync, symlinkSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { spawnSync } from 'node:child_process';
import { buildPlazaPlan, upsertPlaza } from './plaza.mjs';

const fixture = () => ({ existing: [{ id: 'deepseek-v4-pro', family: 'deepseek', hidden: false, context_limits: null, overrides: [{ min_tokens: 0, max_tokens: 0, input: 9, output: 27 }], group_offers: [{ group_id: 114, group_name: '普通', unit: 'tokens' }] }], group: { id: 128, name: '官Key', model_allowlist: ['deepseek-v4-pro', 'deepseek-ocr'] }, channel: { id: 6, group_ids: [128], model_pricing: [{ models: ['deepseek-v4-pro'], billing_mode: 'token', input_price: 0.0000045, output_price: 0.0000135, cache_write_price: 0, time_pricing: { timezone: 'Asia/Shanghai', weekdays_only: true, excluded_dates: ['10-01'], periods: [{ start_time: '09:00', end_time: '12:00', multiplier: 2 }] } }, { models: ['deepseek-ocr'], billing_mode: 'per_request', per_request_price: 0.0015 }] }, family: 'deepseek', verified_models: ['deepseek-v4-pro', 'deepseek-ocr'], units: { 'deepseek-ocr': { unit: 'pages' } } });

test('sync plan copies base prices and dates, preserves other groups and standard prices', () => {
  const input = fixture(), before = structuredClone(input);
  const plan = buildPlazaPlan(input);
  assert.deepEqual(input, before);
  assert.deepEqual(plan[0].config.tiers, input.existing[0].overrides);
  assert.equal(plan[0].config.group_only, false);
  assert.equal(plan[0].config.group_offers[0].group_id, 114);
  const offer = plan[0].config.group_offers[1];
  assert.equal(offer.tiers[0].input, 4.5);
  assert.equal(offer.tiers[0].output, 13.5);
  assert.equal(offer.tiers[0].cache_write, 0);
  assert.equal(offer.tiers[0].cache_read, null);
  assert.deepEqual(offer.time_pricing, input.channel.model_pricing[0].time_pricing);
  assert.equal(plan[1].config.group_only, true);
  assert.equal(plan[1].config.group_offers[0].unit, 'pages');
  assert.equal(plan[1].config.group_offers[0].unit_price, 0.0015);
});
test('full catalog and explicit units are required, no silent subset or unit guesses', () => {
  const input = fixture();
  assert.throws(() => buildPlazaPlan({ ...input, verified_models: ['deepseek-v4-pro'] }), /FULL_VERIFIED/);
  assert.throws(() => buildPlazaPlan({ ...input, units: {} }), /EXPLICIT_TOOL_UNIT/);
  assert.throws(() => buildPlazaPlan({ ...input, channel: { ...input.channel, group_ids: [114] } }), /CHANNEL_GROUP_MISMATCH/);
  assert.throws(() => buildPlazaPlan({ ...input, group: { ...input.group, model_allowlist: { enabled: true, models: ['deepseek-v4-pro'] } } }), /MODEL_NOT_IN_GROUP/);
  assert.equal(buildPlazaPlan({ ...input, group: { ...input.group, model_allowlist: { enabled: true, models: input.verified_models } } }).length, 2);
});

test('arbitrary new model and family can be created, edited, hidden and read back without seeds', async () => {
  const rows = new Map();
  const api = async (method, path, body) => {
    if (method === 'GET' && path === '/api/v1/custom-model-plaza') return [...rows.values()].filter(row => !row.hidden).map(row => ({ id: row.id, family: row.family, tiers: row.default_tiers.map(tier => ({ ...tier, ...row.overrides.find(item => item.min_tokens === tier.min_tokens && item.max_tokens === tier.max_tokens) })), group_offers: row.group_offers, group_only: row.group_only }));
    if (method === 'GET' && path === '/admin/custom-model-plaza') return [...rows.values()];
    if (method === 'GET') return rows.get(decodeURIComponent(path.split('?model=')[1]));
    if (method === 'POST' || method === 'PUT') {
      const saved = { ...body, default_tiers: [{ min_tokens: 0, max_tokens: 0, input: null, output: null }], overrides: body.tiers };
      rows.set(body.id, saved); return saved;
    }
    throw new Error('UNEXPECTED_REQUEST');
  };
  const config = { id: 'future-vendor/new-model-2027', family: 'Future Models', context_limits: [], tiers: [{ min_tokens: 0, max_tokens: 0, input: 3.75, output: 12.5, cache_write: 0 }] };
  const plan = await upsertPlaza(api, config);
  assert.equal(plan.executed, false);
  assert.equal(rows.size, 0);
  const created = await upsertPlaza(api, config, true);
  assert.equal(created.method, 'POST');
  assert.equal(created.public.tiers[0].input, 3.75);
  assert.equal(created.public.tiers[0].cache_write, 0);
  const changed = await upsertPlaza(api, { id: config.id, tiers: [{ min_tokens: 0, max_tokens: 0, input: 4.25, output: 12.5 }] }, true);
  assert.equal(changed.method, 'PUT');
  assert.equal(changed.public.tiers[0].input, 4.25);
  const hidden = await upsertPlaza(api, { id: config.id, hidden: true }, true);
  assert.equal(hidden.public, null);
  assert.equal(rows.size, 1);
});

test('CLI entry point runs through symlinked checkout paths', () => {
  const root = mkdtempSync(join(tmpdir(), 'plaza-cli-path-'));
  try {
    const path = join(root, 'plaza.mjs');
    symlinkSync(fileURLToPath(new URL('./plaza.mjs', import.meta.url)), path);
    const result = spawnSync(process.execPath, [path, '--help'], { encoding: 'utf8' });
    assert.equal(result.status, 0);
    assert.match(result.stdout, /Usage: node plaza.mjs/);
  } finally { rmSync(root, { recursive: true }); }
});

test('source disclosure is rejected by both sync and upsert before any write', async () => {
  const input = fixture();
  input.units['deepseek-ocr'].note = '上游账单型号为 OCR';
  assert.throws(() => buildPlazaPlan(input), /CUSTOMER_DISPLAY_INTERNAL_TEXT/);
  input.units['deepseek-ocr'].note = '每页计价';
  input.group.name = 'https://mdkj.lol';
  assert.throws(() => buildPlazaPlan(input), /CUSTOMER_DISPLAY_INTERNAL_TEXT/);
  let writes = 0;
  const api = async method => { if (method !== 'GET') writes++; return [] };
  await assert.rejects(upsertPlaza(api, { id: 'new-model', family: 'DeepSeek', group_offers: [{ group_id: 128, group_name: '官Key', note: 'upstream provider account' }] }, true), /CUSTOMER_DISPLAY_INTERNAL_TEXT/);
  assert.equal(writes, 0);
});
