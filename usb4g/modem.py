"""Modem 基本信息: 型号/固件/IMEI/SIM/信号/注册状态。"""
from __future__ import annotations

import re
from dataclasses import dataclass, field

from .at import AtClient, AtResponse
from .device import find_at_port
from .errors import AtError, AtTimeout
from .sms import Sms


@dataclass
class Modem:
    port: str
    baudrate: int = 115200
    at: AtClient = field(default=None)   # type: ignore[assignment]
    sms: Sms = field(default=None)       # type: ignore[assignment]

    def __post_init__(self) -> None:
        if self.at is None:
            self.at = AtClient(self.port, self.baudrate)
        self.at.open()
        self.sms = Sms(self.at)

    @classmethod
    def open(cls, port: str | None = None, baudrate: int = 115200, log=print) -> "Modem":
        if not port:
            port = find_at_port(log=log)
        return cls(port=port, baudrate=baudrate)

    def close(self) -> None:
        self.at.close()

    def __enter__(self) -> "Modem":
        return self

    def __exit__(self, *exc) -> None:
        self.close()

    def at_cmd(self, cmd: str, timeout: float = 4.0) -> AtResponse | None:
        """执行 AT 命令，不支持/超时则返回 None（用于信息查询）。"""
        try:
            return self.at.command(cmd, timeout=timeout, raise_error=False)
        except (AtError, AtTimeout):
            return None

    # ------------------------------------------------------------------
    def identity(self) -> dict:
        out: dict[str, str] = {}
        for key, cmd in (("厂商", "AT+CGMI"), ("型号", "AT+CGMM"), ("固件", "AT+CGMR"),
                         ("IMEI", "AT+GSN"), ("SN", "AT+CGSN")):
            r = self.at_cmd(cmd)
            if r and r.ok and r.lines:
                out[key] = r.lines[0]
        r = self.at_cmd("ATI")
        if r and r.ok and r.lines:
            out.setdefault("ATI", " / ".join(r.lines))
        return out

    def sim_info(self) -> dict:
        out: dict[str, str] = {}
        r = self.at_cmd("AT+CPIN?")
        if r and r.ok:
            out["SIM 状态"] = r.value() or ""
        for key, cmds in (("IMSI", ["AT+CIMI"]),
                          ("ICCID", ["AT+CCID", "AT+ICCID", "AT+QCCID"]),
                          ("MSISDN", ["AT+CNUM"])):
            for cmd in cmds:
                r = self.at_cmd(cmd)
                if not (r and r.ok and r.lines):
                    continue
                text = " ".join(r.lines)
                m = re.search(r'"(\+?\d{5,})"', text)
                if m:
                    out[key] = m.group(1)
                    break
                m2 = re.search(r"([0-9+]{8,})", text)
                if m2:
                    out[key] = m2.group(1)
                    break
        return out

    def signal(self) -> dict:
        r = self.at_cmd("AT+CSQ")
        if not r or not r.ok:
            return {}
        m = re.search(r"(\d+)\s*,\s*(\d+)", r.value() or "")
        if not m:
            return {}
        rssi, ber = int(m.group(1)), int(m.group(2))
        dbm = -113 + 2 * rssi if rssi <= 31 else None
        return {"RSSI": rssi, "BER": ber, "信号强度dBm": dbm,
                "质量": _rsrp_quality(rssi)}

    def network(self) -> dict:
        out: dict[str, str] = {}
        for cmd, label in (("AT+CEREG?", "LTE 注册"), ("AT+CGATT?", "分组域附着")):
            r = self.at_cmd(cmd)
            if r and r.ok:
                out[label] = _fmt_reg(r.value() or "")
        r = self.at_cmd("AT+COPS?")
        if r and r.ok and r.lines:
            m = re.search(r'"([^"]*)"(?:,(\d+))?', r.lines[0])
            if m:
                tech = {"0": "GSM", "2": "UTRAN", "7": "LTE", "8": "NR"}.get(m.group(2) or "", "")
                out["运营商"] = m.group(1) + (" / " + tech if tech else "")
        r = self.at_cmd("AT+CGDCONT?")
        if r and r.ok and r.lines:
            m = re.search(r'"([^"]*)","([^"]*)"', r.lines[0])
            if m:
                out["APN"] = m.group(2)
        return out

    def sms_capability(self) -> dict:
        ok, why = self.sms.supported()
        info = {"支持短信": "是" if ok else "否"}
        if why:
            info["原因"] = why
        if ok:
            st = self.sms.storage_info()
            for k, v in st.items():
                info[k] = "%s %d/%d" % (v["mem"], v["used"], v["max"])
            smsc, ton = self.sms.smsc()
            if smsc:
                info["短信中心"] = smsc
            r = self.at_cmd("AT+CSMS?")
            if r and r.ok:
                info["服务支持"] = r.value() or ""
            info["附着"] = self.sms.attach_info()
        return info

    def status(self) -> dict:
        out = {}
        out["模块"] = self.identity()
        out["SIM"] = self.sim_info()
        out["网络"] = self.network()
        out["信号"] = self.signal()
        out["短信"] = self.sms_capability()
        return out


_REG = {"0": "未注册", "1": "已注册(本地网)", "2": "未注册,正在搜网",
        "3": "注册被拒绝", "4": "未知", "5": "已注册(漫游)"}


def _fmt_reg(value: str) -> str:
    parts = [p.strip() for p in value.split(",")]
    if len(parts) >= 2:
        return "%s%s" % (_REG.get(parts[1], parts[1]),
                         " tac=0x%s ci=%s" % (parts[2], parts[3]) if len(parts) > 3 else "")
    return value


def _rsrp_quality(rssi: int) -> str:
    if rssi >= 20:
        return "很好"
    if rssi >= 14:
        return "好"
    if rssi >= 8:
        return "一般"
    if rssi <= 2:
        return "很差"
    return "较差"
