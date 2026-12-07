"""PDU 短信编解码（3GPP TS 23.040 / 23.038）。

功能:
  * 解析 SMS-DELIVER / SMS-SUBMIT / SMS-STATUS-REPORT
  * 用户数据支持 GSM 7bit(packed)、GSM 8bit、UCS-2
  * UDH（长短信拼接头）解析与生成
  * 长短信自动拆分与 PDU 组包

对模块上报的 PDU 做了容错: ML307A(ASR 平台) 上报的接收短信 PDU 在 TP-OA 之后
多了一个 TP-PID(0x00) 字节，与标准 SMS-DELIVER 结构不同；解析时通过"字段自洽性
搜索"自动识别（见 _layouts()）。
"""
from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
import re

from .encoding import (
    TON_ALPHANUMERIC,
    TON_INTERNATIONAL,
    hex_to_ucs2,
    semi_octet_pack,
    semi_octet_unpack,
    septet_count,
    septets_to_text,
    text_septets,
    ucs2_hex,
)
from .errors import SmsEncodeError

# --------------------------------------------------------------------------
# 首字节: MTI + 标志位(按 3GPP TS 23.040 的位序, bit0 = 最低位)
# --------------------------------------------------------------------------
CP_TYPE_MASK = 0xC0
CP_TYPE_MO = 0x40

MTI_MASK = 0x03
MTI_DELIVER = 0x00
MTI_SUBMIT = 0x01

# SMS-DELIVER(MT 方向)
F_UDHI = 0x04          # TP-UDHI: 用户数据里包含 UDH
F_EDC = 0x04           # TP-OVP 存在(与 TP-UDHI 共用 bit3)
F_MMS = 0x08           # TP-MMS
F_OAI = 0x10
F_ODB = 0x20
F_AOI = 0x40
F_FF = 0x80

# SMS-SUBMIT(MO 方向)
F_RD_MO = 0x04         # TP-RD 拒绝重复
F_VPI_MO = 0x08        # TP-VPI: 带 TP-VP 字段
F_RP_MO = 0x10         # TP-RP 回复路径
F_UDHI_MO = 0x20       # TP-UDHI
F_RR_MO = 0x40         # TP-RR: 要求状态报告
F_MMS_MO = 0x80

# SMS-STATUS-REPORT(MT 方向 MTI=00, 靠结构识别; 下面是 MO 方向的位)
F_OTI_SR = 0x08
F_OMSG_SR = 0x10
F_MMS_SR = 0x20

# --------------------------------------------------------------------------
# TP-DCS
# --------------------------------------------------------------------------
DCS_GSM7 = "gsm7"
DCS_8BIT = "8bit"
DCS_UCS2 = "ucs2"


def dcs_group(dcs: int) -> int:
    return (dcs >> 2) & 0x03


def dcs_encoding(dcs: int) -> str:
    """按网络实际使用习惯解释 TP-DCS:

    0x00..0x03 -> GSM 7bit (packed)      0x04..0x07 -> GSM 8bit
    0x08..0x0B -> UCS-2                  0x0C..0x0F -> UCS-2
    注: 规范里 0x08 组属于 "class 0/8bit"，但现网(含国内三大运营商)一律用
    0x08 承载 UCS-2，ML307A 上报的短信也是 0x08+UCS-2，因此这里按 UCS-2 处理。
    """
    g = dcs_group(dcs)
    if g == 0:
        return DCS_GSM7
    if g == 1:
        return DCS_8BIT
    return DCS_UCS2


def dcs_msg_class(dcs: int) -> int:
    g = dcs_group(dcs)
    return dcs & 0x03 if g in (0, 3) else 0


# --------------------------------------------------------------------------
# bit 流（GSM 7bit 打包/解包，UDH 与 septet 混排时同样适用）
# --------------------------------------------------------------------------
class BitWriter:
    def __init__(self) -> None:
        self._out = bytearray()
        self._acc = 0
        self._bits = 0

    def put(self, value: int, nbits: int) -> None:
        self._acc |= (value & ((1 << nbits) - 1)) << self._bits
        self._bits += nbits
        while self._bits >= 8:
            self._out.append(self._acc & 0xFF)
            self._acc >>= 8
            self._bits -= 8

    def finish(self) -> bytes:
        if self._bits:
            self._out.append(self._acc & 0xFF)   # 剩余位用 0 填充
            self._acc, self._bits = 0, 0
        return bytes(self._out)


class BitReader:
    def __init__(self, data: bytes) -> None:
        self._data = data
        self._pos = 0
        self._bit = 0

    def remaining(self) -> int:
        return (len(self._data) - self._pos) * 8 - self._bit

    def read(self, nbits: int) -> int | None:
        if self.remaining() < nbits:
            return None
        val = 0
        for i in range(nbits):
            byte = self._data[self._pos]
            bit = (byte >> self._bit) & 1
            val |= bit << i
            self._bit += 1
            if self._bit == 8:
                self._bit = 0
                self._pos += 1
        return val


# --------------------------------------------------------------------------
# 电话号码 / SMSC（交换半字节）
# --------------------------------------------------------------------------
def split_address(number: str, country_prefix: str = "86") -> tuple[int, str]:
    """号码 -> (TON/NPI, 用于 PDU 的地址串)。"""
    number = number.strip().replace(" ", "").replace("-", "")
    if re.fullmatch(r"[+]?[0-9]+", number):
        if number.startswith("+"):
            return TON_INTERNATIONAL, number[1:]
        digits = number
        if country_prefix and len(digits) == 11 and not digits.startswith(country_prefix):
            digits = country_prefix + digits
        elif country_prefix and len(digits) == 12 and digits.startswith("0" + country_prefix):
            digits = country_prefix + digits[1:]
        return TON_INTERNATIONAL, digits
    return TON_ALPHANUMERIC, number.upper()


def encode_address(number: str, country_prefix: str = "86") -> tuple[int, str]:
    """号码 -> (TON/NPI 字节, 交换半字节 hex)。"""
    ton, text = split_address(number, country_prefix)
    return ton, semi_octet_pack(text)


def addr_field_bytes(number: str, country_prefix: str = "86") -> bytes:
    """TP-OA/TP-DA 字段: [地址半字节个数] [TON/NPI] [交换半字节地址]。"""
    ton, text = split_address(number, country_prefix)
    return bytes([len(text), ton]) + bytes.fromhex(semi_octet_pack(text))


def sca_field_bytes(number: str) -> bytes:
    """TP-SCA 字段: [字节数(含类型字节)] [TON/NPI] [交换半字节地址]。"""
    ton, text = split_address(number, country_prefix="")
    return bytes([1 + (len(text) + 1) // 2, ton]) + bytes.fromhex(semi_octet_pack(text))


def decode_address(type_octet: int, body_hex: str) -> str:
    digits = semi_octet_unpack(body_hex)
    if (type_octet & 0xF0) in (0xA0, 0xD0, 0xF0) and not digits.isdigit():
        return digits                       # 字母型发送方
    if type_octet & 0x70 == TON_INTERNATIONAL & 0x70:
        return "+" + digits
    return digits


def _parse_smsc(pdu: bytes) -> tuple[str | None, int]:
    """解析 TP-SCA，返回 (地址, 该字段占用字节数)。"""
    """解析 TP-SCA，返回 (地址, 该字段占用字节数)。"""
    scl = pdu[0]
    if scl == 0:
        return None, 1
    if 1 + scl > len(pdu):
        return None, 1
    typ = pdu[1]
    digits = semi_octet_unpack(pdu[2:1 + scl].hex())
    addr = "+" + digits if (typ & 0x70) == (TON_INTERNATIONAL & 0x70) else digits
    return addr, 1 + scl


# --------------------------------------------------------------------------
# 时间戳 / 有效期
# --------------------------------------------------------------------------
def decode_sc_timestamp(data: bytes) -> datetime | None:
    """TP-SC-TS: 半字节交换的 YY MM DD hh mm ss TZ。"""
    if len(data) < 7:
        return None
    s = semi_octet_unpack(data[:7].hex())
    if len(s) < 14 or not s[:12].isdigit():
        return None
    yy, mm, dd, hh, mi, ss = (int(s[i:i + 2]) for i in range(0, 12, 2))
    if not (1 <= mm <= 12 and 1 <= dd <= 31 and hh <= 23 and mi <= 59 and ss <= 59):
        return None
    tz = None
    b = int(s[12:14], 16) if re.fullmatch(r"[0-9A-F]{2}", s[12:14]) else None
    if b is not None:
        sign = -1 if b & 0x08 else 1
        quarters = ((b & 0xF0) >> 4) * 10 + (b & 0x07)
        tz = timezone(timedelta(minutes=sign * quarters * 15))
    try:
        return datetime(2000 + yy, mm, dd, hh, mi, ss, tzinfo=tz)
    except ValueError:
        return None


def encode_sc_timestamp(dt: datetime) -> bytes:
    """TP-SC-TS 编码(与 decode_sc_timestamp 对称): YY MM DD hh mm ss TZ 半字节交换。"""
    off = dt.utcoffset() or timedelta(0)
    quarters = int(off.total_seconds() // 900)
    val = (abs(quarters) // 10 << 4) + (abs(quarters) % 10)
    if quarters < 0:
        val |= 0x08
    s = "%02d%02d%02d%02d%02d%02d%02X" % (dt.year % 100, dt.month, dt.day,
                                          dt.hour, dt.minute, dt.second, val)
    return bytes.fromhex(semi_octet_pack(s))


def build_status_report_pdu(number: str, submit_time: datetime, delivery_time: datetime | None = None,
                           status: int = 0x00, mr: int = 0, smsc: str | None = None,
                           country_prefix: str = "86") -> str:
    """构造 SMS-STATUS-REPORT: TP-MR | TP-RA | SCTS | DTCS | TP-ST。

    模块通常会自己生成状态报告，这个函数主要用于离线测试/演示。
    """
    delivery_time = delivery_time or submit_time
    ra = addr_field_bytes(number, country_prefix)
    tpdu = (bytes([0x00, mr & 0xFF]) + ra
            + encode_sc_timestamp(submit_time) + encode_sc_timestamp(delivery_time)
            + bytes([status & 0xFF]))
    sca = sca_field_bytes(smsc) if smsc else b"\x00"
    return (sca + tpdu).hex().upper()


def decode_relative_vp(value: int) -> str:
    """TP-VP 相对时间 -> 可读文本。"""
    if value <= 143:
        return "%d 分钟" % ((value + 1) * 5)
    if value <= 196:
        return "%d 小时" % ((value - 140) * 12 + 12)
    if value <= 207:
        return "%d 周" % (value - 206)
    return "%d 小时" % (value - 166)


# --------------------------------------------------------------------------
# UDH
# --------------------------------------------------------------------------
def parse_udh_octets(data: bytes) -> tuple[list[dict], bytes, bool]:
    """按 octet 方式解析 UDH（UCS-2/8bit 短信）。

    返回 (IE 列表, 去掉 UDH 后的数据, 结构是否合法)。“合法”要求每个 IE 的长度
    字段与实际数据吻合，且 IE 链刚好消耗完 UDH 信息区（避免把 UCS-2 文本误判为 UDH）。
    """
    if not data:
        return [], data, False
    udh_len = data[0]
    if udh_len == 0 or udh_len + 1 > len(data):
        return [], data, False
    info = data[1:1 + udh_len]
    ies: list[dict] = []
    i = 0
    ok = True
    while i < len(info):
        if i + 1 >= len(info):
            ok = False
            break
        iei, ln = info[i], info[i + 1]
        val = info[i + 2:i + 2 + ln]
        if len(val) != ln:
            ok = False
            break
        ies.append({"iei": iei, "data": val})
        i += 2 + ln
    if not ies or i != len(info):
        ok = False
    return ies, data[1 + udh_len:], ok


def concat_info(ies: list[dict]) -> dict | None:
    """从 IE 列表中提取长短信分片信息。"""
    for ie in ies:
        iei, v = ie["iei"], ie["data"]
        if iei == 0x00 and len(v) == 3:
            return {"ref": v[0], "total": v[1], "seq": v[2]}
        if iei == 0x08 and len(v) == 4:
            return {"ref": (v[0] << 8) | v[1], "total": v[2], "seq": v[3]}
        if iei in (0x22, 0x24) and len(v) >= 5:
            return {"ref": int.from_bytes(v[:2], "big"),
                    "total": (v[2] << 8) | v[3],
                    "seq": (v[4] << 8) | v[5] if len(v) >= 6 else v[4]}
    return None


def build_udh_concat(ref: int, total: int, seq: int, wide_ref: bool) -> bytes:
    """生成长短信 UDH（含首字节的 UDH 长度）。"""
    if wide_ref:
        body = bytes([0x08, 0x04, (ref >> 8) & 0xFF, ref & 0xFF, total, seq])
    else:
        body = bytes([0x00, 0x03, ref & 0xFF, total, seq])
    return bytes([len(body)]) + body


# --------------------------------------------------------------------------
# 解析结果
# --------------------------------------------------------------------------
@dataclass
class SmsPdu:
    raw: str = ""
    type: str = "deliver"
    first_octet: int = 0
    smsc: str | None = None
    sender: str | None = None
    recipient: str | None = None
    mr: int | None = None
    pid: int | None = None
    dcs: int = 0
    encoding: str = DCS_GSM7
    msg_class: int = 0
    timestamp: datetime | None = None
    vp: str | None = None
    udl: int = 0
    user_data: bytes = b""
    udh_raw: bytes = b""
    concat: dict | None = None
    text: str = ""
    status: int | None = None
    layout: str = ""
    verified: bool = True
    quirks: list[str] = field(default_factory=list)

    @property
    def hex_user_data(self) -> str:
        return self.user_data.hex().upper()

    def time_str(self) -> str:
        return self.timestamp.isoformat(sep=" ") if self.timestamp else ""

    def part_str(self) -> str:
        if not self.concat:
            return ""
        return "%d/%d" % (self.concat["seq"], self.concat["total"])

    def to_dict(self) -> dict:
        return {
            "type": self.type,
            "first_octet": self.first_octet,
            "smsc": self.smsc,
            "sender": self.sender,
            "recipient": self.recipient,
            "mr": self.mr,
            "pid": self.pid,
            "dcs": self.dcs,
            "encoding": self.encoding,
            "msg_class": self.msg_class,
            "timestamp": self.time_str(),
            "vp": self.vp,
            "udl": self.udl,
            "udh": self.udh_raw.hex().upper() if self.udh_raw else "",
            "concat": self.concat,
            "user_data_hex": self.hex_user_data,
            "text": self.text,
            "status": self.status,
            "layout": self.layout,
            "verified": self.verified,
            "quirks": list(self.quirks),
            "raw": self.raw,
        }


# --------------------------------------------------------------------------
# 解析
# --------------------------------------------------------------------------
def parse_pdu(pdu_hex: str) -> SmsPdu:
    pdu_hex = "".join(pdu_hex.split()).upper()
    pdu = bytes.fromhex(pdu_hex)
    if len(pdu) < 3:
        raise ValueError("PDU 太短: %r" % pdu_hex)

    smsc, off = _parse_smsc(pdu)
    oct1 = pdu[off]
    res = SmsPdu(raw=pdu_hex, first_octet=oct1, smsc=smsc)
    pos = off + 1
    mti = oct1 & MTI_MASK

    if mti == MTI_SUBMIT:
        # TP-VP 存在标志在很多模块/文档的例子里并不可靠，两种布局都试，
        # 以 TP-UDL 与剩余长度是否自洽为准。
        for vp in ((True, False) if (oct1 & F_VPI_MO) else (False, True)):
            parsed = _try_submit(pdu, pos, res, vp)
            if parsed is not None:
                return parsed

    # 状态报告: MT 方向的 MTI 也是 00，只能靠结构识别(长度必须自洽才接受)
    sp = _try_status_report(pdu, pos, res)
    if sp is not None and sp.verified:
        return sp

    # 按 SMS-DELIVER 结构解析：先取 TP-OA，再搜索 DCS/TS/UDL 的合理位置
    alen = pdu[pos]
    atyp = pdu[pos + 1]
    nbytes = (alen + 1) // 2
    res.sender = decode_address(atyp, pdu[pos + 2:pos + 2 + nbytes].hex())
    addr_end = pos + 2 + nbytes

    for name, pre_dcs, ts_len, post_ts in _layouts(oct1):
        p = addr_end + pre_dcs
        udl_pos = p + 1 + ts_len + post_ts
        if udl_pos >= len(pdu):
            continue
        dcs = pdu[p]
        enc = dcs_encoding(dcs)
        ts = decode_sc_timestamp(pdu[p + 1:p + 8]) if ts_len == 7 else None
        if ts_len == 7 and ts is None:
            continue
        udl = pdu[udl_pos]
        ud = pdu[udl_pos + 1:]
        if not _udl_matches(enc, udl, len(ud)):
            continue
        res.layout = name
        if pre_dcs:
            res.pid = pdu[addr_end]
            res.quirks.append("TP-OA 与 TP-DCS 之间有 1 字节(TP-PID=0x%02X)，模块非标准上报" % res.pid)
        res.dcs, res.encoding = dcs, enc
        res.msg_class = dcs_msg_class(dcs)
        res.timestamp = ts
        if post_ts:
            res.vp = "原始有效期 " + decode_relative_vp(pdu[p + 1 + ts_len])
        res.udl = udl
        _fill_user_data(res, ud)
        return res

    # 兜底：标准布局尽力解析
    # 兑底一: 首字节 MTI 不可靠时(有些模块存储/上报时不改)，再按 SUBMIT 试一次
    for vp in (False, True):
        parsed = _try_submit(pdu, pos, res, vp)
        if parsed is not None:
            parsed.quirks.append("首字节 0x%02X 的 MTI 不是 SMS-SUBMIT, 但按 SUBMIT 能自洽解析"
                                 % oct1)
            return parsed

    # 兑底二: 标准布局尽力解析
    res.layout = "standard(best-effort)"
    res.verified = False
    res.quirks.append("字段长度不自洽，按标准布局尽力解析")
    dcs = pdu[addr_end]
    res.dcs, res.encoding = dcs, dcs_encoding(dcs)
    res.timestamp = decode_sc_timestamp(pdu[addr_end + 1:addr_end + 8])
    udl_pos = addr_end + 8
    if udl_pos < len(pdu):
        res.udl = pdu[udl_pos]
        _fill_user_data(res, pdu[udl_pos + 1:])
    else:
        _fill_user_data(res, pdu[addr_end + 1:])
    return res


def _try_submit(pdu: bytes, pos: int, base: SmsPdu, vp: bool) -> SmsPdu | None:
    """按 SMS-SUBMIT(MO) 解析; vp=True 表示带 TP-VP 字段。不自洽时返回 None。"""
    p = pos
    if p + 5 >= len(pdu):
        return None
    mr = pdu[p]
    p += 1
    alen = pdu[p]
    p += 1
    if not 0 < alen <= 40:
        return None
    nbytes = (alen + 1) // 2
    if p + nbytes + 3 > len(pdu):
        return None
    atyp = pdu[p]
    p += 1
    addr = decode_address(atyp, pdu[p:p + nbytes].hex())
    p += nbytes
    pid, dcs = pdu[p], pdu[p + 1]
    p += 2
    vp_octet = None
    if vp:
        if p >= len(pdu):
            return None
        vp_octet, p = pdu[p], p + 1
    if p >= len(pdu):
        return None
    udl = pdu[p]
    p += 1
    enc = dcs_encoding(dcs)
    if not _udl_matches(enc, udl, len(pdu) - p):
        return None
    res = SmsPdu(raw=base.raw, first_octet=base.first_octet, smsc=base.smsc)
    res.type = "submit"
    res.mr = mr
    res.recipient = addr
    res.pid, res.dcs = pid, dcs
    res.encoding, res.msg_class = enc, dcs_msg_class(dcs)
    if vp_octet is not None:
        res.vp = decode_relative_vp(vp_octet)
    res.udl = udl
    _fill_user_data(res, pdu[p:])
    res.layout = "submit+VP" if vp else "submit"
    return res


def _try_status_report(pdu: bytes, pos: int, base: SmsPdu) -> SmsPdu | None:
    """按 SMS-STATUS-REPORT 解析: MR | RA | SCTS | DTCS | ST [| PMC]。

    RA 的长度字段可能按 octet 计数(标准)，也可能按半字节/位数计数(ML307A 上报的
    短信里见过后一种)，两种都试，以 SCTS 能解出合法时间 + 总长度自洽为准。
    """
    if pos + 3 >= len(pdu):
        return None
    mr = pdu[pos]
    alen = pdu[pos + 1]
    if not 0 < alen <= 40:
        return None
    atyp = pdu[pos + 2]
    for nb in {max(1, (alen + 1) // 2), max(1, alen - 1)}:
        ra_end = pos + 3 + nb
        if ra_end + 15 > len(pdu):
            continue
        scts = decode_sc_timestamp(pdu[ra_end:ra_end + 7])
        if scts is None:
            continue
        dtcs = decode_sc_timestamp(pdu[ra_end + 7:ra_end + 14])
        status = pdu[ra_end + 14]
        extra = len(pdu) - (ra_end + 15)
        if extra not in (0, 1):
            continue
        res = SmsPdu(raw=base.raw, first_octet=base.first_octet, smsc=base.smsc)
        res.type = "status_report"
        res.mr = mr
        res.recipient = decode_address(atyp, pdu[pos + 3:ra_end].hex())
        res.timestamp = scts
        res.status = status
        res.text = _status_text(status)
        res.layout = "status-report"
        res.verified = True
        if dtcs is not None:
            res.vp = "送达时间 %s" % dtcs.isoformat(sep=" ")
        if extra == 1:
            res.quirks.append("附带 TP-PMC(回执参数, 0x%02X)" % pdu[ra_end + 15])
        return res
    return None


def _layouts(oct1: int):
    """候选布局 (名字, DCS 前的额外字节, TS 长度, TS 后的额外字节)，标准优先。

    TP-OVP 的存在位与 TP-UDHI 共用一个 bit，不单独判断，直接两种都试，
    由 TP-UDL 与剩余字节数是否自洽来决定。
    """
    return [
        ("standard", 0, 7, 0),       # 标准 SMS-DELIVER
        ("pid+deliver", 1, 7, 0),    # ML307A / ASR 平台(OA 后多一个 TP-PID)
        ("standard+OVP", 0, 7, 1),
        ("pid+deliver+OVP", 1, 7, 1),
        ("no-timestamp", 0, 0, 0),
    ]


def _udl_matches(enc: str, udl: int, ud_len: int) -> bool:
    if enc in (DCS_UCS2, DCS_8BIT):
        return udl == ud_len
    need = (udl * 7 + 7) // 8
    return need == ud_len or abs(need - ud_len) <= 1


def _udhi_flag(res: SmsPdu) -> bool:
    """UDHI 标志位: MT(SMS-DELIVER) 用 bit3, MO(SMS-SUBMIT) 用 bit6。"""
    if (res.first_octet & MTI_MASK) == MTI_SUBMIT:
        return bool(res.first_octet & F_UDHI_MO)
    return bool(res.first_octet & F_UDHI)


def _fill_user_data(res: SmsPdu, ud: bytes) -> None:
    """拆出 UDH 并解码用户数据。"""
    if res.encoding == DCS_GSM7:
        udh, concat, limit = _gsm_udh(res, ud)
        res.udh_raw, res.concat = udh, concat
        septets: list[int] = []
        br = BitReader(ud)
        if udh:
            for _ in range(len(udh)):
                br.read(8)
        while limit is None or len(septets) < limit:
            v = br.read(7)
            if v is None:
                break
            septets.append(v)
        res.user_data = _pack_only_septets(septets)
        res.text = septets_to_text(septets)
        if _udhi_flag(res) and not udh:
            res.quirks.append("首字节标带 UDH 标志，但未解析出合法 UDH")
        return

    ies, rest, ok = parse_udh_octets(ud)
    if ok:
        res.udh_raw = ud[:1 + ud[0]]
        res.concat = concat_info(ies)
    else:
        rest = ud
        if _udhi_flag(res):
            res.quirks.append("首字节标带 UDH 标志，但未解析出合法 UDH")
    res.user_data = rest
    if res.encoding == DCS_UCS2:
        res.text = hex_to_ucs2(res.user_data.hex())
    else:                                    # 8bit
        if len(res.user_data) % 2 == 0:
            guess = hex_to_ucs2(res.user_data.hex())
            if guess and any(ord(c) > 0x7F for c in guess):
                res.text = guess
                res.quirks.append("DCS=0x%02X(8bit)，内容按 UCS-2 解读" % res.dcs)
            else:
                res.text = "".join(chr(b) if 0x20 <= b < 0x7F else "." for b in res.user_data)
        else:
            res.text = "".join(chr(b) if 0x20 <= b < 0x7F else "." for b in res.user_data)


def _gsm_udh(res: SmsPdu, ud: bytes) -> tuple[bytes, dict | None, int | None]:
    """GSM 7bit: 先从 bit 流里取出 UDH octet。

    返回 (UDH, 分片信息, 应继续读取的 septet 数)。TP-UDL 里包含 UDH 占用的
    septet 数: ceil(len(UDH)*8/7)。
    """
    if not _udhi_flag(res):
        return b"", None, res.udl or None
    br = BitReader(ud)
    ln = br.read(8)
    if ln is None or not 0 < ln <= 16 or br.remaining() < ln * 8:
        return b"", None, res.udl or None
    octets = bytearray([ln])
    for _ in range(ln):
        v = br.read(8)
        octets.append(v if v is not None else 0)
    ies, _rest, ok = parse_udh_octets(bytes(octets))
    if not ok:
        return b"", None, res.udl or None
    udh_septets = -(-len(octets) * 8 // 7)
    limit = max(0, res.udl - udh_septets) if res.udl else None
    return bytes(octets), concat_info(ies), limit


def _pack_only_septets(septets: list[int]) -> bytes:
    bw = BitWriter()
    for s in septets:
        bw.put(s, 7)
    return bw.finish()


_STATUS_TEXTS = {
    0x00: "已送达", 0x20: "等待中(未送达)", 0x21: "已过期", 0x22: "发送失败(拥塞)",
    0x23: "发送失败(无法路由到被叫)", 0x24: "被叫已注销", 0x25: "被叫忙",
    0x26: "被叫无响应", 0x27: "被叫已转移", 0x28: "被叫工具未就绪",
    0x2C: "其他故障", 0x2F: "数据缺失",
}


def _status_text(status: int | None) -> str:
    return "状态报告: " + _STATUS_TEXTS.get(status or 0, "未知状态 0x%02X" % (status or 0))


# --------------------------------------------------------------------------
# 组包（发送）
# --------------------------------------------------------------------------
ENCODING_LIMITS = {DCS_GSM7: (160, 153), DCS_UCS2: (70, 67), DCS_8BIT: (140, 134)}
DCS_VALUE = {DCS_GSM7: 0x00, DCS_UCS2: 0x08, DCS_8BIT: 0x04}


def choose_encoding(text: str) -> str:
    return DCS_GSM7 if septet_count(text) is not None else DCS_UCS2


def split_message(text: str, encoding: str | None = None) -> tuple[str, list[str]]:
    """把短信文本按编码切段。返回 (编码, 分段列表)。"""
    enc = encoding or choose_encoding(text)
    single, multi = ENCODING_LIMITS[enc]

    def unit(ch: str) -> int:
        if enc == DCS_GSM7:
            s = text_septets(ch)
            if s is None:
                raise SmsEncodeError("字符 %r 无法用 GSM 7bit 表示" % ch)
            return len(s)
        if enc == DCS_UCS2:
            return 2 if ord(ch) > 0xFFFF else 1
        return 1

    total = sum(unit(ch) for ch in text)
    if enc == DCS_GSM7 and total == 0:
        return enc, [""]
    limit = single if total <= single else multi

    parts: list[str] = []
    cur, units = "", 0
    for ch in text:
        u = unit(ch)
        if units + u > limit:
            parts.append(cur)
            cur, units = "", 0
        cur += ch
        units += u
    if cur:
        parts.append(cur)
    return enc, parts


def build_submit_pdus(
    number: str,
    text: str,
    smsc: str | None = None,
    encoding: str | None = None,
    mr: int = 0,
    request_report: bool = True,
    vp_seconds: int | None = None,
    pid: int = 0x00,
    ref: int = 1,
    country_prefix: str = "86",
) -> list[str]:
    """构造 SMS-SUBMIT PDU；长短信自动拆分并加拼接 UDH。

    smsc=None 时使用 "00"（让网络自己选短信中心，等价 AT+CMGS 不带 SCA 的写法）；
    vp_seconds 为 None 时不带 TP-VP 字段（AT+CSMP 默认 33,167,0,0 即不带 VP）。
    """
    enc, chunks = split_message(text, encoding)
    total = len(chunks)
    out: list[str] = []
    wide_ref = enc != DCS_GSM7
    for idx, chunk in enumerate(chunks, start=1):
        oct1 = MTI_SUBMIT | (F_RR_MO if request_report else 0)
        udh = b""
        if total > 1:
            oct1 |= F_UDHI_MO
            udh = build_udh_concat(ref, total, idx, wide_ref)
        if enc == DCS_GSM7:
            septets = text_septets(chunk) or []
            bw = BitWriter()
            for b in udh:
                bw.put(b, 8)
            for s in septets:
                bw.put(s, 7)
            ud = bw.finish()
            udl = -(-len(udh) * 8 // 7) + len(septets)
        else:
            body = bytes.fromhex(ucs2_hex(chunk)) if enc == DCS_UCS2 else chunk.encode("latin-1", "?")
            ud = udh + body
            udl = len(ud)
        if vp_seconds is not None:
            oct1 |= F_VPI_MO
            vp_field = bytes([min(255, max(0, vp_seconds // 300))])  # 5 分钟为单位
        else:
            vp_field = b""
        tpdu = bytes([oct1, mr & 0xFF]) + addr_field_bytes(number, country_prefix)
        tpdu += bytes([pid, DCS_VALUE[enc]]) + vp_field + bytes([udl & 0xFF]) + ud
        if smsc:
            sca = sca_field_bytes(smsc)
        else:
            sca = b"\x00"
        out.append((sca + tpdu).hex().upper())
    return out


def septets_of(text: str) -> int | None:
    return septet_count(text)
