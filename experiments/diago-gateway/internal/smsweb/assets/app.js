'use strict';
const el = id => document.getElementById(id);
const node = (tag, cls, text) => { const n = document.createElement(tag); if (cls) n.className = cls; if (text != null) n.textContent = text; return n; };
const state = {csrf:'', session:0, events:null, busy:false, pending:false, pushInfo:null, pushRegistration:null, pushSubscription:null, pushDevice:null, pushSeen:null, pushBusy:false, messages:[], contacts:[], calls:[], voiceEnabled:false, sendEnabled:false, peer:null, tab:'sms', scroll:0};
// In-memory only: a lost HTTP response must not turn the same draft into
// a new send. Do not put message text or phone numbers in browser storage.
const pendingSMS = new Map();
let sendingSMS = false;
const byTime = (a,b) => b.event_ms - a.event_ms || b.id - a.id;
const day = new Intl.DateTimeFormat('zh-CN', {year:'numeric', month:'long', day:'numeric'});
const clock = new Intl.DateTimeFormat('zh-CN', {hour:'2-digit', minute:'2-digit'});
const brief = new Intl.DateTimeFormat('zh-CN', {month:'short', day:'numeric'});
const briefClock = new Intl.DateTimeFormat('zh-CN', {month:'short', day:'numeric', hour:'2-digit', minute:'2-digit'});
const statuses = {login_failed:'管理密码不正确', rate_limited:'操作太频繁，请稍后再试', login_required:'登录已过期，请重新登录', contact_not_saved:'无法保存，请检查姓名和号码', send_disabled:'短信发送未启用', enqueue_failed:'发送失败，请检查收件人号码和短信内容', idempotency_conflict:'请勿重复提交同一请求'};
const outboxLabels = {queued:'排队中', sending:'发送中…', submitted:'已发送', delivered:'已送达', failed:'发送失败', unknown:'状态未知'};
function notice(text='') { el('status').textContent=text; el('status').hidden=!text; }
function fail(e) { if(e.message==='login_required') reset(); notice(statuses[e.message] || '操作未完成，请稍后再试。'); }
function makeIdemKey() {
  const bytes=new Uint8Array(16);
  if(globalThis.crypto?.getRandomValues) globalThis.crypto.getRandomValues(bytes);
  else for(let i=0;i<16;i++) bytes[i]=Math.floor(Math.random()*256);
  return Array.from(bytes,b=>b.toString(16).padStart(2,'0')).join('');
}
async function api(path, body, extraHeaders) {
  const init={cache:'no-store'};
  if(body!==undefined) Object.assign(init,{method:'POST',headers:Object.assign({'Content-Type':'application/json','X-CSRF-Token':state.csrf},extraHeaders||{}),body:JSON.stringify(body)});
  const response=await fetch('/api/v1/'+path,init);
  const value=await response.json();
  if(!response.ok) throw Error(value.error);
  return value;
}
function icon(id) { const svg=document.createElementNS('http://www.w3.org/2000/svg','svg'); const use=document.createElementNS(svg.namespaceURI,'use'); use.setAttribute('href','#'+id); svg.append(use); svg.setAttribute('aria-hidden','true'); return svg; }
function avatar(name) { const a=node('span','avatar'); a.setAttribute('aria-hidden','true'); if(name) a.textContent=Array.from(name.trim())[0] || ''; if(!a.textContent) a.append(icon('person')); return a; }
function nameFor(peer) { return state.contacts.find(c=>c.peer===peer)?.label || ''; }
function reconcile(root, models, build) {
  const previous=new Map([...root.children].map(child=>[child.dataset.key,child]));
  models.forEach((model,index)=>{
    const {key, signature}=model;
    let current=previous.get(key); previous.delete(key);
    if(!current || current.signature!==signature){
      const replacement=build(model); replacement.dataset.key=key; replacement.signature=signature;
      if(current) current.replaceWith(replacement); current=replacement;
    }
    const slot=root.children[index]; if(slot!==current) root.insertBefore(current,slot || null);
  });
  for(const stale of previous.values()) stale.remove();
}
function conversations() {
  const groups=new Map();
  for(const m of state.messages) {
    if(!groups.has(m.peer)) groups.set(m.peer,{peer:m.peer,label:nameFor(m.peer),messages:[]});
    groups.get(m.peer).messages.push(m);
  }
  return [...groups.values()];
}
function renderList() {
  const groups=conversations(), select=el('peer'), selected=select.value;
  const choices=JSON.stringify(groups.map(g=>[g.peer,g.label]));
  if(select.signature!==choices){select.replaceChildren(new Option('全部会话','')); for(const g of groups) select.add(new Option(g.label || g.peer,g.peer)); select.value=groups.some(g=>g.peer===selected)?selected:''; select.signature=choices;}
  const peer=select.value, direction=el('direction').value, q=el('search').value.trim().toLocaleLowerCase();
  const rows=[];
  for(const group of groups) {
    if(peer && group.peer!==peer) continue;
    const identityMatches=(group.peer+' '+group.label).toLocaleLowerCase().includes(q);
    const matched=group.messages.filter(m=>(!direction || (direction==='unread'?m.unread:m.direction===direction)) && (identityMatches || m.body.toLocaleLowerCase().includes(q)));
    if(!matched.length) continue;
    const m=matched[0], unread=group.messages.some(m=>m.unread);
    rows.push({key:group.peer,group,m,unread,signature:JSON.stringify([group.label,m,unread])});
  }
  rows.sort((a,b)=>byTime(a.m,b.m));
  reconcile(el('conversations'),rows,({group,m,unread})=>{
    const li=node('li'), button=node('button','row-button'); button.type='button'; button.onclick=()=>openThread(group.peer);
    const content=node('span','row-content'), heading=node('span','row-heading');
    heading.append(node('strong','truncate',group.label || group.peer),node('time','row-time',day.format(m.event_ms)===day.format(Date.now())?clock.format(m.event_ms):brief.format(m.event_ms)));
    heading.lastChild.dateTime=new Date(m.event_ms).toISOString();
    const preview=node('span','preview',(m.direction==='out'?'你：':'')+m.body);
    content.append(heading,preview); button.append(avatar(group.label),content);
    const side=node('span','row-side'); if(unread){const dot=node('span','dot'); dot.setAttribute('aria-label','有未读短信'); side.append(dot);} side.append(icon('chevron'));
    button.append(side); li.append(button); return li;
  });
  el('empty-messages').hidden=rows.length>0;
}
function syncComposeBars() {
  const inThread=state.tab==='sms' && state.peer!==null;
  el('readonly-bar').hidden=!inThread || state.sendEnabled;
  el('compose-bar').hidden=!inThread || !state.sendEnabled;
  el('new-sms').hidden=!state.sendEnabled;
}
function openThread(peer) {
  state.scroll=window.scrollY; state.peer=peer; el('conversation-view').hidden=true; el('thread-view').hidden=false;
  const isNew=peer==='';
  el('compose-peer-wrap').hidden=!isNew;
  if(isNew) el('compose-peer').value='';
  syncComposeBars();
  renderThread(); window.scrollTo(0,document.documentElement.scrollHeight);
  if(isNew) el('compose-peer').focus({preventScroll:true}); else el('back').focus({preventScroll:true});
}
function closeThread() { state.peer=null; el('thread-view').hidden=true; el('compose-peer-wrap').hidden=true; el('thread').replaceChildren(); el('conversation-view').hidden=false; syncComposeBars(); window.scrollTo(0,state.scroll); }
function renderThread() {
  if(state.peer===null)return;
  const thread=el('thread'), isNew=state.peer==='', label=isNew?'新建短信':nameFor(state.peer);
  const messages=isNew?[]:state.messages.filter(m=>m.peer===state.peer).reverse();
  const person=el('thread-person');
  const identity=JSON.stringify([state.peer,label]); if(person.signature!==identity){person.replaceChildren(avatar(isNew?'':label),node('strong','truncate',label||state.peer)); person.signature=identity;}
  el('mark-read').hidden=!messages.some(m=>m.unread);
  const atBottom=window.scrollY+window.innerHeight>=document.documentElement.scrollHeight-90;
  const rows=[]; let previous;
  for(const m of messages){
    const date=day.format(m.event_ms), sameDay=previous && day.format(previous.event_ms)===date;
    if(!sameDay) rows.push({key:'date-'+date,signature:date,date});
    const compact=sameDay && previous.direction===m.direction && m.event_ms-previous.event_ms<180000;
    rows.push({key:'m-'+m.id,signature:JSON.stringify([m,compact]),m,compact}); previous=m;
  }
  reconcile(thread,rows,({date,m,compact})=>{
    if(date) return node('li','date',date);
    const li=node('li','bubble-row '+(m.direction==='out'?'out':'in')+(compact?' compact':''));
    const bubble=node('div','bubble',m.body);
    const stateText=m.direction==='out' && m.state ? ' · '+(outboxLabels[m.state]||m.state) : '';
    const time=node('time','bubble-time'+(m.state==='failed'?' failed':''),clock.format(m.event_ms)+stateText);
    time.dateTime=new Date(m.event_ms).toISOString();
    li.append(bubble,time); return li;
  });
  if(atBottom && state.tab==='sms') window.scrollTo(0,document.documentElement.scrollHeight);
}
function applyUnreadBadge(count) {
  try {
    if(!Number.isSafeInteger(count) || count < 0) return;
    const update=count===0?navigator.clearAppBadge?.():navigator.setAppBadge?.(count);
    update?.catch(()=>{});
  } catch {}
}
let pushRefreshVersion=0, deviceRequestVersion=0;
const pushCheckInInterval=15*60*1000;
function subscriptionData(subscription) {
  const {endpoint,keys}=subscription.toJSON();
  return {endpoint,keys};
}
async function refreshPush(ticket) {
  const version=++pushRefreshVersion;
  const current=()=>ticket===state.session && version===pushRefreshVersion;
  try {
    const info=await api('push');
    if(!current()) return;
    state.pushInfo=info.enabled?info:null;
    el('push-devices-open').hidden=!info.enabled;
    if(!info.enabled) {
      el('sms-push-toggle').hidden=true;
      state.pushDevice=null;state.pushSeen=null;
      applyUnreadBadge(0);
      return;
    }
    if(!window.isSecureContext || !('PushManager' in window) || !('serviceWorker' in navigator)) return;
    const registration=await navigator.serviceWorker.getRegistration('/');
    if(!current() || !registration?.active) return;
    const subscription=await registration.pushManager.getSubscription();
    if(!current()) return;
    let device=null;
    if(subscription) {
      const sample=subscriptionData(subscription);
      const key=sample.endpoint+'\u0000'+sample.keys.p256dh+'\u0000'+sample.keys.auth;
      const seen=state.pushSeen;
      const recheck=!seen || seen.key!==key || seen.revision!==info.device_revision || Date.now()-seen.at>=pushCheckInInterval;
      if(recheck) {
        const value=await api('push/check-in',sample);
        if(!current()) return;
        device=value.device;
        state.pushSeen={key,revision:info.device_revision,at:Date.now(),device};
      }else device=seen.device;
    }else state.pushSeen=null;
    state.pushRegistration=registration; state.pushSubscription=subscription; state.pushDevice=device;
    const button=el('sms-push-toggle');
    button.hidden=false;
    button.textContent=device?'关闭此设备通知':'开启网关通知';
    applyUnreadBadge(device?info.unread:0);
  } catch {
    // Notifications are optional. Push setup never blocks the ordinary UI.
  } finally {
    if(current() && el('push-devices-dialog').open) void updateDeviceList(ticket);
  }
}
el('sms-push-toggle').onclick=async()=>{
  if(!state.pushInfo || !state.pushRegistration || state.pushBusy) return;
  const ticket=state.session, button=el('sms-push-toggle'), had=state.pushSubscription, current=state.pushDevice;
  state.pushBusy=true; button.disabled=true;
  try {
    if(had && current){
      await api('push/devices/revoke',{id:current.id});
      await had.unsubscribe();
      applyUnreadBadge(0);
    }else{
      let b64=state.pushInfo.public_key.replace(/-/g,'+').replace(/_/g,'/');
      b64=b64.padEnd(Math.ceil(b64.length/4)*4,'=');
      const applicationServerKey=Uint8Array.from(atob(b64),x=>x.charCodeAt(0));
      // This explicit click can re-enroll an existing browser subscription.
      // A background check-in never re-enrolls a revoked device.
      const subscription=had || await state.pushRegistration.pushManager.subscribe({userVisibleOnly:true,applicationServerKey});
      if(ticket!==state.session) { if(!had) await subscription.unsubscribe(); return; }
      await api('push/register',subscriptionData(subscription));
      notice('网关通知已开启。锁屏仅显示通用提醒。');
    }
  }catch(err){
    if(ticket===state.session) notice('未能确认通知设置，请查看设备列表后再试。');
  }finally{
    state.pushBusy=false; button.disabled=false;
    if(ticket===state.session) {state.pushSeen=null;await refreshPush(ticket);}
  }
};
function renderDevices(devices,ticket) {
  const list=el('push-device-list');
  reconcile(list,devices.map(d=>({key:d.id,signature:JSON.stringify([d.last_seen_ms,d.id===state.pushDevice?.id]),d})),({d})=>{
    const li=node('li'), desc=node('span'), local=d.id===state.pushDevice?.id;
    const label=local?'此浏览器 · '+d.id.slice(0,8):'设备 '+d.id.slice(0,8);
    const when=d.last_seen_ms>0?new Date(d.last_seen_ms):null;
    desc.append(node('strong','',label),node('small','',when && !Number.isNaN(when.valueOf())?'最近访问：'+briefClock.format(when):'最近访问：未知'));
    const revoke=node('button','text-button','撤销');revoke.type='button';revoke.setAttribute('aria-label','撤销 '+label);
    revoke.onclick=async()=>{
      if(ticket!==state.session || !window.confirm('撤销 '+label+' 的网关推送？'))return;
      revoke.disabled=true;
      try {
        await api('push/devices/revoke',{id:d.id});
        if(ticket!==state.session)return;
        state.pushSeen=null;
        el('push-device-result').textContent='已撤销推送。';
        await refreshPush(ticket);
      }catch{if(ticket===state.session)el('push-device-result').textContent='撤销未确认，请重试。';}
      finally{revoke.disabled=false;}
    };
    li.append(desc,revoke);return li;
  });
  if(!devices.length)list.replaceChildren(node('li','','没有推送设备。'));
}
async function updateDeviceList(ticket) {
  const request=++deviceRequestVersion;
  try {
    const devices=await api('push/devices');
    if(ticket===state.session && request===deviceRequestVersion && el('push-devices-dialog').open) renderDevices(devices,ticket);
  } catch {
    if(ticket===state.session && request===deviceRequestVersion)el('push-device-result').textContent='无法读取设备列表。';
  }
}
el('push-devices-open').onclick=()=>{
  const dialog=el('push-devices-dialog');
  if(dialog.open)return;
  el('account-menu').hidden=true;
  el('menu-toggle').setAttribute('aria-expanded','false');
  el('push-device-result').textContent='';
  el('push-device-list').replaceChildren();
  dialog.showModal();
  void updateDeviceList(state.session);
};
navigator.serviceWorker?.ready.then(()=>{if(state.csrf) void refreshPush(state.session);}).catch(()=>{});
window.addEventListener('focus',()=>{if(state.csrf){state.pushSeen=null;void refreshPush(state.session);}});

async function refresh() {
  if(!state.csrf)return;
  if(state.busy){state.pending=true;return;}
  const ticket=state.session;state.busy=true;
  void refreshPush(ticket);
  try {
    const [contacts, modemStatus]=await Promise.all([api('contacts'), api('modem/status').catch(()=>null)]);
    const messages=[], calls=[];
    let before=0;
    for(;;){
      const page=await api('sms/messages'+(before?'?before='+before:''));
      if(ticket!==state.session)return;
      messages.push(...page); if(page.length<30)break;
      const next=page.at(-1).id; if(next<=0 || (before && next>=before)) throw Error('invalid page'); before=next;
    }
    let callBefore=0;
    for(;;){
      const page=await api('calls'+(callBefore?'?before='+callBefore:''));
      if(ticket!==state.session)return;
      calls.push(...page); if(page.length<50)break;
      const next=page.at(-1).id; if(next<=0 || (callBefore && next>=callBefore)) throw Error('invalid call page'); callBefore=next;
    }
    if(ticket!==state.session)return;
    state.contacts=contacts;state.messages=messages.sort(byTime);state.calls=calls;
    state.voiceEnabled=Boolean(modemStatus && modemStatus.voice_enabled);
    if(modemStatus && typeof modemStatus.sms_send==='boolean') state.sendEnabled=modemStatus.sms_send;
    const dl=el('contact-peers'); dl.replaceChildren(...contacts.map(c=>{const o=document.createElement('option');o.value=c.peer;o.label=c.label;return o;}));
    updateLine(modemStatus);
    updateIncomingCallAlert(modemStatus);
    updateSMSReceive(modemStatus);
    syncComposeBars();
    const smsActive=state.sendEnabled || (modemStatus?.sms_receive && modemStatus.sms_receive!=='disabled');
    el('mode-badge').textContent=state.voiceEnabled?(smsActive?'语音 · 短信收发':'语音已启用 · 短信只读'):(smsActive?'短信收发':'只读');
    el('dial-hint').textContent=state.voiceEnabled?'请使用已注册的 SIP 客户端拨号与接听':'拨号功能尚未启用';
    renderList();renderThread();renderContacts();renderCalls();
  } catch(e){if(ticket===state.session)fail(e);}
  finally {state.busy=false;if(state.pending){state.pending=false;void refresh();}}
}
let smsSyncPending=false;
function updateSMSReceive(status){
  const labels={disabled:'真实短信自动接收未启用，历史短信仅供查看',mock:'模拟短信接收（不连接真实网络）',offline:'短信线路离线，可能存在未接收的短信',needs_scan:'短信需要核对，断线期间可能有遗漏',monitoring:'短信接收监听中；送达及 SIM 容量仍取决于运营商和设备'};
  el('sms-receive-state').textContent=smsSyncPending?'正在核对短信，请勿重复操作…':labels[status?.sms_receive] || '短信接收状态未知';
  const button=el('sync-sms');button.hidden=status?.sms_receive!=='needs_scan';
  button.dataset.generation=button.hidden?'':status?.broker?.generation || '';
  button.disabled=smsSyncPending || !button.dataset.generation;
}
el('sync-sms').onclick=async()=>{
  const button=el('sync-sms'), generation=button.dataset.generation, ticket=state.session;
  if(!generation || smsSyncPending || !confirm('将读取 SIM 中的短信以核对遗漏，可能把未读短信标为已读，核对期间电话操作可能延迟；不会删除短信。确认执行一次？'))return;
  smsSyncPending=true;button.disabled=true;el('sms-receive-state').textContent='正在核对短信，请勿重复操作…';
  try{await api('sms/reconcile',{generation,acknowledge:'read_sm_may_mark_read'});if(ticket===state.session)notice('短信核对完成。');}
  catch(e){if(ticket===state.session)notice('短信核对未完成，请检查线路状态；不会自动重试。');}
  finally{smsSyncPending=false;if(ticket===state.session)void refresh();}
};
let recoveryPending=false;
let incomingCallAlertTimer;
function updateIncomingCallAlert(status){
  clearTimeout(incomingCallAlertTimer);
  const alert=el('incoming-call-alert'), deadline=status?.incoming_call_alert_until_ms;
  const remaining=Number.isSafeInteger(deadline)?Math.min(60000,deadline-Date.now()):0;
  alert.hidden=remaining<=0;
  if(remaining>0) incomingCallAlertTimer=setTimeout(()=>{alert.hidden=true;},remaining);
}
function updateLine(status){
  const b=status?.broker, button=el('recover-line');
  el('line-panel').hidden=!status?.voice_enabled;
  button.dataset.generation=status?.recovery_available && b?.generation || '';
  button.disabled=recoveryPending || !button.dataset.generation;
  const online=['connected','reconnected'].includes(b?.state);
  el('line-state').textContent=recoveryPending?'正在请求恢复…':b?.lease_present?'通话中':online?'线路就绪':b?.state==='reconciling'?'正在核对线路…':status?.recovery_available?'线路已停用，可恢复':'线路未就绪，暂不可恢复';
}
el('recover-line').onclick=async()=>{
  const button=el('recover-line'), generation=button.dataset.generation, ticket=state.session;
  if(!generation || recoveryPending || !confirm('确认手机与 SIP 两端均已挂断？将重新连接模组并核对空闲状态，不会重拨或清除媒体锁。'))return;
  recoveryPending=true;button.disabled=true;
  try{
    await api('calls/recover',{generation,both_ended:true});
    if(ticket===state.session)notice('恢复请求已提交，请等待线路就绪后再拨号。');
  }catch(e){if(ticket===state.session)fail(e);}
  finally{recoveryPending=false;if(ticket===state.session)void refresh();}
};
function formatDuration(ms) {
  const sec=Math.max(1,Math.round(ms/1000)), h=Math.floor(sec/3600), m=Math.floor((sec%3600)/60), s=sec%60;
  if(h>0) return h+'小时'+String(m).padStart(2,'0')+'分';
  if(m>0) return m+'分'+String(s).padStart(2,'0')+'秒';
  return s+'秒';
}
function callSummary(c) {
  if(c.direction==='in') {
    if(c.status==='answered') return '呼入 · 通话 '+formatDuration(c.duration_ms);
    if(c.status==='missed') return '未接来电';
    if(c.status==='rejected') return '来电已拒接';
    return '来电未接通';
  }
  if(c.status==='answered') return '呼出 · 通话 '+formatDuration(c.duration_ms);
  return '呼出 · 未接通';
}
function renderCalls() {
  const q=el('call-search').value.trim().toLocaleLowerCase(), filter=el('call-filter').value;
  const rows=[];
  for(const c of state.calls) {
    const label=nameFor(c.peer) || c.label || '';
    const display=label || c.peer || '未知号码';
    if(filter==='missed' && !(c.direction==='in' && (c.status==='missed' || c.status==='rejected'))) continue;
    if((filter==='in' || filter==='out') && c.direction!==filter) continue;
    const summary=callSummary(c);
    if(q && !(display+' '+c.peer+' '+summary).toLocaleLowerCase().includes(q)) continue;
    const missed=c.direction==='in' && c.status!=='answered';
    rows.push({key:'call-'+c.id,c,label,display,summary,missed,signature:JSON.stringify([c,label,missed])});
  }
  reconcile(el('calls-list'),rows,({c,label,display,summary,missed})=>{
    const li=node('li',missed?'call-missed':''), button=node('button','row-button'); button.type='button';
    if(c.peer) button.onclick=()=>{selectTab('contacts');contactDetail({peer:c.peer,label});};
    else button.disabled=true;
    const content=node('span','row-content'), heading=node('span','row-heading');
    const timeText=day.format(c.started_ms)===day.format(Date.now())?clock.format(c.started_ms):briefClock.format(c.started_ms);
    const timeNode=node('time','row-time',timeText); timeNode.dateTime=new Date(c.started_ms).toISOString();
    heading.append(node('strong','truncate',display),timeNode);
    const detail=label && c.peer ? summary+' · '+c.peer : summary;
    content.append(heading,node('span','preview',detail));
    button.append(avatar(label),content);
    if(c.peer) { const side=node('span','row-side'); side.append(icon('chevron')); button.append(side); }
    li.append(button); return li;
  });
  el('empty-calls').hidden=rows.length>0;
}
function renderContacts() {
  const q=el('contact-search').value.trim().toLocaleLowerCase(), root=el('contact-list');
  const filtered=state.contacts.filter(c=>(c.label+' '+c.peer).toLocaleLowerCase().includes(q));
  if(!filtered.length){root.replaceChildren(node('p','empty','没有符合条件的联系人'));return;}
  const sections=new Map();
  for(const c of filtered){const ch=Array.from(c.label.trim())[0]?.toUpperCase(), group=ch && /\p{L}/u.test(ch)?ch:'#';if(!sections.has(group))sections.set(group,[]);sections.get(group).push(c);}
  const models=[...sections].sort(([a],[b])=>a.localeCompare(b,'zh-CN')).map(([group,items])=>({key:group,signature:JSON.stringify(items),items}));
  reconcile(root,models,({key,items})=>{
    const section=node('section','contact-group'), list=node('ul','rows');section.append(node('h2','group-title',key),list);
    for(const c of items){const li=node('li'), b=node('button','row-button'); b.type='button'; b.onclick=()=>contactDetail(c);const content=node('span','row-content'); content.append(node('strong','truncate',c.label),node('span','preview',c.peer));b.append(avatar(c.label),content,icon('chevron'));li.append(b);list.append(li);}
    return section;
  });
}
function contactDetail(c={label:'',peer:''}) {
  el('contact-list').hidden=true;el('contact-detail').hidden=false;
  const form=el('contact-form');form.elements.label.value=c.label;form.elements.peer.value=c.peer;form.elements.peer.readOnly=Boolean(c.peer);
  el('contact-person').replaceChildren(avatar(c.label),node('h2','',c.label||'新增联系人'));form.elements.label.focus();
}
function closeContact(){el('contact-detail').hidden=true;el('contact-list').hidden=false;el('contact-form').reset();el('contact-person').replaceChildren();}
function selectTab(tab){state.tab=tab;syncComposeBars();el('account-menu').hidden=true;el('menu-toggle').setAttribute('aria-expanded','false');for(const b of document.querySelectorAll('[data-tab]')){const active=b.dataset.tab===tab;el('tab-'+b.dataset.tab).hidden=!active;if(active)b.setAttribute('aria-current','page');else b.removeAttribute('aria-current');}window.scrollTo(0,0);}
function reset(){
  state.session++;state.events?.close();state.events=null;state.csrf='';state.peer=null;state.messages=[];state.contacts=[];state.calls=[];state.voiceEnabled=false;state.sendEnabled=false;state.pushInfo=null;state.pushRegistration=null;state.pushSubscription=null;state.pushDevice=null;state.pushSeen=null;el('sms-push-toggle').hidden=true;el('push-devices-open').hidden=true;el('push-device-list').replaceChildren();el('push-device-result').textContent='';if(el('push-devices-dialog').open)el('push-devices-dialog').close();applyUnreadBadge(0);state.pending=false;state.scroll=0;
  el('app').hidden=true;el('login-view').hidden=false;el('conversation-view').hidden=false;el('thread-view').hidden=true;el('compose-peer-wrap').hidden=true;
  for(const id of ['conversations','thread','thread-person','contact-list','calls-list','contact-peers'])el(id).replaceChildren();
  for(const id of ['search','contact-search','call-search','call-filter','dial-number','direction','peer','compose-peer','compose-text'])el(id).value='';
  syncComposeBars();
  updateLine(null);updateSMSReceive(null);
  updateIncomingCallAlert(null);
  el('empty-calls').hidden=false;el('mode-badge').textContent='只读';el('dial-hint').textContent='拨号功能尚未启用';
  el('peer').replaceChildren(new Option('全部会话',''));el('peer').signature=null;el('thread-person').signature=null;
  el('filters').hidden=true;el('filters-toggle').setAttribute('aria-expanded','false');el('account-menu').hidden=true;el('menu-toggle').setAttribute('aria-expanded','false');
  closeContact();selectTab('sms');
}
function signed(info){
  state.session++;state.csrf=info.csrf;state.sendEnabled=Boolean(info.send_enabled);syncComposeBars();el('login-view').hidden=true;el('app').hidden=false;notice();
  state.events?.close();state.events=new EventSource('/api/v1/events');state.events.addEventListener('refresh',()=>void refresh());
  state.events.addEventListener('open',()=>{if(state.csrf){state.pushSeen=null;void refreshPush(state.session);}});
  const ticket=state.session;
  state.events.onerror=()=>{if(ticket===state.session && state.events.readyState===EventSource.CLOSED) void refresh();};
  void refresh();
}
el('login').onsubmit=async e=>{e.preventDefault();const form=e.currentTarget;try{signed(await api('login',{password:form.elements.password.value}));}catch(e){fail(e);}finally{form.reset();}};
el('logout').onclick=async()=>{try{await api('logout',{});pendingSMS.clear();reset();notice();}catch(e){fail(e);}};
el('menu-toggle').onclick=()=>{const menu=el('account-menu'), open=menu.hidden;menu.hidden=!open;el('menu-toggle').setAttribute('aria-expanded',String(open));};
document.addEventListener('click',e=>{if(!e.target.closest('.menu-wrap')){el('account-menu').hidden=true;el('menu-toggle').setAttribute('aria-expanded','false');}});
el('filters-toggle').onclick=()=>{const open=el('filters').hidden;el('filters').hidden=!open;el('filters-toggle').setAttribute('aria-expanded',String(open));};
el('search').oninput=el('peer').onchange=el('direction').onchange=renderList;
el('back').onclick=closeThread;
el('new-sms').onclick=()=>openThread('');
el('compose-text').onkeydown=e=>{if(e.key==='Enter' && !e.shiftKey && !e.isComposing){e.preventDefault();el('compose-bar').requestSubmit();}};
el('compose-bar').onsubmit=async e=>{
  e.preventDefault();
  if(sendingSMS || !state.sendEnabled)return;
  const activePeer=state.peer, draft=el('compose-text'), to=el('compose-peer');
  const target=(activePeer===''?to.value:activePeer||'').trim(), text=draft.value.trim();
  if(!target || !text){notice('请填写收件人号码和短信内容。');return;}
  const fingerprint=JSON.stringify([target,text]);
  let idem=pendingSMS.get(fingerprint);
  if(!idem) {
    if(pendingSMS.size>=32){notice('待确认短信过多。请先检查发送记录，再重试之前的短信。');return;}
    idem=makeIdemKey();
    pendingSMS.set(fingerprint,idem);
  }
  const btn=el('compose-send'), ticket=state.session;
  sendingSMS=true;btn.disabled=true;
  try{
    await api('sms/send',{number:target,text},{'Idempotency-Key':idem});
    pendingSMS.delete(fingerprint);
    if(ticket!==state.session)return;
    if(state.peer===activePeer && draft.value.trim()===text && (activePeer!=='' || to.value.trim()===target)){
      draft.value='';
      if(state.peer===''){state.peer=target;el('compose-peer-wrap').hidden=true;}
    }
    notice();
    await refresh();
    window.scrollTo(0,document.documentElement.scrollHeight);
  }catch(err){
    if(ticket===state.session){
      if(statuses[err.message])fail(err);
      else notice('发送结果暂未确认。请在此页面重试原内容，不会重复入队。');
    }
  }finally{sendingSMS=false;btn.disabled=false;}
};
el('mark-read').onclick=async()=>{const button=el('mark-read'), peer=state.peer, ticket=state.session;button.disabled=true;try{for(const m of state.messages.filter(m=>m.peer===peer && m.unread)){if(ticket!==state.session)return;await api('sms/messages/read',{id:m.id});}}catch(e){fail(e);}finally{button.disabled=false;void refresh();}};
el('contact-search').oninput=renderContacts;el('add-contact').onclick=()=>contactDetail();el('close-contact').onclick=closeContact;
el('call-search').oninput=el('call-filter').onchange=renderCalls;
el('contact-form').onsubmit=async e=>{e.preventDefault();const form=e.currentTarget;try{await api('contacts',{label:form.elements.label.value.trim(),peer:form.elements.peer.value.trim()});closeContact();void refresh();}catch(e){fail(e);}};
for(const button of document.querySelectorAll('[data-tab]'))button.onclick=()=>selectTab(button.dataset.tab);
for(const digit of '123456789*0#'){const button=node('button','',digit);button.type='button';button.onclick=()=>{el('dial-number').value=(el('dial-number').value+digit).slice(0,16);};el('keypad').append(button);}
el('erase').onclick=()=>{el('dial-number').value=el('dial-number').value.slice(0,-1);};
api('session').then(signed).catch(()=>{});
