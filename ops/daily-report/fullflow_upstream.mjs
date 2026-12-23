// One audit entry invokes this stage. Secrets stay inside vault/session callbacks.
import {createHash} from 'node:crypto';
import {readFileSync} from 'node:fs';
import {spawnSync} from 'node:child_process';
import {pathToFileURL} from 'node:url';
import {join} from 'node:path';
import {SessionStore, getSession, http, normalizeSub2} from './upstream.mjs';

const hash = x => createHash('sha256').update(x).digest('hex');
function textGet(origin, path) {
  if (!path.startsWith('/') || path.startsWith('//') || /[\r\n]/.test(path)) throw new Error('INVALID_PUBLIC_PATH');
  const config = ['url = '+JSON.stringify(origin+path),'silent','show-error','compressed',
    'connect-timeout = 8','max-time = 20'];
  const p=spawnSync('curl',['--config','-'],{input:config.join('\n'),encoding:'utf8',timeout:25000,maxBuffer:8*1024*1024});
  if(p.status!==0)throw new Error('PUBLIC_ASSET_UNAVAILABLE');
  return p.stdout;
}
export function discoverReadEndpoints(origin, get=textGet) {
  const html=get(origin,'/'), assets=[], scanned=[], sources=[];
  for(const m of html.matchAll(/(?:src|href)=["']([^"']+\.js)["']/g)) {
    try { const u=new URL(m[1],origin);if(u.origin===origin && !assets.includes(u.pathname))assets.push(u.pathname); }catch{}
  }
  // A translation bootstrap can precede the actual app. Scan all app entries
  // and prioritize finance/user chunks, rather than stopping at that shim.
  const queue=assets.slice(0,6), endpoints=new Set(), creditEndpoints=new Set(), adminOnly=new Set();
  const priority=p=>/(balance|wallet|ledger|transaction)/i.test(p)?0:/(profile|user-|usage)/i.test(p)?1:/redeem/i.test(p)?2:3;
  while(queue.length && scanned.length<40) {
    const path=queue.shift();if(scanned.includes(path))continue;scanned.push(path);
    let code;try{code=get(origin,path);}catch{continue;}sources.push({path,sha256:hash(code)});
    for(const m of code.matchAll(/["']([^"']+\.js)["']/g)) {
      const value=m[1];if(!/(balance|wallet|ledger|transaction|redeem|billing|purchase|payment|user|profile|index-)/i.test(value))continue;
      try{const u=new URL(value.startsWith('assets/')?'/'+value:value,new URL(path,origin));if(u.origin===origin&&!queue.includes(u.pathname)&&!scanned.includes(u.pathname))queue.push(u.pathname);}catch{}
    }
    queue.sort((a,b)=>priority(a)-priority(b));
    for(const m of code.matchAll(/\.get\(\s*["'`](\/[^"'`]+)["'`]/g)) {
      let path=m[1];if(path.includes('/admin/')||path.startsWith('/admin')){
        if(/balance|ledger|transaction/i.test(path))adminOnly.add(path.replace(/\$\{[^}]+\}/g,':id'));
        continue;
      }
      if(!/^\/[A-Za-z0-9_/-]+$/.test(path))continue;
      if(!/(balance|ledger|transaction|redeem.*history)/i.test(path))continue;
      if(/alert|notif|settings|threshold|telegram/i.test(path))continue;
      if(!path.startsWith('/api/'))path='/api/v1'+path;
      if(/redeem.*history/i.test(path))creditEndpoints.add(path);else endpoints.add(path);
    }
  }
  return {assets:sources,ledger_endpoints:[...endpoints],credit_endpoints:[...creditEndpoints],
    admin_only_ledger_endpoints:[...adminOnly],asset_scan_complete:queue.length===0};
}
export function safeLedgerRow(r) {
  const out={};for(const k of ['id','type','amount','value','balance_before','balance_after','previous_balance','new_balance','created_at','used_at','usedAt','status','request_id']) {
    if(r[k]!==undefined && (r[k]===null || ['string','number','boolean'].includes(typeof r[k])))out[k]=r[k];
  }return out;
}
function payload(x){return x.data?.data??x.data;}
async function main(input) {
  const vault=await import(pathToFileURL(join(input.skills,'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
  const store=new SessionStore(), keys=[], checks=[], refreshed=[], origins=new Map();
  await vault.withVault(async json=>{
    const items=json('Resolve exact collected identities for complete audit',['list','items']);
    for(const source of input.providers.filter(p=>p.status==='collected')) {
      const account=[...new Set(items.filter(x=>x.type===1&&!x.deletedDate&&x.login?.uris?.some(v=>{try{return new URL(v.uri).origin===source.origin;}catch{return false;}})).map(x=>x.login.username))].find(a=>hash(source.origin+':'+a).slice(0,16)===source.account_ref);
      const base={origin:source.origin,account_ref:source.account_ref};
      if(!account){checks.push({...base,status:'unverified',reason:'VAULT_IDENTITY_NOT_FOUND'});continue;}
      try {
        // The collector already owns fresh credential login. Do not re-attempt refused identities.
        let ready=await getSession({origin:source.origin,account,adapter:source.adapter,store,vault});
        if(source.adapter!=='sub2api'){checks.push({...base,status:'unverified',reason:'FOLLOWTHROUGH_ADAPTER_UNSUPPORTED'});continue;}
        let headers={Authorization:'Bearer '+ready.session.access_token};
        const read=async path=>{try{return payload(http(source.origin,path,{headers}));}catch(e){
          if(e.message!=='AUTH_EXPIRED')throw e;
          ready=await getSession({origin:source.origin,account,adapter:source.adapter,store,vault});
          headers={Authorization:'Bearer '+ready.session.access_token};return payload(http(source.origin,path,{headers}));}};
        const me=await read('/api/v1/auth/me');
        let seen=0,total=null;const ids=new Set();
        for(let page=1;page<=1000;page++) {
          const d=await read('/api/v1/keys?page='+page+'&page_size=100');
          if(!Array.isArray(d.items)||!Number.isSafeInteger(d.total))throw new Error('KEY_LIST_SCHEMA');
          total=d.total;
          for(const k of d.items){if(ids.has(k.id))throw new Error('KEY_PAGE_OVERLAP');ids.add(k.id);seen++;
            if(typeof k.key==='string'&&k.key.length>10&&!k.key.includes('*'))keys.push({...base,key_id:k.id,key_sha256:hash(k.key),group_id:k.group_id});}
          if(seen>=total)break;if(!d.items.length||page===1000)throw new Error('KEY_PAGE_INCOMPLETE');
        }
        // Key ownership is independently completed before optional slow asset,
        // ledger and bill-detail reads. A later timeout must not erase identity.
        if(input.identity_only){
          checks.push({...base,status:'checked',session_action:ready.action,key_count:seen,
            observed_at:new Date().toISOString(),identity_only:true});
          continue;
        }
        if(!origins.has(source.origin)){try{origins.set(source.origin,discoverReadEndpoints(source.origin));}catch{origins.set(source.origin,{assets:[],ledger_endpoints:[],credit_endpoints:[],discovery_error:'PUBLIC_ASSET_DISCOVERY_FAILED'});}}
        const capability=origins.get(source.origin),ledgers=[],credits=[],reads=[];
        const ownAdminLedger=Number.isSafeInteger(me.id)&&capability.admin_only_ledger_endpoints?.includes('/admin/users/:id/balance-history')
          ?'/api/v1/admin/users/'+me.id+'/balance-history':null;
        // Check only the logged-in user's own documented read route. A 403 on
        // an admin-only route is a role boundary, not a request to log in again.
        for(const endpoint of [...capability.ledger_endpoints,...capability.credit_endpoints,...(ownAdminLedger?[ownAdminLedger]:[])]) {
          let count=0,expected=null,complete=false,rows=[],metadata={};
          try {
            for(let page=1;page<=1000;page++){
              const d=await read(endpoint+'?page='+page+'&page_size=100');
              const rr=Array.isArray(d)?d:d.items??d.records??d.transactions;
              if(!Array.isArray(rr))throw new Error('LEDGER_SCHEMA');
              expected=Array.isArray(d)?rr.length:d.total;
              if(!Number.isSafeInteger(expected))throw new Error('LEDGER_TOTAL_REQUIRED');
              for(const k of ['coverage_start','coverage_end','opening_balance','closing_balance'])if(d[k]!==undefined)metadata[k]=d[k];
              count+=rr.length;rows.push(...rr.map(safeLedgerRow));
              if(count>=expected){complete=true;break;}if(!rr.length)throw new Error('LEDGER_PAGE_INCOMPLETE');
            }
            const rec={endpoint,complete,total:expected,rows,...metadata};
            if(capability.credit_endpoints.includes(endpoint))credits.push(rec);else ledgers.push(rec);
            reads.push({endpoint,status:'collected',rows:count,complete});
          }catch(e){reads.push({endpoint,status:'unverified',reason:endpoint===ownAdminLedger&&e.message==='HUMAN_AUTH_OR_FORBIDDEN'?'OWN_HISTORY_REQUIRES_UPSTREAM_ADMIN_ROLE':e.message});}
        }
        checks.push({...base,status:'checked',session_action:ready.action,key_count:seen,authorization_role:String(me.role??''),
          observed_at:new Date().toISOString(),current_balance:String(me.balance??''),
          independent_debit_ledger_exposed:ledgers.some(x=>x.complete&&x.rows.some(r=>r.balance_after!==undefined||r.balance_before!==undefined)),
          ledgers,credits,capability,reads});
        // Re-read only discrepancy sources, retaining duration/status fields for boundary/root-cause checks.
        const targetKeys=input.discrepancy_sources.filter(x=>x.origin===source.origin).map(x=>x.key_id);
        if(targetKeys.length){
          const rows=[],rawIds=new Set();let count=0;
          const day=input.start.slice(0,10);
          for(let page=1;page<=10000;page++){
            const q=new URLSearchParams({page:String(page),page_size:'1000',timezone:'Asia/Shanghai',start_date:day,end_date:day,sort_by:'id',sort_order:'asc'});
            const d=await read('/api/v1/usage?'+q);
            if(!Array.isArray(d.items)||!Number.isSafeInteger(d.total))throw new Error('BILL_DETAIL_SCHEMA');
            for(const row of d.items){if(rawIds.has(row.id))throw new Error('BILL_DETAIL_OVERLAP');rawIds.add(row.id);count++;
              if(!targetKeys.includes(row.api_key_id))continue;
              const safe=normalizeSub2(row);for(const k of ['upstream_request_id','duration_ms','first_token_ms'])if(row[k]!==undefined)safe[k]=row[k];rows.push(safe);}
            if(count>=d.total)break;if(!d.items.length||page===10000)throw new Error('BILL_DETAIL_PAGE_INCOMPLETE');
          }
          refreshed.push({...base,rows});
        }
      }catch(e){const prior=checks.find(x=>x.origin===base.origin&&x.account_ref===base.account_ref);
        const failure={reason:/^[A-Z_0-9]+$/.test(e.message)?e.message:'FOLLOWTHROUGH_SOURCE_FAILED'};
        if(prior){prior.detail_read_error=failure.reason;}else checks.push({...base,status:'unverified',...failure});}
    }
  },{scope:{kind:'login',origin:input.providers.find(p=>p.status==='collected')?.origin}});
  return {status:'collected',keys,checks,refreshed};
}
if(process.argv[1]&&import.meta.url===pathToFileURL(process.argv[1]).href){
  try{process.stdout.write(JSON.stringify(await main(JSON.parse(readFileSync(0,'utf8')))));}
  catch(e){process.stderr.write(JSON.stringify({status:'failed',reason:'FOLLOWTHROUGH_UPSTREAM_FAILED',error_type:e.constructor.name}));process.exitCode=2;}
}
