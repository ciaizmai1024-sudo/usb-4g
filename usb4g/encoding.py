"""短信编码工具：GSM 03.38 7bit、UCS-2、GSM 8bit、半字节(BCD)电话号码。

字符表来自 3GPP TS 23.038 "Alphabets and language-specific information"
(7 bit default alphabet 基本字符集 + 基本字符集扩展表)。
"""
from __future__ import annotations

# ---------------------------------------------------------------------------
# GSM 03.38 7bit 默认 alphabet（基本字符集）  septet -> unicode char
# 注: 0x1B 为扩展表转义(ESC)，0x20 为空格，0x0A/0x0D 为控制字符。
# ---------------------------------------------------------------------------
GSM_BASIC = {
    0x00: "@", 0x01: "\u00a3", 0x02: "$", 0x03: "\u00a5", 0x04: "\u00e8", 0x05: "\u00e9",
    0x06: "\u00f9", 0x07: "\u00ec", 0x08: "\u00f2", 0x09: "\u00c7", 0x0A: "\n",
    0x0B: "\u00d8", 0x0C: "\u00f8", 0x0D: "\r", 0x0E: "\u00c5", 0x0F: "\u00e5",
    0x10: "\u0394", 0x11: "_", 0x12: "\u03a6", 0x13: "\u0393", 0x14: "\u039b", 0x15: "\u03a9",
    0x16: "\u03a0", 0x17: "\u03a8", 0x18: "\u03a3", 0x19: "\u0398", 0x1A: "\u039e",
    0x1B: "\x1b", 0x1C: "\u00c6", 0x1D: "\u00e6", 0x1E: "\u00df", 0x1F: "\u00c9",
    0x20: " ", 0x21: "!", 0x22: '"', 0x23: "#", 0x24: "\u00a4", 0x25: "%", 0x26: "&",
    0x27: "'", 0x28: "(", 0x29: ")", 0x2A: "*", 0x2B: "+", 0x2C: ",", 0x2D: "-",
    0x2E: ".", 0x2F: "/",
    0x30: "0", 0x31: "1", 0x32: "2", 0x33: "3", 0x34: "4", 0x35: "5", 0x36: "6",
    0x37: "7", 0x38: "8", 0x39: "9",
    0x3A: ":", 0x3B: ";", 0x3C: "<", 0x3D: "=", 0x3E: ">", 0x3F: "?",
    0x40: "\u00a1",
    0x41: "A", 0x42: "B", 0x43: "C", 0x44: "D", 0x45: "E", 0x46: "F", 0x47: "G",
    0x48: "H", 0x49: "I", 0x4A: "J", 0x4B: "K", 0x4C: "L", 0x4D: "M", 0x4E: "N",
    0x4F: "O", 0x50: "P", 0x51: "Q", 0x52: "R", 0x53: "S", 0x54: "T", 0x55: "U",
    0x56: "V", 0x57: "W", 0x58: "X", 0x59: "Y", 0x5A: "Z",
    0x5B: "\u00c4", 0x5C: "\u00d6", 0x5D: "\u00d1", 0x5E: "\u00dc", 0x5F: "\u00a7",
    0x60: "\u00bf",
    0x61: "a", 0x62: "b", 0x63: "c", 0x64: "d", 0x65: "e", 0x66: "f", 0x67: "g",
    0x68: "h", 0x69: "i", 0x6A: "j", 0x6B: "k", 0x6C: "l", 0x6D: "m", 0x6E: "n",
    0x6F: "o", 0x70: "p", 0x71: "q", 0x72: "r", 0x73: "s", 0x74: "t", 0x75: "u",
    0x76: "v", 0x77: "w", 0x78: "x", 0x79: "y", 0x7A: "z",
    0x7B: "\u00e4", 0x7C: "\u00f6", 0x7D: "\u00f1", 0x7E: "\u00fc", 0x7F: "\u00e0",
}

# 基本字符集扩展表：使用前需先放一个 ESC(0x1B) septet，占 2 个 septet。
GSM_EXT = {
    0x0A: "\x0c",      # FF 分页符，无法识别时按 LF 处理
    0x0B: "\x02",      # SS2
    0x0D: "\x0d",      # CR2
    0x14: "^",
    0x28: "{",
    0x29: "}",
    0x2F: "\\",
    0x3C: "[",
    0x3D: "~",
    0x3E: "]",
    0x40: "|",
    0x65: "\u20ac",    # 欧元
}

_EXT_ESCAPE = 0x1B

# septet -> char 与 char -> septet（编码时优先使用单 septet 的基本字符集）
SEPTET_TO_CHAR = dict(GSM_BASIC)
_char_to_septet: dict[str, list[int]] = {}
for _s, _c in GSM_BASIC.items():
    _char_to_septet.setdefault(_c, []).append(_s)
for _s, _c in GSM_EXT.items():
    _char_to_septet.setdefault(_c, []).append(_s | (1 << 16))  # 标记需要 ESC


def _septets_for_char(ch: str) -> list[int] | None:
    """返回字符对应的 septet 序列（可能含 ESC），不可编码时返回 None。"""
    cand = _char_to_septet.get(ch)
    if not cand:
        return None
    # 优先基本字符集（无标志位）
    basic = [c for c in cand if not (c & (1 << 16))]
    if basic:
        return [min(basic)]
    ext = min(c & 0xFFFF for c in cand)
    return [_EXT_ESCAPE, ext]


def text_septets(text: str) -> list[int] | None:
    """把文本转换为 septet 列表；含 GSM 无法表示的字符时返回 None。"""
    out: list[int] = []
    for ch in text:
        s = _septets_for_char(ch)
        if s is None:
            return None
        out.extend(s)
    return out


def septets_to_text(septets: list[int]) -> str:
    """septet 列表 -> 文本（支持扩展表转义，未知 septet 用 '?' 代替）。"""
    out: list[str] = []
    i = 0
    while i < len(septets):
        s = septets[i]
        if s == _EXT_ESCAPE and i + 1 < len(septets):
            out.append(GSM_EXT.get(septets[i + 1], "?"))
            i += 2
            continue
        out.append(GSM_BASIC.get(s, "?"))
        i += 1
    return "".join(out)


# ---------------------------------------------------------------------------
# septet 打包(unpack/pack 8bit <-> 7bit)
# 8 个 septet 打包成 7 个 octet，按低位在前(bit0 起)填充。
# ---------------------------------------------------------------------------
def pack_septets(septets: list[int]) -> bytes:
    """septet 列表 -> 打包后的 8bit 数据（GSM 7bit 压缩编码）。"""
    out = bytearray()
    acc = 0
    bits = 0
    for s in septets:
        acc |= (s & 0x7F) << bits
        bits += 7
        while bits >= 8:
            out.append(acc & 0xFF)
            acc >>= 8
            bits -= 8
    if bits:
        out.append(acc & 0xFF)  # 剩余高位用 0 填充（fill bits）
    return bytes(out)


def unpack_septets(data: bytes, count: int | None = None) -> list[int]:
    """打包的 8bit 数据 -> septet 列表。count=None 时按数据长度尽量解析。"""
    out: list[int] = []
    acc = 0
    bits = 0
    for b in data:
        acc |= (b & 0xFF) << bits
        bits += 8
        while bits >= 7:
            out.append(acc & 0x7F)
            acc >>= 7
            bits -= 7
            if count is not None and len(out) >= count:
                return out
    if bits and count is None:
        out.append(acc & 0x7F)
    return out


# ---------------------------------------------------------------------------
# UCS-2 (BMP) 与 UTF-8 互转 helpers
# ---------------------------------------------------------------------------
def ucs2_hex(text: str) -> str:
    """文本 -> UCS-2 大端十六进制字符串。非 BMP 字符(emoji)会被降级为 '?'。"""
    out = []
    for ch in text:
        cp = ord(ch)
        if cp > 0xFFFF:
            # UCS-2 无法表示代理区以外字符（emoji 等）
            for sur in _surrogate_pair(cp):
                out.append("%04X" % sur)
        else:
            out.append("%04X" % cp)
    return "".join(out)


def _surrogate_pair(cp: int) -> tuple[int, int]:
    cp -= 0x10000
    return 0xD800 + (cp >> 10), 0xDC00 + (cp & 0x3FF)


def hex_to_ucs2(hexstr: str, lenient: bool = True) -> str:
    """UCS-2 大端十六进制 -> 文本。奇数长度时按字节截断处理。"""
    h = "".join(hexstr.split())
    if len(h) % 2:
        h = h[:-1]
    data = bytes.fromhex(h)
    out = []
    for i in range(0, len(data) - 1, 2):
        cp = (data[i] << 8) | data[i + 1]
        if lenient and cp == 0:
            continue
        out.append(chr(cp) if cp <= 0xFFFF else "?")
    return "".join(out)


# ---------------------------------------------------------------------------
# 电话号码（交换半字节 semi-octet）与 TON/NPI
# ---------------------------------------------------------------------------
TON_UNKNOWN = 0x80
TON_INTERNATIONAL = 0x91
TON_NATIONAL = 0xA1
TON_ALPHANUMERIC = 0xAA


def encode_number(digits: str, ton: int = TON_INTERNATIONAL) -> str:
    """电话号码 -> (类型字节 + 交换半字节) 十六进制。"""
    body = semi_octet_pack(digits)
    return "%02X%s" % (ton, body)


def semi_octet_pack(s: str) -> str:
    """数字/字母字符串 -> 交换半字节 hex（奇数位用 F 填充）。"""
    s = s.upper()
    if len(s) % 2:
        s += "F"
    return "".join(s[i + 1] + s[i] for i in range(0, len(s), 2))


def semi_octet_unpack(hexstr: str) -> str:
    """交换半字节 hex -> 字符串，去掉填充位(F/E)。"""
    h = "".join(hexstr.split()).upper()
    if len(h) % 2:
        h += "0"
    chars = [h[i + 1] + h[i] for i in range(0, len(h), 2)]
    out = []
    for c in chars:
        hi, lo = c[0], c[1]
        if hi == "F":
            break
        out.append(hi)
        if lo in "FE":
            break
        out.append(lo)
    return "".join(out)


def septet_count(text: str) -> int | None:
    """文本用 GSM 7bit 编码所需的 septet 数（含扩展表转义），不可编码返回 None。"""
    s = text_septets(text)
    return None if s is None else len(s)


def ucs2_len(text: str) -> int:
    """文本用 UCS-2 编码所需的码元个数（即字节数的一半）。"""
    return sum(2 if ord(c) > 0xFFFF else 1 for c in text)
