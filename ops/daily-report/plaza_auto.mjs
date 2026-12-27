// Display-only backfill. Billing settings, source identities and account data never enter writes.
import assert from 'node:assert/strict';
import {upsertPlaza} from '../upstream-onboarding/plaza.mjs';
import {assertCustomerOffers} from '../upstream-onboarding/customer-display.mjs';
import {readFileSync,writeFileSync} from 'node:fs';
import {pathToFileURL} from 'node:url';
import {resolve,join} from 'node:path';
import {homedir} from 'node:os';
import {http} from './upstream.mjs';
const copy=x=>JSON.parse(JSON.stringify(x));
// The display service stores one settings key per case-insensitive model ID.
// Keep billing SKU matching exact, and use this key only for display identity.
const displayKey=id=>String(id).toLowerCase();
const rateFields={input:'input_price',output:'output_price',cache_read:'cache_read_price',cache_write:'cache_write_price',cache_write_1h:'cache_write_1h_price',cache_write_12h:'cache_write_12h_price'};
const perMillion=x=>x==null?null:Number((Number(x)*1e6).toFixed(10));
const internal=/上游|供应商|供應商|内部|內部|账单|帳單|模型映射|\bupstream\b|\bsupplier\b|https?:\/\/|(?:[a-z0-9][a-z0-9-]*\.)+[a-z]{2,}(?:\b|\/)/i;
export function familyOf(id){
 const value=id.toLowerCase();if(value.startsWith('gpt')||value.startsWith('codex')||/^o[134](?:-|$)/.test(value))return 'gpt';
 const head=value.split(/[-/:]/)[0];assert.ok(/^[a-z][a-z0-9]{0,39}$/.test(head),'MODEL_FAMILY_REVIEW_REQUIRED');return head;
}
export function safeIdentity(id,sources=[]){
 assert.ok(typeof id==='string'&&/^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$/.test(id),'MODEL_ID_REVIEW_REQUIRED');
 assert.ok(!internal.test(id),'MODEL_SOURCE_DISCLOSURE');
 for(const source of sources.filter(Boolean)){
  const s=source.toLowerCase().trim();if(s.length<2)continue;
  const candidate=id.toLowerCase();assert.ok(!candidate.includes(s),'MODEL_SOURCE_IDENTITY_DISCLOSURE');
 }
 return id;
}
export function sourceNames(current,watch){
 const names=[];
 for(const s of current.suppliers??[]){names.push(s.name);for(const url of [s.base_url,...(s.gateway_urls??[])])try{names.push(new URL(url).hostname);}catch{}}
 for(const d of watch.directories??[]){names.push(d.supplier);try{names.push(new URL(d.origin).hostname);}catch{}}
 return [...new Set(names.filter(Boolean).flatMap(s=>[s,s.replace(/\s*(?:API|biu|中转站|中轉站)$/i,'').replaceAll(' ', '')]).filter(s=>s.length>1))];
}
export function candidateModels(current={},watch={}){
 const ids=new Map();
 for(const r of current.usage??[]){const id=r.requested_model||r.model;if(id)ids.set(id,{id,reasons:['usage']});}
 for(const d of watch.directories??[])for(const m of d.models??[]){const item=ids.get(m.id)??{id:m.id,reasons:[]};if(!item.reasons.includes('directory'))item.reasons.push('directory');ids.set(m.id,item);}
 return [...ids.values()].sort((a,b)=>a.id.localeCompare(b.id));
}
export function offerFor(card,group,sources=[]){
 assertCustomerOffers([{group_name:group.name}]);
 for(const source of sources)assert.ok(!group.name.toLowerCase().includes(source.toLowerCase()),'GROUP_SOURCE_IDENTITY_DISCLOSURE');
 if(card.intervals?.length)throw new Error('TIER_CARD_REQUIRES_REVIEW');
 if(!['token','',undefined].includes(card.billing_mode))throw new Error('UNIT_CARD_REQUIRES_EXPLICIT_METADATA');
 if(card.input_price==null&&card.output_price==null)return null;
 assert.ok(card.input_price!=null&&card.output_price!=null,'INCOMPLETE_LOCAL_PRICE_CARD');
 const tiers=[{min_tokens:0,max_tokens:0,...Object.fromEntries(Object.entries(rateFields).map(([k,f])=>[k,perMillion(card[f])]))}];
 const offer={group_id:group.id,group_name:group.name,unit:'tokens',tiers};
 if(card.time_pricing)offer.time_pricing=copy(card.time_pricing);
 return offer;
}
export function planModel(prior,model,groups,channels,{unhideDiscovered=false,sources=[]}={}){
 safeIdentity(model.id,sources);
 if(prior?.hidden&&!unhideDiscovered)return {id:model.id,status:'preserved_hidden'};
 const offers=copy(prior?.group_offers??[]),issues=[];let changed=false;
 for(const group of groups){
  // Existing manually set offers are immutable in this additive operation.
  if(offers.some(o=>o.group_id===group.id))continue;
  const own=(group.model_pricing??[]).filter(p=>(p.models??[]).includes(model.id));
  const channelCards=channels.filter(c=>c.status!=='disabled'&&(c.group_ids??[]).includes(group.id)).flatMap(c=>c.model_pricing??[]).filter(p=>(p.models??[]).includes(model.id));
  const matches=own.length?own:channelCards;
  if(matches.length>1){issues.push({group_id:group.id,reason:'AMBIGUOUS_LOCAL_PRICE_CARDS'});continue;}
  if(matches.length===1)try{const offer=offerFor(matches[0],group,sources);if(offer){offers.push(offer);changed=true;}}catch(e){issues.push({group_id:group.id,reason:e.message});}
  // Image count pricing is a separate real group price. Do not copy upstream image prices.
  if(!offers.some(o=>o.group_id===group.id)&&/^gpt-image/.test(model.id)&&group.image_count_billing){
   assertCustomerOffers([{group_name:group.name}]);
   for(const source of sources)assert.ok(!group.name.toLowerCase().includes(source.toLowerCase()),'GROUP_SOURCE_IDENTITY_DISCLOSURE');
   const prices=[group.image_price_1k,group.image_price_2k,group.image_price_4k];
   if(prices.every(v=>v!=null&&Number.isFinite(Number(v))&&Number(v)>=0)&&prices.every(v=>Number(v)===Number(prices[0]))){
    offers.push({group_id:group.id,group_name:group.name,unit:'images',unit_price:Number(prices[0]),note:'1K / 2K / 4K 同价'});changed=true;
   }else issues.push({group_id:group.id,reason:'IMAGE_SIZE_PRICES_REQUIRE_REVIEW'});
  }
 }
 const needsGeneric=Boolean(prior?.group_only&&model.reasons.includes('usage'));
 if(prior&&!prior.hidden&&!changed&&!needsGeneric)return {id:model.id,status:'already_present',issues};
 const config={id:prior?.id??model.id,family:prior?.family??familyOf(model.id),hidden:false,group_offers:offers};
 // A formerly group-only row needs a generic unknown/default row for other applicable groups.
 if(prior?.group_only&&model.reasons.includes('usage'))config.group_only=false;
 assertCustomerOffers(offers);
 return {id:model.id,status:prior?'extend_display':'create_display',config,issues};
}
function channelItems(result){const items=Array.isArray(result)?result:result.items;assert.ok(Array.isArray(items),'CHANNEL_LIST_SCHEMA');if(!Array.isArray(result))assert.ok(items.length>=result.total,'CHANNEL_PAGE_INCOMPLETE');return items;}
export async function syncDetected(api,{current={},watch={},execute=false,unhideDiscovered=false,sources=[],runId=null}={},checkpoint=()=>{}){
 const before=await api('GET','/admin/custom-model-plaza'),publicBefore=await api('GET','/custom-model-plaza');
 const groups=await api('GET','/admin/groups/all'),channelsRaw=await api('GET','/admin/channels?page=1&page_size=100');
 const channels=channelItems(channelsRaw);assert.ok(Array.isArray(groups),'GROUP_LIST_SCHEMA');
 const result={version:1,run_id:runId,started_at:new Date().toISOString(),execute,before,public_before:publicBefore,candidates:candidateModels(current,watch),plan:[],applied:[],issues:[],billing_unchanged:false};
 for(const model of result.candidates)try{const item=planModel(before.find(x=>displayKey(x.id)===displayKey(model.id)),model,groups,channels,{unhideDiscovered,sources});result.plan.push(item);result.issues.push(...(item.issues??[]).map(issue=>({id:model.id,...issue})));}catch(e){result.issues.push({id:model.id,reason:e.message});}
 checkpoint(result);if(!execute)return result;
 for(const planned of result.plan){
  if(!planned.config)continue;
  // Concurrent changes are re-read by the existing per-ID executor; omission keeps user fields.
  try{
   const latest=await api('GET','/admin/custom-model-plaza');const now=latest.find(x=>displayKey(x.id)===displayKey(planned.id)),old=before.find(x=>displayKey(x.id)===displayKey(planned.id));
   assert.deepEqual(now,old,'CONCURRENT_DISPLAY_CHANGE_REVIEW_REQUIRED');
   const saved=await upsertPlaza(api,planned.config,true,x=>{result.pending={id:planned.id,...x};checkpoint(result);});
   result.applied.push({id:planned.id,method:saved.method,before:saved.before,config:saved.config,admin:saved.admin,public:saved.public});
   delete result.pending;checkpoint(result);
  }catch(e){
   // Unknown write result is inspected, never blindly re-POSTed.
   result.issues.push({id:planned.id,reason:/^[A-Z_0-9:]+$/.test(e.message)?e.message:'DISPLAY_WRITE_OR_READBACK_FAILED'});checkpoint(result);
  }
 }
 const after=await api('GET','/admin/custom-model-plaza'),publicAfter=await api('GET','/custom-model-plaza');
 const changed=new Set(result.applied.map(x=>displayKey(x.id)));
 assert.deepEqual(after.filter(x=>!changed.has(displayKey(x.id))),before.filter(x=>!changed.has(displayKey(x.id))),'UNRELATED_DISPLAY_CHANGED');
 assert.deepEqual(await api('GET','/admin/groups/all'),groups,'BILLING_GROUP_CONFIG_CHANGED');
 assert.deepEqual(await api('GET','/admin/channels?page=1&page_size=100'),channelsRaw,'BILLING_CHANNEL_CONFIG_CHANGED');
 result.billing_unchanged=true;result.public_after=publicAfter;result.public_before_count=publicBefore.length;result.public_after_count=publicAfter.length;
 result.missing_after=result.candidates.filter(x=>!publicAfter.some(m=>displayKey(m.id)===displayKey(x.id))).map(x=>x.id);
 result.finished_at=new Date().toISOString();checkpoint(result);return result;
}

export async function authorizedApi(vault,call=http){
 const origin='https://xiaohondou.com';let secret;
 await vault.withVault(async json=>{const x=json('Use exact site display administration credential',['get','item','a65d87d9-7377-4924-8412-6f7ac9cc1e2a']);assert.equal(x.name,'小红豆 · 正式站管理 API');assert.equal(x.login?.username,'admin-api-key');assert.ok(x.login.uris.some(u=>new URL(u.uri).origin===origin));secret=x.login.password;},{scope:{kind:'login',origin}});
 return async(method,path,body)=>{
  if(method!=='GET')assert.ok(['POST','PUT'].includes(method)&&path==='/admin/custom-model-plaza','DISPLAY_ONLY_WRITE_BOUNDARY');
  const response=call(origin,path.startsWith('/api/')?path:'/api/v1'+path,{method,headers:{'x-api-key':secret},body});
  return JSON.parse(JSON.stringify(response.data?.data??response.data),(k,v)=>typeof v==='string'&&/multiplier/.test(k)&&Number.isFinite(Number(v))?Number(v):v);
 };
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
 try{
  const input=JSON.parse(readFileSync(0,'utf8'));const vault=await import(pathToFileURL(join(input.skills??join(homedir(),'.agents/skills'),'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
  const api=await authorizedApi(vault),checkpoint=x=>{if(input.output)writeFileSync(input.output,JSON.stringify(x,null,2)+'\n',{mode:0o600});};
  const result=await syncDetected(api,{current:input.current??{},watch:input.watch??{},sources:sourceNames(input.current??{},input.watch??{}),execute:process.argv.includes('--execute'),unhideDiscovered:false,runId:input.run_id??null},checkpoint);
  const hidden=new Set(result.plan.filter(x=>x.status==='preserved_hidden').map(x=>x.id));
  const incomplete=result.issues.length||result.missing_after?.some(id=>!hidden.has(id));
  console.log(JSON.stringify({status:incomplete?'incomplete':'checked',output:input.output,applied:result.applied.length,issues:result.issues.length,missing:result.missing_after?.length??null}));
  if(incomplete)process.exitCode=2;
 }catch(e){console.error(JSON.stringify({status:'failed',reason:/^[A-Z_0-9:]+$/.test(e.message)?e.message:'PLAZA_AUTOFILL_FAILED'}));process.exitCode=2;}
}
