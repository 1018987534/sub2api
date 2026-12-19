import test from 'node:test';import assert from 'node:assert/strict';
import {knownModels,plannedModels,measuredRates,normalizeModels,protocol} from './model_watch.mjs';
import {catalogueResults,identity as catalogueID} from './model_watch.mjs';
test('full catalogue retains known bills and previously verified probes without dispatch',()=>{
 const origin='https://fixture.invalid',id=catalogueID(origin,1,'verified');
 const dirs=[{origin,group_id:1,models:[{id:'known'},{id:'verified'},{id:'new'}]}];
 const known=new Set([catalogueID(origin,1,'known'),id]);
 const rows=catalogueResults(dirs,[],{[id]:{id,model:'verified',status:'verified',checks:[{request_id:'EXACT'}]}},known);
 assert.equal(rows.length,3);assert.equal(rows.find(x=>x.model==='known').status,'historical_billed');
 assert.equal(rows.find(x=>x.model==='verified').status,'verified');assert.equal(rows.find(x=>x.model==='new').status,'pending');
});
import {buildRequest,parseResult} from './model_probe.mjs';
import {resolvedFlat,compareQuotes} from './watch_quotes.mjs';
test('unknown/unused catalogue model has a result; known bill is scoped to supplier/group',()=>{
 const known=knownModels([{origin:'https://a.test',rows:[{model:'known',group_id:1,input_tokens:1}]}]);
 const dirs=[{origin:'https://a.test',group_id:1,models:[{id:'known'},{id:'unused'}]},
 {origin:'https://a.test',group_id:2,models:[{id:'known'}]},{origin:'https://b.test',group_id:1,models:[{id:'known'}]}];
 assert.equal(plannedModels(dirs,known).length,3);
});
test('catalogue dedup is scoped and preserves distinct models',()=>assert.equal(normalizeModels({data:[{id:'a'},{id:'a'},{id:'b'}]}).length,2));
test('invalid catalogue is not empty/normal',()=>assert.throws(()=>normalizeModels({error:'no models'}),/SCHEMA/));
test('actual price comes from base components, never actual fee/multiplier',()=>{
 const b={input_tokens:100,input_cost:'.0002',output_tokens:1,output_cost:'.000008',cache_read_tokens:0,cache_read_cost:'0',cache_creation_tokens:0,cache_creation_cost:'0',total_cost:'.000208',actual_cost:'999',rate_multiplier:'999'};
 assert.deepEqual(measuredRates(b),{input:'2',output:'8',cache_read:null,cache_write:null});
});
test('native protocol selected without chat spoofing media or tools',()=>{
 for(const [id,kind] of [['gpt-6.3-sol','responses'],['claude-case','messages'],['gemini-case','gemini'],['deepseek-case','chat'],['gpt-image-2','images'],['deepseek-asr',null]])assert.equal(protocol({id}),kind);
});
test('minimal native requests cap tokens; images request one image',()=>{
 for(const k of ['responses','messages','gemini','chat']){
  const r=buildRequest('new-model',k);assert.ok(r.path.startsWith('/'));assert.ok(JSON.stringify(r.body).includes('128'));
 }assert.equal(buildRequest('gpt-image-2','images').body.n,1);
});
test('HTTP 200 with no completed output/usage is not text success',()=>{
 for(const k of ['responses','messages','gemini','chat'])assert.equal(Boolean(parseResult({},k).valid),false);
 assert.equal(parseResult({status:'completed',usage:{input_tokens:1},output:[{content:[{text:'OK'}]}]},'responses').valid,true);
});
test('group overrides channel; prices are per million without group multiplier',()=>{
 const g={id:1,rate_multiplier:999,model_pricing:[{models:['m'],input_price:.000002,output_price:.000008}]};
 const q=resolvedFlat(g,[{group_ids:[1],model_pricing:[{models:['m'],input_price:.1}]}],'m',{found:true,input_price:.5});
 assert.equal(q.rates.input,'2');assert.equal(q.rates.output,'8');assert.equal(q.source,'group');
});
test('unresolved time, wildcard, duplicate cards stay unverified',()=>{
 for(const model_pricing of [[{models:['m'],time_pricing:{}}],[{models:['*']}],[{models:['m']},{models:['m']}]])assert.equal(resolvedFlat({id:1,model_pricing},[],'m',{}).status,'unverified');
});
test('price mismatch lists both values and unknown cache is never free',()=>{
 const r=compareQuotes({measured_rates:{input:'1',output:'4',cache_read:null},local_quotes:[{status:'quoted',rates:{input:'2',output:'8',cache_read:'0.04'}}]})[0];
 assert.equal(r.comparison_status,'different');assert.equal(r.differences.length,2);assert.ok(r.unknown_components.includes('cache_read'));
});
import {mkdtempSync,readFileSync,rmSync} from 'node:fs';import {tmpdir} from 'node:os';import {join} from 'node:path';import {createHash} from 'node:crypto';import {run} from './model_watch.mjs';
function setup({cost='.001',crash=false,group=2}={}){
 const dir=mkdtempSync(join(tmpdir(),'model-watch-fixture-')),origin='https://fixture.invalid',account='fixture-account';
 const ref=createHash('sha256').update(origin+':'+account).digest('hex').slice(0,16);
 const input={state_root:join(dir,'state'),output:join(dir,'out.json'),max_requests:2,providers:[{origin,account_ref:ref,status:'collected',name:'fixture',rows:[]}],identity:[{account_id:9,match:'exact_origin_key',upstream:[{origin,account_ref:ref,key_id:1}]}]};
 const store={identity:()=>'',lock:()=>()=>{},read:()=>({access_token:'TEST_ONLY_ACCESS'})};
 const vault={withVault:async cb=>cb((_label,args)=>args[0]==='get'?{name:'小红豆 · 正式站管理 API',login:{username:'admin-api-key',password:'TEST_ONLY_ADMIN',uris:[{uri:'https://xiaohondou.com'}]}}:[{type:1,login:{username:account,uris:[{uri:origin}]}}])};
 const call=(o,path)=>{
  if(path==='/api/v1/custom-model-plaza')return {data:[]};
  if(path.endsWith('/auth/me'))return {data:{email:account}};
  if(path.includes('/keys?'))return {data:{items:[{id:1,key:'TEST_ONLY_KEY',group_id:2}],total:1}};
  if(path==='/v1/models')return {data:{data:[{id:'gpt-new-a'},{id:'gpt-new-b'}]}};
  if(path.endsWith('/groups/all'))return {data:[{id:2,name:'fixture',model_pricing:[]}]};
  if(path.includes('/channels/model-pricing?'))return {data:{found:true,input_price:.000002,output_price:.000008}};
  if(path.includes('/channels?'))return {data:{items:[],total:0}};
  if(path.includes('/accounts?'))return {data:{items:[{id:9,group_ids:[2]}],total:1}};
  throw new Error('UNEXPECTED_FIXTURE_PATH');
 };
 let calls=0,last;
 const request=(_o,_k,model)=>{calls++;if(crash)throw new Error('FIXTURE_CRASH');last={model,id:'request-'+calls};return {request_id:last.id,status:'passed',started_at:'2026-12-19T06:00:00Z',headers:{}};};
 const readBills=()=>[{id:calls,request_id:last.id,model:last.model,api_key_id:1,group_id:group,actual_cost:cost,input_tokens:1,output_tokens:1,cache_read_tokens:0,cache_creation_tokens:0,input_cost:'.000002',output_cost:'.000008',cache_read_cost:'0',cache_creation_cost:'0',total_cost:'.00001'}];
 return {input,options:{vault,store,call,request,readBills,wait:async()=>{},execute:true},calls:()=>calls,cleanup:()=>rmSync(dir,{recursive:true,force:true})};
}
test('runtime makes real-request-shaped probes and exact bills, never persists credentials',async()=>{
 const f=setup();try{const r=await run(f.input,f.options);assert.equal(f.calls(),2);assert.ok(r.probes.every(x=>x.status==='verified'));
 const raw=readFileSync(f.input.output,'utf8');assert.ok(!raw.includes('TEST_ONLY_KEY'));assert.ok(!raw.includes('TEST_ONLY_ACCESS'));assert.ok(!raw.includes('TEST_ONLY_ADMIN'));
 }finally{f.cleanup();}
});
test('missing identity proof is a directory gap, not checked empty catalogue',async()=>{
 const f=setup();try{
  const r=await run({...f.input,identity:[]},f.options);
  assert.equal(f.calls(),0);assert.equal(r.directories.length,0);
  assert.ok(r.gaps.some(g=>g.reason==='PRODUCTION_KEY_IDENTITY_UNVERIFIED'&&g.origin===f.input.providers[0].origin));
  assert.equal(r.status,'checked_with_gaps');
 }finally{f.cleanup();}
});
test('observed-cost stop and daily request budget survive rerun',async()=>{
 const f=setup({cost:'.1'});try{const a=await run(f.input,f.options);assert.equal(f.calls(),1);assert.equal(a.probes.filter(x=>x.status==='budget_pending').length,1);
 await run(f.input,f.options);assert.equal(f.calls(),1);
 }finally{f.cleanup();}
});
test('crash after dispatch intent is not resent',async()=>{
 const f=setup({crash:true});try{await assert.rejects(run({...f.input,max_requests:1},f.options),/FIXTURE_CRASH/);
 const r=await run({...f.input,max_requests:1},f.options);assert.equal(f.calls(),1);assert.ok(r.probes.some(x=>x.status==='outcome_unknown_no_retry'));
 }finally{f.cleanup();}
});
test('exact request ID with wrong supplier group cannot verify billing',async()=>{
 const f=setup({group:99});try{const r=await run(f.input,f.options);assert.ok(r.probes.some(x=>x.status==='bill_unverified'));assert.equal(f.calls(),1);
 }finally{f.cleanup();}
});
test('image and conflicting component totals never produce zero token prices',()=>{
 assert.equal(measuredRates({billing_mode:'image',image_count:1,input_tokens:15,input_cost:0,total_cost:1.2}),null);
 assert.equal(measuredRates({input_tokens:1,input_cost:1,output_tokens:1,output_cost:1,cache_read_tokens:0,cache_read_cost:0,cache_creation_tokens:0,cache_creation_cost:0,total_cost:100}),null);
});
test('delayed exact bill is rechecked read-only without repeating paid request',async()=>{
 const f=setup();const realRead=f.options.readBills;let ready=false;
 f.options.readBills=(...args)=>ready?realRead(...args):[];
 try{await run({...f.input,max_requests:1},f.options);assert.equal(f.calls(),1);ready=true;
 const r=await run({...f.input,max_requests:1},f.options);assert.equal(f.calls(),1);assert.ok(r.probes.some(x=>x.status==='verified'));
 }finally{f.cleanup();}
});
test('unexpected JSON scalar is not successful output',()=>{
 for(const kind of ['chat','responses','messages','gemini','images'])for(const value of [null,[],1,'OK'])assert.equal(parseResult(value,kind).valid,false);
});
