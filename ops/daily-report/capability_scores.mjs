// Scores are uploaded as observations only. No business/model requests or routing writes.
import assert from 'node:assert/strict';
import {readFileSync,writeFileSync} from 'node:fs';
import {pathToFileURL, fileURLToPath} from 'node:url';
import {resolve,join} from 'node:path';
import {homedir} from 'node:os';
import {http,SafeError} from './upstream.mjs';

export function sameDay(a,b){return JSON.stringify(canonical(a))===JSON.stringify(canonical(b));}
function canonical(value){
 if(Array.isArray(value))return value.map(canonical);
 if(value&&typeof value==='object')return Object.fromEntries(Object.keys(value).sort().map(k=>[k,canonical(value[k])]));
 return value;
}
export function scorePayload(review){
 assert.equal(review.daily_scores?.rubric,'t3-task-performance-v1','SCORING_EVIDENCE_MISSING');
 assert.equal(review.daily_scores.date,review.date,'SCORING_DATE_MISMATCH');
 assert.equal(Date.parse(review.daily_scores.window_start),Date.parse(review.window.start),'SCORING_WINDOW_MISMATCH');
 assert.equal(Date.parse(review.daily_scores.window_end),Date.parse(review.window.end),'SCORING_WINDOW_MISMATCH');
 const payload=structuredClone(review.daily_scores),inventory=review.call_inventory??[],messages=review.message_inventory??[];
 for(const account of payload.accounts??[]){
  const calls=inventory.filter(x=>x.status==='matched'&&x.account_id===account.account_id);
  assert.equal(account.scheduled_calls,calls.length,'SCHEDULED_CALL_COUNT_MISMATCH');
  assert.ok(calls.some(x=>x.usage_id===account.scheduled_usage_id),'SCHEDULED_ACCOUNT_EVIDENCE_MISSING');
  for(const sample of account.samples??[]){
   const call=calls.find(x=>x.usage_id===sample.usage_id);
   assert.ok(call&&call.thread_id===sample.thread_id,'SAMPLE_USAGE_BINDING_MISSING');
   assert.equal(call.response_model||call.outbound_model||call.billed_model,sample.actual_model,'SAMPLE_ACTUAL_MODEL_MISMATCH');
   assert.ok(messages.some(x=>x.thread_id===sample.thread_id&&x.item_id===sample.message_id&&x.reviewed&&x.usage_id===sample.usage_id),'REVIEWED_MESSAGE_BINDING_MISSING');
  }
  account.samples.sort((a,b)=>a.usage_id-b.usage_id);
 }
 payload.accounts.sort((a,b)=>a.account_id-b.account_id);
 return payload;
}

export async function publishScores(api,payload,checkpoint=()=>{}){
 const path='/admin/accounts/capability-scores/'+payload.date;
 let before;
 try{before=await api('GET',path);}catch(e){
  const result={status:e.message==='HTTP_404'?'requires_initial_release':'read_failed',reason:e.message==='HTTP_404'?'CAPABILITY_API_NOT_DEPLOYED':'CAPABILITY_API_READ_FAILED',diagnostic:e instanceof SafeError?e.message:undefined,wrote:false};checkpoint(result);return result;
 }
 if(sameDay(before.day,payload)){const result={status:'already_current',wrote:false,revision:before.revision};checkpoint(result);return result;}
 assert.ok(before.revision==='absent'||/^[a-f0-9]{64}$/.test(before.revision),'INVALID_SCORE_REVISION');
 checkpoint({status:'write_intent',date:payload.date,before,account_count:payload.accounts.length});
 let saved;
 try{saved=await api('PUT',path,payload,{'If-Match':'"'+before.revision+'"'});}
 catch(e){
  // A timed-out PUT is never repeated. Independently inspect the same date.
  let current;try{current=await api('GET',path);}catch{}
  const result={status:current&&sameDay(current.day,payload)?'readback_confirmed':'write_unconfirmed',wrote:current&&sameDay(current.day,payload)?true:null,date:payload.date,reason:e.message==='HTTP_409'?'CONCURRENT_SCORE_CHANGE':'SCORE_WRITE_UNKNOWN'};
  checkpoint(result);return result;
 }
 const readback=await api('GET',path);
 assert.ok(sameDay(saved.day,payload)&&sameDay(readback.day,payload),'SCORE_READBACK_MISMATCH');
 const result={status:'updated',wrote:true,date:payload.date,revision:readback.revision,account_count:payload.accounts.length};checkpoint(result);return result;
}

export async function capabilityScoreApi(vault,call=http){
 const origin='https://xiaohondou.com';let secret;
 await vault.withVault(async json=>{const x=json('Use exact site administrator score API credential',['get','item','a65d87d9-7377-4924-8412-6f7ac9cc1e2a']);assert.equal(x.name,'小红豆 · 正式站管理 API');assert.equal(x.login?.username,'admin-api-key');assert.ok(x.login.uris.some(u=>new URL(u.uri).origin===origin));secret=x.login.password;},{scope:{kind:'login',origin}});
 return async(method,path,body,headers={})=>{
  assert.ok(/^\/admin\/accounts\/capability-scores\/\d{4}-\d{2}-\d{2}$/.test(path)&&['GET','PUT'].includes(method),'SCORE_ONLY_API_BOUNDARY');
  const response=call(origin,'/api/v1'+path,{method,headers:{...headers,'x-api-key':secret},body});
  return response.data?.data??response.data;
 };
}
if(process.argv[1]&&resolve(process.argv[1])===fileURLToPath(import.meta.url)){
 let output;
 try{
  const args=process.argv.slice(2),reviewPath=args[args.indexOf('--review')+1];
  assert.ok(args.includes('--review')&&reviewPath,'REVIEW_PATH_REQUIRED');
  output=join(resolve(reviewPath,'..'),'account-score-update.json');
  const payload=scorePayload(JSON.parse(readFileSync(reviewPath,'utf8')));
  if(!args.includes('--execute')){console.log(JSON.stringify({status:'validated',date:payload.date,accounts:payload.accounts.length,write:false}));}
  else{
   const vault=await import(pathToFileURL(join(homedir(),'.agents/skills/pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
   const api=await capabilityScoreApi(vault);
   const result=await publishScores(api,payload,x=>writeFileSync(output,JSON.stringify(x,null,2)+'\n',{mode:0o600}));
   console.log(JSON.stringify(result));if(!['updated','already_current','readback_confirmed'].includes(result.status))process.exitCode=2;
  }
 }catch(e){const result={status:'failed',reason:e instanceof SafeError?e.message:'SCORING_INPUT_OR_READBACK_INVALID',wrote:null};if(output)writeFileSync(output,JSON.stringify(result)+'\n',{mode:0o600});console.error(JSON.stringify(result));process.exitCode=2;}
}
