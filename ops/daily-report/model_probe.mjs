// One minimal native-protocol request. Never resend unknown/paid outcomes.
import {spawnSync} from 'node:child_process';
import {randomUUID} from 'node:crypto';
export function protocol(model){
 const name=model.id.toLowerCase(),meta=JSON.stringify(model.supported_endpoint_types??'').toLowerCase();
 if(/(?:asr|ocr|embedding|whisper|realtime|sora|veo|video|tts|fetch|search)/.test(name))return null;
 if(/image|dall-e|nano-banana/.test(name))return /^gpt-image/.test(name)?'images':null;
 if(/messages|anthropic/.test(meta)||name.startsWith('claude'))return 'messages';
 if(/gemini/.test(meta)||name.startsWith('gemini'))return 'gemini';
 if(/responses/.test(meta)||/^(gpt|codex|o[134](?:-|$))/.test(name))return 'responses';
 return /^(deepseek|kimi|glm|qwen|minimax|doubao)/.test(name)?'chat':null;
}
export function buildRequest(model,kind){
 const text='Reply only OK.';
 if(kind==='responses')return {path:'/v1/responses',body:{model,input:text,max_output_tokens:128,stream:false}};
 if(kind==='messages')return {path:'/v1/messages',body:{model,messages:[{role:'user',content:text}],max_tokens:128,stream:false},headers:{'anthropic-version':'2023-06-01'}};
 if(kind==='gemini')return {path:'/v1beta/models/'+encodeURIComponent(model)+':generateContent',body:{contents:[{role:'user',parts:[{text}]}],generationConfig:{maxOutputTokens:128}}};
 if(kind==='images')return {path:'/v1/images/generations',body:{model,prompt:'A single black dot on a white background.',n:1,size:'1024x1024',quality:'low'}};
 return {path:'/v1/chat/completions',body:{model,messages:[{role:'user',content:text}],max_tokens:128,stream:false}};
}
export function parseResult(obj,kind){
 if(!obj||typeof obj!=='object'||Array.isArray(obj))return {valid:false,error_code:'INVALID_JSON_SHAPE'};
 if(obj.error)return {valid:false,error_code:String(obj.error.code??obj.error.type??'PROTOCOL_ERROR')};
 if(kind==='responses')return {valid:obj.status==='completed'&&Boolean(obj.usage)&&Boolean((obj.output??[]).some(x=>(x.content??[]).some(c=>typeof c.text==='string'&&c.text.trim()))),response_id:obj.id,response_model:obj.model,usage:obj.usage};
 if(kind==='messages')return {valid:Boolean(obj.stop_reason)&&Boolean(obj.usage)&&(obj.content??[]).some(x=>typeof x.text==='string'&&x.text.trim()),response_id:obj.id,response_model:obj.model,usage:obj.usage};
 if(kind==='gemini')return {valid:Boolean(obj.usageMetadata)&&(obj.candidates??[]).some(x=>Boolean(x.finishReason)&&(x.content?.parts??[]).some(p=>typeof p.text==='string'&&p.text.trim())),response_id:obj.responseId,response_model:obj.modelVersion,usage:obj.usageMetadata};
 if(kind==='images')return {valid:(obj.data??[]).some(x=>Boolean(x.url||x.b64_json)),usage:obj.usage};
 return {valid:Boolean(obj.usage)&&(obj.choices??[]).some(c=>Boolean(c.finish_reason)&&typeof c.message?.content==='string'&&c.message.content.trim()),response_id:obj.id,response_model:obj.model,usage:obj.usage};
}
export function requestModel(origin,key,model,kind){
 const req=buildRequest(model,kind),id='daily-price-'+randomUUID(),start=Date.now();
 const cfg=['url = '+JSON.stringify(origin+req.path),'silent','show-error','include','compressed','connect-timeout = 8','max-time = 45','request = "POST"',
 'header = '+JSON.stringify('Authorization: Bearer '+key),'header = "Content-Type: application/json"','header = '+JSON.stringify('X-Request-ID: '+id),
 ...Object.entries(req.headers??{}).map(([k,v])=>'header = '+JSON.stringify(k+': '+v)),
 'data = '+JSON.stringify(JSON.stringify(req.body)),'write-out = "\\n%{http_code}"'];
 const r=spawnSync('curl',['--config','-'],{input:cfg.join('\n'),encoding:'utf8',timeout:50000,maxBuffer:16*1024*1024});
 const out={request_id:id,model,protocol:kind,started_at:new Date(start).toISOString(),duration_ms:Date.now()-start,curl_exit:r.status};
 if(r.status!==0)return {...out,status:'outcome_unknown',error_code:'CURL_'+r.status};
 const at=r.stdout.lastIndexOf('\n'),status=Number(r.stdout.slice(at+1));let raw=r.stdout.slice(0,at),head='';
 while(raw.startsWith('HTTP/')){let n=raw.indexOf('\r\n\r\n'),len=4;if(n<0){n=raw.indexOf('\n\n');len=2;}if(n<0)return {...out,status:'outcome_unknown'};head=raw.slice(0,n);raw=raw.slice(n+len);}
 const headers={};for(const line of head.split('\n')){const i=line.indexOf(':');if(i<0)continue;const k=line.slice(0,i).toLowerCase();if(['x-request-id','x-client-request-id','x-upstream-request-id','request-id'].includes(k))headers[k]=line.slice(i+1).trim();}
 out.http_status=status;out.headers=headers;
 let obj;try{obj=JSON.parse(raw);}catch{return {...out,status:'invalid_output'};}
 if(status<200||status>=300)return {...out,status:'http_failed',error_code:String(obj.error?.code??obj.error?.type??obj.code??('HTTP_'+status))};
 const parsed=parseResult(obj,kind);return {...out,...parsed,status:parsed.valid?'passed':'invalid_output'};
}
