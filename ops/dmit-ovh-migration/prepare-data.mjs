#!/usr/bin/env node
// Pinned SSH and the scoped Vaultwarden bridge carry credentials in child stdin.
import { spawnSync } from 'node:child_process';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const directory = dirname(fileURLToPath(import.meta.url));
const [runId, confirmation] = process.argv.slice(2);
if (!/^[a-f0-9]{32}$/.test(runId ?? '') || confirmation !== '--prepare-readonly-replicas') {
  console.error('Usage: prepare-data.mjs RUN_ID --prepare-readonly-replicas');
  process.exit(1);
}

const registered = spawnSync('plutil', ['-extract', 'skills', 'raw', '-o', '-',
  join(homedir(), 'Library/Application Support/CDD Sync/paths.plist')], { encoding: 'utf8' });
if (registered.status !== 0) throw new Error('Cannot resolve the local skills root');
const bridge = join(registered.stdout.trim(), 'pwd-xiaofanqie-login/scripts/website-login.mjs');
const { withVault } = await import(pathToFileURL(bridge).href);
const origin = 'https://gateway-ovh-origin.xiaohondou.com';
const account = `sub2api-ovh-data:${runId}`;
const scope = { kind: 'login', origin, account };

function python(code, input) {
  const result = spawnSync('python3', ['-B', '-c', code, runId], {
    cwd: directory, encoding: 'utf8', input, timeout: 180_000,
  });
  if (result.status !== 0) throw new Error(result.stderr?.split('\n').find(line => line.startsWith('STOP: ')) ?? 'Candidate data step failed');
  return JSON.parse(result.stdout);
}

function find(json) {
  const items = json('查找 OVH 迁移副本凭据', ['list', 'items', '--url', origin + '/']);
  const matches = items.filter(item => item.type === 1 && !item.deletedDate && item.login?.username === account &&
    item.login?.uris?.some(({ uri }) => uri === origin + '/'));
  if (matches.length > 1) throw new Error('数据迁移密码库条目不唯一');
  return matches[0];
}

try {
  const current = await withVault(find, { scope });
  const live = python(`import json,sys\nfrom site_stage import host,OVH\nprint(json.dumps(host(OVH,sys.argv[1],'staging-secrets')))`, '');
  const keys = ['postgres', 'redis-repl', 'redis-target'];
  if (current && (current.login.password !== live.postgres || keys.slice(1).some(key =>
    current.fields?.find(field => field.name === key)?.value !== live[key]))) {
    throw new Error('OVH 运行时凭据与已有密码库条目不匹配');
  }
  const result = python(`import json,sys,subprocess\nfrom site_stage import start_data\nfrom migrate import Stop\ntry:\n print(json.dumps(start_data(sys.argv[1],json.load(sys.stdin))))\nexcept (Stop, ValueError, OSError, KeyError, subprocess.SubprocessError) as e:\n print('STOP: '+(str(e) if isinstance(e,Stop) else type(e).__name__),file=sys.stderr)\n sys.exit(1)`, JSON.stringify(live));
  if (result.credentials_verified !== true) throw new Error('副本凭据尚未验证');
  if (!current) {
    await withVault(json => {
      if (find(json)) throw new Error('密码库条目在执行期间变化');
      const saved = json('保存已验证的 OVH 迁移凭据', ['create', 'item'], {
        type: 1, name: '小红豆 · OVH 迁移副本认证',
        login: { username: account, password: live.postgres, uris: [{ uri: origin + '/', match: 3 }] },
        fields: keys.slice(1).map(name => ({ type: 1, name, value: live[name] })),
        notes: '此运行的 PostgreSQL/Redis 私网复制凭据及目标 Redis 本机授权。核验入口为 OVH 迁移执行包。结束复制后在当前维护流程中撤销两项源端复制授权。',
      });
      if (!saved.id) throw new Error('副本凭据保存结果需核对');
    }, { scope, write: true });
  }
  const verified = await withVault(json => {
    const item = find(json);
    return Boolean(item && item.login.password === live.postgres && keys.slice(1).every(key =>
      item.fields?.find(field => field.name === key)?.value === live[key]));
  }, { scope });
  if (!verified) throw new Error('副本凭据未通过密码库回读');
  console.log(JSON.stringify({ ...result, vault_readback: true }));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
