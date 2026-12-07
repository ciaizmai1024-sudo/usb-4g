"""PDU 解析/组包测试(含文档 4.2 示例与 ML307A 实测 PDU)。"""
import unittest
from datetime import datetime, timedelta, timezone

from usb4g.pdu import (
    DCS_GSM7,
    DCS_UCS2,
    build_status_report_pdu,
    build_submit_pdus,
    build_udh_concat,
    decode_sc_timestamp,
    encode_sc_timestamp,
    parse_pdu,
    split_message,
)

# 文档 4.2 PDU 模式发送示例: AT+CMGS=23
DOC_SUBMIT = "0891683108200305F011000D91688188234896F50000AA09F4F29C1E8193EB37"

# Synthetic SMS-DELIVER fixtures: no real SMS, sender, timestamp or account data.
def _synthetic_deliver(text, udh=b""):
    address = bytes.fromhex("912143658709")
    stamp = encode_sc_timestamp(datetime(2024, 1, 2, 3, 4, 5, tzinfo=timezone.utc))
    payload = udh + text.encode("utf-16-be")
    return (bytes([0, 0x40 if udh else 0, 10]) + address + bytes([0, 8]) + stamp + bytes([len(payload)]) + payload).hex().upper()

REAL_PART1 = _synthetic_deliver("合成长短信第一部分，", bytes.fromhex("050003300201"))
REAL_PART2 = _synthetic_deliver("合成长短信第二部分。", bytes.fromhex("050003300202"))
REAL_SINGLE = _synthetic_deliver("合成单条短信")


class DocPduTest(unittest.TestCase):
    def test_parse_doc_submit(self):
        p = parse_pdu(DOC_SUBMIT)
        self.assertEqual(p.type, "submit")
        self.assertTrue(p.verified)
        self.assertEqual(p.smsc, "+8613800230500")
        self.assertEqual(p.recipient, "+8618883284695")
        self.assertEqual(p.encoding, DCS_GSM7)
        self.assertEqual(p.udl, 9)
        self.assertEqual(p.text, "test_pdu7")
        self.assertIsNotNone(p.vp)                       # 文档里带 TP-VP=0xAA

    def test_build_same_number(self):
        # 我们自己组包: 除了不带 TP-VP(文档示例用 AT+CSMP 带 VP=0xAA)、不要求状态报告
        # 之外，其他字段应与文档完全一致。
        pdu = build_submit_pdus("18883284695", "test_pdu7", smsc="+8613800230500",
                               request_report=False)[0]
        # 首字节 01 = MTI(SMS-SUBMIT)
        self.assertEqual(pdu, "0891683108200305F001000D91688188234896F5000009F4F29C1E8193EB37")
        # 带 VP 时与文档完全一致(文档 AT+CSMP=33,167,0,0, TP-VP=0xAA 即相对有效期)
        self.assertEqual(bytes.fromhex(DOC_SUBMIT)[9] & ~0x01, 0x10)
        # AT+CMGS 的长度 = 去掉 SMSC 字段后的字节数(文档里是 23)
        raw = bytes.fromhex(pdu)
        self.assertEqual(len(raw) - (raw[0] + 1), 22)
        self.assertEqual(len(bytes.fromhex(DOC_SUBMIT)) - 9, 23)


class RealMl307aTest(unittest.TestCase):
    """Synthetic DELIVER fixtures avoid including personal messages."""

    def test_part1(self):
        p = parse_pdu(REAL_PART1)
        self.assertEqual(p.type, "deliver")
        self.assertTrue(p.verified)
        self.assertEqual(p.sender, "+1234567890")
        self.assertEqual(p.encoding, DCS_UCS2)
        self.assertEqual(p.concat, {"ref": 0x30, "total": 2, "seq": 1})
        self.assertEqual(p.timestamp.year, 2024)
        self.assertTrue(p.text.startswith("合成长短信"))

    def test_part2(self):
        p = parse_pdu(REAL_PART2)
        self.assertEqual(p.concat["seq"], 2)
        self.assertIn("第二部分", p.text)

    def test_single(self):
        p = parse_pdu(REAL_SINGLE)
        self.assertTrue(p.verified)
        self.assertIsNone(p.concat)
        self.assertIn("合成单条短信", p.text)

    def test_concatenated_full(self):
        a, b = parse_pdu(REAL_PART1), parse_pdu(REAL_PART2)
        full = a.text + b.text
        self.assertIn("第一部分", full)
        self.assertIn("第二部分", full)


class BuildTest(unittest.TestCase):
    def test_ascii_gsm7(self):
        pdu = build_submit_pdus("13888888888", "Hello!", smsc="+8613800230500")[0]
        p = parse_pdu(pdu)
        self.assertEqual(p.type, "submit")
        self.assertEqual(p.encoding, DCS_GSM7)
        self.assertEqual(p.text, "Hello!")
        self.assertEqual(p.recipient, "+8613888888888")
        self.assertTrue(p.verified)

    def test_chinese_ucs2(self):
        pdu = build_submit_pdus("13888888888", "你好世界")[0]
        p = parse_pdu(pdu)
        self.assertEqual(p.encoding, DCS_UCS2)
        self.assertEqual(p.text, "你好世界")

    def test_long_gsm7_split_limits(self):
        enc, parts = split_message("a" * 300, DCS_GSM7)
        self.assertEqual(enc, DCS_GSM7)
        self.assertEqual([len(p) for p in parts], [153, 147])
        pdus = build_submit_pdus("13888888888", "a" * 300, ref=7)
        infos = [parse_pdu(x).concat for x in pdus]
        self.assertEqual([i["seq"] for i in infos], [1, 2])
        self.assertEqual([i["total"] for i in infos], [2, 2])
        self.assertEqual({i["ref"] for i in infos}, {7})
        self.assertEqual("".join(parse_pdu(x).text for x in pdus), "a" * 300)

    def test_long_ucs2_split_limits(self):
        enc, parts = split_message("测" * 200, DCS_UCS2)
        self.assertEqual([len(p) for p in parts], [67, 67, 66])
        pdus = build_submit_pdus("13888888888", "测" * 200)
        texts = [parse_pdu(p).text for p in pdus]
        self.assertEqual("".join(texts), "测" * 200)
        for p in pdus:
            info = parse_pdu(p).concat
            self.assertEqual(info["total"], 3)

    def test_udh_bytes(self):
        # 16 位引用号: 05 00 03 <ref> <total> <seq>
        self.assertEqual(build_udh_concat(0x30, 2, 1, wide_ref=False).hex().upper(),
                         "050003300201")
        # 8 位引用号(IEI=08): 06 08 04 <ref> <total> <seq>
        self.assertEqual(build_udh_concat(9, 3, 1, wide_ref=True).hex().upper(),
                         "06080400090301")

    def test_no_smsc_field(self):
        pdu = build_submit_pdus("10010", "hi", smsc=None)[0]
        self.assertTrue(pdu.startswith("00"))
        self.assertIsNone(parse_pdu(pdu).smsc)


class SubmitFlagsTest(unittest.TestCase):
    """组包出来的 SMS-SUBMIT 首字节必须按 3GPP 位序, 否则空口上会被解析成别的类型。"""

    def test_first_octet_bits(self):
        one = bytes.fromhex(build_submit_pdus("13888888888", "hi", request_report=True)[0])
        self.assertEqual(one[1] & 0x03, 0x01)          # MTI = SMS-SUBMIT
        self.assertTrue(one[1] & 0x40)                 # TP-RR  要求状态报告
        self.assertFalse(one[1] & 0x20)                # TP-UDHI 单段不置位

        parts = build_submit_pdus("13888888888", "x" * 300, request_report=False)
        self.assertEqual(len(parts), 2)
        for i, p in enumerate(parts, 1):
            raw = bytes.fromhex(p)
            self.assertTrue(raw[1] & 0x20)             # TP-UDHI 置位
            self.assertFalse(raw[1] & 0x40)
            parsed = parse_pdu(p)
            self.assertEqual(parsed.type, "submit")
            self.assertEqual(parsed.concat["seq"], i)
            self.assertEqual(parsed.part_str(), "%d/2" % i)
        self.assertEqual("".join(parse_pdu(p).text for p in parts), "x" * 300)

    def test_roundtrip_ucs2(self):
        pdu = build_submit_pdus("13888888888", "你好，世界 hello", smsc="+8613010341500")[0]
        r = parse_pdu(pdu)
        self.assertEqual(r.type, "submit")
        self.assertEqual(r.encoding, "ucs2")
        self.assertEqual(r.text, "你好，世界 hello")
        self.assertEqual(r.recipient, "+8613888888888")
        self.assertEqual(r.smsc, "+8613010341500")
        self.assertTrue(r.verified)

    def test_vp_field_probe(self):
        # 文档示例的首字节没置 VP 标志位但带了 TP-VP 字段, 解析要能靠自洽性发现
        r = parse_pdu(DOC_SUBMIT)
        self.assertEqual(r.layout, "submit+VP")
        self.assertEqual(r.text, "test_pdu7")


class StatusReportTest(unittest.TestCase):
    def test_roundtrip(self):
        dt = datetime(2026, 12, 6, 21, 30, 41,
                      tzinfo=timezone(timedelta(hours=8)))
        pdu = build_status_report_pdu("13888888888", dt, dt, status=0x00, mr=42,
                                      smsc="+8613010341500")
        r = parse_pdu(pdu)
        self.assertEqual(r.type, "status_report")
        self.assertEqual(r.mr, 42)
        self.assertEqual(r.status, 0)
        self.assertEqual(r.recipient, "+8613888888888")
        self.assertEqual(r.timestamp, dt)
        self.assertIn("已送达", r.text)
        self.assertTrue(r.verified)

    def test_failed_status(self):
        dt = datetime(2026, 12, 6, 21, 30, 41, tzinfo=timezone(timedelta(hours=8)))
        pdu = build_status_report_pdu("13888888888", dt, status=0x25, mr=7)
        r = parse_pdu(pdu)
        self.assertEqual(r.type, "status_report")
        self.assertIn("被叫忙", r.text)

    def test_deliver_not_misread(self):
        for pdu in (REAL_PART1, REAL_PART2, REAL_SINGLE, DOC_SUBMIT):
            self.assertNotEqual(parse_pdu(pdu).type, "status_report")

    def test_timestamp_codec(self):
        dt = datetime(2024, 1, 2, 3, 4, 5, tzinfo=timezone(timedelta(hours=8)))
        data = encode_sc_timestamp(dt)
        self.assertEqual(data.hex().upper(), "42102030405023")  # synthetic timestamp
        self.assertEqual(decode_sc_timestamp(data), dt)


if __name__ == "__main__":
    unittest.main()
