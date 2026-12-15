// Optional one-time import from the same site's authorized same-device managed-browser login. Read stdin only.
// Input: {origin,account,access_token,refresh_token?,expires_in?}. Never pass secrets in argv.
import {readFileSync} from 'node:fs';
import {SessionStore,originOf,http,SafeError} from './upstream.mjs';
try{
  const input=JSON.parse(readFileSync(0,'utf8')),origin=originOf(input.origin);
  if(!input.account||!input.access_token)throw new SafeError('EXACT_IDENTITY_AND_SESSION_REQUIRED');
  const r=http(origin,'/api/v1/auth/me',{headers:{Authorization:'Bearer '+input.access_token}});
  const me=r.data.data;
  if(![me?.email,me?.username].some(x=>x&&x.toLowerCase()===input.account.toLowerCase()))throw new SafeError('IDENTITY_MISMATCH');
  const store=new SessionStore(),id=store.identity(origin,input.account,'sub2api'),release=store.lock(id);
  try{
    store.write(id,{access_token:input.access_token,refresh_token:input.refresh_token,expires_in:input.expires_in,
      verified_at:new Date().toISOString(),source:'same-origin-authorized-session'});
    if(store.read(id)?.access_token!==input.access_token)throw new SafeError('SESSION_READBACK_FAILED');
  }finally{release();}
  process.stdout.write(JSON.stringify({verified:true,origin,stored:'device-private-encrypted'}));
}catch(e){process.stderr.write(JSON.stringify({verified:false,reason:e instanceof SafeError?e.message:'SESSION_IMPORT_FAILED'}));process.exitCode=2;}
