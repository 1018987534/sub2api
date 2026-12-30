import test from 'node:test';
import assert from 'node:assert/strict';
import {generalPriceWatch,generalPreferenceInventory,attachQuotes} from './watch_quotes.mjs';
const base={found:true,input_price:4e-6,output_price:20e-6,cache_read_price:.2e-6,cache_write_price:4e-6};
const card=(model='m',extra={})=>({models:[model],billing_mode:'token',input_price:2e-6,output_price:10e-6,...extra});
const group=(cards=[card()],extra={})=>({id:118,name:'企业',status:'active',model_pricing:cards,...extra});
test('full governance inventory includes disabled targets and null cards but no secrets',()=>{
 const groups=[group([card()],{status:'disabled',credentials:{api_key:'must-not-export'}})];
 const channels=[{id:2,name:'channel',group_ids:[118],status:'disabled',base_url:'must-not-export',
  model_pricing:[{models:['null-model'],input_price:null,credentials:'must-not-export'}]}];
 const r=generalPreferenceInventory(groups,channels,()=>base,()=>true);
 assert.equal(r.groups_count,1);assert.equal(r.channels_count,1);assert.equal(r.cards.length,2);
 assert.equal(r.cards[1].models[0].model,'null-model');
 assert.equal(r.cards[0].models[0].general_exact_model,true);
 assert.ok(!JSON.stringify(r).includes('must-not-export'));
});
test('general lookup failure keeps every exact model result without zero substitution',()=>{
 const r=generalPreferenceInventory([group([card('a'),card('b')])],[],()=>{throw new Error('private-error');});
 assert.equal(r.cards.length,2);assert.equal(r.gaps.length,2);
 assert.equal(r.cards[0].models[0].general_token_rates.input,null);
 assert.equal(r.cards[1].models[0].model,'b');assert.ok(!JSON.stringify(r).includes('private-error'));
});
test('found token fallback does not establish exact general SKU identity',()=>{
 const r=generalPreferenceInventory([group()],[],()=>base);
 assert.equal(r.cards[0].models[0].general_found,true);
 assert.equal(r.cards[0].models[0].general_exact_model,false);
});
test('exact catalogue identity failure preserves known current base prices',()=>{
 const r=generalPreferenceInventory([group()],[],()=>base,()=>{throw new Error('private-error');});
 assert.equal(r.cards[0].models[0].general_token_rates.input,'4');
 assert.equal(r.cards[0].models[0].general_exact_model,false);assert.equal(r.gaps.length,1);
});
test('all four lower override components are high attention without any usage',()=>{
 const r=generalPriceWatch([group([card('m',{cache_read_price:.1e-6,cache_write_price:0})])],[],()=>base);
 assert.equal(r.high_attention_count,1);assert.equal(r.alerts[0].config_rows,1);
 assert.deepEqual(r.alerts[0].differences.map(d=>d.component),['input','output','cache_read','cache_write']);
 assert.equal(r.alerts[0].local_rates.cache_write,'0');assert.equal(r.status,'checked');
});
test('null inherits, never averages or multiplies; equality and higher rates do not alert',()=>{
 const r=generalPriceWatch([group([card('m',{input_price:null,output_price:21e-6})],{rate_multiplier:.00001})],[],()=>base);
 assert.equal(r.high_attention_count,0);assert.equal(r.results[0].local_rates.input,'4');assert.equal(r.results[0].local_rates.cache_write,'4');
});
test('channel override found in any active group, exact group card wins',()=>{
 const c={id:2,group_ids:[118,127],status:'enabled',model_pricing:[card()]};
 const r=generalPriceWatch([group([card('m',{input_price:6e-6,output_price:30e-6})]),group([],{id:127})],[c],()=>base);
 assert.equal(r.high_attention_count,1);assert.equal(r.alerts[0].group_id,127);assert.equal(r.alerts[0].source,'channel');
});
test('inactive groups and disabled channels do not reenter the watch',()=>{
 const r=generalPriceWatch([group([card()],{status:'disabled'}),group([],{id:127})],[{status:'disabled',group_ids:[127],model_pricing:[card()]}],()=>{throw Error('MUST_NOT_READ');});
 assert.equal(r.total_configurations,0);
});
test('exact group/model deduplicated, shared general reads cached',()=>{
 let calls=0;const r=generalPriceWatch([group(),group([],{id:127})],[{group_ids:[118,127],model_pricing:[card()]}],()=>{calls++;return base;});
 assert.equal(r.total_configurations,2);assert.equal(r.high_attention_count,2);assert.equal(calls,1);
});
test('unknown cache is not zero, still alerts on proven lower input/output',()=>{
 const r=generalPriceWatch([group()],[],()=>({...base,cache_read_price:null,cache_write_price:null}));
 assert.equal(r.alerts[0].local_rates.cache_read,null);assert.equal(r.high_attention_count,1);
 assert.equal(r.unverified_count,1);assert.equal(r.status,'checked_with_gaps');
});
test('wildcards, tiers, native units, ambiguous cards and missing base are unverified',()=>{
 for(const cards of [[card('*')],[card('m',{intervals:[{}]})],[card('m',{time_pricing:{}})],[card('m',{billing_mode:'image'})],[card(),card()]]){
  const r=generalPriceWatch([group(cards)],[],()=>base);assert.equal(r.high_attention_count,0);assert.ok(r.unverified_count);
 }
 assert.equal(generalPriceWatch([group()],[],()=>({found:false})).unverified[0].reason,'GENERAL_PRICE_NOT_FOUND');
});
test('channel conflicts do not choose cheapest or average',()=>{
 const r=generalPriceWatch([group([])],[{id:1,group_ids:[118],model_pricing:[card()]},{id:2,group_ids:[118],model_pricing:[card()]}],()=>base);
 assert.equal(r.high_attention_count,0);assert.equal(r.unverified[0].reason,'MULTIPLE_CHANNEL_PRICE_CARDS');
});
test('read errors/limits are explicit and not mistaken for no risk',()=>{
 const r=generalPriceWatch([group([card('a'),card('b')])],[],()=>{throw Error('sensitive transport error');},{maxModels:1});
 assert.equal(r.status,'checked_with_gaps');assert.deepEqual(r.unverified.map(x=>x.reason),['LOCAL_PRICE_READ_FAILED','GENERAL_PRICE_READ_LIMIT']);
 assert.ok(!JSON.stringify(r).includes('sensitive'));
});
test('missing admin authentication remains an explicit watch gap',async()=>{
 const out={gaps:[]};const result=await attachQuotes(out,{withVault:async()=>{throw Error('SECRET');}});
 assert.equal(result,null);assert.equal(out.general_price_watch.status,'unavailable');assert.ok(!JSON.stringify(out).includes('SECRET'));
});
