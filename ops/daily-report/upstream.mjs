// Read-only supplier billing; secrets remain in vault callbacks and encrypted device storage.
import {spawnSync} from 'node:child_process';
import {createCipheriv,createDecipheriv,randomBytes,createHash} from 'node:crypto';
import {mkdirSync,readFileSync,writeFileSync,appendFileSync,renameSync,statSync,existsSync,rmSync} from 'node:fs';
import {homedir} from 'node:os';
import {join,resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
const NL=String.fromCharCode(10), CR=String.fromCharCode(13);
export class SafeError extends Error {}
export function originOf(value) {
  const u=new URL(value);
  if(u.protocol!=='https:'||u.username||u.password) throw new SafeError('HTTPS_ORIGIN_REQUIRED');
  return u.origin;
}
export class SessionStore {
  constructor(root=join(homedir(),'.local/share/sub2api-billing-audit')) {
    this.root=root;mkdirSync(root,{recursive:true,mode:0o700});
    if((statSync(root).mode&0o077)!==0||statSync(root).uid!==process.getuid()) throw new SafeError('PRIVATE_DIRECTORY_PERMISSIONS');
    const keyFile=join(root,'device-key');
    if(!existsSync(keyFile)) {
      try{writeFileSync(keyFile,randomBytes(32),{mode:0o600,flag:'wx'});}catch(e){if(e.code!=='EEXIST')throw new SafeError('PRIVATE_KEY_WRITE_FAILED');}
    }
    if((statSync(keyFile).mode&0o077)!==0) throw new SafeError('PRIVATE_KEY_PERMISSIONS');
    this.key=readFileSync(keyFile);if(this.key.length!==32)throw new SafeError('PRIVATE_KEY_INVALID');
  }
  identity(origin,account,adapter){return JSON.stringify({origin:originOf(origin),account,adapter,environment:'production'});}
  path(identity){return join(this.root,createHash('sha256').update(identity).digest('hex')+'.session');}
  read(identity){
    const p=this.path(identity);if(!existsSync(p))return null;
    if((statSync(p).mode&0o077)!==0)throw new SafeError('SESSION_PERMISSIONS');
    try{
      const b=readFileSync(p),d=createDecipheriv('aes-256-gcm',this.key,b.subarray(0,12));
      d.setAAD(Buffer.from(identity));d.setAuthTag(b.subarray(12,28));
      return JSON.parse(Buffer.concat([d.update(b.subarray(28)),d.final()]).toString());
    }catch{throw new SafeError('SESSION_CORRUPT');}
  }
  write(identity,data){
    const iv=randomBytes(12),c=createCipheriv('aes-256-gcm',this.key,iv);c.setAAD(Buffer.from(identity));
    const encrypted=Buffer.concat([c.update(JSON.stringify(data)),c.final()]);
    const p=this.path(identity),temp=p+'.'+randomBytes(8).toString('hex');
    writeFileSync(temp,Buffer.concat([iv,c.getAuthTag(),encrypted]),{mode:0o600,flag:'wx'});renameSync(temp,p);
  }
  lock(identity){
    const p=this.path(identity)+'.lock';
    if(existsSync(p)){
      let stale=false;
      try{const owner=JSON.parse(readFileSync(join(p,'owner.json'),'utf8'));try{process.kill(owner.pid,0);}catch(e){if(e.code==='ESRCH')stale=true;}}
      catch{stale=Date.now()-statSync(p).mtimeMs>120000;}
      if(stale){
        const quarantine=p+'.stale-'+randomBytes(8).toString('hex');
        try{renameSync(p,quarantine);rmSync(quarantine,{recursive:true});}catch{}
      }
    }
    try{mkdirSync(p,{mode:0o700});writeFileSync(join(p,'owner.json'),JSON.stringify({pid:process.pid}),{mode:0o600});}
    catch{throw new SafeError('SESSION_BUSY');}
    return()=>rmSync(p,{recursive:true});
  }
}
export function nonJsonErrorCode(status,headers,body){
  if(status!==403)return 'NOT_JSON_API';
  if(/cloudflare/i.test(headers+' '+body)&&/sorry,?\s*you have been blocked/i.test(body))return 'CLOUDFLARE_ACCESS_BLOCKED';
  if(/cf-mitigated:\s*challenge/i.test(headers))return 'HUMAN_AUTH_REQUIRED';
  return 'HUMAN_AUTH_OR_FORBIDDEN';
}
export function http(origin,path,{method='GET',body,headers={}}={}){
  if(!path.startsWith('/')||path.startsWith('//'))throw new SafeError('INVALID_API_PATH');
  const config=['url = '+JSON.stringify(originOf(origin)+path),'silent','show-error','include','compressed',
    'connect-timeout = 8','max-time = 25','request = '+JSON.stringify(method),
    'write-out = '+JSON.stringify(String.fromCharCode(92)+'n%{http_code}')];
  for(const [k,v] of Object.entries(headers)){
    if((k+v).includes(NL)||(k+v).includes(CR))throw new SafeError('INVALID_HTTP_HEADER');
    config.push('header = '+JSON.stringify(k+': '+v));
  }
  if(body!==undefined){config.push('header = "Content-Type: application/json"');config.push('data = '+JSON.stringify(JSON.stringify(body)));}
  const r=spawnSync('curl',['--config','-'],{input:config.join(NL),encoding:'utf8',timeout:30000,maxBuffer:64*1024*1024});
  if(r.status!==0)throw new SafeError('NETWORK_UNAVAILABLE');
  const pos=r.stdout.lastIndexOf(NL),status=Number(r.stdout.slice(pos+1));let raw=r.stdout.slice(0,pos),head='';
  while(raw.startsWith('HTTP/')){
    let sep=CR+NL+CR+NL,split=raw.indexOf(sep);if(split<0){sep=NL+NL;split=raw.indexOf(sep);}
    if(split<0)throw new SafeError('INVALID_HTTP_RESPONSE');head=raw.slice(0,split);raw=raw.slice(split+sep.length);
  }
  let data;try{data=JSON.parse(raw,(key,value,context)=>typeof value==='number'&&/cost|multiplier|quota_per_unit|balance/.test(key)?context.source:value);}catch{throw new SafeError(nonJsonErrorCode(status,head,raw));}
  const errorCode=String(data?.code??data?.error?.code??'');
  const authText=errorCode+' '+String(data?.message??data?.error?.message??'');
  if(/TURNSTILE|CAPTCHA|TOTP|2FA|TWO_FACTOR|验证码|人机/i.test(authText))throw new SafeError('HUMAN_AUTH_REQUIRED');
  if(status===401)throw new SafeError(path.endsWith('/login')?'CREDENTIAL_REJECTED':'AUTH_EXPIRED');if(status===403)throw new SafeError('HUMAN_AUTH_OR_FORBIDDEN');
  if(status<200||status>=300)throw new SafeError('HTTP_'+status);
  const cookies=head.split(NL).filter(x=>x.toLowerCase().startsWith('set-cookie:')).map(x=>x.slice(11).trim().split(';')[0]).join('; ');
  return{data,cookies};
}
const pick=(obj,keys)=>Object.fromEntries(keys.filter(k=>obj?.[k]!==undefined).map(k=>[k,obj[k]]));
const rowKeys='id request_id created_at model requested_model upstream_model upstream_response_model upstream_model_mismatch model_mapping_chain service_tier input_tokens output_tokens cache_creation_tokens cache_read_tokens input_cost output_cost cache_creation_cost cache_read_cost total_cost actual_cost rate_multiplier group_id api_key_id long_context_billing_applied billing_mode billing_type image_count status_code'.split(' ');
export function normalizeSub2(row){return pick(row,rowKeys);}
function payload(reply){return reply.data?.data??reply.data;}
function authHeaders(adapter,s){return adapter==='sub2api'?{Authorization:'Bearer '+s.access_token}:{Cookie:s.cookie,'New-Api-User':String(s.user_id)};}
function identityMatches(me,account){return[me?.email,me?.username].filter(Boolean).some(v=>String(v).toLowerCase()===String(account).toLowerCase());}
async function exactVaultLogin(vault,origin,account,callback){
  const result=await vault.withWebsiteLogin(origin+'/login',callback,{account});
  if(result.usable||result.matches<=1||!vault.withVault)return result;
  // Same-origin duplicate categories may contain the very same credential.
  // Distinct passwords remain ambiguous; never pick the first record.
  return vault.withVault(async json=>{
    const rows=json('Resolve exact duplicate login',['list','items','--url',origin]).filter(x=>x.type===1&&!x.deletedDate&&
      x.login?.username===account&&x.login.uris?.some(v=>{try{return originOf(v.uri)===origin;}catch{return false;}}));
    const values=[...new Set(rows.map(x=>x.login.password).filter(Boolean))];
    if(values.length!==1)return{usable:false,matches:rows.length};
    await callback({username:account,password:values[0]});return{usable:true,matches:rows.length};
  },{scope:{kind:'login',origin,account}});
}
export async function getSession({origin,account,adapter,store,vault,httpCall=http,interactiveRequired=false,loginHints={},forceRefresh=false}){
  const id=store.identity(origin,account,adapter),release=store.lock(id);
  const state={cache:'missing',access:'missing',refresh:'not_attempted',login:'not_attempted',
    captcha_configured:Boolean(loginHints.captcha_configured),agreement_configured:Boolean(loginHints.agreement_configured)};
  try{
    let saved=store.read(id);
    const verify=s=>{
      const me=payload(httpCall(origin,adapter==='sub2api'?'/api/v1/auth/me':'/api/user/self/',{headers:authHeaders(adapter,s)}));
      if(!identityMatches(me,account))throw new SafeError('IDENTITY_MISMATCH');return me;
    };
    if(saved){
      state.cache='present';
      if(forceRefresh)state.access='expired';
      else{
        try{verify(saved);state.access='valid';return{session:saved,action:'reused',auth_state:state};}
        catch(e){state.access=e.message==='AUTH_EXPIRED'?'expired':'verification_failed';if(e.message!=='AUTH_EXPIRED')throw e;}
      }
      if(adapter==='sub2api'&&saved.refresh_token){
        state.refresh='attempted';
        try{
          const f=payload(httpCall(origin,'/api/v1/auth/refresh',{method:'POST',body:{refresh_token:saved.refresh_token}}));
          if(!f?.access_token)throw new SafeError('INVALID_REFRESH_RESPONSE');
          saved={...saved,...pick(f,['access_token','refresh_token','expires_in'])};verify(saved);
          saved.verified_at=new Date().toISOString();
          if(Number(f.expires_in)>0)saved.expires_at=new Date(Date.now()+Number(f.expires_in)*1000).toISOString();
          else delete saved.expires_at;
          store.write(id,saved);state.refresh='succeeded';state.access='valid';
          return{session:saved,action:'refreshed',auth_state:state};
        }catch(e){state.refresh=['AUTH_EXPIRED','HTTP_400','HTTP_404'].includes(e.message)?'rejected':'failed';
          if(!['AUTH_EXPIRED','HTTP_400','HTTP_404'].includes(e.message))throw e;}
      }else state.refresh='unavailable';
    }
    if(interactiveRequired){state.login='interactive_required';throw new SafeError('HUMAN_AUTH_REQUIRED');}
    let result;
    const found=await exactVaultLogin(vault,origin,account,async({username,password})=>{
      state.login='attempted';
      const reply=httpCall(origin,adapter==='sub2api'?'/api/v1/auth/login':'/api/user/login',{
        method:'POST',body:adapter==='sub2api'?{email:username,password}:{username,password}}),data=payload(reply);
      if(data?.require_2fa||data?.two_factor_required||data?.requires_2fa)throw new SafeError('HUMAN_AUTH_REQUIRED');
      const s=adapter==='sub2api'?pick(data,['access_token','refresh_token','expires_in']):{cookie:reply.cookies,user_id:data?.id};
      if(adapter==='sub2api'?!s.access_token:!s.cookie||!s.user_id)throw new SafeError('LOGIN_REJECTED_OR_HUMAN_AUTH');
      verify(s);s.verified_at=new Date().toISOString();
      if(s.expires_in)s.expires_at=new Date(Date.now()+Number(s.expires_in)*1000).toISOString();
      store.write(id,s);state.login='succeeded';state.access='valid';result={session:s,action:'logged_in',auth_state:state};
    });
    if(!found.usable||!result)throw new SafeError(found.matches>1?'CREDENTIAL_AMBIGUOUS':'CREDENTIAL_MISSING');
    return result;
  }catch(e){
    if(state.login==='attempted')state.login=['HUMAN_AUTH_REQUIRED','HUMAN_AUTH_OR_FORBIDDEN','LOGIN_REJECTED_OR_HUMAN_AUTH'].includes(e.message)?'challenge_or_refusal':'rejected';
    if(e instanceof SafeError)e.auth_state={...state};
    throw e;
  }finally{release();}
}
export function readSub2(origin,session,start,end,call=http){
  const rows=[],ids=new Set(),headers=authHeaders('sub2api',session);let expected=null,lastId=0;
  // The Sub2API end_date is inclusive; our reconciliation cutoff is exclusive.
  const endDay=new Intl.DateTimeFormat('en-CA',{timeZone:'Asia/Shanghai',year:'numeric',month:'2-digit',day:'2-digit'}).format(new Date(new Date(end).getTime()-1));
  for(let page=1;page<=10000;page++){
    const q=new URLSearchParams({page:String(page),page_size:'1000',timezone:'Asia/Shanghai',start_date:start.slice(0,10),end_date:endDay,sort_by:'id',sort_order:'asc'});
    const data=payload(call(origin,'/api/v1/usage?'+q,{headers}));
    if(!Array.isArray(data.items)||!Number.isSafeInteger(data.total)||data.total<0)throw new SafeError('BILLING_SCHEMA_UNKNOWN');
    if(expected===null)expected=data.total;if(data.total<expected)throw new SafeError('BILLING_REMOVED_DURING_PAGINATION');
    for(const row of data.items){
      if(ids.has(row.id))throw new SafeError('BILLING_PAGE_OVERLAP');
      if(row.id<=lastId)throw new SafeError('STABLE_ASCENDING_SORT_UNSUPPORTED');
      lastId=row.id;ids.add(row.id);rows.push(normalizeSub2(row));
    }
    if(rows.length>=data.total)break;
    if(!data.items.length||page===10000)throw new SafeError('BILLING_PAGINATION_INCOMPLETE');
  }
  let safeGroups=[],metadata_warning=null;
  try{
    const g=payload(call(origin,'/api/v1/groups/available',{headers}));
    safeGroups=(Array.isArray(g)?g:g?.items??[]).map(x=>pick(x,['id','name','rate_multiplier','free_openai_fast','description']));
  }catch{metadata_warning='GROUP_METADATA_UNAVAILABLE';}
  return{rows:rows.filter(r=>new Date(r.created_at)>=new Date(start)&&new Date(r.created_at)<new Date(end)),
    fetched_rows:rows.length,groups:safeGroups,metadata_warning,currency:'supplier_credits',balance_ledger_verified:false};
}
export function readNewApi(origin,session,start,end,status,call=http){
  const rows=[],ids=new Set(),headers=authHeaders('newapi',session);let total=null;
  for(let p=0;p<10000;p++){
    const q=new URLSearchParams({p:String(p),page_size:'100',type:'0',start_timestamp:String(Math.floor(new Date(start).getTime()/1000)),end_timestamp:String(Math.floor(new Date(end).getTime()/1000)-1)});
    const b=payload(call(origin,'/api/log/self/?'+q,{headers}));
    if(!Array.isArray(b.items)||!Number.isSafeInteger(b.total))throw new SafeError('BILLING_SCHEMA_UNKNOWN');
    if(total===null)total=b.total;if(total!==b.total)throw new SafeError('BILLING_CHANGED_DURING_PAGINATION');
    for(const r of b.items){
      if(ids.has(r.id))throw new SafeError('BILLING_PAGE_OVERLAP');ids.add(r.id);if(r.type!==2&&!r.quota)continue;
      let o={};try{o=JSON.parse(r.other??'{}');}catch{}
      rows.push({id:r.id,request_id:r.request_id??o.request_id,created_at:new Date(r.created_at*1000).toISOString(),model:r.model_name,
        input_tokens:r.prompt_tokens,output_tokens:r.completion_tokens,actual_cost:String(r.quota??0),quota:r.quota,
        billing_mode:'quota',type:r.type,token_id:r.token_id,service_tier:o.service_tier,group:r.group});
    }
    if(ids.size===total)break;if(!b.items.length||ids.size>total||p===9999)throw new SafeError('BILLING_PAGINATION_INCOMPLETE');
  }
  return{rows:rows.filter(r=>new Date(r.created_at)>=new Date(start)&&new Date(r.created_at)<new Date(end)),fetched_rows:ids.size,
    groups:[],currency:'quota_units',balance_ledger_verified:false,quota_per_unit:status?.quota_per_unit??null};
}
async function accountsFor(vault,origin){
  return vault.withVault(json=>{
    const items=json('Find exact upstream logins',['list','items','--url',origin]);
    return[...new Set(items.filter(x=>x.type===1&&!x.deletedDate&&x.login?.password&&x.login?.uris?.some(v=>{
      try{return originOf(v.uri)===origin;}catch{return false;}
    })).map(x=>x.login.username).filter(Boolean))].sort();
  },{scope:{kind:'login',origin}});
}
export async function collectProviders(input,{vault,store=new SessionStore(),call=http,progress=()=>{},checkpoint=()=>{}}){
  const results=[],plans=[];
  // Finish session recovery for every source before downloading any missing bills.
  for(const provider of input.providers){
    let origin,adapter,status,loginHints={};
    try{
      origin=originOf(provider.origin);
      // Fixed-window bills already collected survive unavailable live discovery.
      const specified=input.login_accounts?.[origin];
      const specifiedRef=specified?createHash('sha256').update(origin+':'+specified).digest('hex').slice(0,16):null;
      for(const cached of input.resume??[]){
        if(cached.origin!==origin||cached.status!=='collected'||(specifiedRef&&cached.account_ref!==specifiedRef))continue;
        if(!results.some(x=>x.origin===origin&&x.account_ref===cached.account_ref))results.push({...cached,session_action:'cached_bills'});
      }
      try{const b=call(origin,'/api/v1/settings/public').data;if(b.code===0&&b.data){adapter='sub2api';
        loginHints={captcha_configured:Boolean(b.data.turnstile_enabled||b.data.tencent_captcha_enabled||b.data.aliyun_captcha_enabled),
          agreement_configured:Boolean(b.data.login_agreement_enabled)};}}
      catch(e){if(e.message==='NETWORK_UNAVAILABLE')throw e;}
      if(!adapter){const b=call(origin,'/api/status').data;if(b.success===true&&b.data){adapter='newapi';status=b.data;}}
      if(!adapter)throw new SafeError('UNSUPPORTED_BILLING_API');
      let accounts=await accountsFor(vault,origin);if(!accounts.length)throw new SafeError('CREDENTIAL_MISSING');
      if(specified){if(!accounts.includes(specified))throw new SafeError('EXACT_ACCOUNT_CREDENTIAL_MISSING');accounts=[specified];}
      else if(accounts.length>1&&!input.enumerate_exact_vault_accounts)throw new SafeError('CREDENTIAL_ACCOUNT_AMBIGUOUS');
      for(const account of accounts){
        const ref=createHash('sha256').update(origin+':'+account).digest('hex').slice(0,16);
        const cached=input.resume?.find(x=>x.origin===origin&&x.account_ref===ref&&x.status==='collected');
        if(cached)continue;
        try{
          // Public configuration is a hint, not evidence of an actual challenge.
          // A normal login is attempted once; an actual challenge/refusal stops it.
          const{session,action,auth_state}=await getSession({origin,account,adapter,store,vault,httpCall:call,loginHints});
          const index=results.length;
          results.push({...provider,adapter,account_ref:ref,status:'session_ready',session_action:action,auth_state,rows:[]});
          plans.push({index,origin,adapter,session,status,account,loginHints});
        }catch(e){results.push({...provider,adapter,account_ref:ref,status:'unverified',reason:e instanceof SafeError?e.message:'CREDENTIAL_FLOW_FAILED',auth_state:e.auth_state??null,rows:[]});}
      }
    }catch(e){results.push({...provider,status:'unverified',reason:e instanceof SafeError?e.message:'CREDENTIAL_FLOW_FAILED',rows:[]});}
    progress({origin:provider.origin,phase:'sessions',status:results.filter(x=>x.origin===provider.origin).map(x=>x.status)});
  }
  for(const provider of input.providers){
    for(const plan of plans.filter(x=>x.origin===provider.origin)){
      const {index,origin,adapter,status,account,loginHints}=plan;
      let {session}=plan;
      const readBills=()=>adapter==='sub2api'?readSub2(origin,session,input.start,input.end,call):readNewApi(origin,session,input.start,input.end,status,call);
      try{
        let bill;
        try{bill=readBills();}
        catch(e){
          if(e.message!=='AUTH_EXPIRED')throw e;
          // Access may expire after the all-source session preflight or mid-page.
          // Renew once, verify the same identity, then restart this window cleanly.
          const recovered=await getSession({origin,account,adapter,store,vault,httpCall:call,loginHints,forceRefresh:true});
          session=recovered.session;
          results[index]={...results[index],session_action:recovered.action,auth_state:{...recovered.auth_state,billing:'retried_after_expiry'}};
          bill=readBills();
        }
        results[index]={...results[index],status:'collected',...bill};
      }catch(e){
        let auth_state=e.auth_state??results[index].auth_state;
        if(e.message==='AUTH_EXPIRED')auth_state={...auth_state,access:'expired'};
        results[index]={...results[index],status:'unverified',reason:e instanceof SafeError?e.message:'BILLING_COLLECTION_FAILED',auth_state,rows:[]};
      }
    }
    checkpoint(results.filter(x=>x.origin===provider.origin));
    progress({origin:provider.origin,phase:'bills',status:results.filter(x=>x.origin===provider.origin).map(x=>x.status),bill_rows:results.filter(x=>x.origin===provider.origin).reduce((n,x)=>n+x.rows.length,0)});
  }
  return{version:1,start:input.start,end:input.end,collected_at:new Date().toISOString(),providers:results};
}
if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
  try{
    const input=JSON.parse(readFileSync(0,'utf8')),skill=resolve(process.env.CODEX_SKILLS_ROOT??join(homedir(),'.agents/skills'));
    const vault=await import(pathToFileURL(join(skill,'pwd-xiaofanqie-login/scripts/website-login.mjs')).href);
    const checkpoint=process.argv[2];
    const data=await collectProviders(input,{vault,progress:row=>process.stderr.write(JSON.stringify(row)+NL),
      checkpoint:rows=>{if(checkpoint)appendFileSync(checkpoint,JSON.stringify({providers:rows})+NL,{mode:0o600});}});
    process.stdout.write(JSON.stringify(data));
  }catch(e){process.stderr.write(JSON.stringify({status:'failed',reason:e instanceof SafeError?e.message:'UPSTREAM_COLLECTION_FAILED'})+NL);process.exitCode=2;}
}
