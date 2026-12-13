'use strict';
const el = id => document.getElementById(id);
let csrf = '', cursor = 0, events, retryKey, draft;
const label = {queued:'排队',sending:'发送中',submitted:'已提交（未确认送达）',delivered:'已送达',failed:'失败',unknown:'结果未知，请勿重复发送'};
async function request(path, opt = {}) {
  const res = await fetch('/api/v1/' + path, {...opt, cache:'no-store'});
  if (!res.ok) throw Error((await res.json()).error);
  return res.json();
}
function post(path, value, more = {}) { return request(path, {method:'POST', headers:{'Content-Type':'application/json','X-CSRF-Token':csrf,...more}, body:JSON.stringify(value)}); }
async function render(more=false) {
  const peer=el('peer').value;
  const query=new URLSearchParams({peer,direction:el('direction').value,q:el('search').value});
  if(more && cursor) query.set('before', cursor);
  const rows = await request('sms/messages?' + query);
  if (!more) {
    const conversations=await request('sms/conversations');
    const select=el('peer'), all=new Option('全部会话','');
    select.replaceChildren(all);
    for(const c of conversations) select.add(new Option((c.label || c.peer)+(c.unread?' · 未读 '+c.unread:''),c.peer));
    if(peer && !Array.from(select.options).some(o=>o.value===peer)) select.add(new Option(peer,peer));
    select.value=peer;
  }
  if (!more) el('list').replaceChildren();
  for (const m of rows) {
    const item = document.createElement('li');
    const head = document.createElement('strong'); head.textContent = `${m.direction === 'in' ? '收件' : '发件'} · ${m.peer}`;
    const body = document.createElement('p'); body.textContent = m.body;
    const meta = document.createElement('small'); meta.textContent = [m.unread?'未读':'',label[m.state],new Date(m.event_ms).toLocaleString()].filter(Boolean).join(' · ');
    item.append(head,body,meta);
    if(m.unread){const read=document.createElement('button');read.textContent='标为已读';read.onclick=()=>post('sms/messages/read',{id:m.id}).then(()=>render()).catch(setError);item.append(' ',read);}
    if(!el('send').hidden){const reply=document.createElement('button');reply.textContent='回复';reply.onclick=()=>{el('send').number.value=m.peer;el('send').text.focus();};item.append(' ',reply);}
    el('list').append(item);
  }
  cursor = rows.at(-1)?.id ?? 0; el('more').hidden = rows.length < 30;
}
async function renderModem() {
  const s=await request('modem/status');
  if (!s) {el('modem').textContent='状态不可用';return;}
  const b=s.broker||{}, report=s.capabilities;
  const lines=[`连接：${b.state||'未知'} (${s.transport||'未知'})`];
  if(report){
    lines.push(`代次：${report.generation}`,`更新时间：${new Date(report.updated).toLocaleString()}`);
    const fields={'AT+CGMI':'厂商','AT+CGMM':'型号','AT+CGMR':'固件','AT+COPS?':'运营商','AT+CPIN?':'SIM','AT+CSQ':'信号','AT+CEREG?':'LTE 注册','AT+CPMS?':'短信存储','AT+CNMI?':'短信通知','AT+CMGF?':'短信模式'};
    for(const r of report.results){if(fields[r.command])lines.push(`${fields[r.command]}：${r.lines?.join(' ')||r.outcome}`);}
    const cpms=report.results.find(r=>r.command==='AT+CPMS?')?.lines?.[0];
    const m=cpms?.match(/^\+CPMS:\s*"([^"]+)",(\d+),(\d+),"([^"]+)",(\d+),(\d+),"([^"]+)",(\d+),(\d+)$/);
    if(m){for(let i=0;i<3;i++){const name=m[1+i*3],used=Number(m[2+i*3]),total=Number(m[3+i*3]);lines.push(`${['读取','写入','接收'][i]}存储：${name} ${used}/${total}`);if(total>0&&used<=total){lines.push(`剩余：${total-used}`);if(used/total>=0.9)lines.push(used===total?'警告：短信存储已满':'警告：短信存储接近满载');}}lines.push('各存储角色可能重叠，容量不可相加');}
  }else lines.push('能力快照不可用或正在查询');
  el('modem').textContent=lines.join('\n');
}
async function renderContacts() {
  const contacts=await request('contacts'); el('contacts').replaceChildren();
  for(const c of contacts){const li=document.createElement('li'), name=document.createElement('strong'), number=document.createElement('p');name.textContent=c.label;number.textContent=c.peer;li.append(name,number);el('contacts').append(li);}
}
const titles={calls:'电话',sms:'信息',contacts:'联系人',dial:'拨号键盘'};
for(const button of document.querySelectorAll('[data-tab]')) button.onclick=()=>{
  for(const tab of Object.keys(titles)) el('tab-'+tab).hidden=tab!==button.dataset.tab;
  for(const b of document.querySelectorAll('[data-tab]')) b.removeAttribute('aria-current');
  button.setAttribute('aria-current','page');el('title').textContent=titles[button.dataset.tab];
  if(button.dataset.tab==='contacts') renderContacts().catch(setError);
};
for(const digit of ['1','2','3','4','5','6','7','8','9','*','0','#']){const button=document.createElement('button');button.type='button';button.textContent=digit;button.onclick=()=>{el('dial-number').value+=digit;};el('keypad').append(button);}
el('contact-form').onsubmit=async e=>{e.preventDefault();const form=e.currentTarget;try{await post('contacts',{label:form.label.value,peer:form.peer.value});form.reset();await renderContacts();}catch(e){setError(e);}};
function signed(info) {
  csrf=info.csrf; el('login').hidden=true; el('inbox').hidden=false; el('send').hidden=!info.send_enabled;
  el('status').textContent=info.send_enabled?'模拟模式':'只读';
  events?.close(); events=new EventSource('/api/v1/events'); events.addEventListener('refresh', () => {render().catch(() => {});renderModem().catch(()=>{});});
  renderModem().catch(()=>{});
  return render();
}
function setError(e) { el('status').textContent = '操作未完成：' + e.message; }
el('login').onsubmit=async e=>{e.preventDefault(); const form=e.currentTarget; try { await signed(await post('login',{password:form.password.value})); } catch(e) { setError(e); } finally {form.reset();}};
el('send').onsubmit=async e=>{
  e.preventDefault();const form=e.currentTarget, send=form.querySelector('button');
  const value={number:form.number.value,text:form.text.value}, raw=JSON.stringify(value);
  if (draft!==raw) { const key=new Uint8Array(16);crypto.getRandomValues(key); retryKey=Array.from(key,x=>x.toString(16).padStart(2,'0')).join(''); draft=raw; }
  send.disabled=true;
  try { await post('sms/send',value,{'Idempotency-Key':retryKey}); form.reset(); draft=null; await render(); } catch(e) {setError(e);} finally{send.disabled=false;}
};
el('more').onclick=()=>render(true).catch(setError);
el('filter').onsubmit=e=>{e.preventDefault();render().catch(setError);};
el('logout').onclick=async()=>{try{await post('logout',{});events?.close();el('list').replaceChildren();el('inbox').hidden=true;el('login').hidden=false;el('status').textContent='已退出';csrf='';draft=null;el('send').reset();}catch(e){setError(e);}};
request('session').then(signed).catch(()=>{});
