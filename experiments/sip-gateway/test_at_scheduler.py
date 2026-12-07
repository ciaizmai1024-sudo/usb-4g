import unittest
from at_scheduler import Scheduler, UnsafeState


class SchedulerTests(unittest.TestCase):
    def new(self):
        return Scheduler('123456789', timeout=10, queue_timeout=5)

    def test_sms_prompt_blocks_ipc_and_preserves_message(self):
        s = self.new()
        s.feed_pty(b'AT+CMGS=4\r', now=0)
        self.assertEqual(s.take_actions()[0].data, b'AT+CMGS=4\r')
        s.submit_ipc('a', 'AT+CLCC', now=1)
        self.assertEqual(s.take_actions(), [])
        s.feed_modem(b'\r\n> ', now=2)
        self.assertEqual(s.mode, 'sms_data')
        s.take_actions()
        s.feed_pty(b'ABCD\x1a', now=2.1)
        self.assertEqual(b''.join(a.data for a in s.take_actions()), b'ABCD\x1a')
        s.feed_modem(b'\r\n+CMGS: 8\r\n', now=3)
        self.assertFalse(any(a.kind == 'modem_write' for a in s.take_actions()))
        s.feed_modem(b'\r\nOK\r\n', now=3.2)
        self.assertFalse(any(a.kind == 'modem_write' for a in s.take_actions()))
        s.tick(now=3.6)
        self.assertEqual(s.take_actions()[0].data, b'AT+CLCC\r')

    def test_cmgs_without_final_fails_closed_for_ipc(self):
        s = self.new()
        s.feed_pty(b'AT+CMGS=4\r', now=0)
        s.take_actions()
        s.feed_modem(b'>', now=1)
        s.take_actions()
        s.feed_pty(b'ABCD\x1a', now=2)
        s.take_actions()
        s.feed_modem(b'\r\n+CMGS: 8\r\n', now=3)
        s.take_actions()
        s.submit_ipc('a', 'AT+CLCC', now=4)
        s.tick(now=20)
        self.assertFalse(any(a.kind == 'modem_write' for a in s.take_actions()))
        self.assertTrue(s.pty_unattributed_final)

    def test_pty_command_and_ipc_do_not_interleave(self):
        s = self.new()
        s.feed_pty(b'AT+CSQ\r', now=0)
        s.take_actions()
        s.submit_ipc('a', 'AT+CGMR', now=1)
        s.feed_modem(b'\r\n+CSQ: 15,99\r\n\r\nOK\r\n', now=2)
        actions = s.take_actions()
        self.assertEqual([a.data for a in actions if a.kind == 'modem_write'], [b'AT+CGMR\r'])
        s.feed_pty(b'AT+CSQ\r', now=2.1)
        s.feed_modem(b'\r\nML307A-DSLN-MTSH1S00\r\n\r\nOK\r\n', now=2.2)
        actions = s.take_actions()
        self.assertEqual([a.data for a in actions if a.kind == 'modem_write'], [b'AT+CSQ\r'])
        self.assertFalse(any(a.kind == 'pty_write' and b'ML307A' in a.data for a in actions))

    def test_sms_urc_not_leaked_to_ipc(self):
        s = self.new()
        s.submit_ipc('a', 'AT+CLCC', now=0)
        s.take_actions()
        s.feed_modem(b'\r\n+CMT: 2\r\nsecret content\r\n+CLCC: 1,0,0,0,0\r\nOK\r\n', now=1)
        a = s.take_actions()
        self.assertTrue(any(x.kind == 'pty_write' and b'secret content' in x.data for x in a))
        self.assertFalse(any(x.kind.startswith('ipc') and b'secret content' in x.data for x in a))
        self.assertTrue(any(x.kind == 'ipc_done' for x in a))

    def test_delete_block_and_single_dial(self):
        s = self.new()
        s.feed_pty(b'AT+CMGD=1\r', now=0)
        self.assertEqual([a.kind for a in s.take_actions()], ['pty_write'])
        with self.assertRaises(ValueError):
            s.submit_ipc('x', 'ATD987654321;', now=1)
        s.submit_ipc('x', 'ATD123456789;', now=1)
        self.assertEqual(s.take_actions()[0].data, b'ATD123456789;\r')
        s.feed_modem(b'\r\nOK\r\n', now=2)
        s.take_actions()
        with self.assertRaises(ValueError):
            s.submit_ipc('x2', 'ATD123456789;', now=3)
        s.submit_ipc('h', 'AT+CHUP', now=3)
        s.take_actions()
        s.feed_modem(b'\r\nNO CARRIER\r\n', now=4)
        self.assertFalse(any(a.kind == 'ipc_done' for a in s.take_actions()))
        s.feed_modem(b'\r\nOK\r\n', now=4.1)
        self.assertTrue(any(a.kind == 'ipc_done' for a in s.take_actions()))

    def test_timeout_fails_closed(self):
        s = self.new()
        s.feed_pty(b'AT+CSQ\r', now=0)
        s.submit_ipc('a', 'AT+CLCC', now=1)
        s.tick(now=11)
        self.assertEqual(s.mode, 'failed')
        with self.assertRaises(UnsafeState):
            s.submit_ipc('b', 'AT+CGMR', now=12)

    def test_partial_command_timeout_fails_closed(self):
        s = self.new()
        s.feed_pty(b'AT+CS', now=0)
        s.submit_ipc('a', 'AT+CLCC', now=1)
        s.tick(now=11)
        self.assertEqual(s.mode, 'failed')
        self.assertFalse(any(a.kind == 'modem_write' for a in s.take_actions()))

    def test_partial_command_cannot_be_overtaken(self):
        s = self.new()
        s.feed_pty(b'AT+CS', now=0)
        s.submit_ipc('a', 'AT+CLCC', now=1)
        self.assertEqual(s.take_actions(), [])
        s.feed_pty(b'Q\r', now=2)
        # Existing PTY bytes take precedence over a queued IPC request.
        self.assertEqual(s.take_actions()[0].data, b'AT+CSQ\r')

if __name__ == '__main__':
    unittest.main()
