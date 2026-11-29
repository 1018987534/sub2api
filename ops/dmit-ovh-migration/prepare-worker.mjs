#!/usr/bin/env node
// Upload an inactive version using the existing Cloudflare account token.
import { spawnSync } from 'node:child_process';
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { homedir, tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const directory = dirname(fileURLToPath(import.meta.url));
const [runId, confirmation] = process.argv.slice(2);
if (!/^[a-f0-9]{32}$/.test(runId ?? '') || confirmation !== '--upload-inactive-version') {
  console.error('Usage: prepare-worker.mjs RUN_ID --upload-inactive-version');
  process.exit(1);
}
const registered = spawnSync('plutil', ['-extract', 'skills', 'raw', '-o', '-',
  join(homedir(), 'Library/Application Support/CDD Sync/paths.plist')], { encoding: 'utf8' });
if (registered.status !== 0) throw new Error('Cannot resolve the local skills root');
const bridge = join(registered.stdout.trim(), 'pwd-xiaofanqie-login/scripts/website-login.mjs');
const { withVault, withWebsiteLogin } = await import(pathToFileURL(bridge).href);
const account = '3e1de9bb31a7b222215fcec006ccd468';
const worker = 'sub2api-responses-dispatcher';
const tag = `ovh-${runId}`;
const origin = 'https://gateway-ovh-origin.xiaohondou.com';
const edgeAccount = `sub2api-ovh-ingress:${runId}`;
const scope = { kind: 'login', origin, account: edgeAccount };

function python(code, { input = '', password } = {}) {
  const result = spawnSync('python3', ['-B', '-c', code, runId], {
    cwd: directory, encoding: 'utf8', input, timeout: 110_000,
    env: password ? { ...process.env, CLOUDFLARE_API_TOKEN: password } : process.env,
  });
  if (result.status !== 0) throw new Error('Cloudflare baseline, candidate or host lookup failed');
  return JSON.parse(result.stdout);
}

function entry(json) {
  const items = json('查找 OVH 受信入口密钥', ['list', 'items', '--url', origin + '/']);
  const matches = items.filter(item => item.type === 1 && !item.deletedDate && item.login?.username === edgeAccount &&
    item.login?.uris?.some(({ uri }) => uri === origin + '/'));
  if (matches.length > 1) throw new Error('OVH 入口凭据条目不唯一');
  return matches[0];
}

try {
  const secrets = python(`import json,sys\nfrom site_stage import host,OVH\nprint(json.dumps(host(OVH,sys.argv[1],'staging-secrets')))`, {});
  const baselineCode = 'import json\nfrom cloudflare import Edge\nprint(json.dumps(Edge().snapshot(),sort_keys=True))';
  const match = await withWebsiteLogin('https://api.cloudflare.com', async ({ password }) => {
    const before = python(baselineCode, { password });
    if (Object.keys(before.routes).length !== 5) throw new Error('Cloudflare does not have the legacy route baseline');
    const temp = mkdtempSync(join(tmpdir(), 'sub2api-inactive-worker-'));
    let candidate;
    try {
      const versions = await fetch(`https://api.cloudflare.com/client/v4/accounts/${account}/workers/scripts/${worker}/versions?per_page=50`, {
        headers: { Authorization: `Bearer ${password}`, Accept: 'application/json' },
        redirect: 'error', signal: AbortSignal.timeout(15_000),
      });
      const inventory = await versions.json();
      if (!versions.ok || !inventory.success || !Array.isArray(inventory.result?.items)) throw new Error('Cloudflare version inventory unavailable');
      const existing = inventory.result.items.filter(row => row.annotations?.['workers/tag'] === tag);
      if (existing.length > 1) throw new Error('More than one staged Worker version has this run tag');
      if (existing.length) {
        candidate = existing[0].id;
      } else {
        const secretFile = join(temp, 'secrets.json');
        const outputFile = join(temp, 'output.jsonl');
        writeFileSync(secretFile, JSON.stringify({ ORIGIN_AUTH_TOKEN: secrets.origin }), { mode: 0o600 });
        const config = resolve(directory, '../../deploy/multi-node/worker/wrangler.whole-site.toml');
        const upload = spawnSync('wrangler', ['versions', 'upload', '--config', config,
          '--tag', tag, '--message', 'OVH whole-site migration candidate', '--secrets-file', secretFile], {
          env: { ...process.env, CLOUDFLARE_API_TOKEN: password, WRANGLER_SEND_METRICS: 'false',
            WRANGLER_LOG: 'error', WRANGLER_OUTPUT_FILE_PATH: outputFile, CI: '1' },
          encoding: 'utf8', timeout: 90_000,
        });
        if (upload.status !== 0) throw new Error('Cloudflare version upload did not confirm success. Read the tagged version inventory before retrying.');
        candidate = readFileSync(outputFile, 'utf8').trim().split('\n').map(line => JSON.parse(line))
          .find(row => row.type === 'version-upload' && row.worker_name === worker)?.version_id;
      }
      if (!/^[a-f0-9-]{36}$/.test(candidate ?? '') || before.version === candidate) throw new Error('Invalid inactive Worker version');
      python('import json,sys\nfrom cloudflare import Edge\nEdge().check_candidate(json.load(sys.stdin))\nprint("true")',
        { input: JSON.stringify(candidate), password });
      const after = python(baselineCode, { password });
      if (JSON.stringify(before) !== JSON.stringify(after)) throw new Error('Active production Cloudflare baseline changed during candidate upload');
    } finally {
      rmSync(temp, { recursive: true, force: true });
    }
    await withVault(json => {
      const existing = entry(json);
      if (existing) {
        if (existing.login.password !== secrets.origin || existing.fields?.find(field => field.name === 'app-proxy')?.value !== secrets.proxy) {
          throw new Error('OVH ingress credential mismatch');
        }
        return;
      }
      const saved = json('保存已验证的 OVH 受信入口凭据', ['create', 'item'], {
        type: 1, name: '小红豆 · OVH 整站入口认证',
        login: { username: edgeAccount, password: secrets.origin, uris: [{ uri: origin + '/', match: 3 }] },
        fields: [{ type: 1, name: 'app-proxy', value: secrets.proxy }],
        notes: '整站 Worker 到自有源站的认证密钥与 OVH Nginx 到 Sub2API 的认证密钥。轮换时先部署兼容的新密钥，再逐入口验证并切换。'
      });
      if (!saved.id) throw new Error('OVH ingress credential save is unconfirmed');
    }, { write: true, scope });
    const readback = await withVault(json => {
      const item = entry(json);
      return Boolean(item && item.login?.password === secrets.origin &&
        item.fields?.find(field => field.name === 'app-proxy')?.value === secrets.proxy);
    }, { scope });
    if (!readback) throw new Error('OVH ingress credentials did not read back');
    console.log(JSON.stringify({ candidate, active: before.version, routes: Object.keys(before.routes).length,
      baseline_unchanged: true, vault_readback: true }));
  }, { account });
  if (!match.usable) throw new Error('Cloudflare credential is missing from Vaultwarden');
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
