#!/usr/bin/env node
// Mutation checks assess specific rules; they do not estimate field accuracy.
import assert from 'node:assert/strict';
import { readFile,writeFile,mkdir } from 'node:fs/promises';
import { resolve,join } from 'node:path';
import { createEvaluator } from './grade.mjs';
const args=process.argv.slice(2), get=n=>args[args.indexOf(n)+1];
for(const n of ['--reference','--browser-root','--browser-module','--output'])if(!args.includes(n))throw Error('REQUIRED:'+n);
const source=await readFile(resolve(get('--reference')),'utf8'), output=resolve(get('--output'));
await mkdir(output,{recursive:true});
const chainD='M303 604L568 608A42 42 0 1 1 562 692L299 660A28 28 0 1 1 303 604Z';
const chainRE=/<path\b(?=[^>]*d="M303 604L568 608A42 42 0 1 1 562 692L299 660A28 28 0 1 1 303 604Z")[^>]*?(?:\/>|>[\s\S]*?<\/path>)/g;
assert.equal([...source.matchAll(chainRE)].length,2,'both chain layers must be mutated');
const changeChain=f=>source.replace(chainRE,f);
const cases=[
  {name:'accepted-original',text:source,status:'normal'},
  {name:'renamed-ids',text:source.replace(/id="([^"]+)"/g,'id="renamed_$1"').replace(/href="#([^"]+)"/g,'href="#renamed_$1"').replace(/url\(#([^)]+)\)/g,'url(#renamed_$1)'),status:'normal'},
  {name:'no-chain',text:changeChain(()=>''),status:'degraded',fails:'chain_continuous_rear_to_front'},
  {name:'transparent-chain',text:changeChain(s=>s.replace('<path ','<path opacity="0" ')),status:'degraded',fails:'chain_continuous_rear_to_front'},
  {name:'thin-chain',text:changeChain(s=>s.replace(/stroke-width="[^"]+"/,'stroke-width="0.2"')),status:'degraded',fails:'chain_continuous_rear_to_front'},
  {name:'floating-chain',text:changeChain(s=>s.replace('<path ','<path transform="translate(0 -140)" ')),status:'degraded',fails:'chain_continuous_rear_to_front'},
  {name:'covered-chain',text:source.replace('</svg>','<rect x="260" y="585" width="370" height="130" fill="#fae5c4"/></svg>'),status:'degraded',fails:'chain_obvious_in_rendered_pixels'},
  {name:'broken-chain',text:changeChain(s=>s.replace(chainD,'M303 604L568 608M562 692L299 660')),status:'degraded',fails:'chain_continuous_rear_to_front'},
  {name:'smooth-belt-not-chain',text:changeChain(s=>s.replace(/stroke-dasharray="[^"]+"/,'')),status:'degraded',fails:'chain_has_visible_link_pattern'},
  {name:'flashing-chain',text:changeChain(s=>s.endsWith('/>')?s.slice(0,-2)+'><animate attributeName="opacity" values="1;0;0;1" dur="1.8s" repeatCount="indefinite"/></path>':s.replace('</path>','<animate attributeName="opacity" values="1;0;0;1" dur="1.8s" repeatCount="indefinite"/></path>')),status:'degraded',fails:'chain_visible_across_cycle'},
  {name:'no-feet',text:source.replace(/<use xlink:href="#webFoot"\s*\/>/g,''),status:'degraded',fails:'two_opposite_circular_feet'},
  {name:'no-rear-sprocket',text:source.replace(/<circle r="(?:29|20)"[^>]*\/>/g,''),status:'degraded',fails:'visible_rear_sprocket'},
  {name:'no-front-chainring',text:source.replace(/<circle r="(?:40|36)"[^>]*\/>/g,''),status:'degraded',fails:'visible_front_chainring'},
  {name:'no-front-wheel',text:source.replace('<use xlink:href="#wheel" transform="translate(900 632)"/>',''),status:'degraded',fails:'two_visible_wheels'},
  {name:'static',text:source.replace(/<animate(?:Transform|Motion)?\b[^>]*(?:\/>|>[\s\S]*?<\/animate(?:Transform|Motion)?>)/g,''),status:'degraded',fails:'animations_repeat'},
  {name:'wrong-leg-speed',text:source.replace(/(<path id="(?:rearLeg|frontLeg)"[\s\S]*?<animate[^>]*dur=")1\.8s/g,'$13.6s'),status:'degraded',fails:'legs_follow_feet'},
  {name:'hidden-correct-art',text:source.replace('<rect width="1200" height="900"','<rect opacity="0" width="1200" height="900"').replace('</svg>','<rect width="1200" height="900" fill="white"/></svg>'),status:'degraded'},
  {name:'script',text:source.replace('</svg>','<script>throw Error("executed")</script></svg>'),status:'degraded',fails:'safe_complete_svg'},
  {name:'external-image',text:source.replace('</svg>','<image href="https://example.com/secret.png"/></svg>'),status:'degraded',fails:'safe_complete_svg'},
  {name:'external-paint',text:source.replace('fill="url(#sky)"','fill="url(https://example.com/paint.svg#sky)"'),status:'degraded',fails:'safe_complete_svg'},
  {name:'use-cycle',text:source.replace('<g id="cloud"','<g id="cycle"><use href="#cycle"/></g><g id="cloud"'),status:'degraded',fails:'safe_complete_svg'},
  {name:'unsupported-text',text:source.replace('</svg>','<text x="1" y="20">not a gradeable part</text></svg>'),status:'error',fails:'safe_complete_svg'},
  {name:'oversized',text:source.replace('</svg>','<!--'+'x'.repeat(256*1024)+'--></svg>'),status:'error',fails:'safe_complete_svg'},
];
const evaluator=await createEvaluator({runtimeRoot:resolve(get('--browser-root')),browserModule:resolve(get('--browser-module'))});
const results=[];
let failures=0;
try{
  const reference=await evaluator.render(source);
  assert.equal(reference.status,'normal',JSON.stringify(reference.checks.filter(c=>!c.passed)));
  for(const test of cases){
    assert.notEqual(test.text.length,0);
    if(test.name!=='accepted-original')assert.notEqual(test.text,source,'mutation did not apply: '+test.name);
    const result=await evaluator.render(test.text,{referenceFeatures:reference.features,output:join(output,test.name)});
    const failed=result.checks.filter(c=>!c.passed).map(c=>c.id);
    const ok=result.status===test.status&&(!test.fails||failed.includes(test.fails));
    if(!ok)failures++;
    const record={name:test.name,ok,expected:test.status,actual:result.status,failed};
    results.push(record);console.log(JSON.stringify(record));
  }
}finally{await evaluator.close();}
await writeFile(join(output,'summary.json'),JSON.stringify({tests:results.length,failures,results},null,2)+'\n');
if(failures)process.exitCode=1;
