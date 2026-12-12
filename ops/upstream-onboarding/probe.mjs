// Bounded paid probes. Credentials only enter curl on stdin; no browser state.
import {spawnSync} from 'node:child_process';
import {randomUUID} from 'node:crypto';
import {readFileSync,writeFileSync,existsSync} from 'node:fs';
import {pathToFileURL} from 'node:url';
import {resolve,join} from 'node:path';
import {homedir} from 'node:os';
import {discover} from './discover.mjs';
import {http,SafeError} from '../daily-report/upstream.mjs';
const NL=String.fromCharCode(10),CR=String.fromCharCode(13);
const unwrap=r=>r.data?.data??r.data;
const pick=(o,ks)=>Object.fromEntries(ks.filter(k=>o?.[k]!==undefined).map(k=>[k,o[k]]));
export function parseCompletion(raw,stream){
  let objects=[];
  if(stream){
    for(const line of raw.split(NL)){
      if(!line.startsWith('data:'))continue;
      const data=line.slice(5).trim();if(!data||data==='[DONE]')continue;
      try{objects.push(JSON.parse(data));}catch{throw new SafeError('INVALID_SSE_JSON');}
    }
  }else{try{objects=[JSON.parse(raw)];}catch{throw new SafeError('INVALID_COMPLETION_JSON');}}
  let content='',reasoning='',usage,finish,model,id,error=false;
  for(const obj of objects){
    if(obj.error)error=true;
    model=obj.model??model;id=obj.id??id;usage=obj.usage??usage;
    for(const choice of obj.choices??[]){
      const msg=choice.delta??choice.message??{};
      content+=typeof msg.content==='string'?msg.content:'';
      reasoning+=typeof msg.reasoning_content==='string'?msg.reasoning_content:'';
      finish=choice.finish_reason??finish;
    }
  }
  return {valid:!error&&Boolean(content.trim())&&Boolean(finish)&&Boolean(usage)&&(!stream||raw.includes('data: [DONE]')),
    response_id:id,response_model:model,content:content.slice(0,350),reasoning_chars:reasoning.length,
    finish_reason:finish,usage,protocol_error:error};
}
export function requestCompletion(origin,key,model,stream,{maxTokens=128,timeout=65}={}){
  const requestID='onboard-'+randomUUID(),body={model,messages:[{role:'user',content:'Reply only ONBOARD_OK.'}],max_tokens:maxTokens,stream};
  if(stream)body.stream_options={include_usage:true};
  const config=['url = '+JSON.stringify(origin+'/v1/chat/completions'),'silent','show-error','include','compressed',
    'connect-timeout = 8','max-time = '+timeout,'request = "POST"',
    'header = '+JSON.stringify('Authorization: Bearer '+key),'header = "Content-Type: application/json"',
    'header = '+JSON.stringify('X-Request-ID: '+requestID),'data = '+JSON.stringify(JSON.stringify(body)),
    'write-out = '+JSON.stringify(NL+'%{http_code}')];
  const start=Date.now(),r=spawnSync('curl',['--config','-'],{input:config.join(NL),encoding:'utf8',timeout:(timeout+5)*1000,maxBuffer:8*1024*1024});
  const out={model,stream,request_id:requestID,started_at:new Date(start).toISOString(),duration_ms:Date.now()-start,curl_exit:r.status};
  if(r.status!==0)return {...out,status:'transport_failed',error_code:'CURL_'+r.status};
  const pos=r.stdout.lastIndexOf(NL),status=Number(r.stdout.slice(pos+1));let raw=r.stdout.slice(0,pos),head='';
  while(raw.startsWith('HTTP/')){
    let sep=CR+NL+CR+NL,at=raw.indexOf(sep);if(at<0){sep=NL+NL;at=raw.indexOf(sep);}
    if(at<0)return {...out,status:'invalid_http'};head=raw.slice(0,at);raw=raw.slice(at+sep.length);
  }
  const responseHeaders={};
  for(const line of head.split(NL)){
    const at=line.indexOf(':');if(at<0)continue;const k=line.slice(0,at).trim().toLowerCase();
    if(['x-request-id','x-client-request-id','x-upstream-request-id','request-id','content-type'].includes(k))responseHeaders[k]=line.slice(at+1).trim();
  }
  if(status<200||status>=300){
    let code;try{const d=JSON.parse(raw);code=d.error?.code??d.error?.type??d.code;}catch{}
    return {...out,http_status:status,status:'http_failed',error_code:String(code??'HTTP_'+status),headers:responseHeaders};
  }
  try{const parsed=parseCompletion(raw,stream);return {...out,http_status:status,status:parsed.valid?'passed':'invalid_output',...parsed,headers:responseHeaders};}
  catch(e){return {...out,http_status:status,status:'invalid_output',error_code:e instanceof SafeError?e.message:'PARSE_FAILED'};}
}
export function bills(origin,headers,keyID){
  const rows=[];let total=Infinity;
  const day=new Intl.DateTimeFormat('en-CA',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit'}).format(new Date());
  for(let page=1;page<=50&&rows.length<total;page++){
    const q=new URLSearchParams({page:String(page),page_size:'100',api_key_id:String(keyID),sort_by:'id',sort_order:'desc',start_date:day,end_date:day,timezone:'Asia/Shanghai'});
    const d=unwrap(http(origin,'/api/v1/usage?'+q,{headers}));
    if(!Array.isArray(d.items))throw new SafeError('BILLING_SCHEMA_UNKNOWN');
    total=d.total;rows.push(...d.items);if(!d.items.length)break;
  }
  if(rows.length<total)throw new SafeError('BILLING_PAGINATION_INCOMPLETE');
  const fields='id request_id created_at model input_tokens output_tokens cache_creation_tokens cache_read_tokens input_cost output_cost cache_creation_cost cache_read_cost total_cost actual_cost rate_multiplier group_id api_key_id long_context_billing_applied service_tier'.split(' ');
  return rows.filter(r=>r.api_key_id===keyID).map(r=>pick(r,fields));
}
export function matchBill(result,rows){
  const ids=[result.request_id,result.response_id,...['x-request-id','x-client-request-id','x-upstream-request-id','request-id'].map(k=>result.headers?.[k])].filter(v=>typeof v==='string'&&v.trim());
  const matches=rows.filter(r=>ids.some(id=>r.request_id===id||r.request_id==='client:'+id||r.request_id==='local:'+id));
  return matches.length===1?{status:'exact_request_id',bill_id:matches[0].id}:{status:matches.length?'ambiguous':'unmatched'};
}
export async function run(config,{vault,execute=false,output}={}){
  const {safe,key,headers}=await discover(config,{vault});
  if(safe.models.length>20)throw new SafeError('MODEL_COUNT_REQUIRES_EXPLICIT_BATCH_PLAN');
  if(output&&existsSync(output))throw new SafeError('EXISTING_RESULT_REUSE_REQUIRED');
  const plan={inventory:safe,max_output_tokens:128,max_requests:safe.models.length*2,max_observed_cost:'0.05',currency:'supplier_credits',
    note:'Observed-cost stop, not a provider-side hard spend cap; unknown prices remain unverified.'};
  if(!execute)return {...plan,status:'dry_run'};
  const before=bills(config.origin,headers,safe.key.id),seen=new Set(before.map(x=>x.id));
  const me=()=>unwrap(http(config.origin,'/api/v1/auth/me',{headers}));
  const balanceBefore=me().balance;
  const results=[],checkpoint=data=>{if(output)writeFileSync(output,JSON.stringify(data,null,2)+NL,{mode:0o600});};
  const state={...plan,status:'running',started_at:new Date().toISOString(),balance_before:balanceBefore,results};checkpoint(state);
  for(const m of safe.models){
    const row={model:m.id,checks:[]};results.push(row);
    if(!/^(deepseek|gpt|kimi|glm|qwen|MiniMax)/i.test(m.id)){row.status='untested_protocol_adapter_required';checkpoint(state);continue;}
    for(const stream of [false,true]){
      const check=requestCompletion(config.origin,key,m.id,stream);row.checks.push(check);checkpoint(state);
      // Read billing after each request; never automatically retry a paid call.
      await new Promise(resolve=>setTimeout(resolve,1600));
      const current=bills(config.origin,headers,safe.key.id).filter(x=>!seen.has(x.id));
      state.new_bills=current;check.billing=matchBill(check,current);
      const cost=current.reduce((n,r)=>n+Number(r.actual_cost??0),0);
      state.observed_actual_cost=String(cost);checkpoint(state);
      if(!Number.isFinite(cost)||cost>0.05){state.status='budget_stopped';checkpoint(state);return state;}
      if(check.status==='http_failed'&&[401,403,429].includes(check.http_status))break;
    }
    row.status=row.checks.length===2&&row.checks.every(x=>x.status==='passed')?'passed':'failed_or_incomplete';
  }
  await new Promise(resolve=>setTimeout(resolve,2500));
  state.new_bills=bills(config.origin,headers,safe.key.id).filter(x=>!seen.has(x.id));
  for(const row of results)for(const check of row.checks)check.billing=matchBill(check,state.new_bills);
  state.balance_after=me().balance;state.status='finished';state.finished_at=new Date().toISOString();checkpoint(state);return state;
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
  try{
    const config=JSON.parse(readFileSync(0,'utf8')),root=process.env.CODEX_SKILLS_ROOT??join(homedir(),'.agents/skills');
    const vault=await import(pathToFileURL(join(root,'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
    const result=await run(config,{vault,execute:process.argv.includes('--execute'),output:process.argv.find(x=>x.startsWith('--output='))?.slice(9)});
    process.stdout.write(JSON.stringify(result,null,2)+NL);
  }catch(e){process.stderr.write(JSON.stringify({status:'failed',reason:e instanceof SafeError?e.message:'PROBE_FAILED'})+NL);process.exitCode=2;}
}
