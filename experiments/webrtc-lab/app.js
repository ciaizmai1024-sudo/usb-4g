'use strict';
const el = id => document.getElementById(id);
const status = msg => { el('status').textContent = msg; };
let csrf = '', live = null, busy = false, ringID = '', ringTimer = null;
const ready = () => {
  el('start').disabled = !csrf || busy || !!live || !!ringID;
  el('stop').disabled = !live;
  el('ring').disabled = !csrf || busy || !!live || !!ringID;
  el('answer').disabled = !ringID || busy || !!live;
  el('reject').disabled = !ringID || busy || !!live;
};
async function api(path, body, signal, keepalive=false) {
  const init={cache:'no-store',signal,keepalive};
  if(body!==undefined) Object.assign(init,{method:'POST',headers:{'Content-Type':'application/json','X-CSRF-Token':csrf},body:JSON.stringify(body)});
  const r=await fetch('/api/'+path,init);
  const data=await r.json();
  if(!r.ok) throw Error(data.error);
  return data;
}
function sendEnd(id){
  return id ? api('end',{id},undefined,true).catch(()=>{}) : Promise.resolve();
}
function finish(run,message){
  if(run!==live) return;
  live=null;
  run.abort.abort();
  clearTimeout(run.timer);
  run.stream?.getTracks().forEach(track=>track.stop());
  run.pc?.close();
  el('speaker').srcObject=null;
  void sendEnd(run.id);
  status(message);
  ready();
}
function gather(pc,signal) {
  if(pc.iceGatheringState==='complete') return Promise.resolve();
  return new Promise((resolve,reject)=>{
    const clean=()=>{
      signal.removeEventListener('abort', abort);
      pc.removeEventListener('icegatheringstatechange', check);
      clearTimeout(timer);
    };
    const check=()=>{if(pc.iceGatheringState==='complete'){clean();resolve();}};
    const abort=()=>{clean();reject(Error('cancelled'));};
    const timer=setTimeout(()=>{clean();reject(Error('gather_timeout'));},3500);
    signal.addEventListener('abort',abort,{once:true});
    pc.addEventListener('icegatheringstatechange',check);
    signal.aborted ? abort() : check();
  });
}
async function runRTC(incoming=''){
  if(!csrf||busy||live) return;
  const run={abort:new AbortController(),id:'',timer:null,pc:null,stream:null};
  live=run;busy=true;ready();
  status('等待麦克风权限');
  try{
    // Permission is triggered directly by the user click.
    const stream=await navigator.mediaDevices.getUserMedia({audio:true,video:false});
    if(live!==run){stream.getTracks().forEach(track=>track.stop());return;}
    run.stream=stream;
    run.timer=setTimeout(()=>finish(run,'测试结束'),60000);
    const pc=new RTCPeerConnection({iceServers:[]}); run.pc=pc;
    const tr=pc.addTransceiver(stream.getAudioTracks()[0],{direction:'sendrecv',streams:[stream]});
    const codecs=RTCRtpReceiver.getCapabilities('audio').codecs.filter(c=>c.mimeType.toLowerCase()==='audio/pcmu');
    if(!codecs.length||typeof tr.setCodecPreferences!=='function') throw Error('no_pcmu');
    tr.setCodecPreferences(codecs);
    pc.ontrack=e=>{if(live===run) el('speaker').srcObject=e.streams[0] || new MediaStream([e.track]);};
    pc.onconnectionstatechange=()=>{
      if(live!==run) return;
      if(pc.connectionState==='connected') status('已连接，讲话可听到回声');
      if(['closed','failed','disconnected'].includes(pc.connectionState)) finish(run,'媒体已断开');
    };
    status('正在协商本机回声');
    await pc.setLocalDescription(await pc.createOffer());
    await gather(pc,run.abort.signal);
    const sdp=pc.localDescription.sdp;
    const answer=incoming?await api('answer',{id:incoming,sdp},run.abort.signal):await api('offer',{sdp},run.abort.signal);
    if(incoming && ringID===incoming) clearRing();
    if(live!==run){await sendEnd(answer.id);return;}
    run.id=answer.id;
    await pc.setRemoteDescription({type:'answer',sdp:answer.sdp});
  }catch(e){
    if(live===run) finish(run,e.message==='busy'?'已有测试正在进行':e.name==='NotAllowedError'?'麦克风未授权':'回声测试未连接');
  }finally{busy=false;ready();}
}
function clearRing(){
  ringID=''; clearInterval(ringTimer); ringTimer=null; ready();
}
el('start').onclick=()=>void runRTC();
el('answer').onclick=()=>{if(ringID) void runRTC(ringID);};
el('reject').onclick=async()=>{
  if(!ringID||busy||live) return;
  const id=ringID; busy=true; ready();
  try{await api('reject',{id}); if(ringID===id){clearRing(); status('已拒接模拟来电');}}
  catch{if(ringID===id)status('模拟来电已结束或暂时无法拒接');}
  finally{busy=false;ready();}
};
el('ring').onclick=async()=>{
  if(busy||live||ringID) return;
  busy=true;ready();
  try{
    ringID=(await api('ring',{})).id;
    status('有一通本机模拟来电，接听前不会启用麦克风');
    ringTimer=setInterval(async()=>{
      if(busy||live||!ringID)return;
      const expected=ringID;
      try{if((await api('ring')).id!==expected&&ringID===expected){clearRing();status('模拟来电已结束');}}catch{}
    },600);
  }catch{status('本机模拟来电无法建立或线路忙');}
  finally{busy=false;ready();}
};
el('stop').onclick=()=>{if(live) finish(live,'你已结束测试');};
window.addEventListener('pagehide',()=>{if(live) finish(live,'测试结束');});
if(!window.isSecureContext||!navigator.mediaDevices||!window.RTCPeerConnection){
  status('需用支持 WebRTC 的浏览器打开本机地址');
}else{
  api('session').then(data=>{csrf=data.csrf;if(data.mock_sip){el('mode').textContent='已启用本机模拟 SIP 转发和来电，不接触任何电话线路。';el('incoming').hidden=false;}status('已就绪，点击按钮才会启用麦克风');ready();})
    .catch(()=>status('未通过本机实验认证'));
}
