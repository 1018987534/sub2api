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
test('a mapped model quote only consumes channel cards for the actual group platform',()=>{
 const q=resolvedFlat({id:1,platform:'openai',model_pricing:[]},[{group_ids:[1],model_pricing:[
  {platform:'anthropic',models:['m'],input_price:1,output_price:2},
  {platform:'openai',models:['m'],input_price:.000002,output_price:.000008}]}],'m',{});
 assert.equal(q.status,'quoted');assert.equal(q.rates.input,'2');assert.equal(q.rates.output,'8');
});
test('unresolved time, wildcard, duplicate cards stay unverified',()=>{
 for(const model_pricing of [[{models:['m'],time_pricing:{}}],[{models:['*']}],[{models:['m']},{models:['m']}]])assert.equal(resolvedFlat({id:1,model_pricing},[],'m',{}).status,'unverified');
});
test('price mismatch lists both values and unknown cache is never free',()=>{
 const r=compareQuotes({measured_rates:{input:'1',output:'4',cache_read:null},local_quotes:[{status:'quoted',rates:{input:'2',output:'8',cache_read:'0.04'}}]})[0];
 assert.equal(r.comparison_status,'different');assert.equal(r.differences.length,2);assert.ok(r.unknown_components.includes('cache_read'));
});
function mappedProbe(){
 const rates={input:'0.2',output:'1.2',cache_read:'0.02',cache_write:'0.25'},high={input:'2',output:'12',cache_read:'0.2',cache_write:'2.5'};
 return {model:'alias',key_id:44,group_id:38,
  bill:{id:99,request_id:'client:exact-map',api_key_id:44,group_id:38,model:'alias',billing_mode:'token',
   input_tokens:750,output_tokens:5,cache_read_tokens:2816,cache_creation_tokens:0,
   input_cost:'0.0015',output_cost:'0.00006',cache_read_cost:'0.0005632',cache_creation_cost:'0',total_cost:'0.0021232'},
  checks:[{request_id:'exact-map',status:'passed',response_model:'underlying',started_at:'2026-12-20T12:38:32Z',billing:{status:'exact_request_id',bill_id:99}}],
  measured_rates:{input:'2',output:'12',cache_read:'0.2',cache_write:null},
  local_quotes:[{group_id:5,status:'quoted',rates}],
  model_quotes:[{group_id:5,model:'alias',status:'quoted',pricing_identified:true,rates},
   {group_id:5,model:'underlying',status:'quoted',pricing_identified:true,rates:high}]};
}
test('response mapping takes the complete higher quote without a supplier or model whitelist',()=>{
 const r=compareQuotes(mappedProbe())[0];
 assert.equal(r.comparison_status,'expected_upstream_mapping_high_price');
 assert.equal(r.effective_billing_model,'underlying');assert.deepEqual(r.differences,[]);
 assert.deepEqual(r.requested_differences.map(x=>x.component),['input','output','cache_read']);
 assert.ok(r.unknown_components.includes('cache_write'));assert.equal(r.local_actual_billing_verified,false);
});
test('missing exact link, conflict and wrong group cannot turn a mapped quote into verified pricing',()=>{
 for(const mutate of [r=>delete r.checks[0].billing,r=>r.bill.request_id='other-request',
  r=>r.bill.group_id=12,r=>r.bill.api_key_id=12,r=>r.checks[0].upstream_response_model_conflict=true,
  r=>r.bill.upstream_response_model='conflicting']){
  const row=mappedProbe();mutate(row);const r=compareQuotes(row)[0];
  assert.equal(r.comparison_status,'unverified');assert.deepEqual(r.differences,[]);
 }
});
test('mapped fallback, time tiers and missing used component stay unknown',()=>{
 for(const mutate of [r=>r.model_quotes[1].pricing_identified=false,r=>r.model_quotes[1].status='unverified',
  r=>r.model_quotes[1].group_id=79,r=>r.model_quotes[1].rates.cache_read=null,
  r=>r.bill.long_context_billing_applied=true,r=>r.bill.service_tier='priority']){
  const row=mappedProbe();mutate(row);assert.equal(compareQuotes(row)[0].comparison_status,'unverified');
 }
});
test('a changed mapped rate still raises a real price difference',()=>{
 const row=mappedProbe();row.model_quotes[1].rates.output='15';
 const q=compareQuotes(row)[0];assert.equal(q.comparison_status,'different');
 assert.equal(q.effective_billing_model,'underlying');assert.deepEqual(q.differences,[{component:'output',supplier:'12',local:'15'}]);
});
test('maximum billing compares full same-usage cost rather than picking each largest component or always the response',()=>{
 const row=mappedProbe();row.bill={...row.bill,input_tokens:1000,output_tokens:1,cache_read_tokens:0,total_cost:'0.010001'};
 row.measured_rates={input:'10',output:'1',cache_read:null,cache_write:null};
 row.model_quotes[0].rates={input:'10',output:'1',cache_read:'0',cache_write:'0'};
 row.local_quotes[0].rates=row.model_quotes[0].rates;
 row.model_quotes[1].rates={input:'1',output:'100',cache_read:'0',cache_write:'0'};
 const q=compareQuotes(row)[0];assert.equal(q.effective_billing_model,'alias');
 assert.equal(q.comparison_status,'expected_upstream_mapping');assert.equal(q.base_cost,.010001);
});
test('an exact bill may keep its alias or carry a mapped billing name',()=>{
 const row=mappedProbe();row.bill.model='underlying';
 assert.equal(compareQuotes(row)[0].comparison_status,'expected_upstream_mapping_high_price');
 row.bill.billing_mode='image';row.bill.image_count=1;
 assert.equal(compareQuotes(row)[0].reason,'NATIVE_UNIT_PRICE_NOT_TOKEN_PRICE');
});
import {mkdtempSync,readFileSync,rmSync} from 'node:fs';import {tmpdir} from 'node:os';import {join} from 'node:path';import {createHash} from 'node:crypto';import {run} from './model_watch.mjs';
function setup({cost='.001',crash=false,group=2,mapped=false,wrongKey=false,unidentified=false}={}){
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
  if(path.endsWith('/groups/all'))return {data:[{id:2,name:'fixture',platform:'openai',model_pricing:[]}]};
  if(path.includes('/channels/pricing/sync-models?'))return {data:{models:unidentified?['gpt-new-a','gpt-new-b']:['gpt-new-a','gpt-new-b','gpt-higher']}};
  if(path.includes('/channels/model-pricing?'))return {data:{found:true,input_price:path.endsWith('gpt-higher')?.000004:.000002,output_price:path.endsWith('gpt-higher')?.000016:.000008}};
  if(path.includes('/channels?'))return {data:{items:[],total:0}};
  if(path.includes('/accounts?'))return {data:{items:[{id:9,group_ids:[2]}],total:1}};
  throw new Error('UNEXPECTED_FIXTURE_PATH');
 };
 let calls=0,last;
 const request=(_o,_k,model)=>{calls++;if(crash)throw new Error('FIXTURE_CRASH');last={model,id:'request-'+calls};return {request_id:last.id,status:'passed',response_model:mapped?'gpt-higher':model,started_at:'2026-12-19T06:00:00Z',headers:{}};};
 const readBills=()=>[{id:calls,request_id:last.id,model:mapped?'gpt-higher':last.model,api_key_id:wrongKey?99:1,group_id:group,actual_cost:cost,input_tokens:1,output_tokens:1,cache_read_tokens:0,cache_creation_tokens:0,input_cost:mapped?'.000004':'.000002',output_cost:mapped?'.000016':'.000008',cache_read_cost:'0',cache_creation_cost:'0',total_cost:mapped?'.00002':'.00001'}];
 return {input,options:{vault,store,call,request,readBills,wait:async()=>{},execute:true},calls:()=>calls,cleanup:()=>rmSync(dir,{recursive:true,force:true})};
}
test('runtime makes real-request-shaped probes and exact bills, never persists credentials',async()=>{
 const f=setup();try{const r=await run(f.input,f.options);assert.equal(f.calls(),2);assert.ok(r.probes.every(x=>x.status==='verified'));
 const raw=readFileSync(f.input.output,'utf8');assert.ok(!raw.includes('TEST_ONLY_KEY'));assert.ok(!raw.includes('TEST_ONLY_ACCESS'));assert.ok(!raw.includes('TEST_ONLY_ADMIN'));
 }finally{f.cleanup();}
});
test('new mapped billing names are re-quoted after exact billing and never resend on replay',async()=>{
 const f=setup({mapped:true});try{
  const out=await run(f.input,f.options);
  assert.ok(out.probes.every(r=>r.status==='verified'&&r.bill.model==='gpt-higher'));
  assert.ok(out.probes.every(r=>r.comparisons[0].comparison_status==='expected_upstream_mapping_high_price'));
  assert.ok(out.probes.every(r=>r.comparisons[0].effective_billing_model==='gpt-higher'));
  await run(f.input,f.options);assert.equal(f.calls(),2);
 }finally{f.cleanup();}
});
test('matching request ID on another Key is not accepted as a verified probe bill',async()=>{
 const f=setup({wrongKey:true});try{const r=await run(f.input,f.options);
  assert.ok(r.probes.some(x=>x.status==='bill_unverified'));assert.equal(f.calls(),1);
 }finally{f.cleanup();}
});
test('found=true for a noncatalogue response fallback does not establish its effective price',async()=>{
 const f=setup({mapped:true,unidentified:true});try{const r=await run(f.input,f.options);
  assert.ok(r.probes.every(x=>x.comparisons[0].comparison_status==='unverified'));
  assert.ok(r.probes.every(x=>x.model_quotes.some(q=>q.reason==='RESPONSE_MODEL_PRICE_NOT_IDENTIFIED')));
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

test('actual-bills-only mode lists eligible directories but dispatches no paid price probes',async()=>{
 const f=setup();try{f.input.actual_bills_only=true;f.input.scope_account_ids=[9];const r=await run(f.input,f.options);
  assert.equal(f.calls(),0);assert.equal(r.executed_requests,0);assert.equal(r.pricing_evidence,'actual_bills_only');
  assert.ok(r.catalogue_results.every(x=>!x.comparisons&&!x.local_quotes));
 }finally{f.cleanup();}
});
test('current directory account bindings override stale checkpoint membership',()=>{
 const id=catalogueID('https://fixture.invalid',1,'m');
 const rows=catalogueResults([{origin:'https://fixture.invalid',group_id:1,local_accounts:[9],models:[{id:'m'}]}],[],{[id]:{id,local_accounts:[99]}});
 assert.deepEqual(rows[0].local_accounts,[9]);
});
