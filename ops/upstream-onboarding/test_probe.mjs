import test from 'node:test';
import assert from 'node:assert/strict';
import {parseCompletion,matchBill} from './probe.mjs';
import {discover} from './discover.mjs';
const obj={id:'response-fixture',model:'model-fixture',choices:[{message:{content:'OK'},finish_reason:'stop'}],usage:{prompt_tokens:1,completion_tokens:1}};
test('non-stream requires content, usage and terminal finish',()=>{
 assert.equal(parseCompletion(JSON.stringify(obj),false).valid,true);
 for(const replacement of [{choices:[]},{usage:undefined},{choices:[{message:{content:' '},finish_reason:'stop'}]}])
  assert.equal(parseCompletion(JSON.stringify({...obj,...replacement}),false).valid,false);
});
test('SSE requires DONE, nonempty content, usage and no error event',()=>{
 const chunk={...obj,choices:[{delta:{content:'OK'},finish_reason:'stop'}]};
 const s='data: '+JSON.stringify(chunk)+'\n\ndata: [DONE]\n\n';
 assert.equal(parseCompletion(s,true).valid,true);
 assert.equal(parseCompletion(s.replace('data: [DONE]',''),true).valid,false);
 assert.equal(parseCompletion(s+'data: {"error":{"code":"fixture"}}\n',true).valid,false);
});
test('malformed SSE is not a success',()=>assert.throws(()=>parseCompletion('data: {broken}\n',true),/INVALID_SSE_JSON/));
test('bill association uses exact IDs, never tokens or timestamps',()=>{
 const r={request_id:'fixture-request',response_id:'fixture-response',headers:{'x-request-id':'fixture-server'}};
 assert.deepEqual(matchBill(r,[{id:1,request_id:'client:fixture-request'}]),{status:'exact_request_id',bill_id:1});
 assert.equal(matchBill(r,[{id:1,request_id:'client:other',input_tokens:1,output_tokens:1}]).status,'unmatched');
 assert.equal(matchBill(r,[{id:1,request_id:'fixture-request'},{id:2,request_id:'fixture-response'}]).status,'ambiguous');
});
test('Sub2API response client ID matches billing prefix; content type cannot match',()=>{
 const r={request_id:'ignored-client-id',headers:{'x-client-request-id':'generated-server-id','content-type':'application/json'}};
 assert.deepEqual(matchBill(r,[{id:9,request_id:'client:generated-server-id'}]),{status:'exact_request_id',bill_id:9});
 assert.equal(matchBill(r,[{id:10,request_id:'client:application/json'}]).status,'unmatched');
});
const store={identity:()=>'',lock:()=>()=>{},read:()=>({access_token:'TEST_ONLY_ACCESS'})};
const config={origin:'https://fixture.invalid',account:'fixture-account',key_name:'fixture-key',group_name:'fixture-group'};
const key={id:1,name:'fixture-key',key:'TEST_ONLY_KEY',group_id:3,group:{name:'fixture-group'}};
function callWith(items){return (_origin,path)=>{
 if(path.endsWith('/auth/me'))return {data:{email:'fixture-account'}};
 if(path.includes('/keys?'))return {data:{items,total:items.length}};
 if(path.includes('/groups/available'))return {data:[{id:3,name:'fixture-group'}]};
 if(path==='/v1/models')return {data:{data:[{id:'model-fixture'}]}};
 throw new Error('unexpected fixture path');
};}
test('discovery rejects ambiguous keys',async()=>assert.rejects(discover(config,{store,call:callWith([key,key])}),/EXACT_KEY_MATCH_COUNT_2/));
test('discovery keeps key/session out of safe artifact',async()=>{
 const r=await discover(config,{store,call:callWith([key])});
 assert.equal(r.safe.models.length,1);
 assert.equal(JSON.stringify(r.safe).includes('TEST_ONLY_KEY'),false);
 assert.equal(JSON.stringify(r.safe).includes('TEST_ONLY_ACCESS'),false);
});
test('masked key cannot be probed',async()=>assert.rejects(discover(config,{store,call:callWith([{...key,key:'sk-123...789'}])}),/FULL_KEY_NOT_AVAILABLE/));
