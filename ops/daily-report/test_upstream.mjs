import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtempSync,readFileSync,writeFileSync,chmodSync,rmSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {SessionStore,SafeError,getSession,readSub2,normalizeSub2,originOf} from './upstream.mjs';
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
    f.store.write(f.store.identity(host,account,'sub2api'),{access_token:'old',refresh_token:'refresh'});
    const r=await getSession({origin:host,account,adapter:'sub2api',store:f.store,vault:{},httpCall:(_origin,path)=>{
      calls++;if(calls===1)throw new SafeError('AUTH_EXPIRED');
      return{data:{data:path.endsWith('/refresh')?{access_token:'new'}:{email:account}}};
    }});
    assert.equal(r.action,'refreshed');assert.equal(calls,3);
    assert.equal(f.store.read(f.store.identity(host,account,'sub2api')).access_token,'new');
  }finally{f.close();}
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
