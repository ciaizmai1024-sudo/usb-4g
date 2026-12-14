import importlib.util
import atbroker
import contextlib
import io
import json
import subprocess
import os
import pty
import select
import signal
import socket
import tempfile
import threading
import time
import tty
import unittest

from atbroker import Broker

class BrokerTest(unittest.TestCase):
    def setUp(self):
        self.tmp=tempfile.TemporaryDirectory();self.path=self.tmp.name+'/broker.sock'
        self.master,self.slave=pty.openpty();tty.setraw(self.slave)
        self.ready=threading.Event();self.appname=None
        def ready(name):self.appname=name;self.ready.set()
        self.b=Broker(os.ttyname(self.slave),self.path,ready,authorized_number='10010',app_filter=getattr(self,'app_filter','strict'))
        self.thread=threading.Thread(target=self.b.run,daemon=True);self.thread.start()
        self.assertTrue(self.ready.wait(2));self.app=os.open(self.appname,os.O_RDWR|os.O_NOCTTY|os.O_NONBLOCK);tty.setraw(self.app)
        self.client=socket.socket(socket.AF_UNIX);self.client.settimeout(2);self.client.connect(self.path)
    def tearDown(self):
        self.b.closed=True;self.thread.join(3);self.client.close();os.close(self.app);os.close(self.master);os.close(self.slave);self.tmp.cleanup()
    def read(self,fd,contains,timeout=2):
        data=b'';end=time.monotonic()+timeout
        while contains not in data and time.monotonic()<end:
            r,_,_=select.select([fd],[],[],max(0,end-time.monotonic()))
            if r:data+=os.read(fd,4096)
        return data
    def request(self,id,method,number=None,lease=None,event_id=None):
        req={'id':id,'method':method}
        if number is not None:req['number']=number
        if event_id is not None:req['event_id']=event_id
        # The harness may read the in-process lease token directly; a real
        # client only learns it from the dial result.
        if method in ('call.hangup','call.status') and lease is None and self.b.call_lease:lease=self.b.call_lease['token']
        if lease is not None:req['lease']=lease
        self.client.sendall(json.dumps(req).encode()+b'\n')
    def test_at_query_readonly_returns_bounded_lines(self):
        self.client.sendall(json.dumps({'id':7,'method':'at.query','command':'AT+CGMR'}).encode()+b'\n')
        self.assertIn(b'AT+CGMR',self.read(self.master,b'\r'))
        os.write(self.master,b'\r\n+CGMR: ML307A-DSLN-MTSH1S00\r\nOK\r\n')
        result=json.loads(self.client.recv(4096))
        self.assertEqual(result['result']['final'],'OK')
        self.assertEqual(result['result']['lines'],['+CGMR: ML307A-DSLN-MTSH1S00'])
        self.assertNotIn('calls',result['result'])
    def test_at_query_preserves_regrw_read_case(self):
        self.client.sendall(json.dumps({'id':8,'method':'at.query','command':'AT*REGRW=r,8030F2B8'}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT*REGRW=r,8030F2B8\r')
        os.write(self.master,b'\r\n*REGRW: 8030F2B8, 7E4065DC\r\nOK\r\n')
        result=json.loads(self.client.recv(4096))
        self.assertEqual(result['result']['lines'],['*REGRW: 8030F2B8, 7E4065DC'])
        # The canonical form is required: the operation letter is significant,
        # so the harness does not normalize the caller's diagnostic read.
        self.client.sendall(json.dumps({'id':9,'method':'at.query','command':'at*regrw=r,8030f2b8'}).encode()+b'\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'query not allowed')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_at_query_allowlist_refuses_writes_and_identifiers(self):
        for bad in ('AT*REGRW=r,00000000','AT*REGRW=r,802B06A9','AT+CGSN','AT+CIMI','AT+MCCID','AT*REGRW=w,802B06A8','AT*REGRW=e,802B06A8','AT*REGRW=R,802B06A8','AT*REGRW=r,802B06A8,1','AT*REGRW','AT+CMGD=1','AT+CSQ;+COPS?','AT+CGMR=1','ATD10010;','at+cgsn','AT+CSQ X','AT+CGMR extra'):
            self.client.sendall(json.dumps({'id':11,'method':'at.query','command':bad}).encode()+b'\n')
            answer=json.loads(self.client.recv(4096))
            self.assertEqual(answer['error'],'query not allowed',bad)
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_at_query_waits_for_app_command(self):
        os.write(self.app,b'AT+CSQ\r');self.assertIn(b'AT+CSQ',self.read(self.master,b'\r'))
        self.client.sendall(json.dumps({'id':15,'method':'at.query','command':'AT+COPS?'}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'AT+COPS',.1),b'')
        os.write(self.master,b'\r\n+CSQ: 10,99\r\nOK\r\n');self.assertIn(b'AT+COPS?',self.read(self.master,b'AT+COPS?'))
        os.write(self.master,b'\r\n+COPS: 0\r\nOK\r\n')
        result=json.loads(self.client.recv(4096));self.assertEqual(result['result']['lines'],['+COPS: 0'])
    def test_at_query_non_printable_reply_fails_closed(self):
        self.client.sendall(json.dumps({'id':12,'method':'at.query','command':'AT+CGMR'}).encode()+b'\n')
        self.assertIn(b'AT+CGMR',self.read(self.master,b'\r'))
        os.write(self.master,b'\r\n\x01\x02garbage\r\nOK\r\n')
        answer=json.loads(self.client.recv(4096))
        self.assertEqual(answer['error'],'query reply not printable or too long')
        self.assertIsNotNone(self.b.failed)
        # The in-flight final must not be reused as a safe synchronization point.
        self.assertTrue(self.b.ambiguous or self.b.failed)
    def test_at_query_excess_lines_fail_closed(self):
        self.client.sendall(json.dumps({'id':16,'method':'at.query','command':'AT+CGMR'}).encode()+b'\n')
        self.assertIn(b'AT+CGMR',self.read(self.master,b'\r'))
        os.write(self.master,b'\r\n'+b'\r\n'.join(b'+CGMR: x%d'%i for i in range(40))+b'\r\nOK\r\n')
        answer=json.loads(self.client.recv(4096))
        self.assertEqual(answer['error'],'query reply not printable or too long')
        self.assertIsNotNone(self.b.failed)
    def test_at_query_blocked_while_serial_state_ambiguous(self):
        os.write(self.app,b'AT+CMGS=4\r');self.read(self.master,b'\r');os.write(self.master,b'\r\n> ');self.read(self.app,b'>')
        os.write(self.app,b'ABCD\x1a');self.assertIn(b'ABCD\x1a',self.read(self.master,b'\x1a'))
        os.write(self.master,b'\r\n+CMGS: 8\r\n')
        # The broker observes the URC on its own loop. Wait for that before the
        # query, otherwise the ordering of two independent events decides the
        # result and the test becomes a coin flip.
        deadline=time.monotonic()+2
        while not self.b.ambiguous and time.monotonic()<deadline:time.sleep(.01)
        self.assertTrue(self.b.ambiguous,'broker did not mark the CMGS state ambiguous')
        self.client.sendall(json.dumps({'id':14,'method':'at.query','command':'AT+CSQ'}).encode()+b'\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'serial state unavailable')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_pty_command_and_ipc_are_serialized(self):
        os.write(self.app,b'AT+CSQ\r');self.assertIn(b'AT+CSQ',self.read(self.master,b'\r'))
        self.request(1,'call.status');self.assertEqual(self.read(self.master,b'AT+CLCC',.1),b'')
        os.write(self.master,b'\r\n+CSQ: 10,99\r\nOK\r\n');self.assertIn(b'AT+CLCC',self.read(self.master,b'\r'))
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n');result=json.loads(self.client.recv(4096));self.assertEqual(result['result']['final'],'OK')
    def test_delete_and_compound_are_rejected(self):
        os.write(self.app,b'AT+CMGD=1\r');self.assertIn(b'ERROR',self.read(self.app,b'ERROR'));self.assertEqual(self.read(self.master,b'\r',.1),b'')
        os.write(self.app,b'AT+CSQ;+CMGD=1\r');self.assertIn(b'ERROR',self.read(self.app,b'ERROR'));self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_cmgs_without_final_blocks_ipc(self):
        os.write(self.app,b'AT+CMGS=4\r');self.read(self.master,b'\r');os.write(self.master,b'\r\n> ');self.read(self.app,b'>')
        os.write(self.app,b'ABCD\x1a');self.assertIn(b'ABCD\x1a',self.read(self.master,b'\x1a'))
        os.write(self.master,b'\r\n+CMGS: 8\r\n');self.assertIn(b'+CMGS',self.read(self.app,b'+CMGS'))
        self.request(2,'call.status');answer=json.loads(self.client.recv(4096));self.assertEqual(answer['error'],'serial state unavailable');self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_call_status_strips_number_from_ipc(self):
        self.request(140,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0,"123456789",129\r\nOK\r\n')
        raw=self.client.recv(4096);self.assertNotIn(b'123456789',raw)
        self.assertEqual(json.loads(raw)['result']['calls'],['+CLCC: 1,1,4,0,0'])
        self.assertIn(b'123456789',self.read(self.app,b'123456789'))
    def test_malformed_call_record_never_echoes_ipc(self):
        self.request(141,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,secret123\r\nOK\r\n')
        raw=self.client.recv(4096);self.assertNotIn(b'secret123',raw);self.assertIn('malformed',json.loads(raw)['error'])
    def test_sms_continuation_not_ipc_response(self):
        self.request(1,'call.status');self.read(self.master,b'\r')
        os.write(self.master,b'\r\n+CMT: 2\r\nOK\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
        result=json.loads(self.client.recv(4096));self.assertEqual(result['result']['final'],'OK');self.assertEqual(len(result['result']['calls']),1)
        self.assertIn(b'+CMT:',self.read(self.app,b'+CMT:'))
    def test_partial_urc_blocks_query_until_complete(self):
        os.write(self.master,b'\r\n+CMT: 2\r\n')
        self.read(self.app,b'+CMT:')
        self.request(9,'call.status')
        self.assertEqual(self.read(self.master,b'AT+CLCC',.15),b'')
        os.write(self.master,b'OK\r\n')
        self.assertIn(b'AT+CLCC',self.read(self.master,b'\r'))
        os.write(self.master,b'OK\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
    def test_unsafe_methods_disabled(self):
        self.request(79,'call.answer')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'invalid incoming event')
        self.request(77,'call.reject')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'invalid incoming event')
        self.request(78,'event.subscribe')
        self.assertIn('disabled',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
    def test_incoming_urc_snapshot_is_structured_and_read_only(self):
        self.request(80,'call.incoming')
        empty=json.loads(self.client.recv(4096))['result']
        self.assertEqual(empty['state'],'none');self.assertEqual(empty['caller'],'')
        self.assertEqual(empty['generation'],self.b.generation)
        self.assertEqual(self.read(self.master,b'\r',.1),b'')

        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(81,'call.incoming')
        ringing=json.loads(self.client.recv(4096))['result']
        self.assertEqual(ringing['state'],'ringing');self.assertEqual(ringing['caller'],'')
        self.assertEqual(len(ringing['event_id']),32)

        os.write(self.master,b'\r\n+CRING: VOICE\r\n+CLIP: "+12025550123",145\r\n')
        self.assertIn(b'+CLIP:',self.read(self.app,b'+CLIP:'))
        self.request(82,'call.incoming')
        identified=json.loads(self.client.recv(4096))['result']
        self.assertEqual(identified['event_id'],ringing['event_id'])
        self.assertEqual(identified['caller'],'+12025550123')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')

        os.write(self.master,b'\r\n+CEND: 1\r\n')
        self.assertIn(b'+CEND:',self.read(self.app,b'+CEND:'))
        self.request(83,'call.incoming')
        ended=json.loads(self.client.recv(4096))['result']
        self.assertEqual(ended['event_id'],ringing['event_id'])
        self.assertEqual(ended['state'],'ended')
        self.assertEqual(ended['caller'],'+12025550123')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
        self.b.incoming_call['ended_at']-=31
        self.request(85,'call.incoming')
        expired=json.loads(self.client.recv(4096))['result']
        self.assertEqual(expired['state'],'none');self.assertEqual(expired['caller'],'')

    def test_incoming_terminal_urc_without_transaction_keeps_broker_healthy(self):
        os.write(self.master,b'\r\nRING\r\n+CLIP: "+12025550123",145\r\nNO CARRIER\r\n')
        self.assertIn(b'NO CARRIER',self.read(self.app,b'NO CARRIER'))
        self.request(86,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.assertEqual(event['state'],'ended');self.assertEqual(event['caller'],'+12025550123')
        self.assertIsNone(self.b.failed)
        self.assertEqual(self.read(self.master,b'AT+CLCC',.1),b'')

    def test_incoming_snapshot_filters_untrusted_caller_id(self):
        os.write(self.master,b'\r\n+CLIP: "123;ATD10010",145\r\n')
        self.assertIn(b'+CLIP:',self.read(self.app,b'+CLIP:'))
        self.request(84,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.assertEqual(event['state'],'ringing');self.assertEqual(event['caller'],'')
        self.assertEqual(self.read(self.master,b'ATD',.1),b'')
    def test_call_reject_confirms_clcc_idle_without_terminal_urc(self):
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(185,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(184,'call.reject',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        result=json.loads(self.client.recv(4096))['result']
        self.assertEqual(result['calls'],[]);self.assertEqual(self.b.incoming_call['state'],'ended')

    def test_call_reject_stale_event_does_not_send_chup(self):
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(186,'call.reject',event_id='0'*32)
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'incoming call unavailable')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
        self.assertFalse(self.b.failed)

    def test_call_reject_fails_if_a_new_ring_follows_chup(self):
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(182,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(183,'call.reject',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nRING\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'incoming reject confirmation uncertain')
        self.assertIsNotNone(self.b.failed)

    def test_call_reject_requires_event_clcc_and_confirmed_idle(self):
        os.write(self.master,b'\r\nRING\r\n+CLIP: "+12025550123",145\r\n')
        self.assertIn(b'+CLIP:',self.read(self.app,b'+CLIP:'))
        self.request(189,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(188,'call.reject',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,1,4,0,0,"+12025550123",145\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        result=json.loads(self.client.recv(4096))['result']
        self.assertEqual(result['final'],'OK');self.assertEqual(result['calls'],[])
        self.assertEqual(result['generation'],self.b.generation)
        self.assertEqual(self.b.incoming_call['state'],'ended')
        self.assertFalse(self.b.dial_started);self.assertIsNone(self.b.call_lease)

    def test_call_answer_requires_clcc_identity_then_lease_hangup(self):
        os.write(self.master,b'\r\nRING\r\n+CLIP: "+12025550123",145\r\n')
        self.assertIn(b'+CLIP:',self.read(self.app,b'+CLIP:'))
        self.request(190,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.assertEqual(event['state'],'ringing')

        self.request(191,'call.answer',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,1,4,0,0,"+12025550123",145\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATA\r')
        self.assertFalse(self.b.dial_used)
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,1,0,0,0,"+12025550123",145\r\nOK\r\n')
        answer=json.loads(self.client.recv(4096))['result']
        self.assertEqual(answer['final'],'OK');self.assertEqual(answer['calls'],['+CLCC: 2,1,0,0,0'])
        self.assertTrue(answer['lease']);self.assertEqual(answer['generation'],self.b.generation)
        self.assertEqual(self.b.call_direction,1);self.assertTrue(self.b.dial_started)
        self.assertEqual(self.b.incoming_call['state'],'answered')

        self.client.sendall(json.dumps({'id':192,'method':'call.hangup','lease':'wrong'}).encode()+b'\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'call lease mismatch')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
        self.client.sendall(json.dumps({'id':193,'method':'call.hangup','lease':answer['lease']}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\nOK\r\n')
        hung=json.loads(self.client.recv(4096))['result']
        self.assertEqual(hung['lease'],answer['lease']);self.assertTrue(self.b.hangup_confirming)
        self.client.sendall(json.dumps({'id':194,'method':'call.status','lease':answer['lease']}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        released=json.loads(self.client.recv(4096))['result']
        self.assertTrue(released['lease_released'])
        deadline=time.monotonic()+1
        while self.b.call_lease is not None and time.monotonic()<deadline:time.sleep(.01)
        self.assertIsNone(self.b.call_lease);self.assertFalse(self.b.dial_started)
        self.assertEqual(self.b.call_direction,None)
        self.assertEqual(self.b.incoming_call['state'],'ended')

    def test_remote_end_of_answered_incoming_call_reconciles_before_release(self):
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(198,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(199,'call.answer',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,1,4,0,0,"123456789",145\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATA\r')
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,1,0,0,0,"123456789",145\r\nOK\r\n')
        answer=json.loads(self.client.recv(4096))['result'];lease=answer['lease']

        os.write(self.master,b'\r\n+CEND: 2\r\n')
        self.assertIn(b'+CEND:',self.read(self.app,b'+CEND:'))
        self.client.sendall(json.dumps({'id':200,'method':'call.status','lease':lease}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        status=json.loads(self.client.recv(4096))['result']
        self.assertTrue(status['incoming_ended']);self.assertEqual(status['calls'],[])

        self.client.sendall(json.dumps({'id':201,'method':'call.hangup','lease':lease}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        released=json.loads(self.client.recv(4096))['result']
        self.assertEqual(released['calls'],[]);self.assertEqual(released['lease'],lease)
        self.client.sendall(json.dumps({'id':202,'method':'call.status','lease':lease}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        ack=json.loads(self.client.recv(4096))['result']
        self.assertTrue(ack['lease_released'])
        deadline=time.monotonic()+1
        while self.b.call_lease is not None and time.monotonic()<deadline:time.sleep(.01)
        self.assertIsNone(self.b.call_lease);self.assertFalse(self.b.dial_started)

    def test_call_answer_error_retains_uncertain_owned_state(self):
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(203,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(204,'call.answer',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATA\r')
        os.write(self.master,b'\r\nERROR\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'incoming answer outcome uncertain')
        self.assertTrue(self.b.dial_started);self.assertTrue(self.b.call_identity_uncertain)
        self.assertEqual(self.b.call_direction,1);self.assertIsNotNone(self.b.failed)
        self.assertEqual(self.read(self.master,b'AT+CHUP',.1),b'')

    def test_call_answer_refuses_stale_event_and_non_ringing_clcc(self):
        self.request(195,'call.answer',event_id='0'*32)
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'incoming call unavailable')
        os.write(self.master,b'\r\nRING\r\n')
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.request(196,'call.incoming')
        event=json.loads(self.client.recv(4096))['result']
        self.request(197,'call.answer',event_id=event['event_id'])
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,0,0,0,"123456789",145\r\nOK\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'incoming call not confirmed')
        self.assertEqual(self.read(self.master,b'ATA',.1),b'')
        self.assertFalse(self.b.dial_started)

    def test_owned_outgoing_no_carrier_is_confirmed_and_released(self):
        # NO CARRIER after a leased outgoing call was active is a normal remote
        # end, not an orphan final that should stop the broker.
        self.request(210,'call.dial','10010')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nCONNECT\r\nOK\r\n')
        dial=json.loads(self.client.recv(4096))['result'];lease=dial['lease']
        self.assertEqual(dial['final'],'CONNECT')

        self.request(211,'call.status',lease=lease)
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,0,0,0,0\r\nOK\r\n')
        self.assertEqual(len(json.loads(self.client.recv(4096))['result']['calls']),1)
        self.assertEqual(self.b.call_index,1)

        os.write(self.master,b'\r\nNO CARRIER\r\n')
        deadline=time.monotonic()+1
        while not self.b.call_remote_ended and self.b.failed is None and time.monotonic()<deadline:time.sleep(.01)
        self.assertIsNone(self.b.failed)
        self.assertTrue(self.b.call_remote_ended, (self.b.dial_started,self.b.call_direction,self.b.call_lease,self.b.call_index,self.b.call_identity_uncertain))
        self.request(212,'call.status',lease=lease)
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        status=json.loads(self.client.recv(4096))['result']
        self.assertTrue(status['call_ended'])
        self.assertEqual(status['calls'],[])

        # Because NO CARRIER already released the remote leg, the owner checks
        # CLCC and confirms idle; it does not blindly send CHUP to a dead call.
        self.client.sendall(json.dumps({'id':213,'method':'call.hangup','lease':lease}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        hung=json.loads(self.client.recv(4096))['result']
        self.assertEqual(hung['final'],'OK');self.assertEqual(hung['calls'],[])
        self.client.sendall(json.dumps({'id':214,'method':'call.status','lease':lease}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        self.assertTrue(json.loads(self.client.recv(4096))['result']['lease_released'])
        deadline=time.monotonic()+1
        while self.b.call_lease is not None and time.monotonic()<deadline:time.sleep(.01)
        self.assertIsNone(self.b.call_lease);self.assertFalse(self.b.dial_started);self.assertIsNone(self.b.failed)

    def test_call_lease_round_trip_closes_confirmed(self):
        self.request(200,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');dial=json.loads(self.client.recv(4096))['result']
        token=dial['lease'];self.assertEqual(dial['generation'],self.b.generation);self.assertTrue(token)
        # A hangup without the lease must never touch the modem.
        self.client.sendall(json.dumps({'id':201,'method':'call.hangup','lease':'wrong'}).encode()+b'\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'call lease mismatch')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
        self.client.sendall(json.dumps({'id':202,'method':'call.hangup','lease':token}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\nOK\r\n')
        hung=json.loads(self.client.recv(4096))['result']
        self.assertEqual(hung['final'],'OK');self.assertEqual(hung['lease'],token)
        self.assertTrue(self.b.dial_started);self.assertTrue(self.b.hangup_confirming)
        # Status without presenting the lease is read-only and cannot close it.
        self.client.sendall(json.dumps({'id':203,'method':'call.status'}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');answer=json.loads(self.client.recv(4096))
        self.assertEqual(answer['error'],'idle unconfirmed; lease ack unavailable')
        self.assertTrue(self.b.hangup_confirming)
        # Presenting the lease on an undisturbed idle CLCC closes the call once
        # the broker has actually written the reply.
        self.client.sendall(json.dumps({'id':204,'method':'call.status','lease':token}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');released=json.loads(self.client.recv(4096))['result']
        self.assertEqual(released['final'],'OK');self.assertEqual(released['calls'],[])
        self.assertTrue(released['lease_released']);self.assertEqual(released['lease'],token)
        deadline=time.monotonic()+1
        while self.b.call_lease is not None and time.monotonic()<deadline:time.sleep(.01)
        self.assertIsNone(self.b.call_lease);self.assertFalse(self.b.dial_started);self.assertFalse(self.b.hangup_confirming)
    def test_fresh_dial_may_stay_invisible_in_clcc_for_a_bounded_grace(self):
        self.request(300,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');dial=json.loads(self.client.recv(4096))['result']
        self.assertTrue(dial['lease'])
        # The network has not listed the call yet. Inside the grace an empty
        # CLCC is a bounded wait, not an identity failure.
        self.request(301,'call.status')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        first=json.loads(self.client.recv(4096))['result']
        self.assertEqual(first['calls'],[]);self.assertTrue(first.get('dial_pending'))
        self.assertFalse(self.b.call_identity_uncertain)
        # Then the call appears and is read normally.
        self.request(302,'call.status')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,0,2,0,0,"10010",129,"",0,0\r\nOK\r\n')
        second=json.loads(self.client.recv(4096))['result']
        self.assertEqual(second['calls'],['+CLCC: 1,0,2,0,0'])
        self.assertFalse(self.b.call_identity_uncertain)
        # Outside the grace the same empty answer is an identity failure, and
        # the reason is reported without exposing subscriber data.
        self.b.dial_at=time.monotonic()-atbroker.DIAL_PENDING_GRACE-1
        self.request(303,'call.status')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        third=json.loads(self.client.recv(4096))
        self.assertIn('error',third);self.assertEqual(third['reason'],'dial_status_empty')
        self.assertTrue(self.b.call_identity_uncertain)
    def test_call_lease_status_is_readable_without_owning_it(self):
        self.request(210,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');token=json.loads(self.client.recv(4096))['result']['lease']
        self.request(211,'call.incoming')
        incoming=json.loads(self.client.recv(4096))['result']
        self.assertEqual(incoming['state'],'busy');self.assertEqual(incoming['caller'],'')
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
        second=socket.socket(socket.AF_UNIX);second.settimeout(2);second.connect(self.path)
        second.sendall(json.dumps({'id':1,'method':'call.status'}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,0,2,0,0\r\nOK\r\n')
        seen=json.loads(second.recv(4096))['result']
        # A different connection can observe the lease but not spend it.
        self.assertEqual(seen['lease'],token);self.assertEqual(seen['generation'],self.b.generation)
        second.close()
    def test_fake_one_shot_dial_and_hangup(self):
        self.request(1,'call.dial','99999');self.assertIn('denied',json.loads(self.client.recv(4096))['error'])
        self.request(2,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.request(3,'call.dial','10010');self.assertIn('denied',json.loads(self.client.recv(4096))['error'])
        self.request(4,'call.hangup');self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\n');self.client.settimeout(.15)
        with self.assertRaises(TimeoutError):self.client.recv(4096)
        self.client.settimeout(2);os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        forwarded=self.read(self.app,b'NO CARRIER',.2)+self.read(self.app,b'NO CARRIER',.1)
        self.assertEqual(forwarded.count(b'NO CARRIER'),1)
    def test_fake_dial_refuses_existing_call(self):
        self.request(5,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
        self.assertIn('idle',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'ATD',.1),b'')
    def test_fake_dial_refuses_waiting_call_during_preflight(self):
        self.request(7,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CCWA: "12345",129\r\nOK\r\n')
        self.assertIn('idle',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'ATD',.1),b'')
    def test_fake_dial_refuses_ringing_during_preflight(self):
        self.request(6,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nRING\r\nOK\r\n')
        self.assertIn('idle',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'ATD',.1),b'')
    def test_client_pipelining_cannot_interleave(self):
        self.client.sendall(b'{"id":1,"method":"call.status"}\n{"id":2,"method":"call.status"}\n')
        self.assertIn(b'AT+CLCC',self.read(self.master,b'\r'))
        os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'AT+CLCC',.15),b'')
    def test_deadline_owner_cleanup_waits_for_idle(self):
        self.request(21,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.b.call_deadline=time.monotonic()-1
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started);self.assertFalse(self.b.failed)
    def test_actual_owner_process_death(self):
        code='''import socket,json,sys,time\ns=socket.socket(socket.AF_UNIX);s.connect(sys.argv[1]);s.sendall(b'{"id":1,"method":"call.dial","number":"10010"}\\n');print(s.recv(4096).decode(),flush=True);time.sleep(30)'''
        p=subprocess.Popen(['python3','-c',code,self.path],stdout=subprocess.PIPE,text=True)
        self.addCleanup(lambda: p.poll() is None and p.kill())
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(json.loads(p.stdout.readline())['result']['final'],'OK')
        self.request(55,'call.hangup');self.assertIn('owner',json.loads(self.client.recv(4096))['error'])
        p.kill();p.wait(timeout=2);p.stdout.close()
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started)
    def test_call_status_refuses_concurrent_ring(self):
        self.request(30,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nRING\r\nOK\r\n')
        self.assertIn('changed',json.loads(self.client.recv(4096))['error'])
    def test_deadline_during_cmgs_refuses_unsafe_hangup(self):
        self.request(31,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.app,b'AT+CMGS=3\r');self.assertEqual(self.read(self.master,b'\r'),b'AT+CMGS=3\r')
        os.write(self.master,b'\r\n> ');self.assertIn(b'>',self.read(self.app,b'>'));os.write(self.app,b'ABC\x1a');self.assertEqual(self.read(self.master,b'\x1a'),b'ABC\x1a')
        self.b.call_deadline=time.monotonic()-1
        self.assertEqual(self.read(self.master,b'AT+CHUP',.15),b'')
        os.write(self.master,b'\r\n+CMGS: 42\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'AT+CHUP',.2),b'')
        time.sleep(.1);self.assertTrue(self.b.dial_started);self.assertTrue(self.b.ambiguous);self.assertIn('cleanup unconfirmed',self.b.failed)
    def test_deadline_with_incomplete_cmgs_times_out_without_hangup(self):
        import atbroker
        old_timeout=atbroker.TIMEOUT;atbroker.TIMEOUT=.3;self.addCleanup(setattr,atbroker,'TIMEOUT',old_timeout)
        self.request(33,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.app,b'AT+CMGS=3\r');self.assertEqual(self.read(self.master,b'\r'),b'AT+CMGS=3\r')
        os.write(self.master,b'\r\n> ');self.assertIn(b'>',self.read(self.app,b'>'));os.write(self.app,b'ABC\x1a');self.assertEqual(self.read(self.master,b'\x1a'),b'ABC\x1a')
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.5),b'')
        self.assertEqual(self.b.failed,'transaction timeout');self.assertTrue(self.b.dial_started)
    def test_cleanup_fails_closed_on_stalled_sms_continuation(self):
        import atbroker
        old_timeout=atbroker.TIMEOUT;atbroker.TIMEOUT=.3;self.addCleanup(setattr,atbroker,'TIMEOUT',old_timeout)
        self.request(35,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.master,b'\r\n+CMT: 4\r\n');self.assertIn(b'+CMT:',self.read(self.app,b'+CMT:'))
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.6),b'')
        self.assertEqual(self.b.failed,'owner cleanup timeout; cleanup unconfirmed');self.assertTrue(self.b.dial_started)
    def test_deadline_does_not_overtake_sms_continuation(self):
        self.request(34,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.master,b'\r\n+CMT: 4\r\n');self.assertIn(b'+CMT:',self.read(self.app,b'+CMT:'))
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.15),b'')
        os.write(self.master,b'00112233\r\n');self.assertIn(b'00112233',self.read(self.app,b'00112233'))
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started)
    def test_deadline_waits_for_non_sms_transaction(self):
        self.request(32,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.app,b'AT+CSQ\r');self.assertEqual(self.read(self.master,b'\r'),b'AT+CSQ\r')
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.15),b'')
        os.write(self.master,b'\r\n+CSQ: 10,99\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started);self.assertFalse(self.b.failed)
    def test_denied_new_dial_cannot_steal_active_owner(self):
        code='''import socket,json,sys,time\ns=socket.socket(socket.AF_UNIX);s.connect(sys.argv[1]);s.sendall(b'{"id":1,"method":"call.dial","number":"10010"}\\n');print(s.recv(4096).decode(),flush=True);time.sleep(30)'''
        p=subprocess.Popen(['python3','-c',code,self.path],stdout=subprocess.PIPE,text=True)
        self.addCleanup(lambda: p.poll() is None and p.kill());self.addCleanup(p.stdout.close)
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(json.loads(p.stdout.readline())['result']['final'],'OK')
        self.request(80,'call.dial','10010');self.assertIn('denied',json.loads(self.client.recv(4096))['error'])
        self.request(81,'call.hangup');self.assertIn('owner',json.loads(self.client.recv(4096))['error'])
        p.kill();p.wait(timeout=2)
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
    def test_cleanup_pending_not_canceled_by_owner_revival(self):
        self.request(82,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.master,b'\r\n+CMT: 4\r\n');self.assertIn(b'+CMT:',self.read(self.app,b'+CMT:'))
        self.b.call_deadline=time.monotonic()-1;time.sleep(.15);self.assertTrue(self.b.cleanup_pending)
        self.b.call_deadline=time.monotonic()+60
        os.write(self.master,b'00112233\r\n');self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started)
    def test_invalid_method_does_not_kill_broker(self):
        self.client.sendall(b'{"id":91,"method":[]}\n')
        self.assertIn('invalid',json.loads(self.client.recv(4096))['error'])
        self.request(92,'modem.status');self.assertTrue(json.loads(self.client.recv(4096))['result']['connected'])
    def test_voice_dial_answered_with_connect_is_accepted(self):
        # Real hardware answered a voice-domain ATD with a bare CONNECT and then
        # a duplicate OK. Treating that as unmodelled output stopped the whole
        # serial state, so the caller heard an instant hangup.
        self.request(400,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nCONNECT\r\nOK\r\n')
        dial=json.loads(self.client.recv(4096))['result']
        self.assertEqual(dial['final'],'CONNECT');self.assertTrue(dial['lease'])
        self.assertIsNone(self.b.failed)
        # The lease is still required to close the call, and the call is only
        # confirmed by CLCC, never by CONNECT itself.
        self.client.sendall(json.dumps({'id':401,'method':'call.status','lease':dial['lease']}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,0,2,0,0\r\nOK\r\n')
        answer=json.loads(self.client.recv(4096))['result']
        self.assertEqual(answer['final'],'OK');self.assertEqual(len(answer['calls']),1)
        self.assertIsNone(self.b.failed)
    def test_a_second_orphan_final_after_connect_is_still_fatal(self):
        self.request(402,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nCONNECT\r\nOK\r\n')
        json.loads(self.client.recv(4096))
        os.write(self.master,b'\r\nOK\r\n')
        deadline=time.monotonic()+2
        while self.b.failed is None and time.monotonic()<deadline:time.sleep(.01)
        self.assertEqual(self.b.failed,'orphan modem final')
    def test_connect_during_a_status_query_invalidates_only_that_query(self):
        self.request(403,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nCONNECT\r\nOK\r\n');dial=json.loads(self.client.recv(4096))['result']
        self.client.sendall(json.dumps({'id':404,'method':'call.status','lease':dial['lease']}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nCONNECT\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'],'call state changed during query')
        self.assertIsNone(self.b.failed)
        self.assertFalse(self.b.call_identity_uncertain)
    def test_operator_failure_reason_is_reported_and_safe(self):
        # An unsolicited final with no transaction in flight stops the broker.
        # The reason must then be readable by an operator, because a stopped
        # serial state otherwise looks identical to a merely busy line.
        os.write(self.master,b'\r\nOK\r\n')
        deadline=time.monotonic()+2
        while self.b.failed is None and time.monotonic()<deadline:time.sleep(.01)
        self.assertEqual(self.b.failed,'orphan modem final')
        self.request(93,'modem.status')
        result=json.loads(self.client.recv(4096))['result']
        self.assertFalse(result['connected'])
        self.assertEqual(result['failure_reason'],'orphan modem final')
        self.assertNotIn('10010',json.dumps(result))
    def test_canceled_preflight_never_dials(self):
        self.request(100,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        self.client.close();time.sleep(.1);os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'ATD',.2),b'');self.assertFalse(self.b.dial_started)
    def test_late_final_after_timeout_does_not_complete_next(self):
        import atbroker
        old_timeout=atbroker.TIMEOUT;atbroker.TIMEOUT=.2;self.addCleanup(setattr,atbroker,'TIMEOUT',old_timeout)
        self.request(101,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        self.assertIn('timeout',json.loads(self.client.recv(4096))['error'])
        os.write(self.master,b'\r\nOK\r\n');self.request(102,'call.status')
        self.assertIn('unavailable',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'AT+CLCC',.1),b'')
    def test_hangup_status_refuses_release_without_lease_or_with_incoming_urc(self):
        self.request(103,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');token=json.loads(self.client.recv(4096))['result']['lease']
        self.request(104,'call.hangup',lease=token);self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nNO CARRIER\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        # A status that does not present the lease cannot close the call.
        self.client.sendall(json.dumps({'id':105,'method':'call.status'}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CEND: 0\r\nOK\r\n')
        self.assertIn('unconfirmed',json.loads(self.client.recv(4096))['error'])
        self.assertTrue(self.b.dial_started);self.assertTrue(self.b.hangup_confirming)
        # An incoming call while the idle query is open also refuses release.
        self.client.sendall(json.dumps({'id':106,'method':'call.status','lease':token}).encode()+b'\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nRING\r\nOK\r\n')
        self.assertIn('changed during query',json.loads(self.client.recv(4096))['error'])
        self.assertIsNotNone(self.b.call_lease);self.assertTrue(self.b.hangup_confirming)
    def test_disconnect_after_dial_response_retains_call(self):
        self.request(106,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        self.client.close();os.write(self.master,b'\r\nOK\r\n');time.sleep(.1)
        self.assertTrue(self.b.dial_started);self.assertTrue(self.b.dial_used)
        self.b.call_deadline=time.monotonic()-1
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r');os.write(self.master,b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r');os.write(self.master,b'\r\nOK\r\n')
        time.sleep(.1);self.assertFalse(self.b.dial_started)
    def test_orphan_final_stops_future_commands(self):
        os.write(self.master,b'\r\nOK\r\n');self.assertIn(b'OK',self.read(self.app,b'OK'))
        self.request(110,'call.status');self.assertIn('unavailable',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'AT+CLCC',.1),b'');self.assertEqual(self.b.failed,'orphan modem final')
    def test_sms_continuation_ring_is_not_call_urc(self):
        self.request(111,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CMT: 4\r\nRING\r\nOK\r\n')
        result=json.loads(self.client.recv(4096));self.assertEqual(result['result']['final'],'OK')
        self.assertEqual(self.b.call_activity_epoch,0);self.assertIn(b'RING',self.read(self.app,b'RING'))
    def test_preflight_final_with_partial_following_urc_never_dials(self):
        self.request(120,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n+CR')
        self.assertIn('boundary',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'ATD',.15),b'');self.assertFalse(self.b.dial_started)
    def test_preflight_final_with_following_ring_never_dials(self):
        self.request(121,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\nRING\r\n')
        self.assertIn('boundary',json.loads(self.client.recv(4096))['error'])
        self.assertIn(b'RING',self.read(self.app,b'RING'))
        self.assertEqual(self.read(self.master,b'ATD',.15),b'');self.assertFalse(self.b.dial_started)
    def test_simultaneous_fake_dial_requests_only_one_preflight(self):
        second=socket.socket(socket.AF_UNIX);second.settimeout(2);second.connect(self.path);self.addCleanup(second.close)
        start=threading.Barrier(3)
        def send(s,i):
            start.wait();s.sendall(json.dumps({'id':i,'method':'call.dial','number':'10010'}).encode()+b'\n')
        a=threading.Thread(target=send,args=(self.client,130));b=threading.Thread(target=send,args=(second,131));a.start();b.start();start.wait();a.join();b.join()
        self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        ready,_,_=select.select([self.client,second],[],[],1);self.assertEqual(len(ready),1)
        denied=json.loads(ready[0].recv(4096));self.assertIn('denied',denied['error'])
        accepted=second if ready[0] is self.client else self.client
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(accepted.recv(4096))['result']['final'],'OK')
        self.assertEqual(self.read(self.master,b'ATD',.1),b'')
    def test_second_call_during_hangup_idle_check_not_accepted(self):
        self.request(132,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.request(133,'call.hangup');self.assertEqual(self.read(self.master,b'\r'),b'AT+CHUP\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.request(134,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CCWA: "12345",129\r\nOK\r\n')
        self.assertIn('changed',json.loads(self.client.recv(4096))['error']);self.assertTrue(self.b.dial_started)
    def test_owner_cleanup_never_hangs_up_observed_waiting_call(self):
        self.request(150,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.master,b'\r\n+CCWA: "12345",129\r\n');self.assertIn(b'+CCWA:',self.read(self.app,b'+CCWA:'))
        self.request(151,'call.hangup');self.assertIn('foreign',json.loads(self.client.recv(4096))['error'])
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.2),b'')
        self.assertIn('foreign or unbound',self.b.failed);self.assertTrue(self.b.dial_started)
    def test_remote_end_prevents_blind_hangup(self):
        self.request(152,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        os.write(self.master,b'\r\nNO CARRIER\r\n');self.assertIn(b'NO CARRIER',self.read(self.app,b'NO CARRIER'))
        self.request(153,'call.hangup');self.assertIn('unbound',json.loads(self.client.recv(4096))['error'])
        self.b.call_deadline=time.monotonic()-1;self.assertEqual(self.read(self.master,b'AT+CHUP',.2),b'')
        self.assertTrue(self.b.failed);self.assertTrue(self.b.call_identity_uncertain)
    def test_changed_clcc_index_blocks_blind_hangup(self):
        self.request(154,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(self.read(self.master,b'\r'),b'ATD10010;\r')
        os.write(self.master,b'\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.request(155,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,0,0,0,0\r\nOK\r\n');self.assertEqual(json.loads(self.client.recv(4096))['result']['final'],'OK')
        self.request(156,'call.status');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 2,0,0,0,0\r\nOK\r\n');self.assertIn('identity',json.loads(self.client.recv(4096))['error'])
        self.request(157,'call.hangup');self.assertIn('unbound',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'AT+CHUP',.1),b'')
    def test_real_serial_path_refused(self):
        with self.assertRaises(ValueError):Broker('/dev/ttyUSB2',self.path)
    def test_real_mode_requires_number_and_rejects_bad_paths(self):
        with self.assertRaises(ValueError):Broker('/dev/ttyUSB2',self.path,real=True)
        regular=os.path.join(self.tmp.name,'regular');open(regular,'w').close()
        with self.assertRaises(ValueError):Broker(regular,self.path,real=True,authorized_number='10010')
        with self.assertRaises(ValueError):Broker(self.appname,self.path,real=True,authorized_number='10010')
    def test_real_mode_over_pty_locks_and_checks_generation(self):
        master,slave=pty.openpty();tty.setraw(slave);self.addCleanup(os.close,master);self.addCleanup(os.close,slave)
        held=Broker(os.ttyname(slave),self.path+'.held',ready=lambda name:None,authorized_number='10010',real=True,allow_pty_for_real_tests=True)
        held.start();self.addCleanup(held.close)
        second=Broker(os.ttyname(slave),self.path+'.second',ready=lambda name:None,authorized_number='10010',real=True,allow_pty_for_real_tests=True)
        try:
            second.start();self.fail('second open allowed while lock held')
        except RuntimeError as exc:self.assertIn('busy',str(exc))
        second.close()
        # Pretending the recorded identity differs must stop call work; a real
        # reconnect changes rdev/USB slot through the same comparison.
        held.identity={'path':os.ttyname(slave),'rdev':0,'usb':None}
        self.assertFalse(held.identity_ok());self.assertEqual(held.failed,'device generation changed')
    def test_real_mode_cli_reports_busy_without_traceback(self):
        master,slave=pty.openpty();tty.setraw(slave);self.addCleanup(os.close,master);self.addCleanup(os.close,slave)
        held=Broker(os.ttyname(slave),self.path+'.cli-held',ready=lambda name:None,authorized_number='10010',real=True,allow_pty_for_real_tests=True)
        held.start();self.addCleanup(held.close)
        err=io.StringIO()
        with contextlib.redirect_stderr(err):
            code=atbroker.main(['--socket',self.path+'.cli-busy','--real-device',os.ttyname(slave),'--authorized-test-number','10010','--acknowledge-real-device','--test-allow-pty-as-real-device'])
        self.assertEqual(code,3);self.assertIn('device busy',err.getvalue());self.assertNotIn('Traceback',err.getvalue())
    def test_real_mode_cli_requires_explicit_flags(self):
        here=os.path.dirname(os.path.abspath(__file__))
        out=subprocess.run(['python3','atbroker.py','--socket',self.path+'.cli','--real-device','/dev/ttyUSB2','--authorized-test-number','10010'],capture_output=True,text=True,timeout=8,cwd=here)
        self.assertNotEqual(out.returncode,0);self.assertIn('acknowledge-real-device',out.stderr)
        out=subprocess.run(['python3','atbroker.py','--socket',self.path+'.cli2','--fake-pty','/dev/pts/999','--real-device','/dev/ttyUSB2'],capture_output=True,text=True,timeout=8,cwd=here)
        self.assertNotEqual(out.returncode,0);self.assertIn('exactly one',out.stderr)
    def test_app_command_case_is_preserved_toward_modem(self):
        os.write(self.app,b'at+csq\r');self.assertEqual(self.read(self.master,b'\r'),b'at+csq\r')
        os.write(self.master,b'\r\n+CSQ: 10,99\r\nOK\r\n');self.read(self.app,b'OK')
        os.write(self.app,b'at+cgdcont=1,"ip","cmnet"\r');self.assertEqual(self.read(self.master,b'\r'),b'at+cgdcont=1,"ip","cmnet"\r')


class OpenDestinationTest(unittest.TestCase):
    """Trusted-LAN open policy: any valid number, repeatable dials.

    The one-shot number stays the default; this class exists to pin what the
    explicit --allow-any-number policy does and, just as importantly, does not
    change: dial gating, number validation and the single-call guard.
    """

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.path = self.tmp.name + '/open.sock'
        self.master, self.slave = pty.openpty()
        tty.setraw(self.slave)
        self.ready = threading.Event()
        self.appname = None
        self.b = Broker(os.ttyname(self.slave), self.path, lambda name: (setattr(self, 'appname', name), self.ready.set()),
                        authorized_number=None, allow_any_number=True, app_filter='strict')
        self.thread = threading.Thread(target=self.b.run, daemon=True)
        self.thread.start()
        self.assertTrue(self.ready.wait(2))
        self.app = os.open(self.appname, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
        tty.setraw(self.app)
        self.client = socket.socket(socket.AF_UNIX)
        self.client.settimeout(2)
        self.client.connect(self.path)

    def tearDown(self):
        self.b.closed = True
        self.thread.join(3)
        self.client.close()
        os.close(self.app)
        os.close(self.master)
        os.close(self.slave)
        self.tmp.cleanup()

    def read(self, fd, contains, timeout=2):
        data = b''
        end = time.monotonic() + timeout
        while contains not in data and time.monotonic() < end:
            r, _, _ = select.select([fd], [], [], max(0, end - time.monotonic()))
            if r:
                data += os.read(fd, 4096)
        return data

    def dial(self, ident, number):
        self.client.sendall(json.dumps({'id': ident, 'method': 'call.dial', 'number': number}).encode() + b'\n')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\nOK\r\n')
        sent = self.read(self.master, b'\r')
        if sent != b'ATD' + number.encode() + b';\r':
            return None, sent
        os.write(self.master, b'\r\nOK\r\n')
        return json.loads(self.client.recv(4096)), sent

    def test_open_policy_dials_different_numbers_in_sequence(self):
        first, _ = self.dial(1, '10010')
        self.assertIn('result', first)
        token = first['result']['lease']
        self.assertTrue(token)
        # A second dial while the first call is live must still be refused: the
        # open policy removes the number pin, never the single-line guard.
        self.client.sendall(json.dumps({'id': 2, 'method': 'call.dial', 'number': '10086'}).encode() + b'\n')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\n+CLCC: 1,0,0,0,0,"10010",145\r\nOK\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['error'], 'call not confirmed idle')
        # Close the first call, then the next number may be dialed.
        self.client.sendall(json.dumps({'id': 3, 'method': 'call.hangup', 'lease': token}).encode() + b'\n')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CHUP\r')
        os.write(self.master, b'\r\nNO CARRIER\r\nOK\r\n')
        self.assertEqual(json.loads(self.client.recv(4096))['result']['final'], 'OK')
        self.client.sendall(json.dumps({'id': 4, 'method': 'call.status', 'lease': token}).encode() + b'\n')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\nOK\r\n')
        self.assertTrue(json.loads(self.client.recv(4096))['result']['lease_released'])
        deadline = time.monotonic() + 1
        while self.b.call_lease is not None and time.monotonic() < deadline:
            time.sleep(.01)
        second, _ = self.dial(5, '10086')
        self.assertIn('result', second)
        self.assertTrue(second['result']['lease'])

    def test_open_policy_still_validates_numbers_and_keeps_one_shot_default(self):
        for bad in ('', '12', 'abc', '10010;ATD9'):
            self.client.sendall(json.dumps({'id': 6, 'method': 'call.dial', 'number': bad}).encode() + b'\n')
            self.assertEqual(json.loads(self.client.recv(4096))['error'], 'test dial denied', repr(bad))
        self.assertEqual(self.read(self.master, b'\r', .1), b'')
        # Without --allow-any-number a real device still needs a pinned number.
        with self.assertRaises(ValueError):
            Broker(os.ttyname(self.slave), self.path + '.pinned', lambda name: None, real=True,
                   allow_pty_for_real_tests=True)

    def test_call_guard_is_configurable_but_bounded(self):
        # The guard is a safety net for a stuck owner, so an operator may raise
        # it for long calls but never remove it.
        long_guard = Broker(os.ttyname(self.slave), self.path + '.long', lambda name: None,
                            allow_any_number=True, call_max_seconds=3600)
        self.assertEqual(long_guard.call_max, 3600)
        self.assertEqual(long_guard.authorized_number, None)
        self.assertTrue(long_guard.allow_any_number)
        for bad in (0, 7201, -1):
            with self.assertRaises(ValueError):
                Broker(os.ttyname(self.slave), self.path + '.guard', lambda name: None,
                       allow_any_number=True, call_max_seconds=bad)


class CompatHarnessTest(BrokerTest):
    """Same harness with the wider app surface; SMS paths must still work."""
    app_filter='compat'

    def test_compat_wider_surface_reaches_modem(self):
        os.write(self.app,b'AT+CGDCONT=1,"IP","CMNET"\r');self.assertEqual(self.read(self.master,b'\r'),b'AT+CGDCONT=1,"IP","CMNET"\r')
        os.write(self.app,b'AT+CEMODE=2\r');self.assertIn(b'ERROR',self.read(self.app,b'ERROR'))
        self.assertEqual(self.read(self.master,b'\r',.1),b'')


class SocketHandoffTest(unittest.TestCase):
    """The runtime socket path must survive a signal-killed previous run, but a
    live broker must never lose its socket to a second broker."""

    def broker_on(self, path):
        master, slave = pty.openpty()
        tty.setraw(slave)
        return atbroker.Broker(os.ttyname(slave), path, None, authorized_number='10010'), master, slave

    def test_stale_socket_is_not_removed(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        path = tmp.name + '/broker.sock'
        stale = socket.socket(socket.AF_UNIX)
        stale.bind(path)
        stale.close()
        b, master, slave = self.broker_on(path)
        try:
            with self.assertRaises(OSError): b.start()
        finally:
            b.close(); os.close(master); os.close(slave)
        self.assertTrue(os.path.exists(path))

    def test_live_listener_is_not_stolen(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        path = tmp.name + '/broker.sock'
        live = socket.socket(socket.AF_UNIX)
        live.bind(path); live.listen(1)
        b, master, slave = self.broker_on(path)
        try:
            with self.assertRaises(OSError):
                b.start()
        finally:
            b.close(); os.close(master); os.close(slave)
        self.assertTrue(os.path.exists(path))
        live.close()

    def test_signal_stop_unlinks_socket(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        path = tmp.name + '/broker.sock'
        here = os.path.dirname(os.path.abspath(__file__))
        code = (
            'import os,pty,signal,subprocess,sys,tty\n'
            'm,s=pty.openpty();tty.setraw(s)\n'
            'p=subprocess.Popen(["python3","-u",sys.argv[2],"--fake-pty",os.ttyname(s),'
            '"--socket",sys.argv[1],"--authorized-test-number","10010"])\n'
            'signal.signal(signal.SIGTERM,lambda *a:p.send_signal(signal.SIGTERM))\n'
            'sys.exit(p.wait())\n')
        wrapper = subprocess.Popen(['python3', '-c', code, path, os.path.join(here, 'atbroker.py')],
                                   cwd=here)
        deadline = time.monotonic() + 5
        while not os.path.exists(path) and time.monotonic() < deadline:
            time.sleep(.05)
        self.assertTrue(os.path.exists(path), 'broker never created its socket')
        wrapper.send_signal(signal.SIGTERM)
        self.assertEqual(wrapper.wait(10), 0, 'broker did not exit cleanly on SIGTERM')
        self.assertFalse(os.path.exists(path), 'stale socket left behind')


class RealCallShapeTest(BrokerTest):
    """Replays what the deployed firmware does: ATD is answered with OK, then the
    same +CLCC record is re-indicated while a query is running. Duplicates of
    the same index and party must not strand the call; a different party in the
    same index must."""

    def dial(self):
        self.request(1, 'call.dial', number='10010')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\nOK\r\n')
        self.assertEqual(self.read(self.master, b'\r'), b'ATD10010;\r')
        os.write(self.master, b'\r\nOK\r\n')
        reply = json.loads(self.client.recv(4096))
        self.assertIn('lease', reply['result'])
        return reply['result']['lease']

    def test_repeated_indication_of_the_same_call_is_accepted(self):
        self.dial()
        self.request(2, 'call.status')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\n+CLCC: 1,0,2,0,0,"10010",129,"",0,0\r\n')
        os.write(self.master, b'\r\n+CLCC: 1,0,2,0,0,"10010",129,"",0,0\r\n')
        os.write(self.master, b'\r\n+CLCC: 1,0,0,0,0,"10010",129,"",0,0\r\n')
        os.write(self.master, b'\r\nOK\r\n')
        reply = json.loads(self.client.recv(4096))
        self.assertEqual(reply['result']['calls'], ['+CLCC: 1,0,0,0,0'])
        self.request(3, 'call.hangup')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CHUP\r', 'lease-bound hangup was refused')
        os.write(self.master, b'\r\nNO CARRIER\r\n\r\nOK\r\n')
        self.client.recv(4096)
        # A client may receive the idle response before the broker completes
        # its intentionally post-write lease release. Exercise that ordering
        # instead of racing the broker thread for an in-process field read.
        release_entered = threading.Event()
        continue_release = threading.Event()
        real_apply_release = self.b.apply_release

        def gate_release(tokens):
            release_entered.set()
            continue_release.wait(5)
            real_apply_release(tokens)

        self.b.apply_release = gate_release
        try:
            self.request(4, 'call.status')
            self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
            os.write(self.master, b'\r\nOK\r\n')
            reply = json.loads(self.read(self.client.fileno(), b'\n'))
            self.assertEqual(reply['id'], 4)
            self.assertEqual(reply['result']['calls'], [])
            self.assertIs(reply['result']['lease_released'], True)
            self.assertTrue(release_entered.wait(2), 'broker did not reach post-write release')
            self.assertIsNotNone(self.b.call_lease, 'lease released before the post-write boundary')
        finally:
            continue_release.set()

        # A fresh same-connection request runs on the same event loop after
        # apply_release and proves the public state, without a modem command.
        self.request(5, 'modem.status')
        status = json.loads(self.read(self.client.fileno(), b'\n'))
        self.assertEqual(status['id'], 5)
        self.assertIs(status['result']['lease_present'], False)
        self.assertIsNone(self.b.call_lease, 'lease must be released on verified idle')

    def test_same_index_for_another_number_is_uncertain(self):
        self.dial()
        self.request(2, 'call.status')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\n+CLCC: 1,0,0,0,0,"10010",129,"",0,0\r\n')
        os.write(self.master, b'\r\n+CLCC: 1,0,0,0,0,"13900000000",145,"",0,0\r\n')
        os.write(self.master, b'\r\nOK\r\n')
        self.assertIn('error', json.loads(self.client.recv(4096)))
        self.request(3, 'call.hangup')
        self.assertIn('error', json.loads(self.client.recv(4096)))
        self.assertEqual(self.read(self.master, b'\r', .3), b'', 'blind AT+CHUP after index reuse')

    def test_different_index_is_still_uncertain_and_not_hung_up_blindly(self):
        self.dial()
        self.request(2, 'call.status')
        self.assertEqual(self.read(self.master, b'\r'), b'AT+CLCC\r')
        os.write(self.master, b'\r\n+CLCC: 1,0,0,0,0,"10010",129,"",0,0\r\n')
        os.write(self.master, b'\r\n+CLCC: 2,1,0,0,0,"13900000000",145,"",0,0\r\n')
        os.write(self.master, b'\r\nOK\r\n')
        json.loads(self.client.recv(4096))
        self.request(3, 'call.hangup')
        reply = json.loads(self.client.recv(4096))
        self.assertIn('error', reply)
        self.assertEqual(self.read(self.master, b'\r', .3), b'', 'a blind AT+CHUP was issued after identity loss')


if __name__=='__main__':unittest.main()
