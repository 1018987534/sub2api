import test from 'node:test';
import assert from 'node:assert/strict';
import {discoverReadEndpoints,safeLedgerRow} from './fullflow_upstream.mjs';
test('Discovers only same-origin documented GET ledger and credit endpoints',()=>{
  const pages={
    '/':'<script src="/assets/index.js"></script>',
    '/assets/index.js':'.get("/redeem/history");.get("/wallet/transactions");.get("/admin/users/balance");.post("/withdraw");"https://evil.example/Balance.js"'
  };
  const r=discoverReadEndpoints('https://a.example',(_o,p)=>{assert.ok(p in pages);return pages[p];});
  assert.deepEqual(r.ledger_endpoints,['/api/v1/wallet/transactions']);
  assert.deepEqual(r.credit_endpoints,['/api/v1/redeem/history']);
});
test('Missing assets never invent a ledger endpoint',()=>{
  const r=discoverReadEndpoints('https://a.example',()=>'<html>no manifest</html>');
  assert.deepEqual(r.ledger_endpoints,[]);assert.deepEqual(r.credit_endpoints,[]);
});
test('Ledger rows remove redemption codes, secrets, IP and notes',()=>{
  const r=safeLedgerRow({id:1,value:2,code:'secret',password:'secret',token:'secret',ip:'private',notes:'private'});
  assert.deepEqual(r,{id:1,value:2});
});
test('Readonly discovery does not follow external asset URLs',()=>{
  let n=0;discoverReadEndpoints('https://a.example',(_o,p)=>{n++;return '<script src="https://other.example/index.js"></script>';});
  assert.equal(n,1);
});
test('Vite root-relative map entries do not acquire a second assets directory',()=>{
  const pages={'/':'<script src="/assets/index.js"></script>',
    '/assets/index.js':'"assets/RedeemView.js"',
    '/assets/RedeemView.js':'.get("/redeem/history")'};
  const r=discoverReadEndpoints('https://a.example',(_o,p)=>{assert.ok(p in pages,p);return pages[p];});
  assert.deepEqual(r.credit_endpoints,['/api/v1/redeem/history']);
});
test('Bootstrap before app entry does not hide ledger capabilities',()=>{
  const pages={'/':'<script src="/i18n.js"></script><script src="/assets/index.js"></script>',
    '/i18n.js':'const messages={}', '/assets/index.js':'.get("/wallet/transactions")'};
  const r=discoverReadEndpoints('https://a.example',(_o,p)=>pages[p]);
  assert.deepEqual(r.ledger_endpoints,['/api/v1/wallet/transactions']);
});
test('An admin-only ledger is recorded but never called as an ordinary user',()=>{
  const pages={'/':'<script src="/assets/index.js"></script>',
    '/assets/index.js':'.get("/admin/users/'+'$'+'{id}/balance-history")'};
  const r=discoverReadEndpoints('https://a.example',(_o,p)=>pages[p]);
  assert.deepEqual(r.ledger_endpoints,[]);
  assert.deepEqual(r.admin_only_ledger_endpoints,['/admin/users/:id/balance-history']);
});
