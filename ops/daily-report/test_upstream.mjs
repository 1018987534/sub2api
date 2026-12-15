import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtempSync,readFileSync,writeFileSync,chmodSync,rmSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {SessionStore,SafeError,getSession,readSub2,normalizeSub2,originOf,collectProviders} from './upstream.mjs';
import {createCipheriv,publicEncrypt,createPublicKey,randomBytes,constants} from 'node:crypto';
import {createHandoff,importHandoff} from './session-handoff.mjs';
const host='https://billing.example',account='owner@example.com';
function fixture(){const dir=mkdtempSync(join(tmpdir(),'upstream-session-'));return{store:new SessionStore(dir),close:()=>rmSync(dir,{recursive:true})};}
test('encrypted sessions are isolated by origin, account and adapter; tampering fails closed',()=>{
  const f=fixture();try{
    const id=f.store.identity(host,account,'sub2api');f.store.write(id,{access_token:'SENSITIVE_TEST_VALUE'});
    assert.equal(readFileSync(f.store.path(id)).includes(Buffer.from('SENSITIVE_TEST_VALUE')),false);
    assert.equal(f.store.read(id).access_token,'SENSITIVE_TEST_VALUE');
    assert.equal(f.store.read(f.store.identity(host,'another','sub2api')),null);
    const raw=readFileSync(f.store.path(id));raw[30]^=1;writeFileSync(f.store.path(id),raw);
    assert.throws(()=>f.store.read(id),/SESSION_CORRUPT/);
  }finally{f.close();}
});
test('insecure private directory permissions and parallel refresh are refused',()=>{
  const f=fixture();try{
    const id=f.store.identity(host,account,'sub2api'),release=f.store.lock(id);
    assert.throws(()=>f.store.lock(id),/SESSION_BUSY/);release();
    chmodSync(f.store.root,0o755);assert.throws(()=>new SessionStore(f.store.root),/PRIVATE_DIRECTORY_PERMISSIONS/);
  }finally{f.close();}
});
test('valid session verifies exact identity without vault lookup',async()=>{
  const f=fixture();try{
    f.store.write(f.store.identity(host,account,'sub2api'),{access_token:'valid'});
    const r=await getSession({origin:host,account,adapter:'sub2api',store:f.store,vault:{withWebsiteLogin(){throw Error('must not login');}},httpCall:()=>({data:{data:{email:account}}})});
    assert.equal(r.action,'reused');
  }finally{f.close();}
});
test('expired session refreshes then validates identity before saving',async()=>{
  const f=fixture();let calls=0;try{
    f.store.write(f.store.identity(host,account,'sub2api'),{access_token:'old',refresh_token:'refresh',expires_at:'2000-01-01T00:00:00Z'});
    const r=await getSession({origin:host,account,adapter:'sub2api',store:f.store,vault:{},httpCall:(_origin,path)=>{
      calls++;if(calls===1)throw new SafeError('AUTH_EXPIRED');
      return{data:{data:path.endsWith('/refresh')?{access_token:'new',expires_in:3600}:{email:account}}};
    }});
    assert.equal(r.action,'refreshed');assert.equal(calls,3);
    assert.equal(f.store.read(f.store.identity(host,account,'sub2api')).access_token,'new');
    assert.ok(new Date(r.session.expires_at)>new Date());assert.ok(r.session.verified_at);
  }finally{f.close();}
});
test('rejected refresh falls back to one exact login and preserves safe diagnosis',async()=>{
  const f=fixture();let logins=0;try{
    f.store.write(f.store.identity(host,account,'sub2api'),{access_token:'old',refresh_token:'rejected'});
    const r=await getSession({origin:host,account,adapter:'sub2api',store:f.store,loginHints:{captcha_configured:true,agreement_configured:true},
      vault:{async withWebsiteLogin(_url,cb){logins++;await cb({username:account,password:'fixture-password'});return{usable:true,matches:1}}},
      httpCall:(_origin,path,options)=>{
        if(path.endsWith('/refresh')||options?.headers?.Authorization==='Bearer old')throw new SafeError('AUTH_EXPIRED');
        return{data:{data:path.endsWith('/login')?{access_token:'new'}:{email:account}}};
      }});
    assert.equal(logins,1);assert.equal(r.action,'logged_in');assert.equal(r.auth_state.refresh,'rejected');
    assert.equal(JSON.stringify(r.auth_state).includes('fixture-password'),false);
  }finally{f.close()}
});
test('an actual challenge stops login once and keeps the previous encrypted cache',async()=>{
  const f=fixture();let logins=0;try{
    const id=f.store.identity(host,account,'sub2api');f.store.write(id,{access_token:'old',refresh_token:'rejected'});
    await assert.rejects(getSession({origin:host,account,adapter:'sub2api',store:f.store,
      vault:{async withWebsiteLogin(_url,cb){logins++;await cb({username:account,password:'fixture-password'})}},
      httpCall:(_origin,path)=>{throw new SafeError(path.endsWith('/login')?'HUMAN_AUTH_REQUIRED':'AUTH_EXPIRED')}}),e=>{
      assert.equal(e.auth_state.refresh,'rejected');assert.equal(e.auth_state.login,'challenge_or_refusal');return e.message==='HUMAN_AUTH_REQUIRED';
    });assert.equal(logins,1);assert.equal(f.store.read(id).access_token,'old');
  }finally{f.close()}
});
test('one collector recovers all sessions before the first bill despite public login hints',async()=>{
  const f=fixture(),origins=[host,'https://second.example'];let logins=0;try{
    const vault={async withVault(cb){return cb(()=>[{type:1,login:{username:account,password:'fixture-password',uris:origins.map(uri=>({uri}))}}])},
      async withWebsiteLogin(_url,cb){logins++;await cb({username:account,password:'fixture-password'});return{usable:true,matches:1}}};
    const result=await collectProviders({providers:origins.map(origin=>({origin})),start:'2026-12-10T00:00:00+08:00',end:'2026-12-10T20:00:00+08:00'},
      {store:f.store,vault,call:(_origin,path)=>{
        if(path.includes('/settings/public'))return{data:{code:0,data:{turnstile_enabled:true,login_agreement_enabled:true}}};
        if(path.endsWith('/auth/login'))return{data:{data:{access_token:'fixture-token'}}};
        if(path.endsWith('/auth/me'))return{data:{data:{email:account}}};
        assert.equal(logins,2,'all sources must be authenticated before billing');
        return{data:{data:path.includes('/usage?')?{items:[],total:0}:[]}};
      }});
    assert.deepEqual(result.providers.map(x=>x.status),['collected','collected']);
  }finally{f.close()}
});
test('encrypted same-device managed-browser handoff validates origin, vault identity, server identity and authenticated encryption',async()=>{
  const f=fixture();try{
    const handoff=createHandoff(host,f.store),key=randomBytes(32),iv=randomBytes(12);
    const cipher=createCipheriv('aes-256-gcm',key,iv);cipher.setAAD(Buffer.from(host));
    const raw=Buffer.concat([cipher.update(JSON.stringify({origin:host,account,adapter:'sub2api',access_token:'fixture-token',expires_at:Date.now()+3600000})),cipher.final(),cipher.getAuthTag()]);
    const packet={origin:host,version:1,status:'ENCRYPTED_FOR_DEVICE',iv:iv.toString('base64'),ciphertext:raw.toString('base64'),
      wrapped_key:publicEncrypt({key:createPublicKey({key:handoff.public_key,format:'jwk'}),oaepHash:'sha256',padding:constants.RSA_PKCS1_OAEP_PADDING},key).toString('base64')};
    const options={origin:host,privateKeyPath:handoff.private_key_path,store:f.store,
      vault:{async withVault(cb){return cb(()=>[{type:1,login:{username:account,uris:[{uri:host}]}}])}},call:()=>({data:{data:{email:account}}})};
    const result=await importHandoff(packet,options);assert.equal(result.encrypted_readback,true);
    assert.equal(JSON.stringify(result).includes('fixture-token'),false);
    await assert.rejects(importHandoff(packet,{...options,origin:'https://wrong.example'}),/ORIGIN_OR_SCHEMA/);
    await assert.rejects(importHandoff(packet,{...options,accountRef:'wrong-account'}),/ACCOUNT_MISMATCH/);
    await assert.rejects(importHandoff(packet,{...options,call:()=>({data:{data:{email:'other'}}})}),/IDENTITY_MISMATCH/);
    raw[0]^=1;await assert.rejects(importHandoff({...packet,ciphertext:raw.toString('base64')},options),/DECRYPT_FAILED/);
    assert.equal(f.store.read(f.store.identity(host,account,'sub2api')).access_token,'fixture-token');
  }finally{f.close()}
});
test('missing session logs in once through exact vault callback; identity mismatch cannot replace it',async()=>{
  const f=fixture();let calls=0;try{
    const vault={async withWebsiteLogin(_url,callback,options){assert.equal(options.account,account);calls++;await callback({username:account,password:'test-secret'});return{usable:true,matches:1};}};
    const r=await getSession({origin:host,account,adapter:'sub2api',store:f.store,vault,httpCall:(_origin,path)=>({data:{data:path.endsWith('/login')?{access_token:'new'}:{email:account}}})});
    assert.equal(r.action,'logged_in');assert.equal(calls,1);
    await assert.rejects(getSession({origin:host,account,adapter:'sub2api',store:f.store,vault,httpCall:()=>({data:{data:{email:'wrong'}}})}),/IDENTITY_MISMATCH/);
    assert.equal(calls,1);
  }finally{f.close();}
});
test('ascending pagination handles concurrent appends, filters cutoff, and redacts nested secrets',()=>{
  const start='2026-12-09T00:00:00+08:00',end='2026-12-10T20:00:00+08:00';let page=0;
  const r=readSub2(host,{access_token:'x'},start,end,(_origin,path)=>{
    if(path.startsWith('/api/v1/groups'))return{data:{data:[]}};
    assert.equal(new URL(host+path).searchParams.get('sort_order'),'asc');page++;
    return{data:{data:{total:page===1?2:3,items:page===1?[{id:1,created_at:start,actual_cost:'0.1',api_key:{key:'secret'}}]:[{id:2,created_at:'2026-12-10T18:00:00+08:00'},{id:3,created_at:'2026-12-10T20:01:00+08:00'}]}}};
  });
  assert.equal(r.rows.length,2);assert.equal(r.fetched_rows,3);assert.equal('api_key' in r.rows[0],false);
  assert.throws(()=>readSub2(host,{},start,end,()=>({data:{data:{total:2,items:[{id:1,created_at:start}]}}})),/BILLING_PAGE_OVERLAP/);
});
test('origin validation refuses credentials, downgrade, and plaintext leaks',()=>{
  assert.throws(()=>originOf('http://example.com'),/HTTPS/);
  assert.throws(()=>originOf('https://user:secret@example.com'),/HTTPS/);
  assert.deepEqual(normalizeSub2({id:1,authorization:'secret',api_key:{key:'secret'}}),{id:1});
});
test('human authentication gate never sends the saved password; existing sessions still reuse',async()=>{
  const f=fixture();let sent=false;try{
    const args={origin:host,account,adapter:'sub2api',store:f.store,interactiveRequired:true,
      vault:{withWebsiteLogin(){sent=true;throw Error('must not submit');}},httpCall:()=>({data:{data:{email:account}}})};
    await assert.rejects(getSession(args),/HUMAN_AUTH_REQUIRED/);assert.equal(sent,false);
    f.store.write(f.store.identity(host,account,'sub2api'),{access_token:'existing'});
    assert.equal((await getSession(args)).action,'reused');
  }finally{f.close();}
});
test('one complete Shanghai day sends the same inclusive start/end date, never today',()=>{
  const start='2026-12-10T00:00:00+08:00',end='2026-12-11T00:00:00+08:00';
  const r=readSub2(host,{access_token:'x'},start,end,(_origin,path)=>{
    if(path.startsWith('/api/v1/groups'))return{data:{data:[]}};
    const q=new URL(host+path).searchParams;
    assert.equal(q.get('start_date'),'2026-12-10');assert.equal(q.get('end_date'),'2026-12-10');
    return{data:{data:{total:2,items:[{id:1,created_at:'2026-12-10T23:59:59+08:00'},{id:2,created_at:end}]}}};
  });
  assert.equal(r.rows.length,1);assert.equal(r.rows[0].id,1);
});
test('model provenance survives normalization without changing billed model or money',()=>{
  const row=normalizeSub2({id:1,model:'billed',requested_model:'requested',upstream_model:'sent',
    upstream_response_model:'billed',upstream_model_mismatch:true,model_mapping_chain:'requested→sent→billed',
    actual_cost:'1.2',total_cost:'0.6',rate_multiplier:'2',authorization:'PRIVATE',prompt:'PRIVATE'});
  assert.equal(row.model,'billed');assert.equal(row.upstream_model,'sent');
  assert.equal(row.upstream_response_model,'billed');assert.equal(row.actual_cost,'1.2');
  assert.equal(row.model_mapping_chain,'requested→sent→billed');assert(!JSON.stringify(row).includes('PRIVATE'));
});
