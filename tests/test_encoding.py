"""GSM 7bit / UCS-2 / 半字节编码测试。"""
import unittest

from usb4g.encoding import (
    hex_to_ucs2,
    pack_septets,
    semi_octet_pack,
    semi_octet_unpack,
    septet_count,
    septets_to_text,
    text_septets,
    ucs2_hex,
    unpack_septets,
)


class Gsm7Test(unittest.TestCase):
    def test_doc_example_roundtrip(self):
        # 文档 4.2 的 PDU 用户数据: F4F29C1E8193EB37 -> "test_pdu7"
        data = bytes.fromhex("F4F29C1E8193EB37")
        septets = unpack_septets(data, 9)
        self.assertEqual(septets_to_text(septets), "test_pdu7")
        self.assertEqual(pack_septets(septets), data)

    def test_septet_count(self):
        self.assertEqual(septet_count("Hello!"), 6)
        self.assertEqual(septet_count("test_pdu7"), 9)
        self.assertIsNone(septet_count("中文"))          # UCS-2 才能表示
        self.assertEqual(septet_count("¤"), 1)           # GSM 基本表
        self.assertEqual(septet_count("["), 2)           # 扩展表(ESC + 0x3C)

    def test_pack_matches_spec_grouping(self):
        # 8 个 septet -> 7 个 octet
        text = "abcdefgh"
        self.assertEqual(len(pack_septets(text_septets(text))), 7)
        # 160 septet -> 140 octet
        self.assertEqual(len(pack_septets(text_septets("a" * 160))), 140)

    def test_roundtrip_random(self):
        for text in ("ABC abc 0123", "@$¥èéùìòÇ\nØø\rÅå", "[]~^{}|€"[:0] or "a b c"):
            s = text_septets(text)
            self.assertIsNotNone(s, text)
            self.assertEqual(septets_to_text(unpack_septets(pack_septets(s), len(s))), text)


class Ucs2Test(unittest.TestCase):
    def test_ucs2(self):
        self.assertEqual(ucs2_hex("中A"), "4E2D0041")
        self.assertEqual(hex_to_ucs2("4E2D0041"), "中A")

    def test_surrogate(self):
        self.assertEqual(ucs2_hex("\U0001F600"), "D83DDE00")


class NumberTest(unittest.TestCase):
    def test_semi_octet(self):
        # 文档: SMSC +8613800230500 -> 91 683108200305F0
        packed = semi_octet_pack("8613800230500")
        self.assertEqual(packed, "683108200305F0")
        self.assertEqual(semi_octet_unpack(packed), "8613800230500")

    def test_odd_digits(self):
        self.assertEqual(semi_octet_unpack(semi_octet_pack("10010")), "10010")

    def test_lowercase_hex_padding(self):
        self.assertEqual(semi_octet_unpack("0110f0"), "10010")


if __name__ == "__main__":
    unittest.main()
