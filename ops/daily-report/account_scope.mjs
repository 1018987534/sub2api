// Read-only current account and group metadata; never export credentials.
import {http,SafeError} from './upstream.mjs';
import {pathToFileURL} from 'node:url';
import {resolve,join} from 'node:path';
import {homedir} from 'node:os';
export async function readAccountScope(vault,call=http){
 const origin='https://xiaohondou.com';let result;
 await vault.withVault(async json=>{
  const item=json('Read production account scheduling scope',['get','item','a65d87d9-7377-4924-8412-6f7ac9cc1e2a']);
  if(item.name!=='小红豆 · 正式站管理 API'||item.login?.username!=='admin-api-key'||!item.login?.uris?.some(u=>new URL(u.uri).origin===origin))throw new SafeError('LOCAL_ADMIN_IDENTITY_MISMATCH');
  const headers={'x-api-key':item.login.password},read=p=>{const r=call(origin,'/api/v1/admin'+p,{headers});return r.data?.data??r.data;};
  const raw=read('/groups/all?include_inactive=true');if(!Array.isArray(raw))throw new SafeError('LOCAL_GROUP_SCHEMA');
  const groups=raw.map(g=>({id:g.id,name:g.name,status:g.status,deleted_at:g.deleted_at??null})),accounts=[];
  for(let page=1;page<=100;page++){
   const d=read('/accounts?page='+page+'&page_size=100');if(!Array.isArray(d.items)||!Number.isSafeInteger(d.total))throw new SafeError('LOCAL_ACCOUNT_SCHEMA');
   for(const a of d.items){
    const fields=['id','status','schedulable','deleted_at','auto_pause_on_expired','expires_at','rate_limit_reset_at','overload_until','temp_unschedulable_until','updated_at'];
    accounts.push({...Object.fromEntries(fields.filter(k=>Object.hasOwn(a,k)).map(k=>[k,a[k]])),group_ids:a.group_ids??a.groups?.map(g=>g.id)??[]});
   }
   if(accounts.length>=d.total)break;if(!d.items.length||page===100)throw new SafeError('LOCAL_ACCOUNT_PAGE_INCOMPLETE');
  }
  result={source:'production_admin_api',observed_at:new Date().toISOString(),groups,accounts};
 },{scope:{kind:'login',origin}});
 return result;
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
 try{const vault=await import(pathToFileURL(join(process.env.CODEX_SKILLS_ROOT??join(homedir(),'.agents/skills'),'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);console.log(JSON.stringify(await readAccountScope(vault)));}
 catch(e){console.error(JSON.stringify({status:'failed',reason:e instanceof SafeError?e.message:'ACCOUNT_SCOPE_READ_FAILED'}));process.exitCode=2;}
}
