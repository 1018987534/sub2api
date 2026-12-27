'use strict';
// Normal same-origin application authentication; no token export or new session.
const $ = (id) => document.getElementById(id);
const state = { view: 'leave', offset: 0, total: 0, user: '', serial: 0 };
const formatTime = (value) => value ? new Intl.DateTimeFormat('zh-CN', { timeZone: 'Asia/Shanghai', year:'numeric', month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit', second:'2-digit', hour12:false }).format(new Date(value * 1000)) : '未知';
const duration = (seconds) => seconds == null ? '未知' : Math.floor(seconds/86400)+'天 '+Math.floor(seconds%86400/3600)+'小时 '+Math.floor(seconds%3600/60)+'分 '+seconds%60+'秒';
const names = {join:'入群',leave:'退群',recall:'撤回',recall_unlinked:'历史撤回通知'};
const sources = {onebot:'实时事件',qq_join_time:'QQ入群时间',native_log:'历史运行日志',guard_receipt:'机器人撤回回执',native_log_no_message_id:'历史日志（无消息ID）'};
const subtypes = {leave:'自行退群',kick:'被移出群',kick_me:'机器人被移出',approve:'审核入群',invite:'邀请入群',guard_confirmed:'机器人已确认撤回'};
function element(tag, text, cls) { const e=document.createElement(tag); if(text!=null)e.textContent=String(text); if(cls)e.className=cls; return e; }
function field(card, label, value) { const p=element('p');p.append(element('span',label+'：','label'),element('span',value));card.append(p); }
function identity(row, operator=false) {
  const id=operator?row.operator_id:row.user_id;
  const name=operator?row.operator_name:row.name;
  const kind=operator?row.operator_name_type:row.name_type;
  if(!name)return String(id)+'（昵称未知）';
  const note=kind==='qq_nickname'?'，QQ昵称':kind==='historical'?'，历史昵称':'';
  return name+'（QQ：'+id+note+'）';
}
async function api(path) {
  const token=localStorage.getItem('notrainmeow_token');
  if(!token) throw Object.assign(new Error('请先登录管理站，再从菜单进入群数据。'),{auth:true});
  const r=await fetch('/api/group-records/'+path,{headers:{'x-notrainmeow-token':token},cache:'no-store',credentials:'same-origin'});
  if(r.status===401||r.status===403) throw Object.assign(new Error(r.status===403?'请先在管理站完成密码设置。':'登录已失效，请返回管理站登录。'),{auth:true});
  if(!r.ok) throw new Error('暂时无法读取数据，已显示的内容仍保留，请稍后刷新。');
  return r.json();
}
function error(error) {
  $('status').replaceChildren(element('span',error.message));
  if(error.auth){$('private').hidden=true;$('list').replaceChildren();$('stats').replaceChildren();const a=element('a','前往管理站登录');a.href='/';$('status').append(' ',a);}
}
function renderEvent(row) {
  const card=element('article',null,'record');card.append(element('h2',names[row.kind]+' · '+identity(row)));
  field(card,'事件时间',formatTime(row.at));
  if(row.kind==='join'||row.kind==='leave')field(card,'入群时间',formatTime(row.join_at));
  if(row.kind==='leave')field(card,'在群时长',duration(row.duration_seconds));
  if(row.operator_id)field(card,'操作者',identity(row,true));
  if(row.sub_type)field(card,'事件说明',subtypes[row.sub_type]||row.sub_type);
  if(row.kind.startsWith('recall')){
    field(card,'消息ID',row.message_id??'未知（历史日志未记录）');
    field(card,'原发送时间',formatTime(row.sent_at));
    const content=row.content_status==='no_message_id'?'未知：历史日志没有消息ID，无法精确关联原文。':row.content_status==='not_retained'?'原文未留存：现有记录和QQ接口未能恢复。':row.content||'（空文本消息）';
    card.append(element('pre',content,'original-message'));
    if(row.content_status==='truncated')card.append(element('p','超长原文已截断。','note'));
    if(row.segment_types)field(card,'消息类型',row.segment_types);
  }
  field(card,'记录来源',sources[row.source]||row.source);return card;
}
function renderMember(row){const card=element('article',null,'record');card.append(element('h2',identity(row)));field(card,'入群时间',formatTime(row.join_at));field(card,'当前在群时长',row.join_at?duration(Math.max(0,Math.floor(Date.now()/1000)-row.join_at)):'未知');field(card,'名单核对时间',formatTime(row.observed_at));return card;}
function renderBans(data){
 const fragment=document.createDocumentFragment();
 const kinds={renewed:'已续期',suspended:'已停止续期',permanent:'列入永久禁言',renew_failed:'续期失败',member_absent:'成员已离群'};
 for(const row of data.list.filter(r=>!state.user||String(r.user_id)===state.user)){
  const card=element('article',null,'record');card.append(element('h2',identity(row)));field(card,'续期标记',row.permanent?'永久禁言（自动续期）':'已停止自动续期');field(card,'当前记录到期',formatTime(row.muted_until));field(card,'已记录处罚次数',row.count);
  const history=data.history.filter(e=>e.user_id===row.user_id);const details=element('details');details.append(element('summary','续期与状态记录（最近 '+history.length+' 条）'));
  for(const e of history)details.append(element('p',formatTime(e.at)+' · '+identity(e)+' · '+(kinds[e.kind]||e.kind)+' · 到期 '+formatTime(e.muted_until)));card.append(details);fragment.append(card);
 }return fragment;
}
async function load(){
 const serial=++state.serial;$('status').textContent='正在读取…';
 try{
  const endpoint=state.view==='bans'?'bans':(state.view==='members'?'members':'events')+'?kind='+(state.view==='members'?'':state.view)+'&user='+encodeURIComponent(state.user)+'&limit=50&offset='+state.offset;
  const [summary,data]=await Promise.all([api('summary'),api(endpoint)]);
  if(serial!==state.serial)return;
  $('private').hidden=false;$('scope').textContent='群 '+summary.group_id+' · 已知记录最早 '+formatTime(summary.earliest_event_at)+' · 采集启用 '+formatTime(summary.started_at);
  const stats=[['当前成员',summary.members],['入群记录',summary.counts.join||0],['退群记录',summary.counts.leave||0],['可定位撤回',summary.counts.recall||0],['已留存消息',summary.messages]];
  $('stats').replaceChildren(...stats.map(([label,value])=>{const c=element('div',null,'stat');c.append(element('strong',value),element('span',label));return c;}));
  $('status').textContent=summary.collector.refresh_error?'名单或历史补录暂时失败，已保存记录仍可查看':summary.collector.connected?'实时采集已连接 · 本页只读，不触发撤回或禁言':'实时采集正在重连 · 历史记录仍可查看';
  $('note').textContent=state.view==='recall_unlinked'?'这类历史日志只有通知，没有消息ID；可能与撤回回执重复，不计入“可定位撤回”。':state.view==='bans'?'每次禁言30天，每小时检查，剩余不超过24小时续期。管理员手动解禁或升为管理员会停止；服务离线时无法续期。以下为持久记录，不冒充QQ此刻的实时处罚查询。':state.view==='join'?'入群记录包括QQ现存成员的入群时间与可用历史日志，不代表群创建以来的完整统计。':'';
  const nodes=state.view==='bans'?renderBans(data):data.list.map(state.view==='members'?renderMember:renderEvent);
  $('list').replaceChildren(...(Array.isArray(nodes)?nodes:[nodes]));if(!$('list').childNodes.length)$('list').append(element('p','没有匹配的已知记录。'));
  state.total=data.total??data.list.length;$('page').textContent=state.view==='bans'?'名单 '+data.list.length+' 人':'共 '+state.total+' 条 · 第 '+(Math.floor(state.offset/50)+1)+' 页';
  $('previous').disabled=state.view==='bans'||state.offset===0;$('next').disabled=state.view==='bans'||state.offset+50>=state.total;
 }catch(e){if(serial===state.serial)error(e);}
}
document.querySelectorAll('[data-view]').forEach(button=>button.addEventListener('click',()=>{state.view=button.dataset.view;state.offset=0;document.querySelectorAll('[data-view]').forEach(b=>b.setAttribute('aria-pressed',String(b===button)));load();}));
$('filter').addEventListener('submit',event=>{event.preventDefault();state.user=$('user').value.trim();state.offset=0;load();});
$('refresh').addEventListener('click',load);
$('previous').addEventListener('click',()=>{state.offset=Math.max(0,state.offset-50);load();});$('next').addEventListener('click',()=>{state.offset+=50;load();});
load();

window.addEventListener('storage',event=>{if(event.key==='notrainmeow_token')load();});
window.addEventListener('focus',()=>load());
