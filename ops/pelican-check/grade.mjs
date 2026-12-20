#!/usr/bin/env node
import { readFile, writeFile, mkdir } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { resolve, join } from 'node:path';
import { pathToFileURL, fileURLToPath } from 'node:url';
import { createHash } from 'node:crypto';
import { prepareSVG, measureScene, chainPixelProbes, hideShapes } from './scene.mjs';
import { VERSION, GENERATION, geometryChecks, imageFeatures, chainPixelEvidence, mean } from './rules.mjs';

const escape=s=>s.replaceAll('&','&amp;').replaceAll('"','&quot;').replaceAll('<','&lt;');
export async function createEvaluator({runtimeRoot,browserModule}) {
  const {ManagedBrowser}=await import(pathToFileURL(browserModule));
  const browser=await ManagedBrowser.connect(runtimeRoot,'pelican-rules');
  const config=JSON.parse(await readFile(join(runtimeRoot,'config.json'),'utf8'));
  const require=createRequire(join(config.dependencyRoot,'package.json'));
  const {PNG}=require('pngjs');
  const tab=await browser.open('offline-grader','about:blank');
  const expected=await tab.url();
  if(expected!=='about:blank')throw Error('OFFLINE_GRADER_TAB_URL_CHANGED');
  async function render(source,{referenceFeatures,output,debug=false}={}) {
    return browser.operation(tab.id,expected,async bound=>{
      const page=bound.page;
      page.setDefaultTimeout(10000);
      let blockedRequests=0;
      await page.unroute('**/*');
      await page.route('**/*',route=>{blockedRequests++;return route.abort();});
      await page.setViewportSize({width:1200,height:900});
      await page.setContent('<html><body style="margin:0"></body></html>');
      const base={version:VERSION,generation:GENERATION,source_sha256:createHash('sha256').update(source).digest('hex'),bytes:Buffer.byteLength(source),checks:[]};
      if(output)await mkdir(output,{recursive:true});
      let prepared;
      try{prepared=await page.evaluate(prepareSVG,source);}catch(e){
        const message=e.message.split('\n')[0];
        const result={...base,status:/UNSUPPORTED|LIMIT/.test(message)?'error':'degraded',checks:[{id:'safe_complete_svg',passed:false,observed:message}]};
        if(output){await writeFile(join(output,'original.svg.txt'),source);await writeFile(join(output,'result.json'),JSON.stringify(result,null,2)+'\n');}
        return result;
      }
      if(output)await writeFile(join(output,'original.svg'),source);
      base.checks.push({id:'safe_complete_svg',passed:true,observed:{sourceNodes:prepared.sourceNodes,expandedNodes:prepared.expandedNodes}});
      const csp="default-src 'none'; script-src 'none'; style-src 'unsafe-inline'; img-src 'none'; connect-src 'none'; base-uri 'none'; form-action 'none'";
      const html='<meta http-equiv="Content-Security-Policy" content="'+csp+'"><style>html,body{margin:0;width:1200px;height:900px;overflow:hidden}svg{display:block}</style>'+prepared.svg;
      await page.setContent('<html><body style="margin:0"><iframe sandbox="allow-same-origin" style="border:0;width:1200px;height:900px" srcdoc="'+escape(html)+'"></iframe></body></html>');
      const frame=page.frames().find(f=>f.url()==='about:srcdoc');
      if(!frame)throw Error('OFFLINE_RENDER_FRAME_MISSING');
      await frame.waitForSelector('svg');
      const durations=[...new Set(prepared.timings.filter(t=>t.type==='rotate').map(t=>t.seconds))];
      const counts=d=>prepared.timings.filter(t=>t.type==='rotate'&&t.seconds===d).length;
      const period=durations.sort((x,y)=>counts(y)-counts(x))[0]||1.8;
      const frames=[];
      for(let i=0;i<=16;i++)frames.push(await frame.evaluate(measureScene,.137+period*i/16));
      const measured=geometryChecks(frames,period);
      base.checks.push(...measured.checks);
      base.checks.push({id:'animations_repeat',passed:prepared.timings.length>=4&&prepared.timings.every(t=>t.repeat==='indefinite'),observed:{animations:prepared.timings.length,period}});
      await frame.evaluate(measureScene,.137);
      const png=await page.locator('iframe').screenshot({animations:'allow',timeout:10000});
      const decoded=PNG.sync.read(png),features=imageFeatures(decoded);
      let chainEvidence={visibleFraction:0,meanContrast:0,samples:0};
      if(measured.chainIDs.length){
        const probes=await frame.evaluate(chainPixelProbes,measured.chainIDs);
        await frame.evaluate(hideShapes,measured.chainIDs);
        const hidden=PNG.sync.read(await page.locator('iframe').screenshot({animations:'allow',timeout:10000}));
        chainEvidence=chainPixelEvidence(decoded,hidden,probes);
      }
      base.checks.push({id:'chain_obvious_in_rendered_pixels',passed:chainEvidence.visibleFraction>=.45&&chainEvidence.meanContrast>=30,observed:{...chainEvidence,minimumVisibleFraction:.45,minimumMeanContrast:30}});
      if(referenceFeatures){
        const difference=mean(features.map((v,i)=>Math.abs(v-referenceFeatures[i])));
        base.checks.push({id:'reference_composition_palette',passed:difference<.115,observed:{difference:Number(difference.toFixed(4)),limit:.115}});
      }
      const status=base.checks.every(c=>c.passed)?'normal':'degraded';
      const result={...base,status,features,isolation:{scripts:false,network:false,blockedRequests}};
      if(output){
        await writeFile(join(output,'frame.png'),png);
        await writeFile(join(output,'result.json'),JSON.stringify(result,null,2)+'\n');
        if(debug)await writeFile(join(output,'geometry.json'),JSON.stringify({period,frames}));
      }
      return result;
    });
  }
  return {render,close:async()=>{await browser.closeTab(tab.id);await browser.disconnect();}};
}

async function main(){
  const args=process.argv.slice(2),get=n=>args[args.indexOf(n)+1];
  if(args.includes('--help')){console.log('node grade.mjs --input FILE --reference FILE --browser-root PATH --browser-module PATH [--output DIR] [--debug]');return;}
  for(const n of ['--input','--reference','--browser-root','--browser-module'])if(!args.includes(n)||!get(n))throw Error('REQUIRED:'+n);
  const evaluator=await createEvaluator({runtimeRoot:resolve(get('--browser-root')),browserModule:resolve(get('--browser-module'))});
  try{
    const ref=await evaluator.render(await readFile(resolve(get('--reference')),'utf8'),{output:args.includes('--debug')&&args.includes('--output')?join(resolve(get('--output')),'reference'):undefined,debug:args.includes('--debug')});
    if(ref.status!=='normal')throw Error('REFERENCE_FAILS_RULES:'+JSON.stringify(ref.checks.filter(c=>!c.passed)));
    const result=await evaluator.render(await readFile(resolve(get('--input')),'utf8'),{referenceFeatures:ref.features,output:args.includes('--output')?resolve(get('--output')):undefined,debug:args.includes('--debug')});
    delete result.features;console.log(JSON.stringify(result,null,2));
  }finally{await evaluator.close();}
}
if(process.argv[1]&&resolve(process.argv[1])===fileURLToPath(import.meta.url))main().catch(e=>{console.error(JSON.stringify({status:'error',error:e.message}));process.exitCode=1;});
