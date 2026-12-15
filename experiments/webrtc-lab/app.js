'use strict';
const el = id => document.getElementById(id);
const status = msg => { el('status').textContent = msg; };
let csrf = '', live = null, busy = false;
const ready = () => { el('start').disabled = !csrf || busy || !!live; el('stop').disabled = !live; };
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
el('start').onclick=async()=>{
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
    const answer=await api('offer',{sdp:pc.localDescription.sdp},run.abort.signal);
    if(live!==run){await sendEnd(answer.id);return;}
    run.id=answer.id;
    await pc.setRemoteDescription({type:'answer',sdp:answer.sdp});
  }catch(e){
    if(live===run) finish(run,e.message==='busy'?'已有测试正在进行':e.name==='NotAllowedError'?'麦克风未授权':'回声测试未连接');
  }finally{busy=false;ready();}
};
el('stop').onclick=()=>{if(live) finish(live,'你已结束测试');};
window.addEventListener('pagehide',()=>{if(live) finish(live,'测试结束');});
if(!window.isSecureContext||!navigator.mediaDevices||!window.RTCPeerConnection){
  status('需用支持 WebRTC 的浏览器打开本机地址');
}else{
  api('session').then(data=>{csrf=data.csrf;if(data.mock_sip) el('mode').textContent='已启用本机模拟 SIP 转发。回声经过替身 SIP/RTP，不接触任何电话线路。';status('已就绪，点击按钮才会启用麦克风');ready();})
    .catch(()=>status('未通过本机实验认证'));
}
