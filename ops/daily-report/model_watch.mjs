// Daily catalogue discovery and bounded, checkpointed paid probes. No production writes.
import {createHash} from 'node:crypto';
import {readFileSync,writeFileSync,existsSync,mkdirSync,renameSync,rmSync} from 'node:fs';
import {join,resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import {homedir} from 'node:os';
import {SessionStore,getSession,http,normalizeSub2,SafeError} from './upstream.mjs';
import {matchBill} from '../upstream-onboarding/probe.mjs';
import {protocol,requestModel} from './model_probe.mjs';
export {protocol} from './model_probe.mjs';
import {attachQuotes,compareQuotes} from './watch_quotes.mjs';
const hash=x=>createHash('sha256').update(x).digest('hex');
const unwrap=x=>x.data?.data??x.data;
const safeReason=e=>e instanceof SafeError||/^[A-Z_0-9]+$/.test(e.message)?e.message:'MODEL_WATCH_STAGE_FAILED';
const save=(path,data)=>{const next=path+'.next';writeFileSync(next,JSON.stringify(data,null,2)+'\n',{mode:0o600});renameSync(next,path);};
export function identity(origin,group,model){return JSON.stringify([origin,group,model]);}
export function knownModels(providers){
  return new Set(providers.flatMap(p=>(p.rows??[]).filter(r=>r.model&&r.group_id!=null&&
    (Number(r.input_tokens??0)+Number(r.output_tokens??0)+Number(r.cache_read_tokens??0)+Number(r.image_count??0)>0))
    .map(r=>identity(p.origin,r.group_id,r.model))));
}
export function plannedModels(directories,known){
 const plan=new Map();
 for(const d of directories)for(const m of d.models){
  const id=identity(d.origin,d.group_id,m.id);if(known.has(id))continue;
  if(!plan.has(id))plan.set(id,{id,supplier:d.supplier,origin:d.origin,account_ref:d.account_ref,
   key_id:d.key_id,group_id:d.group_id,group:d.group,model:m.id,status:'pending',checks:[],local_groups:d.local_groups??[],local_accounts:d.local_accounts??[],metadata:m});
 }
 return [...plan.values()];
}
export function catalogueResults(directories,probes=[],previous={},known=new Set()){
 const pending=new Map(probes.map(r=>[r.id,r]));
 return plannedModels(directories,new Set()).map(row=>{
  const saved=pending.get(row.id)??previous[row.id];
  return saved?{...row,...saved,local_accounts:row.local_accounts,local_groups:row.local_groups,historical_billed:known.has(row.id)}:
   {...row,status:known.has(row.id)?'historical_billed':'pending',historical_billed:known.has(row.id),
    novelty:known.has(row.id)?'previously_observed_billed':'unverified'};
 });
}
export function measuredRates(bill){
 if((bill.billing_mode&&!['token',''].includes(bill.billing_mode))||Number(bill.image_count??0)>0)return null;
 const parts=[['input','input_tokens','input_cost'],['output','output_tokens','output_cost'],['cache_read','cache_read_tokens','cache_read_cost'],['cache_write','cache_creation_tokens','cache_creation_cost']];
 if(parts.some(([,t,c])=>bill[t]==null||bill[c]==null||!Number.isFinite(Number(bill[c]))||Number(bill[c])<0||!Number.isSafeInteger(Number(bill[t]))||Number(bill[t])<0)||bill.total_cost==null||!Number.isFinite(Number(bill.total_cost))||Number(bill.total_cost)<0||Math.abs(parts.reduce((s,[,,c])=>s+Number(bill[c]),0)-Number(bill.total_cost))>2e-8)return null;
 return Object.fromEntries(parts.map(([name,t,c])=>[name,Number(bill[t])>0&&bill[c]!=null?String(Number((Number(bill[c])/Number(bill[t])*1e6).toPrecision(12))):null]));
}
export function normalizeModels(data){
 const rows=Array.isArray(data)?data:data?.data;
 if(!Array.isArray(rows)||rows.some(m=>typeof m.id!=='string'))throw new SafeError('MODEL_DIRECTORY_SCHEMA_UNKNOWN');
 return [...new Map(rows.map(m=>[m.id,{id:m.id,supported_endpoint_types:m.supported_endpoint_types??null}])).values()].sort((a,b)=>a.id.localeCompare(b.id));
}
async function pages(read,path){
 const rows=[];let total;
 for(let page=1;page<=1000;page++){
  const d=await read(path+(path.includes('?')?'&':'?')+'page='+page+'&page_size=100');
  const rr=d.items??d.accounts??d;
  if(!Array.isArray(rr))throw new SafeError('WATCH_PAGE_SCHEMA');
  rows.push(...rr);total=Array.isArray(d)?rr.length:d.total;
  if(!Number.isSafeInteger(total))throw new SafeError('WATCH_PAGE_TOTAL_MISSING');
  if(rows.length>=total)return rows;if(!rr.length)break;
 }
 throw new SafeError('WATCH_PAGE_INCOMPLETE');
}
function billRead(origin,headers,keyID,start){
 const day=new Intl.DateTimeFormat('en-CA',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit'}).format(new Date(start));
 const rows=[];let count=0;
 for(let page=1;page<=100;page++){
  const q=new URLSearchParams({page:String(page),page_size:'100',api_key_id:String(keyID),start_date:day,end_date:day,timezone:'Asia/Shanghai',sort_by:'id',sort_order:'desc'});
  const d=unwrap(http(origin,'/api/v1/usage?'+q,{headers}));
  if(!Array.isArray(d.items)||!Number.isSafeInteger(d.total))throw new SafeError('PROBE_BILL_SCHEMA');
  count+=d.items.length;rows.push(...d.items.filter(r=>r.api_key_id===keyID&&Date.parse(r.created_at)>=Date.parse(start)-1000).map(normalizeSub2));
  if(count>=d.total||d.items.some(r=>Date.parse(r.created_at)<Date.parse(start)-1000))return rows;
  if(!d.items.length)break;
 }
 throw new SafeError('PROBE_BILL_PAGINATION_INCOMPLETE');
}
export async function run(input,{vault,execute=false,call=http,store=new SessionStore(),request=requestModel,readBills=billRead,wait=ms=>new Promise(r=>setTimeout(r,ms))}={}){
 const stateRoot=input.state_root??join(homedir(),'.local/share/sub2api-billing-audit/model-watch');mkdirSync(stateRoot,{recursive:true,mode:0o700});
 const lock=join(stateRoot,'watch.lock');mkdirSync(lock);writeFileSync(join(lock,'pid'),String(process.pid));
 const statePath=join(stateRoot,'verified-probes.json');
 const previous=existsSync(statePath)?JSON.parse(readFileSync(statePath)):{};
 const out={version:1,observed_at:new Date().toISOString(),historical_window:input.window,plaza:{},directories:[],probes:[],gaps:[],limits:{max_requests:Math.min(input.max_requests??20,20),max_output_tokens:128,observed_cost_stop_per_supplier:'0.05',note:'事后停止线，不是供应商硬支出上限；超时或结果未知不重发。'}};
 const checkpoint=()=>{out.catalogue_results=catalogueResults(out.directories,out.probes,previous,new Set(previous.__known_billed??[]));
  if(input.actual_bills_only)for(const row of [...out.probes,...out.catalogue_results])for(const key of ['local_quotes','model_quotes','comparisons','effective_quotes','effective_billing_model'])delete row[key];
  save(input.output,out);};
 try{
  try{out.plaza={status:'collected',observed_at:new Date().toISOString(),url:'https://xiaohondou.com/api/v1/custom-model-plaza',models:unwrap(call('https://xiaohondou.com','/api/v1/custom-model-plaza'))};}
  catch(e){out.plaza={status:'unverified',reason:safeReason(e)};}checkpoint();
  const scopes=new Map();
  for(const own of input.identity??[])for(const up of own.upstream??[]){
   if(input.scope_account_ids&&!input.scope_account_ids.includes(own.account_id))continue;
   if(!['exact_origin_key','registered_gateway_key'].includes(own.match))continue;
   const k=JSON.stringify([up.origin,up.account_ref,up.key_id]);
   const entry=scopes.get(k)??{...up,local_accounts:[]};entry.local_accounts.push(own.account_id);scopes.set(k,entry);
  }
  const secrets=new Map();
  const reused=input.discovery_input?JSON.parse(readFileSync(input.discovery_input)):null;
  if(reused&&(JSON.stringify(reused.historical_window)!==JSON.stringify(input.window)||Date.now()-Date.parse(reused.observed_at)>3600000))throw new SafeError('DISCOVERY_REUSE_SCOPE_OR_AGE_MISMATCH');
  await vault.withVault(async json=>{
   const items=json('Resolve exact upstream identities for daily catalogue checks',['list','items']);
   for(const provider of input.providers.filter(p=>p.status==='collected')){
    const scope=[...scopes.values()].filter(s=>s.origin===provider.origin&&s.account_ref===provider.account_ref);
    if(!scope.length){out.gaps.push({supplier:provider.name,origin:provider.origin,account_ref:provider.account_ref,reason:'PRODUCTION_KEY_IDENTITY_UNVERIFIED'});checkpoint();continue;}
    const names=[...new Set(items.filter(x=>x.type===1&&!x.deletedDate&&x.login?.uris?.some(v=>{try{return new URL(v.uri).origin===provider.origin;}catch{return false;}})).map(x=>x.login.username))];
    const account=names.find(a=>hash(provider.origin+':'+a).slice(0,16)===provider.account_ref);
    if(!account){out.gaps.push({supplier:provider.name,origin:provider.origin,reason:'EXACT_VAULT_IDENTITY_NOT_FOUND'});checkpoint();continue;}
    try{
     const ready=await getSession({origin:provider.origin,account,adapter:'sub2api',store,vault,httpCall:call});
     const headers={Authorization:'Bearer '+ready.session.access_token};
     const keys=await pages(p=>unwrap(call(provider.origin,p,{headers})),'/api/v1/keys');
     for(const s of scope){
      const key=keys.find(k=>k.id===s.key_id);
      if(!key?.key||key.key.includes('*')||key.key.includes('...')){out.gaps.push({supplier:provider.name,key_id:s.key_id,reason:'EXACT_FULL_KEY_UNAVAILABLE'});continue;}
      try{
       const prior=reused?.directories.find(d=>d.origin===provider.origin&&d.account_ref===provider.account_ref&&d.key_id===key.id);
       const blocked=reused?.gaps.find(g=>g.origin===provider.origin&&g.key_id===key.id);if(blocked)throw new SafeError(blocked.reason);
       const models=prior?prior.models:normalizeModels(unwrap(call(provider.origin,'/v1/models',{headers:{Authorization:'Bearer '+key.key}})));
       const d={supplier:provider.name,origin:provider.origin,account_ref:provider.account_ref,key_id:key.id,group_id:key.group_id,
        group:key.group?.name??null,local_accounts:s.local_accounts,models};out.directories.push(d);
       secrets.set(JSON.stringify([provider.origin,provider.account_ref,key.id]),{key:key.key,headers});
      }catch(e){out.gaps.push({supplier:provider.name,origin:provider.origin,key_id:key.id,reason:safeReason(e)});}checkpoint();
     }
    }catch(e){out.gaps.push({supplier:provider.name,origin:provider.origin,account_ref:provider.account_ref,reason:safeReason(e)});checkpoint();}
   }
  },{scope:{kind:'login',origin:input.providers.find(p=>p.status==='collected')?.origin}});
  const known=new Set([...(previous.__known_billed??[]),...knownModels(input.providers)]);
  previous.__known_billed=[...known];
  const seen=previous.__catalogue_seen??{},bootstrapped=Boolean(previous.__catalogue_seen);
  out.probes=plannedModels(out.directories,known).map(p=>{const first=seen[p.id]??out.observed_at;return previous[p.id]?{...p,...previous[p.id],local_accounts:p.local_accounts,local_groups:p.local_groups,reused:true}:{...p,first_seen:first,novelty:seen[p.id]?'unverified_backlog':bootstrapped?'new_since_previous_catalogue':'initial_inventory_unverified'};});
  for(const d of out.directories)for(const m of d.models)seen[identity(d.origin,d.group_id,m.id)]??=out.observed_at;
  previous.__catalogue_seen=seen;save(statePath,previous);checkpoint();
  if(input.actual_bills_only){
   // Configuration governance is separate from bill-derived unit-price checking.
   // Do not invoke the returned quote attacher or issue any paid model probe.
   await attachQuotes(out,vault,call,{accountIds:input.scope_account_ids??input.identity?.map(a=>a.account_id)??[]});
   out.pricing_evidence='actual_bills_only';out.executed_requests=0;
   out.status=out.gaps.length?'discovered_with_gaps':'discovered';
   out.finished_at=new Date().toISOString();checkpoint();return out;
  }
  if(!execute){out.status='discovered';checkpoint();return out;}
  const quote=await attachQuotes(out,vault,call);
  const shown=new Set((out.plaza.models??[]).map(m=>m.id));
  const queues=new Map();
  for(const row of out.probes){const q=queues.get(row.origin)??[];q.push(row);queues.set(row.origin,q);}
  for(const q of queues.values())q.sort((a,b)=>(shown.has(a.model)-shown.has(b.model))||(Boolean(protocol(b.metadata))-Boolean(protocol(a.metadata)))||a.model.localeCompare(b.model));
  const ordered=[];while([...queues.values()].some(q=>q.length))for(const q of queues.values())if(q.length)ordered.push(q.shift());
  // Save intent before dispatch. A crash during a paid call is never a retry instruction.
  const day=new Intl.DateTimeFormat('en-CA',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit'}).format(new Date());
  const daily=previous.__daily?.date===day?previous.__daily:{date:day,requests:0,costs:{},stopped:[]};
  let requests=0;const costs=new Map(Object.entries(daily.costs)),stopped=new Set(daily.stopped);
  for(const row of ordered){
   if(row.bill)row.measured_rates=measuredRates(row.bill);
   if(row.checks.length||row.status==='dispatching'){
    if(!row.bill&&row.checks.length){
     const sec=secrets.get(JSON.stringify([row.origin,row.account_ref,row.key_id])),check=row.checks.at(-1);
     if(sec)try{const rows=readBills(row.origin,sec.headers,row.key_id,check.started_at),link=matchBill(check,rows);check.billing=link;
      const bill=link.status==='exact_request_id'?rows.find(r=>r.id===link.bill_id):null;
      if(bill&&bill.api_key_id===row.key_id&&bill.group_id===row.group_id){row.bill=bill;row.measured_rates=measuredRates(bill);row.status=check.status==='passed'?'verified':'call_failed_billed';}
      row.bill_rechecked_at=new Date().toISOString();
     }catch(e){row.billing_error=safeReason(e);}
    }
    if(quote)quote(row);if(row.status==='dispatching')row.status='outcome_unknown_no_retry';previous[row.id]=row;save(statePath,previous);checkpoint();continue;
   }
   if(!protocol(row.metadata)){row.status='protocol_adapter_required';checkpoint();continue;}
   if(daily.requests>=out.limits.max_requests||stopped.has(row.origin)){row.status=daily.requests>=out.limits.max_requests||(costs.get(row.origin)??0)>=.05?'budget_pending':'billing_paused';checkpoint();continue;}
   const sec=secrets.get(JSON.stringify([row.origin,row.account_ref,row.key_id]));if(!sec){row.status='identity_unavailable';continue;}
   if(quote)quote(row);
   row.status='dispatching';previous[row.id]=row;daily.requests++;previous.__daily=daily;save(statePath,previous);checkpoint();requests++;
   const check=request(row.origin,sec.key,row.model,protocol(row.metadata));delete check.content;row.checks.push(check);
   row.status=check.status==='passed'?'bill_pending':'call_failed';previous[row.id]=row;save(statePath,previous);checkpoint();
   try{
    await wait(1800);
    const rows=readBills(row.origin,sec.headers,row.key_id,check.started_at),link=matchBill(check,rows);check.billing=link;
    const bill=link.status==='exact_request_id'?rows.find(r=>r.id===link.bill_id):null;
    if(bill&&bill.api_key_id===row.key_id&&bill.group_id===row.group_id){row.bill=bill;row.measured_rates=measuredRates(bill);row.status=check.status==='passed'?'verified':'call_failed_billed';if(quote)quote(row);else row.comparisons=compareQuotes(row);
     const cost=Number(bill.actual_cost);if(!Number.isFinite(cost)||cost<0)stopped.add(row.origin);
     else{costs.set(row.origin,(costs.get(row.origin)??0)+cost);if(costs.get(row.origin)>=.05)stopped.add(row.origin);}
    }else{row.status=check.status==='passed'?'bill_unverified':'call_failed';stopped.add(row.origin);}
   }catch(e){row.billing_error=safeReason(e);stopped.add(row.origin);}
   daily.costs=Object.fromEntries(costs);daily.stopped=[...stopped];previous.__daily=daily;
   previous[row.id]=row;save(statePath,previous);checkpoint();
  }
  out.executed_requests=requests;out.daily_requests=daily.requests;out.observed_cost_by_origin=Object.fromEntries(costs);out.status=out.gaps.length?'checked_with_gaps':'checked';out.finished_at=new Date().toISOString();checkpoint();return out;
 }finally{rmSync(lock,{recursive:true,force:true});}
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
 try{const input=JSON.parse(readFileSync(0,'utf8'));const vault=await import(pathToFileURL(join(input.skills??join(homedir(),'.agents/skills'),'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
 const result=await run(input,{vault,execute:process.argv.includes('--execute')});console.log(JSON.stringify({status:result.status,output:input.output,directories:result.directories.length,models:result.directories.reduce((n,d)=>n+d.models.length,0),new_models:result.probes.length,requests:result.executed_requests??0,gaps:result.gaps.length}));
 }catch(e){console.error(JSON.stringify({status:'failed',reason:safeReason(e)}));process.exitCode=2;}
}
