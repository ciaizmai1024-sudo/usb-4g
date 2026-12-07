"""短信流程测试(假 AT 口): 配置、PDU/文本模式收发、+CMTI/+CMT 上报、长短信拼接。

未显式登记的 AT 命令，假串口默认回 OK，因此测试里只写需要特殊响应的部分。
"""
import threading
import time
import unittest

from datetime import datetime, timedelta, timezone

from tests.fake_serial import FakeSerial
from tests.test_pdu import REAL_PART1, REAL_PART2, REAL_SINGLE
from usb4g.at import AtClient
from usb4g.pdu import build_status_report_pdu
from usb4g.sms import Sms

REAL_CMGL = (
    "\r\n+CMGL: 1,0,,157\r\n%s\r\n+CMGL: 2,0,,137\r\n%s\r\n+CMGL: 3,0,,155\r\n%s\r\n\r\nOK\r\n"
    % (REAL_PART1, REAL_PART2, REAL_SINGLE)
)


class FakeAtMixin:
    def setUp(self):
        self.fake = FakeSerial()
        self.at = AtClient("/dev/fake", serial_factory=lambda port, baud: self.fake)
        self.at.open()
        self.sms = Sms(self.at)

    def tearDown(self):
        self.at.close()

    def written_text(self) -> str:
        return self.fake.written().decode("latin-1")


class ConfigureTest(FakeAtMixin, unittest.TestCase):
    def test_doc_defaults(self):
        # Explicit CEMODE change is opt-in; no network-causality claim.
        self.fake.expect("AT+CEMODE?", "\r\n+CEMODE: 2\r\n\r\nOK\r\n")
        res = self.sms.configure(mode="pdu", ce_mode=0)
        self.assertEqual(
            set(res), {"AT+CNMI=2,2,0,2,0", 'AT+CSCS="IRA"', "AT+CSMP=33,167,0,0",
                       "AT+CEMODE=0"})
        self.assertTrue(all(v == "OK" for v in res.values()), res)
        text = self.written_text()
        for cmd in ("AT+CNMI=2,2,0,2,0", 'AT+CSCS="IRA"', "AT+CSMP=33,167,0,0",
                    "AT+CEMODE=0"):
            self.assertIn(cmd, text)
        self.assertTrue(self.sms.reattach_needed)      # 改了附着方式要重新附着

    def test_ce_mode_untouched(self):
        res = self.sms.configure()
        self.assertNotIn("AT+CEMODE=0", res)
        self.assertNotIn("AT+CEMODE", self.written_text())

    def test_ce_mode_already_right(self):
        self.fake.expect("AT+CEMODE?", "\r\n+CEMODE: 0\r\n\r\nOK\r\n")
        self.sms.configure(ce_mode=0)
        self.assertFalse(self.sms.reattach_needed)

    def test_attach_info_reads_sgs(self):
        self.fake.expect("AT+CEMODE?", "\r\n+CEMODE: 0\r\n\r\nOK\r\n")
        self.fake.expect("AT+CEREG?", "\r\n+CEREG: 0,1\r\n\r\nOK\r\n")
        self.fake.expect("AT+CREG?", "\r\n+CREG: 0,11\r\n\r\nOK\r\n")
        self.fake.expect("AT+CGATT?", "\r\n+CGATT: 1\r\n\r\nOK\r\n")
        self.fake.expect("AT+CGSMS?", "\r\n+CGSMS:3\r\n\r\nOK\r\n")
        info = self.sms.attach_info()
        self.assertTrue(info["CEMODE"].startswith("0"))
        self.assertIn("原始注册状态 11", info["CS 域/SGS"])
        self.assertEqual(info["分组域附着"], "1")
        self.assertEqual(info["短信传输偏好"], "3")

    def test_storage_info(self):
        self.fake.expect("AT+CPMS?", '\r\n+CPMS: "SM",3,50,"SM",3,50,"SM",3,50\r\n\r\nOK\r\n')
        info = self.sms.storage_info()
        self.assertEqual(info["mem1"], {"mem": "SM", "used": 3, "max": 50})
        self.assertEqual(self.sms.storage, "SM")

    def test_storage_switch(self):
        self.sms.set_storage("SM")
        self.assertIn('AT+CPMS="SM","SM","SM"', self.written_text())

    def test_unsupported(self):
        self.fake.expect("AT+CPMS=?", "\r\n+CME ERROR: 4\r\n")
        from usb4g.errors import SmsNotSupported

        with self.assertRaises(SmsNotSupported):
            self.sms.configure()


class SendTest(FakeAtMixin, unittest.TestCase):
    def test_send_pdu_chinese(self):
        self.fake.expect("AT+CSCA?", '\r\n+CSCA: "+8613010341500",145\r\n\r\nOK\r\n')
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 178\r\n")
        res = self.sms.send("18883284695", "你好世界", smsc="@default")
        self.assertEqual(res.mr, 178)
        self.assertEqual(res.parts, 1)
        text = self.written_text()
        self.assertIn("AT+CMGF=0", text)
        self.assertIn("AT+CMGS=22", text)                   # TPDU 长度(不含 SMSC 字段)
        self.assertIn("4F60597D4E16754C", text)             # 你好世界 的 UCS-2
        self.assertIn("\x1a", text)                        # Ctrl-Z 结束

    def test_send_pdu_without_smsc(self):
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 1\r\n")
        self.sms.send("18883284695", "hi", smsc="none")
        self.assertIn("0001000D91688188234896F5000002E834", self.written_text())

    def test_send_long_message_split(self):
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 1\r\n")
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 2\r\n")
        res = self.sms.send("13888888888", "a" * 300)
        self.assertEqual(res.parts, 2)
        self.assertEqual(res.mr_list, [1, 2])

    def test_send_text_mode(self):
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMGS: 69\r\nOK\r\n")
        res = self.sms.send("10086", "cxll", mode="text")
        self.assertEqual(res.mode, "text")
        self.assertEqual(res.mr, 69)
        text = self.written_text()
        self.assertIn('AT+CMGF=1', text)
        self.assertIn('AT+CMGS="10086"', text)
        self.assertIn(">cxll", text.replace("\r\n", ">")[-20:].replace("\r\n", ">"))

    def test_send_cms_error(self):
        self.fake.expect("AT+CMGS", "\r\n> ")
        self.fake.expect("\x1a", "\r\n+CMS ERROR: 38\r\n")
        from usb4g.errors import AtError

        with self.assertRaises(AtError):
            self.sms.send("13888888888", "self-send")


class ListReadTest(FakeAtMixin, unittest.TestCase):
    def test_list_pdu_and_merge(self):
        self.fake.expect("AT+CMGL=4", REAL_CMGL)
        msgs = self.sms.list(status="all")
        self.assertEqual(len(msgs), 2)                       # 1 条长短信 + 1 条普通
        long = next(m for m in msgs if m.part_count == 2)
        self.assertEqual(long.sender, "+1234567890")
        self.assertIn("第一部分", long.text)
        self.assertIn("第二部分", long.text)
        single = next(m for m in msgs if m.part_count == 1)
        self.assertIn("合成单条短信", single.text)

    def test_list_no_merge(self):
        self.fake.expect("AT+CMGL=4", REAL_CMGL)
        msgs = self.sms.list("all", merge=False)
        self.assertEqual(len(msgs), 3)
        self.assertEqual([m.index for m in msgs], [1, 2, 3])

    def test_read_pdu(self):
        self.fake.expect("AT+CMGR=35", "\r\n+CMGR: 0,,155\r\n%s\r\n\r\nOK\r\n" % REAL_SINGLE)
        msgs = self.sms.read(35)
        self.assertEqual(len(msgs), 1)
        self.assertEqual(msgs[0].index, 35)
        self.assertIn("合成单条短信", msgs[0].text)

    def test_list_text_mode(self):
        # 文本模式: UCS-2 短信以 hex 上报(要解码), 纯文本原样保留
        self.fake.expect(
            'AT+CMGL="ALL"',
            '\r\n+CMGL: 39,"REC UNREAD","+8613983721234",,"21/08/13,10:03:48+32"\r\n'
            "05000330020130104E2D56FD8054901A30115C0A656C76845BA26237FF0C\r\n"
            '+CMGL: 40,"REC UNREAD","+8613983721234",,"21/08/13,10:03:53+32"\r\n'
            "test2\r\n\r\nOK\r\n",
        )
        self.sms.set_mode("text")
        msgs = self.sms.list("all")
        self.assertEqual(len(msgs), 2)
        m = next(x for x in msgs if x.index == 39)
        self.assertIn("中国联通", m.text)
        self.assertEqual(m.sender, "+8613983721234")
        self.assertEqual(m.timestamp, "21/08/13,10:03:48+32")
        plain = next(x for x in msgs if x.index == 40)
        self.assertEqual(plain.text, "test2")

    def test_delete(self):
        self.sms.delete(5)
        self.assertIn("AT+CMGD=5", self.written_text())
        self.assertEqual(self.sms.delete_all(), 4)
        self.assertIn("AT+CMGD=4", self.written_text())


class WatchTest(FakeAtMixin, unittest.TestCase):
    """watch() 是生成器: 先在后台线程里开始监听, 再喂上报数据。"""

    def run_watch(self, seconds, feeder, **kw):
        out: list = []
        gen = self.sms.watch(seconds=seconds, **kw)

        def consume():
            try:
                for m in gen:
                    out.append(m)
            except Exception as exc:                       # noqa: BLE001
                out.append(("error", exc))

        t = threading.Thread(target=consume, daemon=True)
        t.start()
        time.sleep(0.6)                                    # 等 watch() 里的 CNMI 配置完成
        feeder()
        t.join(timeout=seconds + 5)
        return [x for x in out if not (isinstance(x, tuple) and x and x[0] == "error")]

    def test_cmt_direct_pdu_report(self):
        # AT+CNMI=2,2,0,2,0: 模块直接上报 +CMT，ML307A 把 PDU 放在下一行
        out = self.run_watch(1.5, lambda: self.fake.feed("\r\n+CMT: \r\n%s\r\n" % REAL_SINGLE))
        self.assertEqual(len(out), 1)
        self.assertIn("合成单条短信", out[0].text)

    def test_cmt_full_pdu_on_one_line(self):
        out = self.run_watch(1.5, lambda: self.fake.feed("\r\n+CMT: %s\r\n" % REAL_SINGLE))
        self.assertEqual(len(out), 1)
        self.assertIn("合成单条短信", out[0].text)

    def test_cmti_then_cmgr(self):
        self.fake.expect("AT+CMGR=35", "\r\n+CMGR: 0,,155\r\n%s\r\n\r\nOK\r\n" % REAL_SINGLE)
        out = self.run_watch(2.0, lambda: self.fake.feed('\r\n+CMTI: "SM",35\r\n'),
                             delete=True, cnmi="1,1,0,2,1")
        self.assertEqual(len(out), 1)
        self.assertEqual(out[0].index, 35)
        self.assertIn("AT+CMGD=35", self.written_text())

    def test_concatenated_reports_merged(self):
        def feeder():
            self.fake.feed("\r\n+CMT: \r\n%s\r\n" % REAL_PART1)
            time.sleep(0.3)
            self.fake.feed("\r\n+CMT: \r\n%s\r\n" % REAL_PART2)

        out = self.run_watch(2.0, feeder)
        self.assertEqual(len(out), 1)                      # 两段拼成一条
        self.assertIn("第一部分", out[0].text)
        self.assertIn("第二部分", out[0].text)

    def test_cds_status_report(self):
        # AT+CNMI 的 sr 参数决定状态报告走 +CDS 还是存进存储区
        pdu = build_status_report_pdu("13888888888",
                                      datetime(2026, 12, 6, 21, 30, 41,
                                               tzinfo=timezone(timedelta(hours=8))),
                                      status=0x00, mr=42, smsc="+8613010341500")
        out = self.run_watch(1.5, lambda: self.fake.feed("\r\n+CDS: \r\n%s\r\n" % pdu))
        self.assertEqual(len(out), 1)
        self.assertIn("已送达", out[0].text)
        self.assertEqual(out[0].parts[0].type, "status_report")
        self.assertEqual(out[0].parts[0].mr, 42)

    def test_watch_no_merge(self):
        out = self.run_watch(1.5, lambda: self.fake.feed("\r\n+CMT: \r\n%s\r\n" % REAL_PART1),
                             merge=False)
        self.assertEqual(len(out), 1)
        self.assertEqual(out[0].part_str(), "1/2")


if __name__ == "__main__":
    unittest.main()
