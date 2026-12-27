import test from 'node:test';import assert from 'node:assert/strict';
import {candidateModels,planModel,safeIdentity,syncDetected} from './plaza_auto.mjs';
const group={id:2,name:'DeepSeek',description:'',model_pricing:[],rate_multiplier:999};
const input={id:'deepseek-new',reasons:['usage','directory']};
const prior={id:'deepseek-new',family:'deepseek',hidden:false,context_limits:[200000],overrides:[{min_tokens:0,max_tokens:200000,input:7}],group_offers:[],group_only:false,fast_multiplier:2};
test('all directory models retained without successful usage, dedup exact IDs',()=>{
 const rows=candidateModels({usage:[{model:'used'},{model:'used',requested_model:'public-name',upstream_model:'internal-name'}]},
 {directories:[{models:[{id:'unused'},{id:'used'}]}]});assert.deepEqual(rows.map(x=>x.id),['public-name','unused','used']);
});
test('new unknown model creates display identity but no invented price',()=>{
 const r=planModel(null,input,[],[]);assert.equal(r.status,'create_display');assert.equal(r.config.family,'deepseek');assert.equal(r.config.hidden,false);assert.ok(!('tiers' in r.config));assert.ok(!('input' in r.config));
});
test('copies exact local group price, no multiplier and no source metadata',()=>{
 const g={...group,model_pricing:[{models:['deepseek-new'],billing_mode:'token',input_price:.000002,output_price:.000008,cache_write_price:0,cache_read_price:.00000004}]};
 const x=planModel(null,input,[g],[]).config;assert.equal(x.group_offers[0].tiers[0].input,2);assert.equal(x.group_offers[0].tiers[0].cache_write,0);assert.ok(!JSON.stringify(x).includes('999'));assert.ok(!('description' in x));
});
test('time rules and explicit zero/null preserved without flattening',()=>{
 const card={models:[input.id],billing_mode:'token',input_price:.000001,output_price:.000004,cache_read_price:null,cache_write_price:0,time_pricing:{timezone:'Asia/Shanghai',weekdays_only:true,excluded_dates:['01-01'],periods:[{start_time:'09:00',end_time:'12:00',multiplier:2}]}};
 const o=planModel(null,input,[group],[{group_ids:[2],model_pricing:[card]}]).config.group_offers[0];assert.deepEqual(o.time_pricing,card.time_pricing);assert.equal(o.tiers[0].cache_read,null);
});
test('manual reference tier, context and offers never overwritten',()=>{
 const p={...prior,group_offers:[{group_id:2,group_name:'DeepSeek',unit:'tokens',tiers:[{min_tokens:0,max_tokens:0,input:33}]}]};
 const r=planModel(p,input,[{...group,model_pricing:[{models:[input.id],input_price:1}]}],[]);assert.equal(r.status,'already_present');assert.ok(!r.config);
});
test('explicitly hidden models preserved by recurring task, one-off authorization can reveal',()=>{
 const p={...prior,hidden:true};assert.equal(planModel(p,input,[],[]).status,'preserved_hidden');assert.equal(planModel(p,input,[],[],{unhideDiscovered:true}).config.hidden,false);
});
test('used group-only model gains a generic row without overwriting offers',()=>{
 const p={...prior,group_only:true};const r=planModel(p,input,[],[]);
 assert.equal(r.status,'extend_display');assert.equal(r.config.group_only,false);assert.deepEqual(r.config.group_offers,p.group_offers);
});
test('ambiguous/special prices do not block identity but never guess offer',()=>{
 const cards=[{models:[input.id],input_price:.1},{models:[input.id],input_price:.2}];const r=planModel(null,input,[{...group,model_pricing:cards}],[]);assert.equal(r.config.group_offers.length,0);assert.equal(r.issues[0].reason,'AMBIGUOUS_LOCAL_PRICE_CARDS');
});
test('source names and URLs cannot enter customer IDs or offer text',()=>{
 assert.throws(()=>safeIdentity('vendorX-gpt',['VendorX']),/DISCLOSURE/);assert.throws(()=>safeIdentity('https://secret.example/gpt'),/DISCLOSURE/);
 const r=planModel(null,input,[{...group,name:'上游专供',model_pricing:[{models:[input.id],input_price:1}]}],[]);assert.equal(r.config.group_offers.length,0);
});
test('image count price is per image, never diagnostic token zero or account multiplier',()=>{
 const r=planModel(null,{id:'gpt-image-2.6',reasons:['usage']},[{...group,name:'生图',image_count_billing:true,image_price_1k:.004,image_price_2k:.004,image_price_4k:.004}],[]);
 assert.equal(r.config.group_offers[0].unit,'images');assert.equal(r.config.group_offers[0].unit_price,.004);
});
function fakeApi(){
 const models=[],groups=[group],channels={items:[],total:0},writes=[];
 const standard=m=>[{min_tokens:0,max_tokens:0,input:null,output:null,cache_read:null,cache_write:null,cache_write_1h:null,cache_write_12h:null}];
 const pub=()=>models.filter(x=>!x.hidden).map(m=>({id:m.id,family:m.family,tiers:m.default_tiers,group_offers:m.group_offers,group_only:m.group_only}));
 const api=async(method,path,body)=>{
  if(method!=='GET'){assert.ok(['POST','PUT'].includes(method));assert.equal(path,'/admin/custom-model-plaza');writes.push({method,path,body:structuredClone(body)});const row={...body,default_tiers:standard(body),overrides:body.tiers??[],official_tiers:standard(body)};const i=models.findIndex(m=>m.id===body.id);if(i<0)models.push(row);else models[i]=row;return row;}
  if(path.includes('?model='))return structuredClone(models.find(x=>x.id===decodeURIComponent(path.split('?model=')[1])));
  if(path==='/admin/custom-model-plaza')return structuredClone(models);
  if(path==='/custom-model-plaza'||path==='/api/v1/custom-model-plaza')return structuredClone(pub());
  if(path==='/admin/groups/all')return structuredClone(groups);
  if(path.startsWith('/admin/channels?'))return structuredClone(channels);
  throw new Error('UNEXPECTED_PATH');
 };
 return {api,writes};
}
test('real executor writes only display endpoint, verifies public, rerun no-op',async()=>{
 const f=fakeApi(),watch={directories:[{models:[{id:'deepseek-new'}]}]};let r=await syncDetected(f.api,{watch,execute:true});assert.equal(r.applied.length,1);assert.equal(r.billing_unchanged,true);assert.deepEqual(r.missing_after,[]);
 r=await syncDetected(f.api,{watch,execute:true});assert.equal(r.applied.length,0);assert.equal(f.writes.length,1);
});
test('canonical existing display keeps offers and is not recreated for a case variant',async()=>{
 const f=fakeApi(),canonical='deepseek-v4.1-flash-1017';
 const offers=[{group_id:128,group_name:'DeepSeek',unit:'tokens',tiers:[{min_tokens:0,max_tokens:0,input:1,output:4}],time_pricing:{timezone:'Asia/Shanghai',periods:[]}}];
 await f.api('POST','/admin/custom-model-plaza',{...prior,id:canonical,group_offers:offers});f.writes.length=0;
 const r=await syncDetected(f.api,{watch:{directories:[{models:[{id:'DeepSeek-V4.1-Flash-1017'}]}]},execute:true});
 assert.equal(r.applied.length,0);assert.equal(f.writes.length,0);assert.deepEqual(r.missing_after,[]);
 assert.deepEqual((await f.api('GET','/admin/custom-model-plaza'))[0].group_offers,offers);
});
test('case variant cannot reveal a manually hidden canonical model',async()=>{
 const f=fakeApi();await f.api('POST','/admin/custom-model-plaza',{...prior,id:'deepseek-new',hidden:true});f.writes.length=0;
 const r=await syncDetected(f.api,{watch:{directories:[{models:[{id:'DeepSeek-New'}]}]},execute:true});
 assert.equal(r.plan[0].status,'preserved_hidden');assert.equal(f.writes.length,0);
});
test('extending a case variant writes the canonical ID and preserves prior offers',async()=>{
 const f=fakeApi(),offers=[{group_id:9,group_name:'Original',unit:'tokens',tiers:[{input:33}]}];
 await f.api('POST','/admin/custom-model-plaza',{...prior,id:'deepseek-new',group_offers:offers});f.writes.length=0;
 const groups=[{...group,model_pricing:[{models:['DeepSeek-New'],input_price:.000002,output_price:.000008}]}];
 const api=async(m,p,b)=>p==='/admin/groups/all'?structuredClone(groups):f.api(m,p,b);
 const r=await syncDetected(api,{watch:{directories:[{models:[{id:'DeepSeek-New'}]}]},execute:true});
 assert.equal(r.applied.length,1);assert.equal(f.writes[0].method,'PUT');assert.equal(f.writes[0].body.id,'deepseek-new');
 assert.deepEqual(f.writes[0].body.group_offers[0],offers[0]);assert.equal(r.billing_unchanged,true);assert.deepEqual(r.missing_after,[]);
});
test('dry run has reviewable plan and no writes',async()=>{
 const f=fakeApi();const r=await syncDetected(f.api,{watch:{directories:[{models:[{id:'never-called'}]}]},execute:false});assert.equal(r.plan.length,1);assert.equal(f.writes.length,0);
});
test('plan-level ambiguities are reported even if the identity was added',async()=>{
 const f=fakeApi();const api=async(method,path,body)=>path==='/admin/groups/all'?[{...group,model_pricing:[{models:['deepseek-new'],input_price:1},{models:['deepseek-new'],input_price:2}]}]:f.api(method,path,body);
 const r=await syncDetected(api,{watch:{directories:[{models:[{id:'deepseek-new'}]}]},execute:true});assert.equal(r.applied.length,1);assert.equal(r.issues[0].reason,'AMBIGUOUS_LOCAL_PRICE_CARDS');
});
test('unknown write outcome keeps journal and never retries the POST',async()=>{
 const f=fakeApi();let attempts=0,last;const api=async(m,p,b)=>{if(m==='POST'){attempts++;throw new Error('UNKNOWN_WRITE_RESULT');}return f.api(m,p,b);};
 const r=await syncDetected(api,{watch:{directories:[{models:[{id:'deepseek-new'}]}]},execute:true,runId:'current'},x=>{last=structuredClone(x);});
 assert.equal(attempts,1);assert.deepEqual(r.missing_after,['deepseek-new']);assert.equal(last.pending.id,'deepseek-new');assert.equal(last.run_id,'current');assert.equal(r.issues[0].reason,'UNKNOWN_WRITE_RESULT');
});
test('concurrent creation is not overwritten',async()=>{
 const f=fakeApi();let reads=0;const row={id:'deepseek-new',hidden:false,group_offers:[]};const api=async(m,p,b)=>{if(p==='/admin/custom-model-plaza'&&m==='GET'&&++reads>=2)return [row];return f.api(m,p,b);};
 await assert.rejects(syncDetected(api,{watch:{directories:[{models:[{id:row.id}]}]},execute:true}),/UNRELATED_DISPLAY_CHANGED/);assert.equal(f.writes.length,0);
});
test('authorized API wrapper rejects all non-display writes',async()=>{
 const {authorizedApi}=await import('./plaza_auto.mjs');let calls=0;
 const vault={withVault:async fn=>fn(()=>({name:'小红豆 · 正式站管理 API',login:{username:'admin-api-key',password:'fixture-only',uris:[{uri:'https://xiaohondou.com'}]}}))};
 const api=await authorizedApi(vault,()=>{calls++;return {data:{data:[]}};});
 for(const [m,p] of [['PUT','/admin/groups/2'],['DELETE','/admin/custom-model-plaza'],['POST','/v1/chat/completions']])await assert.rejects(api(m,p,{}),/DISPLAY_ONLY_WRITE_BOUNDARY/);
 assert.equal(calls,0);await api('GET','/admin/custom-model-plaza');assert.equal(calls,1);
});
