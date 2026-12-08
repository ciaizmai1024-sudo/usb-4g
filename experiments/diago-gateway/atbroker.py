#!/usr/bin/env python3
"""Isolated AT broker prototype. Fake mode opens only a PTY; real device mode
is opt-in, takes an exclusive lock and refuses to run if another AT owner
holds the port. Call support is one configured number only; there is no SMS
application protocol or configuration sequence in real mode yet, so it is not
a production replacement for the running SMSATBOX bridge.

Optional dial/hangup is restricted to one configured number. A read-only
incoming URC snapshot is available to the current-UID Unix client; answer, SIM
delete and general AT APIs are absent. The broker exposes a PTY for a fake app and a
root/current-UID Unix socket. It is intentionally fail-closed after ambiguous
CMGS, timeout, or device generation change. Do not replace the running
SMSATBOX bridge with this harness: real mode performs no SMS initialization or
SMS application protocol and has no production cutover story yet.
"""
import argparse
import errno
import fcntl
import hashlib
import json
import os
import re
import secrets
import selectors
import signal
import socket
import stat
import struct
import sys
import termios
import time
import tty
from collections import deque
from dataclasses import dataclass

MAX_LINE=512
MAX_QUEUE=16
MAX_CLIENTS=8
TIMEOUT=10.0
# A mobile-originated call can stay invisible to AT+CLCC for a moment after ATD
# is accepted. Inside this bounded grace an empty CLCC is a wait, not proof that
# the call identity is broken. It never authorises a retry or a blind hangup.
DIAL_PENDING_GRACE=15.0
FINAL={b'OK',b'ERROR',b'NO CARRIER',b'BUSY',b'NO ANSWER',b'NO DIALTONE'}
# A voice-domain dial is normally answered with OK plus call URCs, but this
# firmware answered a real mobile-originated voice dial with a bare CONNECT.
# It is a genuine result code, so it must not be treated as unmodelled output.
VOICE_CONNECT_FINAL={b'CONNECT'}
SAFE_APP=re.compile(rb'AT(?:[+*][A-Z0-9_]+(?:\?|=\?|=[0-9A-Z,?" _.-]+)?|E[01]|V[01]|Q[01])?\Z')
# A deliberately wider passthrough for a future SMSATBOX-compatible takeover.
# It still refuses compound commands and the destructive message deletion.
SAFE_APP_COMPAT=re.compile(rb'AT[+*A-Za-z0-9_ =?,"().:/+-]*\Z')
# Commands observed in the deployed SMSATBOX 4.1.0 binary. Kept as an offline
# compatibility fixture; the list contains no subscriber data or identifiers.
UPSTREAM_AT_COMMANDS=(
 'AT+CCHC=','AT+CCHO="A0000005591010FFFFFFFF8900000100"','AT+CEREG?','AT+CFUN=0','AT+CFUN=1',
 'AT+CGACT=','AT+CGACT?','AT+CGDCONT=','AT+CGDCONT?','AT+CGLA ','AT+CGLA=?','AT+CGMI','AT+CGMM',
 'AT+CGMR','AT+CGREG','AT+CGREG?','AT+CHUP','AT+CIMI','AT+CIREG?','AT+CLIP=1','AT+CMEE=1',
 'AT+CMGD=','AT+CMGF=0','AT+CMGF=1','AT+CMGL=4','AT+CMGR=','AT+CMGR=0','AT+CMGS=','AT+CMGS="',
 'AT+CNMI=2,1,0,0,0','AT+CNUM','AT+COPS=?','AT+COPS?','AT+COPS=0','AT+COPS=1,2,"','AT+CPIN?',
 'AT+CPMS?','AT+CPMS="SM","SM","SM"','AT+CRC=1','AT+CREG','AT+CREG?','AT+CRSM=176,28609,0,0,0',
 'AT+CRSM=178,28609,','AT+CRSM=192,28609,0,0,15','AT+CSCA?','AT+CSCS="GSM"','AT+CSQ','ATE0',
 'AT+GSN','AT+MCCID','AT+MEID?','AT+MHTTPCFG="cached",','AT+MHTTPCFG="encoding",',
 'AT+MHTTPCFG="timeout",','AT+MHTTPCONTENT=','AT+MHTTPCREATE ','AT+MHTTPCREATE="','AT+MHTTPDEL=',
 'AT+MHTTPHEADER=','AT+MHTTPREAD=','AT+MHTTPREQUEST=','AT+MHTTPTERM','AT+MHTTPTERM=')
ALWAYS_BLOCKED=(b'CMGD',b'CMGW',b'CMSS',b'CNMA',b'CFUN',b'CEMODE',b'REGRW')
# Read-only AT available to IPC callers. It exists so the gateway can verify
# the diagnostic audio firmware (AT+CGMR plus fixed-address RAM reads) without
# owning the port. Writes, subscriber identifiers and unbounded reads are
# excluded on purpose; AT*REGRW is accepted only in its read form.
READONLY_AT=re.compile(rb'^(?:AT\+CGMR|AT\+CSQ|AT\+COPS\?|AT\+CREG\?|AT\+CEREG\?|AT\+CGATT\?|AT\+CGDCONT\?)$')
# Only the fixed identity addresses used by the pinned voice verifier are
# admitted. The operation letter is case-sensitive; no arbitrary RAM probing.
VERIFIED_RAM_READ_ADDRESSES=frozenset((b'802B06A8',b'802EE5B4',b'802EE5B8',b'802EE5BC',b'802B06AC',b'802B06B0',b'8030F2B8',b'8030EA0C',b'8030F2D4',b'802B0EFC',b'802B0F04',b'802B111C',b'802B1124'))
READONLY_RAM_READ=re.compile(rb'^AT\*REGRW=r,([0-9A-Fa-f]{8})$')
def verified_ram_read(raw):
    match=READONLY_RAM_READ.fullmatch(raw)
    return match is not None and match.group(1).upper() in VERIFIED_RAM_READ_ADDRESSES
# Compat mode mirrors the deployed bridge more closely but keeps a small set of
# radio/SIM-altering writes blocked until each is individually reviewed.
COMPAT_BLOCKED=(b'CMGD',b'CFUN',b'CEMODE',b'REGRW')

def command_allowed(cmd,mode='strict'):
    """cmd is a single AT line; case is normalized only for the allow decision."""
    if isinstance(cmd,str): cmd=cmd.encode('ascii','ignore')
    cmd=cmd.upper()
    blocked = ALWAYS_BLOCKED if mode=='strict' else COMPAT_BLOCKED
    if mode not in ('strict','compat') or b';' in cmd: return False
    # Call control belongs to the broker's authenticated IPC, never the app:
    # an uncoordinated app dial or hangup would bypass line state and policy.
    if cmd.startswith(b'ATD') or cmd in (b'ATA', b'ATA+', b'AT+CHUP'): return False
    if not (SAFE_APP if mode=='strict' else SAFE_APP_COMPAT).fullmatch(cmd): return False
    return not any(b in cmd for b in blocked)
URC_PREFIX=(b'+CMTI:',b'+CMT:',b'+CDS:',b'+CBM:',b'+CLIP:',b'+CRING:',b'+CEND:',b'+CCWA:',b'+CREG:',b'+CEREG:',b'+CGEV:',b'+CLCC:')
CLCC_CORE=re.compile(rb'^\+CLCC:\s*([0-9]{1,3})\s*,\s*([01])\s*,\s*([0-5])\s*,\s*([0-9]{1,2})\s*,\s*([01])(?:\s*,|\s*$)')
CLIP_NUMBER=re.compile(rb'^\+CLIP:\s*"(\+?[0-9]{3,15})"\s*(?:,|$)')
CRING_VOICE=re.compile(rb'^\+CRING:\s*VOICE(?:\s*,|\s*$)')

@dataclass
class Transaction:
    owner: str
    command: bytes
    client: object=None
    ident: object=None
    deadline: float=0
    payload: bool=False
    prompted: bool=False
    payload_bytes: int=0
    lines: list=None
    method: str=''
    number: str=''
    stage: str=''
    lease: str=''
    abandoned: bool=False
    urc_epoch: int=0
    send_epoch: int=0
    trailing_boundary: bool=False
    clcc: dict=None
    event_id: str=''
    incoming_ended: bool=False
    call_ended: bool=False

def device_identity(path, allow_pty=False):
    """Stable identity for an AT device path: resolved char device plus, when
    present, its USB topology. A reconnect usually changes both rdev and slot.
    This is a change detector, not an authentication of the modem itself."""
    real=os.path.realpath(path)
    try: info=os.stat(real)
    except OSError as exc: raise ValueError('device unavailable: %s' % exc.strerror)
    if not stat.S_ISCHR(info.st_mode): raise ValueError('path is not a character device')
    if re.fullmatch(r'/dev/pts/[0-9]+', real) and not allow_pty: raise ValueError('pseudo terminal is not a real device')
    sysfs=os.path.realpath('/sys/class/tty/%s/device' % os.path.basename(real))
    usb=None
    if not sysfs.endswith('/device') and '/usb' in sysfs:
        usb=sysfs[sysfs.index('/usb')+1:]
    return {'path':real,'rdev':info.st_rdev,'usb':usb}

class Broker:
    def __init__(self,port,sock,ready=None,authorized_number=None,real=False,allow_pty_for_real_tests=False,app_filter='strict',allow_any_number=False,call_max_seconds=60):
        # Fake mode only accepts a pseudo terminal. Real mode is a separate,
        # opt-in path: it still refuses /dev/pts (except an explicit test-only
        # override) and takes an exclusive advisory lock, so it cannot silently
        # share the port with an existing AT owner.
        self.real=real;self.allow_pty_for_real_tests=allow_pty_for_real_tests;self.app_filter=app_filter
        if app_filter not in ('strict','compat'): raise ValueError('unknown app filter')
        if not real and not re.fullmatch(r'/dev/pts/[0-9]+',port):
            raise ValueError('prototype requires /dev/pts/N fake modem')
        if real:
            if authorized_number is None and not allow_any_number:
                raise ValueError('real device requires an explicit one-shot number or --allow-any-number')
            identity=device_identity(port, allow_pty_for_real_tests)
            port=identity['path']
        if authorized_number is not None and not re.fullmatch(r'\+?[0-9]{3,15}',authorized_number):
            raise ValueError('invalid test number')
        if not isinstance(call_max_seconds,(int,float)) or not 1<=call_max_seconds<=7200:
            raise ValueError('call_max_seconds must be between 1 and 7200')
        self.allow_any_number=bool(allow_any_number)
        self.port=port;self.sockpath=sock;self.ready=ready;self.authorized_number=authorized_number
        self.dial_used=False;self.dial_pending=False;self.dial_started=False;self.call_urc_epoch=0;self.hangup_confirming=False
        self.call_activity_epoch=0
        self.call_owner_pid=None;self.call_owner_start=None;self.call_max=call_max_seconds;self.call_deadline=None;self.cleanup_pending=False
        self.cleanup_deadline=None
        self.call_foreign=False;self.call_identity_uncertain=False;self.call_index=None
        self.call_direction=None;self.call_identity_tag=None;self.call_event_id=None;self.call_remote_ended=False
        self.dial_at=None;self.call_uncertain_reason=None;self.call_connect_final=None
        # A call lease binds one dial to one broker start (and, for a real
        # device, one USB generation). It is the only way a caller can prove it
        # owns the pending hangup confirmation, which is what makes a released
        # call confirmable instead of permanently uncertain.
        self.call_lease=None;self.generation=None;self.hangup_requested=False
        # Latest normalized incoming-call snapshot. Caller ID is kept only in
        # memory and is returned to the same-UID Go gateway only after strict
        # numeric validation; raw URC text is never exposed through IPC.
        self.incoming_call=None
        self.sel=selectors.DefaultSelector();self.clients={};self.queue=deque();self.active=None
        self.appbuf=bytearray();self.modbuf=bytearray();self.appout=bytearray();self.modout=bytearray()
        self.ambiguous=False;self.failed=None;self.closed=False;self.sms_continuation=False;self.app_deadline=None
        self.socket_owned=False
        self.identity=None
        self.modem=-1;self.master=-1;self.slave=-1;self.server=None
    def start(self):
        if self.real: self.identity=device_identity(self.port, self.allow_pty_for_real_tests)
        nonce=secrets.token_hex(8)
        self.generation=nonce+';fake' if not self.real else nonce+';'+format(self.identity['rdev'],'x')+';'+(self.identity['usb'] or 'nosysfs')
        self.modem=os.open(self.port,os.O_RDWR|os.O_NOCTTY|os.O_NONBLOCK|os.O_CLOEXEC)
        try: fcntl.flock(self.modem,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError:
            os.close(self.modem);self.modem=-1
            raise RuntimeError('device busy: an existing AT owner still holds it')
        if self.real:
            after=device_identity(self.port, self.allow_pty_for_real_tests)
            if after!=self.identity:
                os.close(self.modem);self.modem=-1
                raise RuntimeError('device generation changed while opening')
        tty.setraw(self.modem)
        self.master,self.slave=os.openpty();tty.setraw(self.slave);os.set_blocking(self.master,False)
        self.server=socket.socket(socket.AF_UNIX,socket.SOCK_STREAM);self.server.setblocking(False)
        self.bind_socket()
        self.sel.register(self.modem,selectors.EVENT_READ,'modem');self.sel.register(self.master,selectors.EVENT_READ,'app');self.sel.register(self.server,selectors.EVENT_READ,'listen')
        if self.ready:self.ready(os.ttyname(self.slave))
    def bind_socket(self):
        # A refused connection does not prove ownership or absence of a racing
        # listener. Never unlink an existing path; an operator must investigate.
        self.server.bind(self.sockpath);self.socket_owned=True
        os.chmod(self.sockpath,0o600);self.server.listen(MAX_CLIENTS)
    def identity_ok(self):
        if not self.real: return True
        try: current=device_identity(self.port, self.allow_pty_for_real_tests)
        except ValueError: return False
        if current!=self.identity:
            self.fail('device generation changed');return False
        return True
    def log_line(self,kind,raw):
        """Operator-only diagnosis of an unmodelled modem line.

        Digits are collapsed, so a subscriber number, IMEI or address cannot
        reach the log. The shape (URC name and field layout) is what matters.
        """
        try:
            text=bytes(raw).decode('ascii','replace')
        except Exception:
            return
        text=re.sub(r'\s+',' ',text).strip()[:500]
        print('BROKER %s: %s' % (kind,re.sub(r'[0-9]+','N',text)),file=sys.stderr,flush=True)
    def fail(self,reason):
        # The reason is one of the fixed identifiers below and carries no
        # subscriber data, so it is safe to put in the operator log.
        print('BROKER FAIL: %s' % reason,file=sys.stderr,flush=True)
        self.failed=reason;self.modout.clear()
        # Response ambiguity must not produce a simulated OK or a retry/dial.
        if self.active and self.active.owner=='ipc':self.reply(self.active.client,{'id':self.active.ident,'error':reason})
        self.active=None
        while self.queue:
            tx=self.queue.popleft()
            if tx.owner=='ipc':self.reply(tx.client,{'id':tx.ident,'error':reason})
    def reply(self,client,obj):
        if client not in self.clients:return
        data=json.dumps(obj,separators=(',',':')).encode()+b'\n'
        state=self.clients[client];state['busy']=False;state['out'].extend(data)
        if len(state['out'])>8192:self.drop(client);return
        self.sel.modify(client,selectors.EVENT_READ|selectors.EVENT_WRITE,'client')
    @staticmethod
    def process_start(pid):
        try:
            with open('/proc/%d/stat' % pid,encoding='ascii') as f: data=f.read()
            # comm is parenthesized and may itself contain spaces or ')'.
            fields=data[data.rfind(')')+2:].split()
            return fields[19]  # field 22 starttime; fields[0] is field 3
        except (OSError,IndexError):return None
    def drop(self,client):
        if client not in self.clients:return
        self.sel.unregister(client);client.close();del self.clients[client]
        removed=[x for x in self.queue if x.client is client]
        self.queue=deque(x for x in self.queue if x.client is not client)
        if any(x.method=='call.dial' for x in removed):self.dial_pending=False
        if self.active and self.active.client is client and self.active.owner=='ipc':
            self.active.abandoned=True
        # Do not abandon a command already written: drain final or fail closed.
    def accept(self):
        c,_=self.server.accept();c.setblocking(False)
        if len(self.clients)>=MAX_CLIENTS:c.close();return
        pid,uid,_=struct.unpack('3i',c.getsockopt(socket.SOL_SOCKET,socket.SO_PEERCRED,12))
        if uid!=os.geteuid():c.close();return
        self.clients[c]={'in':bytearray(),'out':bytearray(),'busy':False,'pid':pid,'start':self.process_start(pid),'releases':[]};self.sel.register(c,selectors.EVENT_READ,'client')
    def incoming_urc(self,line):
        now=time.monotonic()
        starts=(line==b'RING' or CRING_VOICE.match(line) is not None or
                line.startswith((b'+CLIP:',b'+CCWA:')))
        ends=(line.startswith(b'+CEND:') or line in (b'NO CARRIER',b'BUSY',b'NO ANSWER',b'NO DIALTONE'))
        if starts:
            current=self.incoming_call
            owned_answer=(current is not None and current['state']=='answered' and self.call_direction==1 and
                          self.call_event_id==current['id'])
            if current is None or (current['state']!='ringing' and not owned_answer) or now-current['started']>180:
                current={'id':secrets.token_hex(16),'state':'ringing','caller':'','started':now}
                self.incoming_call=current
            if line.startswith(b'+CLIP:'):
                match=CLIP_NUMBER.match(line)
                current['caller']=match.group(1).decode('ascii') if match else ''
        elif ends and self.incoming_call is not None and self.incoming_call['state'] in ('ringing','answered'):
            self.incoming_call['state']='ended';self.incoming_call['ended_at']=now

    def expire_incoming_event(self):
        current=self.incoming_call
        if current is not None and current['state']=='ended' and time.monotonic()-current.get('ended_at',time.monotonic())>30:
            self.incoming_call=None
    def incoming_snapshot(self):
        if self.dial_started or self.call_lease or self.call_foreign or self.call_identity_uncertain:
            return {'event_id':'','state':'busy','caller':''}
        self.expire_incoming_event()
        current=self.incoming_call
        if current is None:
            return {'event_id':'','state':'none','caller':''}
        return {'event_id':current['id'],'state':current['state'],'caller':current['caller']}

    def request(self,c,line):
        try:
            obj=json.loads(line)
            if not isinstance(obj,dict) or not isinstance(obj.get('id'),(str,int)) or isinstance(obj.get('id'),bool):raise ValueError()
            if not set(obj).issubset({'id','method','number','command','lease','event_id'}) or not {'id','method'}.issubset(obj):raise ValueError()
            ident=obj['id'];method=obj.get('method')
            if not isinstance(ident,(str,int)) or len(str(ident))>64:raise ValueError()
            if self.clients[c]['busy']:
                # One outstanding request per connection; concurrent pipelining
                # could scramble response ownership after disconnect/reconnect.
                self.drop(c);return
            if not isinstance(method,str):raise ValueError()
            if method=='modem.status':
                if set(obj)!={'id','method'}:raise ValueError()
                self.reply(c,{'id':ident,'result':{'connected':self.failed is None,'ambiguous':self.ambiguous,'generation':self.generation or '','lease_present':self.call_lease is not None,'uncertain_reason':self.call_uncertain_reason,'failure_reason':self.failed}});return
            if method=='call.incoming':
                if set(obj)!={'id','method'}:raise ValueError()
                if self.failed or self.ambiguous or not self.identity_ok():
                    self.reply(c,{'id':ident,'error':'serial state unavailable'});return
                event=self.incoming_snapshot()
                event['generation']=self.generation or ''
                self.reply(c,{'id':ident,'result':event});return
            if method=='at.query':
                # Read-only queries stay available while a call is active and
                # even while hangup confirmation is pending; they never change
                # modem state, so no lease is required.
                query=obj.get('command')
                raw=query.strip().encode('ascii','ignore') if isinstance(query,str) else b''
                if 'number' in obj or not isinstance(query,str) or len(query)>64 or not (
                        READONLY_AT.fullmatch(raw.upper()) or verified_ram_read(raw)):
                    self.reply(c,{'id':ident,'error':'query not allowed'});return
                # Validate the case-sensitive form exactly, then transmit as
                # sent: AT*REGRW is case sensitive in its operation letter.
                command=raw+b'\r'
                if not command.startswith(b'AT'): self.reply(c,{'id':ident,'error':'query not allowed'});return
                if self.cleanup_pending or (self.sms_continuation and self.active) or self.failed or self.ambiguous or not self.identity_ok():
                    self.reply(c,{'id':ident,'error':'serial state unavailable'});return
                if len(self.queue)>=MAX_QUEUE:self.reply(c,{'id':ident,'error':'queue full'});return
                self.clients[c]['busy']=True
                self.queue.append(Transaction('ipc',command,c,ident,time.monotonic()+TIMEOUT,lines=[],method='at.query'));self.pump();return
            number=obj.get('number','')
            if not isinstance(number,str):raise ValueError()
            if method not in ('call.status','call.dial','call.hangup','call.answer','call.reject'):
                self.reply(c,{'id':ident,'error':'method disabled in isolated prototype'});return
            if method in ('call.answer','call.reject'):
                event_id=obj.get('event_id')
                if set(obj)!={'id','method','event_id'} or not isinstance(event_id,str) or not re.fullmatch(r'[0-9a-f]{32}',event_id):
                    self.reply(c,{'id':ident,'error':'invalid incoming event'});return
                current=self.incoming_call
                if current is None or current['id']!=event_id or current['state']!='ringing':
                    self.reply(c,{'id':ident,'error':'incoming call unavailable'});return
                if self.dial_started or self.call_lease or self.call_foreign or self.call_identity_uncertain or self.clients[c]['start'] is None:
                    self.reply(c,{'id':ident,'error':'call state unavailable'});return
            elif 'event_id' in obj:
                raise ValueError()
            if method=='call.dial':
                # The one-shot number stays the default. An open destination
                # policy is only active when the operator started the broker with
                # --allow-any-number; the number is still validated and only one
                # dial may be in flight at a time.
                open_ok=self.allow_any_number and bool(re.fullmatch(r'\+?[0-9]{3,15}',number))
                pinned_ok=self.authorized_number is not None and number==self.authorized_number and not self.dial_used
                if not (open_ok or pinned_ok) or self.dial_pending or self.clients[c]['start'] is None:
                    self.reply(c,{'id':ident,'error':'test dial denied'});return
            elif number:
                self.reply(c,{'id':ident,'error':'unexpected number'});return
            if self.cleanup_pending:
                self.reply(c,{'id':ident,'error':'call cleanup in progress'});return
            if method=='call.hangup':
                lease=obj.get('lease')
                if self.call_lease is None:
                    self.reply(c,{'id':ident,'error':'no call lease is held'});return
                if not isinstance(lease,str) or len(lease)>64 or not secrets.compare_digest(lease,self.call_lease['token']):
                    self.reply(c,{'id':ident,'error':'call lease mismatch'});return
            presenting=obj.get('lease') if isinstance(obj.get('lease'),str) else ''
            if method=='call.hangup' and not self.dial_started:
                self.reply(c,{'id':ident,'error':'no test call to hang up'});return
            if method=='call.hangup' and (self.call_foreign or self.call_identity_uncertain):
                self.reply(c,{'id':ident,'error':'foreign or unbound call state; hangup unconfirmed','reason':self.call_uncertain_reason or 'unknown'});return
            if method=='call.hangup' and (self.clients[c]['pid'],self.clients[c]['start'])!=(self.call_owner_pid,self.call_owner_start):
                self.reply(c,{'id':ident,'error':'not call owner'});return
            if self.failed or self.ambiguous:self.reply(c,{'id':ident,'error':'serial state unavailable'});return
            if not self.identity_ok():self.reply(c,{'id':ident,'error':'serial state unavailable'});return
            if self.hangup_confirming and method!='call.status':self.reply(c,{'id':ident,'error':'hangup awaiting idle confirmation'});return
            # CLCC can expose caller numbers. Do not inspect calls while the
            # app may be processing direct SMS continuation lines.
            if self.sms_continuation and self.active:self.reply(c,{'id':ident,'error':'SMS continuation in progress'});return
            if len(self.queue)>=MAX_QUEUE:self.reply(c,{'id':ident,'error':'queue full'});return
            remote_end=(method=='call.hangup' and self.call_remote_ended)
            command = b'AT+CLCC\r' if method in ('call.status','call.dial','call.answer','call.reject') or remote_end else b'AT+CHUP\r'
            if method=='call.dial':
                self.dial_pending=True
                self.call_owner_pid=self.clients[c]['pid'];self.call_owner_start=self.clients[c]['start']
            elif method=='call.answer':
                self.call_owner_pid=self.clients[c]['pid'];self.call_owner_start=self.clients[c]['start']
            self.clients[c]['busy']=True
            stage='preflight' if method=='call.dial' else ('answer_preflight' if method=='call.answer' else ('reject_preflight' if method=='call.reject' else ('incoming_remote_end' if remote_end and self.call_direction==1 else ('outgoing_remote_end' if remote_end else ''))))
            self.queue.append(Transaction('ipc',command,c,ident,time.monotonic()+TIMEOUT,lines=[],method=method,number=number,stage=stage,lease=presenting,event_id=obj.get('event_id','')));self.pump()
        except (ValueError,TypeError,json.JSONDecodeError):self.reply(c,{'error':'invalid request'})
    def pump(self):
        if self.active or self.failed or self.ambiguous or self.cleanup_pending or self.appbuf or self.modbuf or self.sms_continuation or getattr(self,'_feeding_app',False) or not self.queue:return
        tx=self.queue.popleft()
        if tx.deadline<time.monotonic():
            if tx.method=='call.dial':self.dial_pending=False
            if tx.owner=='ipc':self.reply(tx.client,{'id':tx.ident,'error':'queue timeout'})
            self.pump();return
        self.active=tx;tx.urc_epoch=self.call_activity_epoch;tx.deadline=time.monotonic()+TIMEOUT;self.modout.extend(tx.command)
        if tx.method in ('call.hangup','owner.cleanup'):self.hangup_requested=True
    def from_app(self,data):
        if self.active and self.active.owner=='ipc' and self.appbuf:
            self.fail('partial app command raced IPC');return
        # Do not process newly arriving app bytes as IPC begins in the middle
        # of the same read; hold IPC until the entire chunk is parsed.
        self._feeding_app=True
        try:self._from_app(data)
        finally:self._feeding_app=False
        self.pump()
    def _from_app(self,data):
        for byte in data:
            if self.failed:return
            if self.active and self.active.owner=='app' and self.active.payload:
                self.active.payload_bytes+=1
                if self.active.payload_bytes>8192:self.fail('SMS payload too long');return
                self.modout.append(byte)
                if byte in (0x1a,0x1b):self.active.payload=False
                continue
            if not self.appbuf:self.app_deadline=time.monotonic()+TIMEOUT
            self.appbuf.append(byte)
            if len(self.appbuf)>MAX_LINE:self.fail('app command too long');return
            if byte not in (10,13):continue
            raw=bytes(self.appbuf).strip();self.appbuf.clear();self.app_deadline=None
            cmd=raw.upper()
            if not cmd:continue
            if self.ambiguous:self.appout.extend(b'\r\nERROR\r\n');continue
            # No compound commands or app-side call control. strict mode also
            # refuses message storage/deletion and radio-mode writes; compat
            # mode is closer to the deployed bridge but still not identical.
            if not command_allowed(cmd,self.app_filter):
                self.appout.extend(b'\r\nERROR\r\n');continue
            if len(self.queue)>=MAX_QUEUE:self.fail('app queue full');return
            # Preserve the application's argument case (APN, HTTP parameters);
            # only the allowlist decision is upper case.
            self.queue.append(Transaction('app',raw+b'\r',deadline=time.monotonic()+TIMEOUT));self.pump()
    def from_modem(self,data):
        self.modbuf.extend(data)
        if len(self.modbuf)>65536:self.fail('modem line overflow');return
        if self.active and self.active.owner=='app' and self.active.command.startswith(b'AT+CMGS=') and not self.active.prompted and b'>' in self.modbuf:
            pos=self.modbuf.index(b'>');self.appout.extend(self.modbuf[:pos+1]);del self.modbuf[:pos+1];self.active.payload=True;self.active.prompted=True
        while b'\n' in self.modbuf:
            raw,_,tail=self.modbuf.partition(b'\n');self.modbuf=bytearray(tail);line=bytes(raw).strip().upper();wire=bytes(raw)+b'\n'
            final=line in FINAL or line in VOICE_CONNECT_FINAL or line.startswith((b'+CME ERROR',b'+CMS ERROR'))
            if self.active and self.active.method=='call.dial' and self.active.stage=='preflight_tail':
                if self.sms_continuation:self.sms_continuation=False
                elif line.startswith((b'+CMT:',b'+CDS:',b'+CBM:')):self.sms_continuation=True
                self.appout.extend(wire);continue
            if self.sms_continuation:
                self.sms_continuation=False;self.appout.extend(wire);self.pump();continue
            if line.startswith((b'+CMT:',b'+CDS:',b'+CBM:')):
                self.sms_continuation=True;self.appout.extend(wire);continue
            if line==b'RING' or line.startswith((b'+CRING:',b'+CLIP:',b'+CEND:',b'+CCWA:')) or line in (b'NO CARRIER',b'BUSY',b'NO ANSWER',b'NO DIALTONE'):
                self.incoming_urc(line)
                self.call_urc_epoch+=1
                if line==b'RING' or line.startswith((b'+CRING:',b'+CLIP:',b'+CCWA:')):
                    same_owned=(self.call_direction==1 and self.call_event_id and self.incoming_call and
                                self.incoming_call['id']==self.call_event_id and self.incoming_call['state'] in ('ringing','answered'))
                    tx=self.active
                    same_transaction=(tx is not None and tx.method in ('call.answer','call.reject') and
                                      (tx.method!='call.reject' or not getattr(tx,'reject_started',False)) and
                                      self.incoming_call is not None and tx.event_id==self.incoming_call['id'] and
                                      self.incoming_call['state']=='ringing')
                    same_incoming=same_owned or same_transaction
                    if not same_incoming:self.call_activity_epoch+=1
                    if self.dial_started and not same_incoming:self.call_foreign=True
                if self.dial_started and (line.startswith(b'+CEND:') or line in (b'NO CARRIER',b'BUSY',b'NO ANSWER',b'NO DIALTONE')) and not self.hangup_requested:
                    same_incoming_end=(self.call_direction==1 and self.call_event_id and self.incoming_call and
                                       self.incoming_call['id']==self.call_event_id and self.incoming_call['state']=='ended')
                    same_outgoing_end=(self.call_direction==0 and self.call_lease is not None and self.call_index is not None and line==b'NO CARRIER')
                    if same_incoming_end or same_outgoing_end:
                        self.call_remote_ended=True
                        if same_outgoing_end:self.log_line('OWNED OUTGOING CALL ENDED',line)
                    else:
                        self.call_identity_uncertain=True
                        self.call_uncertain_reason='remote_end_while_owned'
                if self.active and self.active.method=='call.dial' and self.active.stage=='preflight':
                    self.active.stage='preflight_dirty'
            if self.ambiguous:
                self.appout.extend(wire)
                # An arbitrary final could be a URC or response to an app
                # command rejected while ambiguous; never infer a safe
                # boundary from it. Recovery requires an audited reconnect.
                continue
            tx=self.active
            owned_outgoing_end=(line==b'NO CARRIER' and self.dial_started and self.call_direction==0 and
                                self.call_remote_ended and self.call_lease is not None and self.call_index is not None)
            if owned_outgoing_end:
                # NO CARRIER is the expected network-side release of this
                # lease-bound outgoing call, not an orphan final. If a CLCC is
                # in flight, let its own OK boundary complete the query.
                self.appout.extend(wire)
                continue
            if tx is None and final:
                # A matching incoming call terminal is a known URC when no AT
                # transaction is in flight; preserve it as an event instead of
                # mistaking it for the response to a later command. Other orphan
                # finals remain ambiguous and stop the broker.
                terminal=(line in (b'NO CARRIER',b'BUSY',b'NO ANSWER',b'NO DIALTONE'))
                current=self.incoming_call
                if not self.failed and terminal and current is not None and current['state']=='ended':
                    self.appout.extend(wire);continue
                if line==b'OK' and self.call_connect_final is not None and time.monotonic()-self.call_connect_final<=TIMEOUT:
                    # Exactly one duplicate OK after a CONNECT dial answer is
                    # tolerated; any later bare OK is still a fatal orphan.
                    self.call_connect_final=None
                    self.log_line('POST-CONNECT OK',line)
                    self.appout.extend(wire);continue
                self.appout.extend(wire);self.log_line('ORPHAN FINAL',line);self.fail('orphan modem final');return
            if tx and tx.owner=='ipc' and tx.method=='call.dial' and tx.stage in ('preflight','preflight_dirty') and final and (self.modbuf or self.sms_continuation):
                # Drain the rest of the serial batch into the application,
                # never emit ATD after a trailing byte or unfinished SMS URC.
                tx.trailing_boundary=True
            if tx is None or tx.owner=='app':self.appout.extend(wire)
            elif line in (b'RING',b'NO CARRIER') or line.startswith(URC_PREFIX):self.appout.extend(wire)
            elif tx and tx.owner=='ipc' and line and not final:
                if tx.method=='at.query':
                    # Query replies are plain ASCII text; control bytes, an
                    # over-long line or too many lines mean the response is not
                    # trusted. Original case is preserved for the caller.
                    text=bytes(raw).strip()
                    if len(tx.lines)>=32 or len(text)>254 or any(b<32 or b>126 for b in text):
                        self.fail('query reply not printable or too long');return
                    tx.lines.append(text.decode('ascii'));continue
                # Unknown data could be SMS or an unmodeled URC; never leak it
                # through IPC or use its following line as a command final.
                self.appout.extend(wire);self.log_line('UNMODELLED LINE',line);self.fail('unclassified modem response');return
            if tx and (tx.owner=='ipc' or tx.method=='owner.cleanup') and line.startswith(b'+CLCC:'):
                # IPC consumers only need call index/state/type. Extract only
                # numeric fields; never echo optional or malformed identifiers.
                match=CLCC_CORE.match(line)
                if not match or int(match.group(1)) not in range(1,256):
                    self.log_line('BAD CLCC',line)
                    self.fail('malformed call record');return
                if tx.clcc is None:tx.clcc={}
                if len(tx.clcc)>=16:self.fail('too many call records');return
                idx,direction,state,mode,multi=(int(x) for x in match.groups())
                # The quoted number and everything after it identify whichever
                # subscriber occupies this call index. Hash them, so an index
                # reused by someone else is detected without exposing the number.
                quote=bytes(raw).find(b'"')
                tag=hashlib.sha256(bytes(raw)[quote:] if quote>=0 else b'').digest()[:8]
                prior=tx.clcc.get(idx)
                bad=prior is not None and prior[4]!=tag
                if self.dial_started and tx.method=='call.status':
                    # The same indexed call must remain in its expected direction;
                    # state changes are limited to active/held transitions.
                    if direction!=self.call_direction or state not in (0,2,3) or mode!=0 or multi!=0:
                        bad=True
                    elif prior is None:
                        if tx.clcc or (self.call_index is not None and idx != self.call_index):bad=True
                        else:self.call_index=idx
                    elif (prior[1],state) not in ((0,0),(2,2),(2,0),(3,3)):
                        bad=True
                if bad:
                    self.call_identity_uncertain=True
                    self.call_uncertain_reason='clcc_identity_rule'
                else:tx.clcc[idx]=(direction,state,mode,multi,tag)
                tx.lines=['+CLCC: %d,%d,%d,%d,%d'%(i,rec[0],rec[1],rec[2],rec[3]) for i,rec in sorted(tx.clcc.items())]
            if tx and tx.owner=='app' and tx.command.startswith(b'AT+CMGS=') and line.startswith(b'+CMGS:'):
                # no safe point until a final arrives; even an arbitrarily late
                # OK must not be misattributed to a following transaction.
                self.active=None;self.ambiguous=True;continue
            if tx and tx.method in ('call.hangup','owner.cleanup','call.reject') and line==b'NO CARRIER':
                continue
            if tx and final:
                if tx.method=='owner.cleanup':
                    if line!=b'OK':self.fail('owner cleanup hangup unconfirmed');continue
                    if tx.stage=='hangup':
                        tx.stage='idle';tx.command=b'AT+CLCC\r';tx.lines=[];tx.urc_epoch=self.call_activity_epoch;tx.deadline=time.monotonic()+TIMEOUT;self.modout.extend(tx.command);continue
                    if tx.lines or tx.urc_epoch!=self.call_activity_epoch:self.fail('owner cleanup idle unconfirmed');continue
                    self.mark_owned_incoming_ended()
                    self.dial_started=False;self.call_deadline=None;self.cleanup_pending=False;self.cleanup_deadline=None;self.hangup_confirming=False;self.call_lease=None;self.call_index=None;self.call_direction=None;self.call_identity_tag=None;self.call_event_id=None;self.call_remote_ended=False;self.hangup_requested=False;self.active=None;self.pump();continue
                if tx.method=='call.reject' and tx.stage=='reject_preflight':
                    records=tx.clcc or {}
                    current=self.incoming_call
                    valid=(line==b'OK' and len(records)==1 and not tx.abandoned and tx.client in self.clients and
                           current is not None and current['id']==tx.event_id and current['state']=='ringing')
                    if valid:
                        _,record=next(iter(records.items()))
                        valid=(record[0]==1 and record[1]==4 and record[2]==0 and record[3]==0)
                    if not valid:
                        self.reply(tx.client,{'id':tx.ident,'error':'incoming call not confirmed'})
                        self.active=None;self.pump();continue
                    tx.stage='reject';tx.command=b'AT+CHUP\r';tx.lines=[];tx.clcc={};tx.deadline=time.monotonic()+TIMEOUT
                    self.modout.extend(tx.command);continue
                if tx.method=='call.reject' and tx.stage=='reject':
                    if line!=b'OK':
                        self.fail('incoming reject outcome uncertain');continue
                    tx.stage='reject_confirm';tx.command=b'AT+CLCC\r';tx.lines=[];tx.clcc={};tx.deadline=time.monotonic()+TIMEOUT
                    self.modout.extend(tx.command);continue
                if tx.method=='call.reject' and tx.stage=='reject_confirm':
                    current=self.incoming_call
                    if line!=b'OK' or tx.clcc or tx.abandoned or tx.client not in self.clients or tx.urc_epoch!=self.call_activity_epoch or current is None or current['id']!=tx.event_id or current['state'] not in ('ringing','ended'):
                        self.fail('incoming reject confirmation uncertain');continue
                    if current['state']=='ringing':
                        current['state']='ended';current['ended_at']=time.monotonic()
                    self.reply(tx.client,{'id':tx.ident,'result':{'final':'OK','calls':[],'generation':self.generation}})
                    self.active=None;self.pump();continue
                if tx.method=='call.answer' and tx.stage=='answer_preflight':
                    records=tx.clcc or {}
                    current=self.incoming_call
                    valid=(line==b'OK' and len(records)==1 and not tx.abandoned and tx.client in self.clients and
                           current is not None and current['id']==tx.event_id and current['state']=='ringing')
                    if valid:
                        idx,record=next(iter(records.items()))
                        valid=(record[0]==1 and record[1]==4 and record[2]==0 and record[3]==0)
                    if not valid:
                        self.reply(tx.client,{'id':tx.ident,'error':'incoming call not confirmed'})
                        self.call_owner_pid=None;self.call_owner_start=None;self.active=None;self.pump();continue
                    self.call_index=idx;self.call_identity_tag=record[4];self.call_event_id=tx.event_id
                    self.call_direction=1;self.call_remote_ended=False
                    tx.stage='answer';tx.command=b'ATA\r';tx.lines=[];tx.clcc={};tx.deadline=time.monotonic()+TIMEOUT
                    self.modout.extend(tx.command);continue
                if tx.method=='call.answer' and tx.stage=='answer':
                    if line!=b'OK':
                        # ATA may have taken effect despite an error response;
                        # retain the owned-call state and stop rather than make
                        # a ringing/active call look idle or permit a blind retry.
                        self.call_identity_uncertain=True;self.call_uncertain_reason='incoming_answer_outcome_uncertain'
                        self.fail('incoming answer outcome uncertain');continue
                    tx.stage='answer_confirm';tx.command=b'AT+CLCC\r';tx.lines=[];tx.clcc={};tx.deadline=time.monotonic()+TIMEOUT
                    self.modout.extend(tx.command);continue
                if tx.method=='call.answer' and tx.stage=='answer_confirm':
                    records=tx.clcc or {}
                    current=self.incoming_call
                    record=records.get(self.call_index)
                    valid=(line==b'OK' and self.dial_started and not tx.abandoned and tx.client in self.clients and
                           len(records)==1 and record is not None and record[0]==1 and record[1]==0 and record[2]==0 and record[3]==0 and
                           record[4]==self.call_identity_tag and current is not None and
                           current['id']==tx.event_id and current['state']=='ringing')
                    if not valid:
                        self.call_identity_uncertain=True;self.call_uncertain_reason='incoming_answer_identity_unconfirmed'
                        self.fail('incoming answer identity unconfirmed');continue
                    self.incoming_call['state']='answered'
                    self.call_lease={'token':secrets.token_hex(12),'owner':(self.call_owner_pid,self.call_owner_start)}
                    self.reply(tx.client,{'id':tx.ident,'result':{'final':'OK','calls':tx.lines,'lease':self.call_lease['token'],'generation':self.generation}})
                    self.active=None;self.pump();continue
                if tx.method=='call.hangup' and tx.stage in ('incoming_remote_end','outgoing_remote_end'):
                    if line!=b'OK' or tx.lines or tx.urc_epoch!=self.call_activity_epoch:
                        self.reply(tx.client,{'id':tx.ident,'error':'remote call release unconfirmed'})
                        self.call_identity_uncertain=True;self.call_uncertain_reason='remote_release_unconfirmed'
                        self.active=None;self.pump();continue
                    self.hangup_confirming=True
                    self.reply(tx.client,{'id':tx.ident,'result':{'final':'OK','calls':[],'lease':self.call_lease['token'],'generation':self.generation}})
                    self.active=None;self.pump();continue
                if tx.method=='call.dial' and tx.stage in ('preflight','preflight_dirty'):
                    self.dial_pending=False
                    if tx.trailing_boundary:
                        tx.stage='preflight_tail';continue
                    if line!=b'OK' or tx.lines or tx.stage!='preflight' or tx.abandoned or tx.client not in self.clients:
                        self.reply(tx.client,{'id':tx.ident,'error':'call not confirmed idle'});self.active=None;self.pump();continue
                    # Entire check-and-dial is serialized relative to app and
                    # other IPC, but it cannot atomically exclude a network
                    # arrival after CLCC. This remains PTY-only simulation.
                    self.dial_used=True;self.call_direction=0;self.call_deadline=time.monotonic()+self.call_max;tx.stage='dial';tx.urc_epoch=self.call_activity_epoch;tx.send_epoch=self.call_urc_epoch;tx.command=b'ATD'+tx.number.encode('ascii')+b';\r';tx.deadline=time.monotonic()+TIMEOUT;self.log_line('DIAL SEND',tx.command);self.modout.extend(tx.command);continue
                if tx.method=='call.dial' and tx.stage=='dial':
                    # The dial command is complete. Issue the lease only now, so
                    # it cannot be claimed before ATD was both written and
                    # answered, and only for the connection that dialed.
                    # A voice dial may be answered with CONNECT instead of OK;
                    # that still proves ATD was accepted, and only the later
                    # CLCC check decides whether a call actually exists.
                    if (line!=b'OK' and line not in VOICE_CONNECT_FINAL) or not self.dial_started or self.call_lease is not None:
                        self.reply(tx.client,{'id':tx.ident,'error':'dial not confirmed'});self.active=None;self.pump();continue
                    if line in VOICE_CONNECT_FINAL:
                        # Such a CONNECT can be followed by a duplicate OK. Allow
                        # exactly one, inside a bounded window, and keep it
                        # observable instead of failing the serial state.
                        self.call_connect_final=time.monotonic()
                        self.log_line('DIAL ANSWERED WITH CONNECT',line)
                    self.call_lease={'token':secrets.token_hex(12),'owner':(self.call_owner_pid,self.call_owner_start)}
                    self.reply(tx.client,{'id':tx.ident,'result':{'final':line.decode(),'calls':tx.lines,'lease':self.call_lease['token'],'generation':self.generation}})
                    self.active=None;self.pump();continue
                if tx.method=='call.status' and line in VOICE_CONNECT_FINAL:
                    # A CONNECT result during a CLCC query is call progress, not
                    # a call record. It invalidates this query but must not be
                    # read as a broken call identity or stop the serial state.
                    self.call_connect_final=time.monotonic()
                    self.log_line('CONNECT DURING STATUS',line)
                    self.reply(tx.client,{'id':tx.ident,'error':'call state changed during query','reason':'call_progress_during_query'})
                    self.active=None;self.pump();continue
                if tx.method=='call.status' and self.dial_started and (line!=b'OK' or (not tx.lines and not self.hangup_confirming)):
                    incoming_ended=(self.call_direction==1 and self.call_remote_ended and self.incoming_call is not None and
                                    self.incoming_call['id']==self.call_event_id and self.incoming_call['state']=='ended')
                    outgoing_ended=(self.call_direction==0 and self.call_remote_ended and self.call_lease is not None and self.call_index is not None)
                    if line==b'OK' and not tx.lines and not self.hangup_confirming and incoming_ended:
                        tx.incoming_ended=True
                    elif line==b'OK' and not tx.lines and not self.hangup_confirming and outgoing_ended:
                        tx.call_ended=True
                    elif line==b'OK' and not tx.lines and not self.hangup_confirming and self.call_direction==0 and self.dial_at is not None and time.monotonic()-self.dial_at<=DIAL_PENDING_GRACE:
                        tx.dial_pending=True
                    else:
                        self.call_identity_uncertain=True
                        self.call_uncertain_reason='dial_status_empty' if line==b'OK' else 'dial_status_final'
                if tx.method=='call.status' and tx.urc_epoch!=self.call_activity_epoch:
                    self.reply(tx.client,{'id':tx.ident,'error':'call state changed during query','reason':'query_state_changed'});self.active=None;self.pump();continue
                if tx.method=='call.status' and self.call_identity_uncertain and not self.hangup_confirming:
                    self.reply(tx.client,{'id':tx.ident,'error':'call identity unconfirmed','reason':self.call_uncertain_reason or 'unknown'});self.active=None;self.pump();continue
                if tx.method=='call.hangup' and line==b'OK':self.hangup_confirming=True
                if tx.method=='call.status' and self.hangup_confirming:
                    # A hangup confirmation may only be closed by the owner of
                    # the current lease, on an idle CLCC that was not disturbed
                    # by any URC, and only once the reply has actually been
                    # written to that client socket. Until then the call stays
                    # pending and further call work remains locked.
                    lease=self.call_lease
                    owner_ok=lease is not None and tx.client in self.clients and (self.clients[tx.client]['pid'],self.clients[tx.client]['start'])==lease['owner'] and tx.lease==lease['token']
                    idle_clean=not tx.lines and tx.urc_epoch==self.call_activity_epoch and not self.call_foreign and not self.call_identity_uncertain and not self.cleanup_pending and line==b'OK'
                    if owner_ok and idle_clean:
                        self.clients[tx.client]['releases'].append(lease['token'])
                        self.reply(tx.client,{'id':tx.ident,'result':{'final':line.decode(),'calls':[],'lease':lease['token'],'lease_released':True,'generation':self.generation}})
                    else:
                        self.reply(tx.client,{'id':tx.ident,'error':'idle unconfirmed; lease ack unavailable'})
                    self.active=None;self.pump();continue
                if tx.owner=='ipc' and tx.method=='at.query':
                    if line!=b'OK' or tx.client not in self.clients:
                        self.reply(tx.client,{'id':tx.ident,'error':'query not confirmed'})
                    else:
                        self.reply(tx.client,{'id':tx.ident,'result':{'final':line.decode(),'lines':tx.lines}})
                elif tx.owner=='ipc':
                    result={'final':line.decode(),'calls':tx.lines}
                    if getattr(tx,'dial_pending',False):result['dial_pending']=True
                    if getattr(tx,'incoming_ended',False):result['incoming_ended']=True
                    if getattr(tx,'call_ended',False):result['call_ended']=True
                    if self.call_lease:result['lease']=self.call_lease['token']
                    if self.generation:result['generation']=self.generation
                    self.reply(tx.client,{'id':tx.ident,'result':result})
                self.active=None;self.pump()
        if self.active and self.active.method=='call.dial' and self.active.stage=='preflight_tail':
            self.fail('dial preflight boundary unconfirmed')
    def mark_owned_incoming_ended(self):
        if self.call_direction==1 and self.incoming_call is not None and self.incoming_call['id']==self.call_event_id and self.incoming_call['state']!='ended':
            self.incoming_call['state']='ended';self.incoming_call['ended_at']=time.monotonic()
    def apply_release(self,tokens):
        """Close a hangup confirmation only after its reply left this broker."""
        lease=self.call_lease
        if lease is None or lease['token'] not in set(tokens):return
        if not self.hangup_confirming:return
        self.mark_owned_incoming_ended()
        self.call_lease=None;self.dial_started=False;self.hangup_confirming=False;self.call_index=None;self.call_deadline=None
        self.call_direction=None;self.call_identity_tag=None;self.call_event_id=None;self.call_remote_ended=False
        self.dial_at=None;self.call_uncertain_reason=None
        self.cleanup_pending=False;self.cleanup_deadline=None;self.hangup_requested=False
    def owner_alive(self):
        return self.call_owner_pid is not None and self.process_start(self.call_owner_pid)==self.call_owner_start
    def guard_owner(self):
        if not self.dial_started:return
        if not self.cleanup_pending and self.owner_alive() and time.monotonic()<self.call_deadline:return
        if self.failed or self.ambiguous:
            if not self.failed:self.fail('owner death or deadline in ambiguous state; cleanup unconfirmed')
            return
        if self.active and self.active.method=='owner.cleanup':
            if time.monotonic()>self.cleanup_deadline:self.fail('owner cleanup timeout; cleanup unconfirmed')
            return
        if not self.identity_ok():return
        if self.call_foreign or self.call_identity_uncertain:
            self.fail('foreign or unbound call; cleanup unconfirmed');return
        if not self.cleanup_pending:
            self.cleanup_pending=True;self.cleanup_deadline=time.monotonic()+TIMEOUT
        if time.monotonic()>self.cleanup_deadline:
            self.fail('owner cleanup timeout; cleanup unconfirmed');return
        if self.active or self.modout or self.modbuf or self.appbuf or self.sms_continuation:
            # Never interrupt an in-flight or partial command/URC. Its timeout
            # or CMGS ambiguity can make cleanup unconfirmed instead.
            return
        # Simulation only: automatic bounded cleanup upon verified owner death.
        # Never synthesize success; wait for CHUP final and CLCC empty.
        self.active=Transaction('internal',b'AT+CHUP\r',deadline=time.monotonic()+TIMEOUT,lines=[],method='owner.cleanup',stage='hangup')
        self.modout.extend(self.active.command)
    def flush_fd(self,fd,buf):
        if not buf:return
        try:n=os.write(fd,buf);del buf[:n]
        except BlockingIOError:pass
    def run(self):
        try:
            self.start()
            while not self.closed:
                for key,mask in self.sel.select(.05):
                    obj=key.fileobj;kind=key.data
                    try:
                        if kind=='listen':self.accept()
                        elif kind=='client':
                            if mask&selectors.EVENT_READ:
                                data=obj.recv(2048)
                                if not data:self.drop(obj);continue
                                state=self.clients[obj];state['in'].extend(data)
                                if len(state['in'])>4096:self.drop(obj);continue
                                while obj in self.clients and b'\n' in state['in']:
                                    line,_,rest=state['in'].partition(b'\n');state['in']=bytearray(rest);self.request(obj,line)
                            if obj in self.clients and mask&selectors.EVENT_WRITE:
                                state=self.clients[obj];n=obj.send(state['out']);del state['out'][:n]
                                if not state['out']:
                                    self.sel.modify(obj,selectors.EVENT_READ,'client')
                                    # Only kernel acceptance is known here, not
                                    # client receipt; this is not a safe retry proof.
                                    if state['releases'] and obj in self.clients:
                                        self.apply_release(state['releases']);state['releases']=[]
                        elif kind in ('app','modem'):
                            data=os.read(obj,4096)
                            if not data:self.fail(kind+' disconnected');self.closed=True;break
                            (self.from_app if kind=='app' else self.from_modem)(data)
                    except (OSError,ValueError) as exc:
                        if kind=='client':self.drop(obj)
                        elif isinstance(exc,OSError) and exc.errno in (errno.EAGAIN,errno.EWOULDBLOCK):pass
                        else:self.fail(kind+' disconnected');self.closed=True;break
                if self.app_deadline and time.monotonic()>self.app_deadline:self.fail('partial app command timeout');self.app_deadline=None
                if self.active and time.monotonic()>self.active.deadline:self.fail('transaction timeout')
                self.expire_incoming_event()
                self.guard_owner()
                if len(self.appout)>65536 or len(self.modout)>65536:self.fail('output queue overflow');self.closed=True;continue
                if self.active and self.active.method=='call.reject' and self.active.stage=='reject' and not getattr(self.active,'reject_started',False):
                    tx=self.active
                    current=self.incoming_call
                    if not self.identity_ok() or tx.abandoned or tx.client not in self.clients or current is None or current['id']!=tx.event_id or current['state']!='ringing' or tx.urc_epoch!=self.call_activity_epoch or self.modbuf or self.sms_continuation:
                        self.fail('incoming reject send boundary unconfirmed')
                    else:
                        tx.reject_started=True
                if self.active and self.active.method=='call.answer' and self.active.stage=='answer' and not self.dial_started:
                    tx=self.active
                    current=self.incoming_call
                    if not self.identity_ok():
                        self.fail('incoming answer send boundary unconfirmed')
                    elif tx.abandoned or tx.client not in self.clients or current is None or current['id']!=tx.event_id or current['state']!='ringing' or tx.urc_epoch!=self.call_activity_epoch or self.modbuf or self.sms_continuation:
                        self.fail('incoming answer send boundary unconfirmed')
                    else:
                        # Bind cleanup ownership before writing ATA. If delivery
                        # or its response becomes ambiguous, do not invent success.
                        self.dial_started=True;self.call_deadline=time.monotonic()+self.call_max;self.dial_at=time.monotonic()
                if self.active and self.active.method=='call.dial' and self.active.stage=='dial' and not self.dial_started:
                    tx=self.active
                    if not self.identity_ok():
                        self.fail('dial send boundary unconfirmed')
                    elif tx.abandoned or tx.client not in self.clients or tx.send_epoch!=self.call_urc_epoch or self.modbuf or self.sms_continuation:
                        self.fail('dial send boundary unconfirmed')
                    else:
                        # Set before nonblocking write: partial/error outcomes
                        # are uncertain and watchdog cleanup is mandatory.
                        self.dial_started=True
                        self.dial_at=time.monotonic()
                self.flush_fd(self.master,self.appout);self.flush_fd(self.modem,self.modout)
                self.pump()
        finally:self.close()
    def close(self):
        if self.closed and self.modem==-1:return
        self.closed=True
        for c in list(self.clients):self.drop(c)
        if self.server:
            try:self.sel.unregister(self.server)
            except Exception:pass
            self.server.close()
            if self.socket_owned:
                try:os.unlink(self.sockpath)
                except FileNotFoundError:pass
        for fd in (self.master,self.slave,self.modem):
            if fd>=0:
                try:os.close(fd)
                except OSError:pass
        self.modem=-1;self.sel.close()

def main(argv=None):
    argv=sys.argv[1:] if argv is None else argv
    parser=argparse.ArgumentParser(prog='atbroker.py',description='offline AT broker test harness; real device mode is separate and opt-in')
    parser.add_argument('--fake-pty');parser.add_argument('--socket',required=True)
    parser.add_argument('--authorized-test-number',default=None,help='exact one-shot number; required in real mode unless --allow-any-number is given')
    parser.add_argument('--allow-any-number',action='store_true',help='open destination policy: any valid number, repeatable dials (trusted LAN only)')
    parser.add_argument('--call-max-seconds',type=float,default=60,help='hard broker-side call guard in seconds (1..7200)')
    parser.add_argument('--real-device',default=None,help='real AT device path (exclusive with --fake-pty)')
    parser.add_argument('--acknowledge-real-device',action='store_true',help='required to open a real device')
    parser.add_argument('--app-filter',choices=('strict','compat'),default='strict',help='app AT surface; strict is the default and is not SMSATBOX-compatible')
    parser.add_argument('--test-allow-pty-as-real-device',action='store_true',help=argparse.SUPPRESS)
    a=parser.parse_args(argv)
    if bool(a.fake_pty)==bool(a.real_device):parser.error('exactly one of --fake-pty or --real-device is required')
    if a.real_device and not a.acknowledge_real_device:parser.error('--acknowledge-real-device is required')
    if not 1<=a.call_max_seconds<=7200:parser.error('--call-max-seconds must be between 1 and 7200')
    port=a.real_device or a.fake_pty
    b=Broker(port,a.socket,lambda p:print('FAKE_APP_PTY='+p,flush=True),a.authorized_test_number,real=bool(a.real_device),allow_pty_for_real_tests=a.test_allow_pty_as_real_device,app_filter=a.app_filter,allow_any_number=a.allow_any_number,call_max_seconds=a.call_max_seconds)
    def stop(*_):
        # The select loop polls every 50 ms, so a plain flag keeps cleanup (and
        # the socket unlink) inside the normal finally path.
        b.closed=True
    try:
        signal.signal(signal.SIGTERM,stop);signal.signal(signal.SIGINT,stop)
    except ValueError:
        pass  # not the main thread (embedded use)
    try:
        b.run()
    except (RuntimeError,OSError) as exc:
        # Never open a real port twice and never pretend an unavailable device
        # is usable: report plainly and exit non-zero without a traceback.
        print('device unavailable: %s' % exc,file=sys.stderr);return 3
    return 0
if __name__=='__main__':sys.exit(main())
