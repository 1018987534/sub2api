#!/usr/bin/env node
// Obtain the exact account credential inside the authorized Vaultwarden flow.
import { spawn, spawnSync } from 'node:child_process';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const directory = dirname(fileURLToPath(import.meta.url));
const account = '3e1de9bb31a7b222215fcec006ccd468';
const [phase, ...flags] = process.argv.slice(2);
const local = ['plan', 'status', 'prepare-site'];
const edge = ['prepare', 'stage', 'publish-edge', 'verify', 'rollback-edge', 'rollback-origins', 'finalize'];

function run(token) {
  const env = { ...process.env };
  delete env.CLOUDFLARE_API_TOKEN;
  if (token) env.CLOUDFLARE_API_TOKEN = token;
  return new Promise((resolve, reject) => {
    const script = phase === 'prepare' ? 'site_hook.py' : 'migrate.py';
    const child = spawn('python3', ['-B', join(directory, script), phase, ...flags], { env, stdio: 'inherit' });
    child.once('error', reject);
    child.once('exit', (status, signal) => resolve(signal ? 1 : status));
  });
}

try {
  if (!phase) throw new Error('Usage: node run.mjs PHASE [flags]');
  const requiresEdge = edge.includes(phase) || (phase === 'preflight' && flags.includes('--check-edge'));
  if (local.includes(phase) || !requiresEdge) {
    process.exitCode = await run();
  } else {
    const registered = spawnSync('plutil', ['-extract', 'skills', 'raw', '-o', '-',
      join(homedir(), 'Library/Application Support/CDD Sync/paths.plist')], { encoding: 'utf8' });
    if (registered.status !== 0) throw new Error('Cannot resolve the local skills root');
    const bridge = join(registered.stdout.trim(), 'pwd-xiaofanqie-login/scripts/website-login.mjs');
    const { withWebsiteLogin } = await import(pathToFileURL(bridge).href);
    let result;
    const match = await withWebsiteLogin('https://api.cloudflare.com', async ({ password }) => {
      result = await run(password);
    }, { account });
    if (!match.usable) throw new Error('Missing exact Cloudflare account token. Use the authorized Cloudflare issuance/renewal flow, verify and update Vaultwarden.');
    process.exitCode = result;
  }
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
