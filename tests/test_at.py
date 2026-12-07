"""AT 引擎测试(使用假串口, 不依赖真实模块)。"""
import unittest

from tests.fake_serial import FakeSerial
from usb4g.at import AtClient
from usb4g.errors import AtError, AtTimeout


class AtBase(unittest.TestCase):
    def setUp(self):
        self.fake = FakeSerial(default_ok=False)
        self.at = AtClient("/dev/fake", serial_factory=lambda port, baud: self.fake)
        self.at.open()

    def tearDown(self):
        self.at.close()

    def feed(self, text):
        self.fake.feed(text)


class BasicTest(AtBase):
    def test_simple_ok(self):
        self.fake.expect("AT\r\n", "\r\nOK\r\n")
        r = self.at.command("AT")
        self.assertTrue(r.ok)
        self.assertEqual(r.final, "OK")
        self.assertEqual(self.fake.written(), b"AT\r\n")

    def test_multiline_and_value(self):
        self.fake.expect("AT+CSCS?", "\r\n+CSCS: \"IRA\"\r\n\r\nOK\r\n")
        r = self.at.command("AT+CSCS?")
        self.assertTrue(r.ok)
        self.assertEqual(r.value(), '"IRA"')

    def test_error_with_code(self):
        self.fake.expect("AT+CMGL=0", "\r\n+CME ERROR: 4\r\n")
        with self.assertRaises(AtError) as ctx:
            self.at.command("AT+CMGL=0")
        self.assertEqual(ctx.exception.code, 4)
        # raise_error=False 时不抛异常
        self.fake.expect("AT+CMGL=0", "\r\nERROR\r\n")
        r = self.at.command("AT+CMGL=0", raise_error=False)
        self.assertFalse(r.ok)
        self.assertEqual(r.final, "ERROR")

    def test_timeout(self):
        with self.assertRaises(AtTimeout):
            self.at.command("AT+GGREEE", timeout=0.4)

    def test_prompt_and_ctrl_z(self):
        self.fake.expect("AT+CMGS=22", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 178\r\nOK\r\n")
        r = self.at.command("AT+CMGS=22", timeout=3, prompt_data=b"0891FF",
                            treat_final=("+CMGS",))
        self.assertTrue(r.ok)
        self.assertEqual(r.lines, ["+CMGS: 178"])
        self.assertIn(b"\x1a", self.fake.written())

    def test_treat_final_cms_error(self):
        self.fake.expect("AT+CMGS=12", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMS ERROR: 38\r\n")
        with self.assertRaises(AtError) as ctx:
            self.at.command("AT+CMGS=12", timeout=3, prompt_data=b"0014", treat_final=("+CMGS",))
        self.assertEqual(ctx.exception.final, "+CMS ERROR: 38")
        self.assertEqual(ctx.exception.code, 38)


class UrcTest(AtBase):
    def test_urc_routed_when_idle(self):
        self.feed('\r\n+CMTI: "SM",35\r\n')
        import time

        for _ in range(60):
            line = self.at.poll_urc(0.1)
            if line:
                break
        self.assertEqual(line, '+CMTI: "SM",35')

    def test_urc_during_command_and_pdu_continuation(self):
        # 模块: +CMT 上报的 PDU 在下一行；期间另一条 AT 命令正在执行
        self.fake.expect("AT+CMGL=4", "\r\n+CMGL: 1,0,,22\r\n0891AABBCCDDEE\r\n\r\nOK\r\n")
        self.feed("\r\n+CMT: \r\n00000A9121436587090008AA\r\n")
        r = self.at.command("AT+CMGL=4", timeout=3)
        self.assertTrue(r.ok)
        self.assertEqual(r.lines, ["+CMGL: 1,0,,22", "0891AABBCCDDEE"])
        # URC 行及其续行都进了 URC 队列
        lines = []
        while True:
            line = self.at.poll_urc(0.2)
            if not line:
                break
            lines.append(line)
        self.assertIn("+CMT:", lines[0])
        self.assertIn("00000A9121436587090008AA", lines[1:])

    def test_command_response_not_urc(self):
        # AT+CPIN? 的 +CPIN 响应不应被当成 URC
        self.fake.expect("AT+CPIN?", "\r\n+CPIN: READY\r\n\r\nOK\r\n")
        r = self.at.command("AT+CPIN?")
        self.assertEqual(r.value(), "READY")
        self.assertIsNone(self.at.poll_urc())


if __name__ == "__main__":
    unittest.main()
