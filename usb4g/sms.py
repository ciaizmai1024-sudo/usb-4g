"""短信功能（对应文档第 4 章）: 功能配置、PDU/文本模式收发、长短信拼接。

流程要点(ML307A 手册):
    AT+CNMI=2,2,0,2,0   收到短信自动上报
    AT+CSCS="IRA"       终端编码格式
    AT+CSMP=33,167,0,0  文本模式参数（相对时间有效期 + GSM 7bit）
    AT+CMGF=0 PDU 模式 / AT+CMGF=1 文本模式
    AT+CMGS=<len> 发送（数据以 Ctrl-Z 0x1A 结束）
    +CMTI "SM",35 / +CMT / +CDS 接收上报，AT+CMGL / AT+CMGR 读取
注意: ML307A-DL 等纯数据版本不支持短信，检测到不支持时会抛 SmsNotSupported。
"""
from __future__ import annotations

import re
import time
from dataclasses import dataclass, field
from datetime import datetime

from . import pdu as pdu_mod
from .at import AtClient
from .errors import AtError, AtTimeout, SmsNotSupported
from .pdu import DCS_GSM7, DCS_UCS2, SmsPdu, parse_pdu

# 文档 4.1 的默认配置
CNMI_DEFAULT = "2,2,0,2,0"
CSCS_DEFAULT = '"IRA"'
CSMP_DEFAULT = "33,167,0,0"

STORAGE_MEMO = {"ME": "模块", "SM": "SIM 卡", "MT": "两者"}

# CEMODE 的具体行为取决于固件和网络；不要据此推断短信收发能力。
CE_MODE_TEXT = {i: "原始模式值；行为取决于固件及网络" for i in range(4)}

CREG_CODE = {
    "0": "未注册",
    "1": "已注册(本地网)",
    "2": "未注册,正在搜网",
    "3": "注册被拒",
    "4": "未知",
    "5": "已注册(漫游)",
    "11": "原始注册状态 11（具体含义需固件文档确认）",
}

CMGL_STATUS = {0: "REC UNREAD", 1: "REC READ", 2: "STOR UNREAD", 3: "STOR READ",
               4: "READY ALL"}


@dataclass
class SmsMessage:
    """一条可读的短信（已解码，可能是拼接后的长短信）。"""

    index: int | None = None
    storage: str | None = None
    status: str = ""
    sender: str = ""
    timestamp: str = ""
    text: str = ""
    encoding: str = ""
    parts: list[SmsPdu] = field(default_factory=list)
    raw_pdus: list[str] = field(default_factory=list)

    @property
    def part_count(self) -> int:
        return len(self.parts)

    def part_str(self) -> str:
        parts = [p.part_str() for p in self.parts if p.concat]
        return ",".join(x for x in parts if x)

    @property
    def timestamp_dt(self) -> datetime | None:
        """时间戳(可能是 PDU 解码后的 ISO 字符串, 也可能是文本模式的 yy/MM/dd,HH:mm:ss+TZ)。"""
        return parse_sms_timestamp(self.timestamp)

    def when_str(self) -> str:
        dt = self.timestamp_dt
        return dt.strftime("%Y-%m-%d %H:%M:%S") if dt else (self.timestamp or "-")

    def udh_repr(self) -> str:
        return " ".join(p.udh_raw.hex().upper() for p in self.parts if p.udh_raw)

    def describe(self) -> str:
        head = []
        if self.index is not None:
            head.append("索引 %s" % self.index)
        if self.storage:
            head.append("存储 %s" % self.storage)
        if self.status:
            head.append(self.status)
        head.append("来自 %s" % (self.sender or "未知"))
        if self.timestamp:
            head.append(self.timestamp)
        if self.part_count > 1:
            head.append("共 %d 段" % self.part_count)
        return " | ".join(head)

    def fmt(self, fmt: str) -> str:
        """单行格式。可用占位符: index, storage, status, sender, when, text, udh, part, mr。"""
        return fmt.format(index=self.index if self.index is not None else "?",
                          storage=self.storage or "-",
                          status=self.status or "-",
                          sender=self.sender or "-",
                          when=self.when_str(),
                          text="\\n".join(self.text.splitlines()),
                          udh=self.udh_repr() or "-",
                          part=self.part_str() or "-",
                          mr=self.mr if self.mr is not None else "-")

    @property
    def mr(self) -> int | None:
        for p in self.parts:
            if p.mr is not None:
                return p.mr
        return None

    def to_dict(self) -> dict:
        return {
            "index": self.index,
            "storage": self.storage,
            "status": self.status,
            "sender": self.sender,
            "timestamp": self.timestamp,
            "text": self.text,
            "encoding": self.encoding,
            "parts": [p.to_dict() for p in self.parts],
            "raw_pdus": list(self.raw_pdus),
        }

    @classmethod
    def from_dict(cls, d: dict) -> "SmsMessage":
        """从 to_dict() 的字典恢复(用于子进程回传)。"""
        msg = cls(index=d.get("index"), storage=d.get("storage"), status=d.get("status", ""),
                  sender=d.get("sender", ""), timestamp=d.get("timestamp", ""),
                  text=d.get("text", ""), encoding=d.get("encoding", ""),
                  raw_pdus=list(d.get("raw_pdus") or []))
        for hex_str in msg.raw_pdus:
            try:
                msg.parts.append(parse_pdu(hex_str))
            except Exception:                                   # noqa: BLE001
                pass
        return msg

    def __str__(self) -> str:  # pragma: no cover
        return "%s\n%s" % (self.describe(), self.text)


@dataclass
class SendResult:
    number: str
    text: str
    mode: str
    encoding: str
    mr: int | None
    mr_list: list[int]
    pdus: list[str]
    parts: int


class MessageAssembler:
    """把带 UDH 的分段短信按引用号拼接成完整短信。"""

    def __init__(self) -> None:
        self._pending: dict[tuple, dict[int, SmsMessage]] = {}

    def add(self, msg: SmsMessage) -> SmsMessage | None:
        """加入一条分段；拼完整时返回完整短信，否则返回 None。"""
        if not msg.parts or all(p.concat is None for p in msg.parts):
            return msg
        key = (msg.sender, tuple(p.concat["ref"] if p.concat else 0 for p in msg.parts)[-1])
        total = max((p.concat["total"] for p in msg.parts if p.concat), default=1)
        if total <= 1:
            return msg
        seq = max((p.concat["seq"] for p in msg.parts if p.concat), default=1)
        bucket = self._pending.setdefault(key, {})
        bucket[seq] = msg
        if len(bucket) < total:
            return None
        ordered = [bucket[i] for i in sorted(bucket)]
        full = SmsMessage(index=msg.index, storage=msg.storage, status=msg.status,
                          sender=msg.sender, timestamp=timestamp_of(ordered),
                          text="".join(p.text for p in ordered),
                          encoding=ordered[0].encoding,
                          parts=[p for m in ordered for p in m.parts],
                          raw_pdus=[r for m in ordered for r in m.raw_pdus])
        del self._pending[key]
        return full

    def pending_info(self) -> list[tuple[tuple, dict[int, SmsMessage]]]:
        return list(self._pending.items())


def parse_sms_timestamp(text: str) -> datetime | None:
    """解析短信时间戳: ISO(PDU 解码) 或文本模式 yy/MM/dd,HH:mm:ss+TZ。"""
    if not text:
        return None
    text = text.strip()
    try:
        return datetime.fromisoformat(text)
    except ValueError:
        pass
    m = re.match(r"(\d{2})/(\d{2})/(\d{2}),(\d{2}):(\d{2}):(\d{2})", text)
    if m:
        try:
            return datetime(2000 + int(m.group(1)), int(m.group(2)), int(m.group(3)),
                            int(m.group(4)), int(m.group(5)), int(m.group(6)))
        except ValueError:
            return None
    return None


def timestamp_of(parts: list[SmsPdu] | list[SmsMessage]) -> str:
    for p in parts:
        ts = p.time_str() if isinstance(p, SmsPdu) else p.timestamp
        if ts:
            return ts
    return ""


def _msg_from_pdu(p: SmsPdu, index: int | None = None, storage: str | None = None,
                  status: str = "") -> SmsMessage:
    return SmsMessage(index=index, storage=storage, status=status,
                      sender=p.sender or p.recipient or "",
                      timestamp=p.time_str(), text=p.text, encoding=p.encoding,
                      parts=[p], raw_pdus=[p.raw])


class Sms:
    """短信服务：配置、发送、接收、读取、删除、监听。"""

    def __init__(self, at: AtClient, country_prefix: str = "86"):
        self.at = at
        self.country_prefix = country_prefix
        self.mode = 0            # 0=PDU, 1=text
        self.storage: str | None = None
        self._supported_cache: tuple[bool, str] | None = None
        self.reattach_needed = False

    # ---------------- 能力检测 ----------------
    def supported(self, recheck: bool = False) -> tuple[bool, str]:
        """检测模块是否支持短信（ML307A-DL 这类纯数据版不支持）。

        结果会缓存，避免每次发送前都发 AT+CPMS=?（模块忙时会超时）。
        """
        if self._supported_cache is not None and not recheck:
            return self._supported_cache
        res: tuple[bool, str] = (True, "")
        try:
            r = self.at.command("AT+CPMS=?", timeout=8, raise_error=False)
            if not r.ok:
                res = (False, "AT+CPMS=? 返回 %s" % r.final)
        except AtTimeout as exc:
            res = (False, str(exc))
        if res[0]:
            try:
                self.at.command("AT+CMGF=?", timeout=5, raise_error=False)
            except AtError:
                pass
        self._supported_cache = res
        return res

    def _require_sms(self) -> None:
        ok, why = self.supported()
        if not ok:
            raise SmsNotSupported("模块不支持短信功能: %s（ML307A-DL 不支持短信）" % why)

    # ---------------- 功能配置 ----------------
    def configure(self, mode: str = "pdu", storage: str | None = None,
                  cnmi: str = CNMI_DEFAULT, require_sms: bool = True,
                  ce_mode: int | None = None, reattach: bool = False) -> dict[str, str]:
        """按文档 4.1 应用默认配置，返回每条命令的执行结果。

        ce_mode 默认为 None，不修改 AT+CEMODE。显式指定时会写配置，
        可能影响网络并持久保存；仅在了解设备并授权后使用。
        """
        if require_sms:
            self._require_sms()
        if storage:
            self.set_storage(storage)
        self.set_mode(mode)
        results: dict[str, str] = {}
        mandatory = []
        for cmd in ("AT+CNMI=%s" % cnmi, "AT+CSCS=%s" % CSCS_DEFAULT,
                    "AT+CSMP=%s" % CSMP_DEFAULT):
            mandatory.append(cmd)
            try:
                r = self.at.command(cmd, timeout=5, raise_error=False)
                results[cmd] = r.final
            except AtTimeout as exc:
                results[cmd] = "TIMEOUT: %s" % exc
        self.reattach_needed = False
        if ce_mode is not None:
            cmd = "AT+CEMODE=%d" % int(ce_mode)
            cur, final = self.set_ce_mode(ce_mode)
            results[cmd] = final
            if final == "OK" and cur is not None and cur != int(ce_mode):
                self.reattach_needed = True
        if reattach:
            results["AT+CFUN=0/1"] = self.reattach()
            self.reattach_needed = False
        self._require_all_ok({k: v for k, v in results.items() if k in mandatory})
        return results

    # ---------------- 附着方式(能不能收到短信) ----------------
    def ce_mode(self) -> int | None:
        """AT+CEMODE? -> 当前附着方式; 不支持时返回 None。"""
        r = self.at.command("AT+CEMODE?", timeout=5, raise_error=False)
        if not r.ok:
            return None
        m = re.search(r"(\d+)", r.value() or "")     # value() 已去掉 "+CEMODE:" 前缀
        return int(m.group(1)) if m else None

    def set_ce_mode(self, mode: int) -> tuple[int | None, str]:
        """AT+CEMODE=<n>。返回 (原值, 最终响应)；可能影响网络并持久保存。"""
        cur = self.ce_mode()
        r = self.at.command("AT+CEMODE=%d" % int(mode), timeout=5, raise_error=False)
        return cur, r.final

    def reattach(self, wait: float = 40.0) -> str:
        """AT+CFUN=0 然后 AT+CFUN=1 重新附着(数据会断十几秒)。"""
        self.at.command("AT+CFUN=0", timeout=10, raise_error=False)
        time.sleep(2)
        self.at.command("AT+CFUN=1", timeout=20, raise_error=False)
        end = time.monotonic() + wait
        while time.monotonic() < end:
            r = self.at.command("AT+CGATT?", timeout=5, raise_error=False)
            if r.ok and (r.value() or "").strip() == "1":
                time.sleep(1)
                return "已重新附着(分组域已附着)"
            time.sleep(1)
        return "重新附着后等 AT+CGATT?=1 超时"

    def attach_info(self) -> dict:
        """附着/短信通道诊断: 收不到短信时先看这里。"""
        out: dict = {}
        cm = self.ce_mode()
        if cm is not None:
            out["CEMODE"] = "%d - %s" % (cm, CE_MODE_TEXT.get(cm, "?"))
        for key, cmd in (("EPS 注册", "AT+CEREG?"), ("CS 域/SGS", "AT+CREG?"),
                         ("分组域附着", "AT+CGATT?"), ("短信传输偏好", "AT+CGSMS?")):
            r = self.at.command(cmd, timeout=5, raise_error=False)
            if not r.ok:
                continue
            val = (r.value() or "").replace(" ", "")
            code = val.split(",")[-1] if val else ""
            if cmd in ("AT+CREG?", "AT+CEREG?"):
                out[key] = "%s - %s" % (val, CREG_CODE.get(code, ""))
            else:
                out[key] = val
        return out

    def _require_all_ok(self, results: dict[str, str]) -> None:
        bad = {k: v for k, v in results.items() if v != "OK"}
        if not bad:
            return
        ok, why = self.supported(recheck=True)
        if not ok:
            raise SmsNotSupported("模块不支持短信功能: %s（ML307A-DL 不支持短信）" % why)
        raise AtError(", ".join(bad), "; ".join("%s=%s" % (k, v) for k, v in bad.items()))

    def set_mode(self, mode: str) -> None:
        m = 0 if str(mode).lower().startswith("pdu") else 1
        self.at.command("AT+CMGF=%d" % m, timeout=5)
        self.mode = m

    def query_mode(self) -> int:
        r = self.at.command("AT+CMGF?", timeout=5)
        self.mode = int(r.value() or 0)
        return self.mode

    def set_storage(self, mem: str) -> None:
        mem = mem.upper().strip('"')
        self.at.command('AT+CPMS="%s","%s","%s"' % (mem, mem, mem), timeout=5)
        self.storage = mem

    def storage_info(self) -> dict:
        """AT+CPMS? -> {'mem1': {'mem': 'SM', 'used': 3, 'max': 50}, ...}"""
        r = self.at.command("AT+CPMS?", timeout=5, raise_error=False)
        out: dict = {}
        if not r.ok or not r.lines:
            return out
        text = r.lines[0].split(":", 1)[-1]
        for i, chunk in enumerate(re.findall(r'"(ME|SM|MT|BM|SR)",(\d+),(\d+)', text)):
            out["mem%d" % (i + 1)] = {"mem": chunk[0], "used": int(chunk[1]), "max": int(chunk[2])}
        if out:
            self.storage = out["mem1"]["mem"]
        return out

    def _ensure_storage(self) -> str | None:
        """没显式选过存储区时，先用 AT+CPMS? 查一下(上报的短信属于哪个存储区)。"""
        if not self.storage:
            try:
                self.storage_info()
            except (AtError, AtTimeout):
                return None
        return self.storage

    def smsc(self) -> tuple[str | None, int | None]:
        """AT+CSCA? 查询短信中心号码。"""
        for attempt in range(2):
            r = self.at.command("AT+CSCA?", timeout=8, raise_error=False)
            if r.ok and r.lines:
                m = re.search(r'"(\+?\d+)"(?:,(\d+))?', r.lines[0])
                if m:
                    return m.group(1), int(m.group(2)) if m.group(2) else None
            if attempt == 0:
                time.sleep(0.6)          # 模块刚发完短信时可能短暂不响应
        return None, None

    # ---------------- 发送 ----------------
    def send(self, number: str, text: str, mode: str = "pdu", encoding: str | None = "auto",
             smsc: str | None = "@default", request_report: bool = False,
             ref: int = 1, timeout: float = 30.0) -> SendResult:
        """发送短信。mode='pdu' 走 PDU 模式(默认,支持中文/长短信)，
        mode='text' 走文本模式(仅 IRA/GSM 字符)。

        smsc='@default' 表示使用 AT+CSCA? 查询到的短信中心。
        """
        self._require_sms()
        if not text:
            text = " "
        if mode.lower().startswith("text"):
            return self._send_text(number, text, timeout)
        return self._send_pdu(number, text, smsc, encoding, request_report, ref, timeout)

    def _send_pdu(self, number, text, smsc, encoding, request_report, ref, timeout) -> SendResult:
        if smsc == "@default":
            smsc = self.smsc()[0]
        elif str(smsc).lower() in ("none", "", "auto-network"):
            smsc = None
        enc_hint = None if encoding in (None, "auto") else {
            "gsm": DCS_GSM7, "gsm7": DCS_GSM7, "ucs2": DCS_UCS2}.get(encoding.lower())
        enc, chunks = pdu_mod.split_message(text, enc_hint)
        pdus = pdu_mod.build_submit_pdus(
            number, text, smsc=smsc, encoding=enc_hint, request_report=request_report,
            ref=ref, country_prefix=self.country_prefix)
        self.at.command("AT+CMGF=0", timeout=5)
        self.mode = 0
        mrs: list[int] = []
        for p in pdus:
            body = bytes.fromhex(p)
            scl = body[0]
            length = len(body) - (scl + 1) if scl else len(body)
            r = self.at.command("AT+CMGS=%d" % length, timeout=timeout,
                                prompt_data=p.encode("ascii"), treat_final=("+CMGS",),
                                raise_error=False)
            if not r.ok:
                raise AtError("AT+CMGS=%d" % length, r.final, r.error_code)
            mrs.append(_cmgs_mr(r.lines))
        return SendResult(number=number, text=text, mode="pdu", encoding=enc,
                          mr=mrs[0] if mrs else None, mr_list=mrs, pdus=pdus, parts=len(pdus))

    def _send_text(self, number: str, text: str, timeout: float) -> SendResult:
        self.at.command("AT+CMGF=1", timeout=5)
        self.mode = 1
        cmd = 'AT+CMGS="%s"' % number
        r = self.at.command(cmd, timeout=timeout, prompt_data=text.encode("latin-1", "?"),
                            treat_final=("+CMGS",), raise_error=False)
        if not r.ok:
            raise AtError(cmd, r.final, r.error_code)
        mr = _cmgs_mr(r.lines)
        return SendResult(number=number, text=text, mode="text", encoding="ira",
                          mr=mr, mr_list=[mr], pdus=[], parts=1)

    def send_pdu_hex(self, pdu_hex: str, timeout: float = 30.0) -> int | None:
        """直接发送一条完整的 SMS-SUBMIT PDU(hex)。

        对应文档“使用 AT+CMGS 命令发送 PDU 格式的短信（自带短信中心地址）”。
        AT+CMGS=<len> 里的长度不含 SMSC(SCA) 字段。
        """
        self._require_sms()
        hex_str = "".join(str(pdu_hex).split()).upper()
        raw = bytes.fromhex(hex_str)
        if not raw:
            raise ValueError("空 PDU")
        scl = raw[0]
        length = len(raw) - (scl + 1) if scl else len(raw)
        self.at.command("AT+CMGF=0", timeout=5)
        self.mode = 0
        r = self.at.command("AT+CMGS=%d" % length, timeout=timeout,
                            prompt_data=hex_str.encode("ascii"), treat_final=("+CMGS",),
                            raise_error=False)
        if not r.ok:
            raise AtError("AT+CMGS=%d" % length, r.final, r.error_code)
        return _cmgs_mr(r.lines)

    # ---------------- 读取 ----------------
    def list(self, status: str = "all", storage: str | None = None,
             merge: bool = True) -> list[SmsMessage]:
        """列举短信。status: all/unread/read/0..4。"""
        if storage:
            self.set_storage(storage)
        else:
            self._ensure_storage()
        if self.mode == 0:
            code = _cmgl_code(status)
            r = self.at.command("AT+CMGL=%d" % code, timeout=15)
            msgs = _parse_cmgl_pdu(r.lines, self.storage)
        else:
            r = self.at.command('AT+CMGL="%s"' % _cmgl_text(status), timeout=15)
            msgs = _parse_cmgl_text(r.lines, self.storage)
        return _merge(msgs) if merge else msgs

    def read(self, index: int, delete: bool = False) -> list[SmsMessage]:
        """读取一条（可能是分段）短信。"""
        self._ensure_storage()
        if self.mode == 0:
            r = self.at.command("AT+CMGR=%d" % index, timeout=10)
            lines = [ln for ln in r.lines]
            pdus = [ln for ln in lines if _looks_like_pdu(ln)]
            msgs = [_msg_from_pdu(parse_pdu(p), index=index, storage=self.storage) for p in pdus]
        else:
            r = self.at.command("AT+CMGR=%d" % index, timeout=10)
            msgs = [_parse_cmgr_text(r.lines, index, self.storage)]
        if delete and self.storage:
            self.delete(index)
        return _merge(msgs) if len(msgs) > 1 else msgs

    def delete(self, index: int) -> None:
        self.at.command("AT+CMGD=%d" % index, timeout=10)

    def delete_all(self, read_only: bool = False) -> int:
        """AT+CMGD=1(只删已读) / AT+CMGD=4(全部删除)。"""
        code = 1 if read_only else 4
        self.at.command("AT+CMGD=%d" % code, timeout=10)
        return code

    # ---------------- 监听 ----------------
    def watch(self, seconds: float | None = None, delete: bool = False,
              merge: bool = True, cnmi: str = CNMI_DEFAULT, print_raw: bool = False):
        """监听新短信（依赖 AT+CNMI 上报）。生成 SmsMessage。"""
        self._require_sms()
        self.at.command("AT+CNMI=%s" % cnmi, timeout=5, raise_error=False)
        deadline = None if seconds is None else time.monotonic() + seconds
        asm = MessageAssembler()
        while deadline is None or time.monotonic() < deadline:
            line = self.at.poll_urc(0.5)
            if line is None:
                continue
            if print_raw:
                print("[URC]", line)
            msgs = self._urc_to_messages(line)
            for m in msgs:
                if delete and m.index is not None:
                    try:
                        self.delete(m.index)
                    except (AtError, AtTimeout):
                        pass
                if merge:
                    full = asm.add(m)
                    if full is not None:
                        yield full
                else:
                    yield m

    def _urc_to_messages(self, line: str) -> list[SmsMessage]:
        up = line.upper()
        if up.startswith("+CMTI"):
            m = re.search(r'"(ME|SM|MT)"\s*,\s*(\d+)', line)
            if not m:
                return []
            return self.read(int(m.group(2)))
        if up.startswith("+CMT") or up.startswith("+CDS"):
            payload = line.split(":", 1)[1].strip() if ":" in line else ""
            if _looks_like_pdu(payload):
                return [_msg_from_pdu(parse_pdu(payload))]
            chunks = [payload] if payload else []
            while True:
                nxt = self.at.poll_urc(0.4)
                if nxt is None:
                    break
                if _looks_like_pdu(nxt) or not re.match(r"[+A-Za-z]", nxt):
                    chunks.append(nxt)
                    continue
                joined = "".join(chunks)
                if _looks_like_pdu(joined):
                    base = [_msg_from_pdu(parse_pdu(joined))]
                else:
                    base = _parse_cmt_text(line)
                return base + self._urc_to_messages(nxt)
            joined = "".join(chunks)
            if _looks_like_pdu(joined):
                return [_msg_from_pdu(parse_pdu(joined))]
            return _parse_cmt_text(line)
        return []


# --------------------------------------------------------------------------
def _cmgs_mr(lines: list[str]) -> int:
    for ln in lines:
        m = re.search(r"\+CMGS:\s*(\d+)", ln, re.I)
        if m:
            return int(m.group(1))
    return -1


def _cmgl_code(status: str) -> int:
    s = str(status).lower()
    table = {"unread": 0, "read": 1, "stor_unread": 2, "stor_read": 3, "all": 4, "ready": 4}
    if s.isdigit():
        return int(s)
    return table.get(s.replace(" ", "_"), 4)


def _cmgl_text(status: str) -> str:
    s = str(status).lower().replace('"', "")
    table = {"unread": "REC UNREAD", "read": "REC READ", "all": "ALL",
             "stor unread": "STOR UNREAD", "stor read": "STOR READ"}
    return table.get(s, "ALL")


def _looks_like_pdu(line: str) -> bool:
    return bool(re.fullmatch(r"[0-9A-Fa-f]{10,}", line.strip()))


def _parse_cmgl_pdu(lines: list[str], storage: str | None) -> list[SmsMessage]:
    msgs: list[SmsMessage] = []
    cur: tuple[int, int] | None = None
    for ln in lines:
        m = re.match(r"\+CMGL:\s*(\d+),(\d+)", ln, re.I)
        if m:
            cur = (int(m.group(1)), int(m.group(2)))
            continue
        if _looks_like_pdu(ln) and cur is not None:
            p = parse_pdu(ln)
            msgs.append(_msg_from_pdu(p, index=cur[0], storage=storage,
                                      status=CMGL_STATUS.get(cur[1], str(cur[1]))))
            cur = None
        elif not _looks_like_pdu(ln):
            # 模块上报格式异常，尝试把后续所有 hex 行拼起来
            pass
    return msgs


def _parse_cmgl_text(lines: list[str], storage: str | None) -> list[SmsMessage]:
    msgs: list[SmsMessage] = []
    cur: dict | None = None
    for ln in lines:
        if ln.upper().startswith("+CMGL"):
            if cur:
                msgs.append(_finish_text_record(cur, storage))
            rec = _parse_text_header(ln)
            rec["index"] = _first_int(ln)
            rec["content"] = []
            cur = rec
            continue
        if cur is not None:
            cur["content"].append(ln)
    if cur:
        msgs.append(_finish_text_record(cur, storage))
    return msgs


def _first_int(line: str) -> int | None:
    m = re.search(r"[+]?[A-Z]*:\s*(\d+)", line)
    return int(m.group(1)) if m else None


def _parse_text_header(line: str) -> dict:
    """从 +CMGR/+CMGL/+CMT 文本模式头行里取状态/号码/时间戳（与字段位置无关）。"""
    status = re.search(r'"([A-Z ]*(?:UNREAD|READ|UNSENT|SENT|ANY|INCOMING|OUTGOING|BOTH)[A-Z ]*)"',
                       line, re.I)
    sender = re.search(r'"(\+?\d{3,})"', line)
    ts = re.search(r'"(\d{2}/\d{2}/\d{2},\d{2}:\d{2}:\d{2}[+-]?\d*)"', line)
    return {"status": status.group(1) if status else "",
            "sender": sender.group(1) if sender else "",
            "ts": ts.group(1) if ts else "", "content": []}


def _finish_text_record(rec: dict, storage: str | None) -> SmsMessage:
    body = "\n".join(rec["content"]).strip()
    enc, text, concat = "ira", body, None
    if _looks_like_pdu(body):
        # 文本模式下 UCS-2/8bit 短信会以 hex 原样输出，这里尝试解码
        dec = decode_hex_content(body)
        if dec:
            enc, text, concat = dec
    part = SmsPdu(text=text, encoding=enc, concat=concat, user_data=body.encode("latin-1", "?"))
    return SmsMessage(index=rec["index"], storage=storage, status=rec["status"],
                      sender=rec["sender"], timestamp=rec["ts"], text=text,
                      encoding=enc, parts=[part], raw_pdus=[body])


def decode_hex_content(body: str) -> tuple[str, str, dict | None] | None:
    """尝试解码文本模式上报的 hex 内容，返回 (编码, 文本, 分片信息或 None)。"""
    body = "".join(body.split())
    if not re.fullmatch(r"[0-9A-Fa-f]+", body) or len(body) % 2:
        return None
    data = bytes.fromhex(body)
    if len(body) < 20:
        # 太短的 hex 可能本身就是短信内容(如纯数字短信)，不做猜测
        return None
    concat = None
    _ies, rest, ok = pdu_mod.parse_udh_octets(data)
    if ok and pdu_mod.concat_info(_ies):
        concat = pdu_mod.concat_info(_ies)
        data = rest
    from .encoding import hex_to_ucs2, septets_to_text, unpack_septets
    cands: list[tuple[str, str]] = []
    if len(data) % 2 == 0:
        cands.append((DCS_UCS2, hex_to_ucs2(data.hex())))
    cands.append((DCS_GSM7, septets_to_text(unpack_septets(data))))
    best = max(cands, key=lambda c: _plausibility(c[1]))
    has_cjk = any("\u3000" <= c <= "\u9fff" or "\uff00" <= c <= "\uffef" for c in best[1])
    hex_letters = bool(re.search(r"[A-Fa-f]", body))
    if _plausibility(best[1]) < 0.5 or not (has_cjk or hex_letters):
        return None
    return best[0], best[1], concat


def _plausibility(text: str) -> float:
    if not text:
        return 0.0
    good = sum(1 for c in text
               if c in "\r\n\t" or "\u4e00" <= c <= "\u9fff"
               or "\u3000" <= c <= "\u303f" or 0x20 <= ord(c) < 0x7F
               or 0xC0 <= ord(c) <= 0x10FFFF)
    return good / len(text)


def _parse_cmgr_text(lines: list[str], index: int, storage: str | None) -> SmsMessage:
    header = next((ln for ln in lines if ln.upper().startswith("+CMGR")), "")
    rec = _parse_text_header(header)
    rec["index"] = index
    rec["content"] = [ln for ln in lines if not ln.upper().startswith("+CMGR")]
    return _finish_text_record(rec, storage)


def _parse_cmt_text(line: str) -> list[SmsMessage]:
    rec = _parse_text_header(line)
    return [SmsMessage(sender=rec["sender"], timestamp=rec["ts"], status=rec["status"],
                       text="", encoding="ira")]


def _merge(msgs: list[SmsMessage]) -> list[SmsMessage]:
    """按 (发送方, UDH 引用号) 合并分段短信。"""
    groups: dict[tuple, dict[int, list[SmsMessage]]] = {}
    plain: list[SmsMessage] = []
    for m in msgs:
        p = m.parts[0] if m.parts else None
        if not p or not p.concat:
            plain.append(m)
            continue
        key = (m.sender, p.concat["ref"])
        groups.setdefault(key, {}).setdefault(p.concat["seq"], []).append(m)
    out = list(plain)
    for key in sorted(groups):
        bucket = groups[key]
        parts_msg = [bucket[s][0] for s in sorted(bucket)]
        first = parts_msg[0]
        indexes = [m.index for m in parts_msg if m.index is not None]
        merged = SmsMessage(index=min(indexes) if indexes else None,
                            storage=first.storage, status=first.status, sender=first.sender,
                            timestamp=first.timestamp,
                            text="".join(p.text for m in parts_msg for p in m.parts),
                            encoding=first.encoding,
                            parts=[p for m in parts_msg for p in m.parts],
                            raw_pdus=[r for m in parts_msg for r in m.raw_pdus])
        out.append(merged)
    out.sort(key=lambda m: (m.index if m.index is not None else 0))
    return out
