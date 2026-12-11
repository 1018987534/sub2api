// Protocol-only upstream identity/catalog discovery. Never persist a key or session.
import {SessionStore,getSession,http,SafeError} from '../daily-report/upstream.mjs';
import {pathToFileURL} from 'node:url';
import {resolve,join} from 'node:path';
import {homedir} from 'node:os';
import {writeFileSync,readFileSync} from 'node:fs';
const pick=(o,ks)=>Object.fromEntries(ks.filter(k=>o?.[k]!==undefined).map(k=>[k,o[k]]));
const payload=r=>r.data?.data??r.data;
export async function discover(config,{vault,call=http,store=new SessionStore()}={}){
  const {origin,account,key_name,group_name}=config;
  const {session,action}=await getSession({origin,account,adapter:'sub2api',vault,store,httpCall:call});
  const headers={Authorization:'Bearer '+session.access_token};
  const keys=[];let total=Infinity;
  for(let page=1;keys.length<total&&page<=100;page++){
    const data=payload(call(origin,'/api/v1/keys?page='+page+'&page_size=100',{headers}));
    if(!Array.isArray(data.items)||!Number.isInteger(data.total))throw new SafeError('KEY_LIST_SCHEMA_UNKNOWN');
    if(!data.items.length&&keys.length<data.total)throw new SafeError('KEY_PAGINATION_INCOMPLETE');
    keys.push(...data.items);total=data.total;
  }
  if(keys.length<total)throw new SafeError('KEY_PAGINATION_INCOMPLETE');
  const matches=keys.filter(k=>k.name===key_name&&(!group_name||k.group?.name===group_name));
  if(matches.length!==1)throw new SafeError('EXACT_KEY_MATCH_COUNT_'+matches.length);
  const key=matches[0];
  if(!key.key||key.key.includes('...')||key.key.includes('*'))throw new SafeError('FULL_KEY_NOT_AVAILABLE');
  const groups=payload(call(origin,'/api/v1/groups/available',{headers}));
  const group=(Array.isArray(groups)?groups:groups.items??[]).find(g=>g.id===key.group_id);
  if(!group||group.name!==group_name)throw new SafeError('GROUP_IDENTITY_MISMATCH');
  const models=payload(call(origin,'/v1/models',{headers:{Authorization:'Bearer '+key.key}}));
  const rows=Array.isArray(models)?models:models.data;
  if(!Array.isArray(rows))throw new SafeError('MODEL_DIRECTORY_SCHEMA_UNKNOWN');
  const safe={collected_at:new Date().toISOString(),origin,session_action:action,
    key:pick(key,['id','name','group_id','status','created_at','expires_at']),key_suffix:key.key.slice(-4),
    group,models:rows.map(m=>pick(m,['id','object','owned_by','supported_endpoint_types']))};
  return {safe,key:key.key,session,headers};
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
  try{
    const config=JSON.parse(readFileSync(0,'utf8'));
    const root=process.env.CODEX_SKILLS_ROOT??join(homedir(),'.agents/skills');
    const vault=await import(pathToFileURL(join(root,'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
    const {safe}=await discover(config,{vault});
    if(process.argv[2])writeFileSync(process.argv[2],JSON.stringify(safe,null,2)+'\n',{mode:0o600});
    process.stdout.write(JSON.stringify(safe,null,2)+'\n');
  }catch(e){process.stderr.write(JSON.stringify({status:'failed',reason:e instanceof SafeError?e.message:'DISCOVERY_FAILED'})+'\n');process.exitCode=2;}
}
