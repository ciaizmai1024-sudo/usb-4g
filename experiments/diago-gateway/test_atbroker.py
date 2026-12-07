import importlib.util
import json
import os
import pty
import select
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
        self.b=Broker(os.ttyname(self.slave),self.path,ready,authorized_number='10010')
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
    def request(self,id,method,number=None):
        req={'id':id,'method':method}
        if number is not None:req['number']=number
        self.client.sendall(json.dumps(req).encode()+b'\n')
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
        for i,name in enumerate(['call.answer','event.subscribe']):
            self.request(i,name);self.assertIn('disabled',json.loads(self.client.recv(4096))['error'])
        self.assertEqual(self.read(self.master,b'\r',.1),b'')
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
    def test_fake_dial_refuses_existing_call(self):
        self.request(5,'call.dial','10010');self.assertEqual(self.read(self.master,b'\r'),b'AT+CLCC\r')
        os.write(self.master,b'\r\n+CLCC: 1,1,4,0,0\r\nOK\r\n')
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
    def test_real_serial_path_refused(self):
        with self.assertRaises(ValueError):Broker('/dev/ttyUSB2',self.path)
if __name__=='__main__':unittest.main()
