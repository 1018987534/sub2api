import test from 'node:test';
import assert from 'node:assert/strict';
import {geometryChecks,chainPixelEvidence,imageFeatures,GENERATION} from './rules.mjs';

test('generation contract is gpt-6.3-astra high',()=>{
  assert.deepEqual(GENERATION,{model:'gpt-6.3-astra',reasoning_effort:'high'});
});
test('labels and empty scenes never earn a pass',()=>{
  const r=geometryChecks(Array.from({length:17},()=>[]),1.8);
  assert.equal(r.checks[0].passed,false);assert.deepEqual(r.chainIDs,[]);
});
const png=(r,g,b)=>({width:10,height:10,data:Uint8Array.from(Array.from({length:100},()=>[r,g,b,255]).flat())});
test('invisible chain has no pixel evidence',()=>{
  const r=chainPixelEvidence(png(255,255,255),png(255,255,255),[[4,4],[5,5]]);
  assert.equal(r.visibleFraction,0);assert.equal(r.meanContrast,0);
});
test('obvious chain has measured pixel evidence',()=>{
  const r=chainPixelEvidence(png(20,40,50),png(200,180,150),[[4,4],[5,5]]);
  assert.equal(r.visibleFraction,1);assert.ok(r.meanContrast>100);
});
test('no valid probes cannot manufacture contrast',()=>{
  const r=chainPixelEvidence(png(0,0,0),png(255,255,255),[[-1,0],[100,100]]);
  assert.equal(r.visibleFraction,0);assert.equal(r.samples,0);
});
test('reference pixel features are deterministic and normalized',()=>{
  const p={width:120,height:90,data:Uint8Array.from(Array.from({length:120*90},()=>[255,128,0,255]).flat())};
  const f=imageFeatures(p);assert.equal(f.length,324);assert.ok(f.every(x=>Number.isFinite(x)&&x>=0&&x<=1));assert.deepEqual(f.slice(0,3),[1,128/255,0]);
});
