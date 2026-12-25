// Read current, literal group/channel/default cards. Never use plaza as billing truth.
import {http,SafeError} from './upstream.mjs';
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
 let selected=literalCard(group.model_pricing,model),source='group';
 if(selected.reason)return {status:'unverified',reason:selected.reason};
 if(!selected.card){
  const matching=channels.filter(c=>(c.group_ids??[]).includes(group.id)&&c.status!=='disabled');
  const cards=matching.map(c=>literalCard(c.model_pricing,model));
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
export async function context(vault,call=http){
 const origin='https://xiaohondou.com';let secret;
 await vault.withVault(async json=>{const item=json('Read exact production administrator API credential',['get','item','a65d87d9-7377-4924-8412-6f7ac9cc1e2a']);
  if(item.name!=='小红豆 · 正式站管理 API'||item.login?.username!=='admin-api-key'||!item.login?.uris?.some(u=>new URL(u.uri).origin===origin))throw new SafeError('LOCAL_ADMIN_IDENTITY_MISMATCH');secret=item.login.password;
 },{scope:{kind:'login',origin}});
 const headers={'x-api-key':secret},read=p=>unwrap(call(origin,'/api/v1/admin'+p,{headers}));
 const groups=read('/groups/all');if(!Array.isArray(groups))throw new SafeError('LOCAL_GROUP_SCHEMA');
 const cs=read('/channels?page=1&page_size=100');const channels=Array.isArray(cs)?cs:cs.items;
 if(!Array.isArray(channels)||(!Array.isArray(cs)&&channels.length<cs.total))throw new SafeError('LOCAL_CHANNEL_PAGE_INCOMPLETE');
 const accounts=[];for(let page=1;page<=100;page++){
  const d=read('/accounts?page='+page+'&page_size=100');if(!Array.isArray(d.items))throw new SafeError('LOCAL_ACCOUNT_SCHEMA');
  accounts.push(...d.items.map(a=>({id:a.id,group_ids:a.group_ids??a.groups?.map(g=>g.id)??[]})));
  if(accounts.length>=d.total)break;if(!d.items.length||page===100)throw new SafeError('LOCAL_ACCOUNT_PAGE_INCOMPLETE');
 }
 const cache=new Map();
 const getBase=model=>{if(!cache.has(model))cache.set(model,read('/channels/model-pricing?model='+encodeURIComponent(model)));return cache.get(model);};
 return {generalWatch:()=>generalPriceWatch(groups,channels,getBase),quote:row=>{
  const ids=new Set((row.local_accounts??[]).flatMap(a=>accounts.find(x=>x.id===a)?.group_ids??[]));
  if(!ids.size)return [{status:'unverified',reason:'NO_CURRENT_LOCAL_GROUP_BINDING'}];
  const base=getBase(row.model);
  return [...ids].map(id=>{const group=groups.find(g=>g.id===id);return {group_id:id,group:group?.name??String(id),...(group?resolvedFlat(group,channels,row.model,base.found?base:{}):{status:'unverified',reason:'GROUP_NOT_FOUND'})};});
 }};
}
export function compareQuotes(row){
 return (row.local_quotes??[]).map(q=>{
  if(row.bill&&((row.bill.billing_mode&&!['token',''].includes(row.bill.billing_mode))||Number(row.bill.image_count??0)>0))return {...q,rates:null,differences:[],unknown_components:Object.keys(fields),comparison_status:'unverified',reason:'NATIVE_UNIT_PRICE_NOT_TOKEN_PRICE'};
  const differences=[];for(const key of Object.keys(fields)){
   const a=row.measured_rates?.[key],b=q.rates?.[key];
   if(a!=null&&b!=null&&Math.abs(Number(a)-Number(b))>1e-4)differences.push({component:key,supplier:a,local:b});
  }
  const unknown=Object.keys(fields).filter(k=>row.measured_rates?.[k]==null||q.rates?.[k]==null);
  return {...q,differences,unknown_components:unknown,comparison_status:differences.length?'different':q.status!=='quoted'||!row.measured_rates?'unverified':unknown.length?'partially_equal':'equal'};
 });
}
export async function attachQuotes(out,vault,call=http){
 let local;try{local=await context(vault,call);}catch(e){out.gaps.push({supplier:'本站',reason:safe(e)});out.general_price_watch={checked_at:new Date().toISOString(),status:'unavailable',reason:safe(e),alerts:[],unverified:[]};return null;}
 out.general_price_watch=local.generalWatch();
 return row=>{try{row.local_quotes=local.quote(row);row.comparisons=compareQuotes(row);}catch(e){row.local_quotes=[{status:'unverified',reason:safe(e)}];row.comparisons=compareQuotes(row);}};
}
