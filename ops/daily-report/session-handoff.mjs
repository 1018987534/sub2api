// Same-origin managed-browser recovery. Only public keys and encrypted envelopes cross the tool boundary.
import {createHash,createDecipheriv,privateDecrypt,generateKeyPairSync,constants} from 'node:crypto';
import {readFileSync,writeFileSync,mkdtempSync,statSync} from 'node:fs';
import {homedir} from 'node:os';
import {join,resolve} from 'node:path';
import {pathToFileURL} from 'node:url';
import {SessionStore,originOf,http,SafeError} from './upstream.mjs';

export function browserExpression(origin,publicKey){
  origin=originOf(origin);
  return '('+async function(origin,publicKey){
    if(location.origin!==origin)return{origin,status:'ORIGIN_MISMATCH'};
    const access=localStorage.getItem('auth_token'),refresh=localStorage.getItem('refresh_token');
    if(!access)return{origin,status:'NO_SESSION'};
    const response=await fetch('/api/v1/auth/me',{headers:{Authorization:'Bearer '+access}});
    if(!response.ok)return{origin,status:'VERIFY_REJECTED'};
    const body=await response.json(),me=body.data??body;
    const session={origin,adapter:'sub2api',account:me.email??me.username,access_token:access,refresh_token:refresh,
      expires_at:localStorage.getItem('token_expires_at'),verified_at:new Date().toISOString(),source:'authorized-live-managed-browser'};
    const key=await crypto.subtle.generateKey({name:'AES-GCM',length:256},true,['encrypt']);
    const iv=crypto.getRandomValues(new Uint8Array(12));
    const encrypted=await crypto.subtle.encrypt({name:'AES-GCM',iv,additionalData:new TextEncoder().encode(origin)},key,new TextEncoder().encode(JSON.stringify(session)));
    const pub=await crypto.subtle.importKey('jwk',publicKey,{name:'RSA-OAEP',hash:'SHA-256'},false,['encrypt']);
    const wrapped=await crypto.subtle.encrypt({name:'RSA-OAEP'},pub,await crypto.subtle.exportKey('raw',key));
    const base64=x=>btoa(String.fromCharCode(...new Uint8Array(x)));
    return{origin,status:'ENCRYPTED_FOR_DEVICE',version:1,wrapped_key:base64(wrapped),iv:base64(iv),ciphertext:base64(encrypted)};
  }.toString()+')('+JSON.stringify(origin)+','+JSON.stringify(publicKey)+')';
}

export function createHandoff(origin,store=new SessionStore()){
  origin=originOf(origin);
  const directory=mkdtempSync(join(store.root,'managed-handoff-'));
  const pair=generateKeyPairSync('rsa',{modulusLength:2048});
  const privateKeyPath=join(directory,'private.pem');
  writeFileSync(privateKeyPath,pair.privateKey.export({type:'pkcs8',format:'pem'}),{mode:0o600,flag:'wx'});
  const publicKey=pair.publicKey.export({format:'jwk'});
  return{origin,private_key_path:privateKeyPath,public_key:publicKey,browser_expression:browserExpression(origin,publicKey)};
}

export async function importHandoff(envelope,{origin,accountRef,privateKeyPath,vault,store=new SessionStore(),call=http}){
  origin=originOf(origin);
  if(envelope?.origin!==origin||envelope.version!==1||envelope.status!=='ENCRYPTED_FOR_DEVICE')throw new SafeError('HANDOFF_ORIGIN_OR_SCHEMA_MISMATCH');
  const info=statSync(privateKeyPath);
  if((info.mode&0o077)!==0||info.uid!==process.getuid())throw new SafeError('HANDOFF_KEY_PERMISSIONS');
  let session;
  try{
    const key=privateDecrypt({key:readFileSync(privateKeyPath),oaepHash:'sha256',padding:constants.RSA_PKCS1_OAEP_PADDING},Buffer.from(envelope.wrapped_key,'base64'));
    const raw=Buffer.from(envelope.ciphertext,'base64'),iv=Buffer.from(envelope.iv,'base64');
    if(key.length!==32||iv.length!==12||raw.length<17)throw Error();
    const decoder=createDecipheriv('aes-256-gcm',key,iv);decoder.setAAD(Buffer.from(origin));decoder.setAuthTag(raw.subarray(-16));
    session=JSON.parse(Buffer.concat([decoder.update(raw.subarray(0,-16)),decoder.final()]).toString());
  }catch{throw new SafeError('HANDOFF_DECRYPT_FAILED');}
  if(session.origin!==origin||session.adapter!=='sub2api'||!session.account||!session.access_token)throw new SafeError('HANDOFF_IDENTITY_REQUIRED');
  const ref=createHash('sha256').update(origin+':'+session.account).digest('hex').slice(0,16);
  if(accountRef&&accountRef!==ref)throw new SafeError('HANDOFF_ACCOUNT_MISMATCH');
  const approved=await vault.withVault(json=>json('Verify exact recovery identity',['list','items','--url',origin]).some(x=>
    x.type===1&&!x.deletedDate&&x.login?.username===session.account&&x.login?.uris?.some(u=>{try{return originOf(u.uri)===origin}catch{return false}})),
    {scope:{kind:'login',origin,account:session.account}});
  if(!approved)throw new SafeError('EXACT_ACCOUNT_CREDENTIAL_MISSING');
  const meResponse=call(origin,'/api/v1/auth/me',{headers:{Authorization:'Bearer '+session.access_token}});
  const me=meResponse.data?.data??meResponse.data;
  if(![me?.email,me?.username].some(x=>String(x??'').toLowerCase()===session.account.toLowerCase()))throw new SafeError('IDENTITY_MISMATCH');
  const id=store.identity(origin,session.account,'sub2api'),release=store.lock(id);
  try{
    const previous=store.read(id);
    let expiry=Number(session.expires_at);
    if(!Number.isFinite(expiry)||expiry<=0){
      try{expiry=Number(JSON.parse(Buffer.from(session.access_token.split('.')[1],'base64url')).exp)*1000}catch{expiry=0}
    }
    const saved={access_token:session.access_token,refresh_token:session.refresh_token,verified_at:new Date().toISOString(),source:'authorized-live-managed-browser'};
    if(expiry>0)saved.expires_at=new Date(expiry<1e12?expiry*1000:expiry).toISOString();
    store.write(id,saved);
    if(store.read(id)?.access_token!==saved.access_token)throw new SafeError('SESSION_READBACK_FAILED');
    return{origin,account_ref:ref,restored:true,independent_me_valid:true,encrypted_readback:true,
      refresh_changed_since_saved:Boolean(previous?.refresh_token&&previous.refresh_token!==saved.refresh_token)};
  }finally{release();}
}

if(process.argv[1]&&import.meta.url===pathToFileURL(resolve(process.argv[1])).href){
  try{
    const [command,...args]=process.argv.slice(2),option=name=>args[args.indexOf(name)+1];
    if(!args.includes('--origin'))throw new SafeError('EXACT_ORIGIN_REQUIRED');
    const origin=originOf(option('--origin'));let result;
    if(command==='create')result=createHandoff(origin);
    else if(command==='import'){
      if(!args.includes('--private-key'))throw new SafeError('HANDOFF_KEY_REQUIRED');
      const skills=process.env.CODEX_SKILLS_ROOT??join(homedir(),'.agents/skills');
      const vault=await import(pathToFileURL(join(skills,'pwd-xiaofanqie-login/scripts/website-login.mjs')));
      result=await importHandoff(JSON.parse(readFileSync(0,'utf8')),{origin,accountRef:args.includes('--account-ref')?option('--account-ref'):undefined,privateKeyPath:option('--private-key'),vault});
    }else throw new SafeError('USE_CREATE_OR_IMPORT');
    process.stdout.write(JSON.stringify(result)+'\n');
  }catch(e){process.stderr.write(JSON.stringify({status:'failed',reason:e instanceof SafeError?e.message:'SESSION_HANDOFF_FAILED'})+'\n');process.exitCode=2;}
}
