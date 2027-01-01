import test from 'node:test';
import assert from 'node:assert/strict';
import {scorePayload,publishScores,capabilityScoreApi} from './capability_scores.mjs';

const fixture=()=>({
 date:'2026-12-29',window:{start:'2026-12-29T00:00:00+08:00',end:'2026-12-29T20:00:00+08:00'},
 daily_scores:{rubric:'t3-task-performance-v1',date:'2026-12-29',window_start:'2026-12-29T00:00:00+08:00',window_end:'2026-12-29T20:00:00+08:00',coverage:{candidate_tasks:1,reviewed_tasks:1,associated_calls:1,unassociated_calls:0,total_replies:1,reviewed_replies:1,complete:true},accounts:[{account_id:42,scheduled_calls:1,scheduled_usage_id:123,assessment:'Evidence reviewed',samples:[{usage_id:123,thread_id:'t3-task',message_id:'reply-1',actual_model:'gpt-6.1-sol',task_type:'coding',rationale:'Executed a discriminating regression',dimensions:{understanding:10,constraints:15,reasoning:15,tools:15,verification:15,correction:10,continuity:10,truthfulness:10}}]}]},
 call_inventory:[{status:'matched',account_id:42,usage_id:123,thread_id:'t3-task',response_model:'gpt-6.1-sol',outbound_model:'gpt-6.1-sol',requested_model:'gpt-6-luna'}],
 message_inventory:[{thread_id:'t3-task',item_id:'reply-1',usage_id:123,reviewed:true}]
});

test('requires a reviewed message and exact serving usage, never the requested Luna label',()=>{
 const review=fixture();assert.equal(scorePayload(review).accounts[0].samples[0].actual_model,'gpt-6.1-sol');
 review.daily_scores.accounts[0].samples[0].actual_model='gpt-6-luna';assert.throws(()=>scorePayload(review),/ACTUAL_MODEL/);
 review.daily_scores.accounts[0].samples[0].actual_model='gpt-6.1-sol';review.message_inventory[0].reviewed=false;assert.throws(()=>scorePayload(review),/REVIEWED_MESSAGE/);
});
test('no verdict-to-number default or uncalled account scoring',()=>{
 const review=fixture();delete review.daily_scores;assert.throws(()=>scorePayload(review),/SCORING_EVIDENCE/);
 const other=fixture();other.daily_scores.accounts[0].account_id=99;assert.throws(()=>scorePayload(other),/SCHEDULED_CALL/);
 const wrong=fixture();wrong.daily_scores.window_end='2026-12-29T21:00:00+08:00';assert.throws(()=>scorePayload(wrong),/WINDOW/);
});
test('writes one date with CAS then independently reads it, and replay is idempotent',async()=>{
 const payload=scorePayload(fixture());let day=null;const calls=[];
 const api=async(method,path,body,headers)=>{calls.push({method,path,headers});if(method==='PUT'){assert.equal(headers['If-Match'],'"absent"');day=body;}return {day,revision:day?'a'.repeat(64):'absent'};};
 assert.equal((await publishScores(api,payload)).status,'updated');assert.deepEqual(calls.map(x=>x.method),['GET','PUT','GET']);
 calls.length=0;assert.equal((await publishScores(api,payload)).status,'already_current');assert.deepEqual(calls.map(x=>x.method),['GET']);
});
test('unknown PUT result is read back but never retried',async()=>{
 for(const committed of [false,true]){
  const payload=scorePayload(fixture());let day=null,writes=0,reads=0;
  const api=async(method)=>{if(method==='PUT'){writes++;if(committed)day=payload;throw new Error('NETWORK_UNAVAILABLE');}reads++;return {day,revision:'absent'};};
  const result=await publishScores(api,payload);assert.equal(writes,1);assert.equal(reads,2);assert.equal(result.status,committed?'readback_confirmed':'write_unconfirmed');
 }
});
test('a missing first-release API and concurrent updates do not cause blind writes',async()=>{
 const payload=scorePayload(fixture());let writes=0;
 const missing=async method=>{if(method==='PUT')writes++;throw new Error('HTTP_404');};
 assert.equal((await publishScores(missing,payload)).status,'requires_initial_release');assert.equal(writes,0);
 const conflict=async method=>{if(method==='PUT'){writes++;throw new Error('HTTP_409');}return {day:null,revision:'absent'};};
 assert.equal((await publishScores(conflict,payload)).reason,'CONCURRENT_SCORE_CHANGE');assert.equal(writes,1);
});
test('the credentialed API permits score paths only and never routing/account writes',async()=>{
 const vault={withVault:async callback=>callback(()=>({name:'小红豆 · 正式站管理 API',login:{username:'admin-api-key',password:'fixture-only',uris:[{uri:'https://xiaohondou.com'}]}}))};
 const calls=[];const api=await capabilityScoreApi(vault,(origin,path,args)=>{calls.push({origin,path,args});return {data:{data:{ok:true}}};});
 await api('GET','/admin/accounts/capability-scores/2026-12-29');assert.equal(calls.length,1);
 for(const path of ['/admin/accounts/42','/admin/groups/2','/custom-model-plaza','/admin/accounts/capability-scores/../42'])await assert.rejects(api('PUT',path,{}),/SCORE_ONLY/);
 await assert.rejects(api('DELETE','/admin/accounts/capability-scores/2026-12-29'),/SCORE_ONLY/);
 assert.equal(calls.length,1);
});
