// Read current, literal group/channel/default cards. Never use plaza as billing truth.
import {http,SafeError} from './upstream.mjs';
import {matchBill} from '../upstream-onboarding/probe.mjs';
const unwrap=x=>x.data?.data??x.data;
const fields={input:'input_price',output:'output_price',cache_read:'cache_read_price',cache_write:'cache_write_price'};
const safe=e=>e instanceof SafeError?e.message:'LOCAL_PRICE_READ_FAILED';
export function cardRates(card){return Object.fromEntries(Object.entries(fields).map(([k,f])=>[k,card?.[f]==null||!Number.isFinite(Number(card[f]))||Number(card[f])<0?null:String(Number((Number(card[f])*1e6).toPrecision(12)))]));}
export function literalCard(cards,model){
 const exact=(cards??[]).filter(p=>(p.models??[]).includes(model));
 if(exact.length===1)return {card:exact[0]};
 if(exact.length>1)return {reason:'MULTIPLE_EXACT_PRICE_CARDS'};
 if((cards??[]).some(p=>(p.models??[]).some(m=>m.includes('*'))))return {reason:'WILDCARD_PRICE_REQUIRES_RESOLVER'};
 return {};
}
export function resolvedFlat(group,channels,model,base){
 const scopedCards=cards=>(cards??[]).filter(p=>!p.platform||!group.platform||p.platform===group.platform);
 let selected=literalCard(scopedCards(group.model_pricing),model),source='group';
 if(selected.reason)return {status:'unverified',reason:selected.reason};
 if(!selected.card){
  const matching=channels.filter(c=>(c.group_ids??[]).includes(group.id)&&!['disabled','inactive'].includes(c.status));
  const cards=matching.map(c=>literalCard(scopedCards(c.model_pricing),model));
  if(cards.some(x=>x.reason))return {status:'unverified',reason:cards.find(x=>x.reason).reason};
  const hits=cards.filter(c=>c.card);if(hits.length>1)return {status:'unverified',reason:'MULTIPLE_CHANNEL_PRICE_CARDS'};
  selected=hits[0]??{};source=selected.card?'channel':'base_catalog_or_fallback';
 }
 const p=selected.card;
 if(p&&(p.billing_mode&&p.billing_mode!=='token'))return {status:'unverified',reason:'NON_TOKEN_PRICE_UNIT',source};
 if(p?.time_pricing||p?.intervals?.length)return {status:'unverified',reason:'TIME_OR_TIER_PRICE_REQUIRES_RESOLVER',source};
 const rates=cardRates({...base,...Object.fromEntries(Object.entries(p??{}).filter(([,v])=>v!=null))});
 return {status:rates.input!=null&&rates.output!=null?'quoted':'unverified',source,rates,
  note:'当前精确型号普通文本首档配置；无本站真实账单时不冒充实际扣费。'};
}
// Independent of supplier bills/identities: a lower local override is actionable
// even without traffic. This is a read-only configuration watch, not loss proof.
export function generalPriceWatch(groups,channels,getBase,{maxModels=1000}={}){
 const results=[],cache=new Map();
 const enabled=x=>!['disabled','inactive'].includes(x.status);
 for(const group of groups.filter(enabled)){
  const related=channels.filter(c=>enabled(c)&&(c.group_ids??[]).includes(group.id));
  const models=[...new Set([...(group.model_pricing??[]),...related.flatMap(c=>c.model_pricing??[])].flatMap(p=>p.models??[]))].sort();
  for(const model of models){
   const row={group_id:group.id,group:group.name??String(group.id),model,config_rows:1,unit:'每百万Token',unknown_components:[]};
   if(model.includes('*')){results.push({...row,status:'unverified',reason:'WILDCARD_PRICE_REQUIRES_RESOLVER'});continue;}
   if(!cache.has(model)){
    if(cache.size>=maxModels){results.push({...row,status:'unverified',reason:'GENERAL_PRICE_READ_LIMIT'});continue;}
    try{cache.set(model,{base:getBase(model)});}catch(e){cache.set(model,{reason:safe(e)});}
   }
   const read=cache.get(model),base=read.base;
   if(read.reason||!base?.found){results.push({...row,status:'unverified',reason:read.reason??'GENERAL_PRICE_NOT_FOUND'});continue;}
   const quote=resolvedFlat(group,related,model,base),general=cardRates(base);
   row.general_rates=general;row.local_rates=quote.rates??null;row.source=quote.source;
   row.unknown_components=Object.keys(fields).filter(k=>general[k]==null||quote.rates?.[k]==null);
   if(quote.status!=='quoted'){results.push({...row,status:'unverified',reason:quote.reason??'LOCAL_PRICE_UNVERIFIED'});continue;}
   const differences=Object.keys(fields).filter(k=>general[k]!=null&&quote.rates[k]!=null&&Number(quote.rates[k])<Number(general[k]))
    .map(component=>({component,general:general[component],local:quote.rates[component]}));
   results.push({...row,status:differences.length?'high_attention':row.unknown_components.length?'unverified':'not_lower',differences});
  }
 }
 const alerts=results.filter(r=>r.status==='high_attention');
 const unverified=results.filter(r=>r.status==='unverified'||r.unknown_components.length);
 return {checked_at:new Date().toISOString(),status:unverified.length?'checked_with_gaps':'checked',
  scope:'当前活动分组/启用渠道的全部覆盖价卡；无覆盖继承通用价。仅普通文本首档Token配置，不含倍率、长上下文/服务档及媒体工具原生费用。',
  note:'本站配置价低于本站通用价即高关注，只提醒不自动改价；与历史00—20核账分开，非实测缓存价或已确认亏损。',
  total_configurations:results.length,high_attention_count:alerts.length,unverified_count:unverified.length,alerts,unverified,results};
}
// Full inventory includes inactive targets and null catalogue cards. Export only
// price fields, never channel credentials, account payloads or routing settings.
export function generalPreferenceInventory(groups,channels,getBase,identify=()=>false){
 const allowed=['id','platform','models','billing_mode',...Object.values(fields),
  'cache_write_1h_price','cache_write_12h_price','image_input_price','image_output_price',
  'per_request_price','fast_multiplier','flex_multiplier','ultrafast_multiplier',
  'reasoning_effort_multipliers','intervals','time_pricing'];
 const cards=[],gaps=[];
 for(const [target,items] of [['group',groups],['channel',channels]])for(const item of items){
  for(const [slot,raw] of (item.model_pricing??[]).entries()){
   const card=Object.fromEntries(allowed.filter(k=>Object.hasOwn(raw,k)).map(k=>[k,raw[k]]));
   const models=(card.models??[]).map(model=>{
    let quote;
    try{quote=getBase(model);
    }catch(e){const reason=safe(e);gaps.push({target,target_id:item.id,model,reason});
     return {model,general_token_rates:cardRates({}),general_found:false,general_exact_model:false,reason};}
    const result={model,general_token_rates:cardRates(quote),general_found:quote?.found===true,general_exact_model:false};
    try{result.general_exact_model=quote?.found===true&&identify(model,card.platform??item.platform)===true;
    }catch(e){result.reason=safe(e);gaps.push({target,target_id:item.id,model,reason:result.reason});}
    return result;
   });
   cards.push({target,target_id:item.id,target_name:item.name??String(item.id),target_status:item.status??null,
    group_ids:target==='group'?[item.id]:(item.group_ids??[]),slot,card,models});
  }
 }
 return {version:1,checked_at:new Date().toISOString(),status:gaps.length?'collected_with_gaps':'collected',
  groups_count:groups.length,channels_count:channels.length,cards,gaps};
}
export async function context(vault,call=http,{accountIds=null}={}){
 const origin='https://xiaohondou.com';let secret;
 await vault.withVault(async json=>{const item=json('Read exact production administrator API credential',['get','item','a65d87d9-7377-4924-8412-6f7ac9cc1e2a']);
  if(item.name!=='小红豆 · 正式站管理 API'||item.login?.username!=='admin-api-key'||!item.login?.uris?.some(u=>new URL(u.uri).origin===origin))throw new SafeError('LOCAL_ADMIN_IDENTITY_MISMATCH');secret=item.login.password;
 },{scope:{kind:'login',origin}});
 const headers={'x-api-key':secret},read=p=>unwrap(call(origin,'/api/v1/admin'+p,{headers}));
 let groups=read('/groups/all');if(!Array.isArray(groups))throw new SafeError('LOCAL_GROUP_SCHEMA');
 const cs=read('/channels?page=1&page_size=100');let channels=Array.isArray(cs)?cs:cs.items;
 if(!Array.isArray(channels)||(!Array.isArray(cs)&&channels.length<cs.total))throw new SafeError('LOCAL_CHANNEL_PAGE_INCOMPLETE');
 const accounts=[];for(let page=1;page<=100;page++){
  const d=read('/accounts?page='+page+'&page_size=100');if(!Array.isArray(d.items))throw new SafeError('LOCAL_ACCOUNT_SCHEMA');
  accounts.push(...d.items.map(a=>({id:a.id,group_ids:a.group_ids??a.groups?.map(g=>g.id)??[]})));
  if(accounts.length>=d.total)break;if(!d.items.length||page===100)throw new SafeError('LOCAL_ACCOUNT_PAGE_INCOMPLETE');
 }
 if(accountIds!==null){
  const allowed=new Set(accountIds),groupIds=new Set(accounts.filter(a=>allowed.has(a.id)).flatMap(a=>a.group_ids));
  groups=groups.filter(g=>groupIds.has(g.id)&&g.status==='active');
  const selected=new Set(groups.map(g=>g.id));
  channels=channels.filter(c=>(c.group_ids??[]).some(id=>selected.has(id))).map(c=>({...c,group_ids:c.group_ids.filter(id=>selected.has(id))}));
 }
 const cache=new Map(),catalogues=new Map();
 const getBase=model=>{if(!cache.has(model))cache.set(model,read('/channels/model-pricing?model='+encodeURIComponent(model)));return cache.get(model);};
 const identify=(model,platform)=>{
  if(!platform||platform==='composite')return false;
  if(!catalogues.has(platform)){
   const data=read('/channels/pricing/sync-models?platform='+encodeURIComponent(platform));
   if(!Array.isArray(data.models))throw new SafeError('IDENTIFIED_PRICE_CATALOGUE_UNAVAILABLE');
   catalogues.set(platform,new Set(data.models));
  }
  return catalogues.get(platform).has(model);
 };
 const quoteModel=(row,model,{identify=false}={})=>{
  const ids=new Set((row.local_accounts??[]).flatMap(a=>accounts.find(x=>x.id===a)?.group_ids??[]));
  if(!ids.size)return [{status:'unverified',reason:'NO_CURRENT_LOCAL_GROUP_BINDING'}];
  const base=getBase(model);
  return [...ids].map(id=>{
   const group=groups.find(g=>g.id===id);
   const q={group_id:id,group:group?.name??String(id),model,checked_at:new Date().toISOString(),
    ...(group?resolvedFlat(group,channels,model,base?.found?base:{}):{status:'unverified',reason:'GROUP_NOT_FOUND'})};
   if(!identify||q.status!=='quoted')return q;
   if(!group.platform||group.platform==='composite')return {...q,status:'unverified',reason:'MAPPING_PLATFORM_REQUIRES_RESOLVER'};
   const scoped=channels.filter(c=>(c.group_ids??[]).includes(id)&&!['disabled','inactive'].includes(c.status));
   const explicit=[...(group.model_pricing??[]),...scoped.flatMap(c=>c.model_pricing??[])].some(p=>
    (p.models??[]).includes(model)&&(!p.platform||p.platform===group.platform)&&Object.values(fields).some(f=>p[f]!=null));
   if(!explicit){
    if(!catalogues.has(group.platform)){
     const data=read('/channels/pricing/sync-models?platform='+encodeURIComponent(group.platform));
     if(!Array.isArray(data.models))throw new SafeError('IDENTIFIED_PRICE_CATALOGUE_UNAVAILABLE');
     catalogues.set(group.platform,new Set(data.models));
    }
    if(!catalogues.get(group.platform).has(model))return {...q,status:'unverified',reason:'RESPONSE_MODEL_PRICE_NOT_IDENTIFIED'};
   }
   return {...q,pricing_identified:true};
  });
 };
 return {generalWatch:()=>generalPriceWatch(groups,channels,getBase),
  preferenceInventory:()=>generalPreferenceInventory(groups,channels,getBase,identify),
  quote:row=>quoteModel(row,row.model),quoteModel};
}
const names=values=>[...new Set(values.filter(v=>typeof v==='string'&&v.trim()).map(v=>v.trim()))];
export function modelChainEvidence(row){
 const bill=row.bill,checks=row.checks??[];
 const hints=names([row.model,row.upstream_response_model,...checks.map(x=>x.response_model),
  bill?.model,bill?.requested_model,bill?.upstream_model,bill?.upstream_response_model]);
 if(hints.length<2&&!bill?.model_mapping_chain)return {status:'none',models:hints};
 const linked=bill?checks.filter(c=>c.status==='passed'&&c.billing?.status==='exact_request_id'&&
  String(c.billing.bill_id)===String(bill.id)&&matchBill(c,[bill]).status==='exact_request_id'):[];
 if(linked.length!==1||(row.key_id!=null&&bill?.api_key_id!==row.key_id)||
  (row.group_id!=null&&bill?.group_id!==row.group_id))return {status:'unverified',reason:'MODEL_CHAIN_WITHOUT_EXACT_PROBE_BILL',models:hints};
 const check=linked[0];
 const responses=names([check.response_model,bill.upstream_response_model]);
 if(responses.length>1||check.upstream_response_model_conflict||bill.upstream_response_model_conflict||row.upstream_response_model_conflict)
  return {status:'unverified',reason:'RESPONSE_MODEL_CONFLICT',models:hints};
 const chain=typeof bill.model_mapping_chain==='string'?bill.model_mapping_chain.split('→'):[];
 const models=names([row.model,bill.requested_model,...chain,bill.model,bill.upstream_model,...responses]);
 return {status:models.length>1?'exact':'none',models,requested_model:row.model,
  sent_model:bill.upstream_model??row.model,response_model:responses[0]??null,
  bill_id:bill.id,request_id:check.request_id,observed_at:check.started_at,source:'exact_probe_response_and_bill'};
}
function rateComparison(measured,rates){
 const differences=[],unknown=[];
 for(const key of Object.keys(fields)){
  const a=measured?.[key],b=rates?.[key];
  if(a!=null&&b!=null&&Math.abs(Number(a)-Number(b))>1e-4)differences.push({component:key,supplier:a,local:b});
  if(a==null||b==null)unknown.push(key);
 }
 return {differences,unknown,compared:Object.keys(fields).filter(k=>measured?.[k]!=null&&rates?.[k]!=null)};
}
const tokenFields={input:'input_tokens',output:'output_tokens',cache_read:'cache_read_tokens',cache_write:'cache_creation_tokens'};
function quoteCost(bill,rates){
 let total=0;
 for(const [key,field] of Object.entries(tokenFields)){
  const n=bill?.[field];
  if(n==null||!Number.isSafeInteger(Number(n))||Number(n)<0)return null;
  if(Number(n)===0)continue;
  if(rates?.[key]==null||!Number.isFinite(Number(rates[key]))||Number(rates[key])<0)return null;
  total+=Number(n)*Number(rates[key])/1e6;
 }
 return total;
}
export function compareQuotes(row){
 return (row.local_quotes??[]).map(q=>{
  if(row.bill&&((row.bill.billing_mode&&!['token',''].includes(row.bill.billing_mode))||Number(row.bill.image_count??0)>0))return {...q,rates:null,differences:[],unknown_components:Object.keys(fields),comparison_status:'unverified',reason:'NATIVE_UNIT_PRICE_NOT_TOKEN_PRICE'};
  const requested=rateComparison(row.measured_rates,q.rates);
  const evidence=modelChainEvidence(row);
  if(evidence.status!=='none'){
   const unknown=reason=>({...q,rates:null,requested_rates:q.rates,requested_differences:requested.differences,
    differences:[],unknown_components:Object.keys(fields),comparison_status:'unverified',reason,model_chain:evidence});
   if(evidence.status!=='exact')return unknown(evidence.reason);
   if(!row.measured_rates||row.bill?.long_context_billing_applied||
    ![null,undefined,'','default','standard'].includes(row.bill?.service_tier))return unknown('MAPPED_TIER_OR_COMPONENTS_UNVERIFIED');
   const candidates=evidence.models.map(model=>(row.model_quotes??[]).find(x=>
    String(x.group_id)===String(q.group_id)&&x.model===model));
   if(candidates.some(x=>x?.status!=='quoted'||x.pricing_identified!==true))return unknown('MAPPED_MODEL_QUOTE_UNVERIFIED');
   const quoted=candidates.map(x=>({...x,base_cost:quoteCost(row.bill,x.rates)}));
   if(quoted.some(x=>x.base_cost==null))return unknown('MAPPED_USED_COMPONENT_PRICE_UNKNOWN');
   // Compare each complete quote on the exact same usage; never mix component maxima.
   let chosen=quoted[0];for(const x of quoted)if(x.base_cost>chosen.base_cost+1e-12)chosen=x;
   const effective=rateComparison(row.measured_rates,chosen.rates);
   const high=chosen.model!==row.model&&chosen.base_cost>quoted[0].base_cost+1e-12;
   const same=effective.differences.length===0&&Math.abs(chosen.base_cost-Number(row.bill.total_cost))<=2e-8;
   return {...chosen,requested_rates:q.rates,requested_differences:requested.differences,model_chain:evidence,
    effective_billing_model:chosen.model,quote_costs:quoted.map(x=>({model:x.model,base_cost:x.base_cost})),
    differences:effective.differences,unknown_components:effective.unknown,
    comparison_status:same?(high?'expected_upstream_mapping_high_price':'expected_upstream_mapping'):'different',
    supplier_base_cost:row.bill.total_cost,base_fee_difference:chosen.base_cost-Number(row.bill.total_cost),
    comparison_note:same?'精确上游探测账单与模型链取高后的本站当前配置价一致；未触发费项仍未知，此报价对照不证明本站实际扣费。':'已按实际模型链完整取高，仍有基础分项或费用差，继续待核。',
    local_actual_billing_verified:false};
  }
  return {...q,differences:requested.differences,unknown_components:requested.unknown,comparison_status:requested.differences.length?'different':q.status!=='quoted'||!row.measured_rates?'unverified':requested.unknown.length?'partially_equal':'equal'};
 });
}
export async function attachQuotes(out,vault,call=http,options={}){
 let local;try{local=await context(vault,call,options);}catch(e){out.gaps.push({supplier:'本站',reason:safe(e)});out.general_price_watch={checked_at:new Date().toISOString(),status:'unavailable',reason:safe(e),alerts:[],unverified:[]};return null;}
 out.general_price_watch=local.generalWatch();
 out.general_preference_inventory=local.preferenceInventory();
 return row=>{try{
  delete row.effective_quotes;delete row.effective_billing_model;delete row.response_model_evidence;
  row.local_quotes=local.quote(row);row.model_quotes=[];
  const evidence=modelChainEvidence(row);
  if(evidence.status==='exact')for(const model of evidence.models)row.model_quotes.push(...local.quoteModel(row,model,{identify:true}));
  row.comparisons=compareQuotes(row);
 }catch(e){row.local_quotes=[{status:'unverified',reason:safe(e)}];row.comparisons=compareQuotes(row);}};
}
