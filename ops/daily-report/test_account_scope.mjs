import test from 'node:test';import assert from 'node:assert/strict';
import {readAccountScope} from './account_scope.mjs';
const vault={withVault:async cb=>cb(()=>({name:'小红豆 · 正式站管理 API',login:{username:'admin-api-key',password:'TEST_SECRET',uris:[{uri:'https://xiaohondou.com'}]}}))};
test('current scope uses production flags and exact bindings without exporting credentials',async()=>{
 const seen=[];const r=await readAccountScope(vault,(_o,path)=>{seen.push(path);return path.includes('/groups/')?{data:[{id:1,name:'g',status:'inactive',credentials:'NEVER_EXPORT'}]}:{data:{total:1,items:[{id:9,status:'active',schedulable:false,group_ids:[1],credentials:{key:'NEVER_EXPORT'}}]}};});
 assert.equal(r.source,'production_admin_api');assert.equal(r.accounts[0].schedulable,false);assert.deepEqual(r.accounts[0].group_ids,[1]);
 assert.ok(seen.some(p=>p.endsWith('/groups/all?include_inactive=true')));assert.ok(!JSON.stringify(r).includes('NEVER_EXPORT'));assert.ok(!JSON.stringify(r).includes('TEST_SECRET'));
});
test('an incomplete current-account page cannot become an empty healthy scope',async()=>{
 await assert.rejects(readAccountScope(vault,(_o,path)=>path.includes('/groups/')?{data:[]}:{data:{total:2,items:[]}}),/LOCAL_ACCOUNT_PAGE_INCOMPLETE/);
});
