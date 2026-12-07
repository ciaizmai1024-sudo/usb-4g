"""4G 模块串口发现: 通过 /dev/serial/by-id、sysfs USB 信息识别 AT 口。

OneMO/中移物联网 ML307A(ASR 平台) 的 USB 串口分布（Linux）:
    if02 -> AT 指令口   (如 /dev/ttyUSB2)
    if03 ->  modem/PPP
    if04 ->  调试日志口
不同模块（Quectel EC2x/SIM7600 等）AT 口序号不同，因此这里用 "AT 探测" 的方式确认。
"""
from __future__ import annotations

import glob
import os
import re
import time
from dataclasses import dataclass

from .at import AtClient
from .errors import PortBusy, PortNotFound

# 常见 4G 模块 USB VID:PID
USB_IDS = {
    (0x2ECC, 0x3012): "ML307A (OneMO/中移物联网)",
    (0x2ECC, 0x3011): "ML307A",
    (0x2C7C, 0x0125): "Quectel EC25",
    (0x2C7C, 0x0121): "Quectel EC20",
    (0x2C7C, 0x0900): "Quectel RG500",
    (0x1E0E, 0x9001): "SIMCom SIM7600",
    (0x1E0E, 0x9003): "SIMCom SIM7000",
    (0x05C6, 0x9090): "Quectel/ASR 复合设备",
}

NAME_HINTS = ("ml307", "ec2", "ec25", "rg500", "sim7", "quectel", "cmiot", "fibocom", "me312")


@dataclass
class SerialPortInfo:
    path: str
    by_id: str | None = None
    vid: int | None = None
    pid: int | None = None
    interface: int | None = None

    @property
    def device_id(self) -> str:
        if self.vid is None:
            return self.by_id or self.path
        return "%04x:%04x" % (self.vid, self.pid)

    def describe(self) -> str:
        name = USB_IDS.get((self.vid or 0, self.pid or 0), "")
        bits = [self.path]
        if self.by_id:
            bits.append("by-id=%s" % self.by_id)
        if self.vid is not None:
            bits.append("USB %s" % self.device_id)
        if self.interface is not None:
            bits.append("iface if0%d" % self.interface)
        if name:
            bits.append(name)
        return "  ".join(bits)


def _tty_from_link(path: str) -> str:
    real = os.path.realpath(path)
    return os.path.basename(real)


def list_serial_ports() -> list[SerialPortInfo]:
    """列出系统串口及其 USB 信息。"""
    ports: dict[str, SerialPortInfo] = {}
    for entry in sorted(glob.glob("/dev/serial/by-id/*")):
        name = os.path.basename(entry)
        tty = _tty_from_link(entry)
        info = _read_usb_info(tty)
        info.by_id = name
        ports[info.path] = info
    for dev in sorted(glob.glob("/dev/tty[AU][CS]*")):
        tty = os.path.basename(dev)
        if tty in ("ttyS0",):
            continue
        if dev not in ports:
            info = _read_usb_info(tty)
            ports[dev] = info
    return list(ports.values())


def _read_usb_info(tty: str) -> SerialPortInfo:
    path = "/dev/" + tty
    info = SerialPortInfo(path=path)
    base = "/sys/class/tty/%s/device" % tty
    try:
        link = os.path.realpath(base)
    except OSError:
        return info
    # 例: /sys/.../usb1/1-1/1-1.2/1-1.2:1.2/ttyUSB2  -> 接口 2, USB 设备目录 1-1.2
    m = re.search(r"(\d+(?:\.\d+)*)\:(\d+)\.(\d+)", link)
    if m:
        info.interface = int(m.group(3))
    node = os.path.dirname(link)
    for _ in range(8):
        vidf, pidf = os.path.join(node, "idVendor"), os.path.join(node, "idProduct")
        if os.path.exists(vidf) and os.path.exists(pidf):
            try:
                info.vid = int(open(vidf).read().strip(), 16)
                info.pid = int(open(pidf).read().strip(), 16)
            except (OSError, ValueError):
                pass
            break
        parent = os.path.dirname(node)
        if parent == node:
            break
        node = parent
    return info


def find_at_port(ports: list[str] | None = None, preferred: str | None = None,
                 probe_timeout: float = 1.2, log=print) -> str:
    """找出能响应 AT 指令的串口。

    ports/preferred 可同时给出候选列表与优先端口；找不到时抛 PortNotFound。
    """
    candidates: list[str] = []
    infos = list_serial_ports()
    if preferred:
        candidates.append(preferred)
    if ports:
        candidates.extend(ports)
    if not candidates:
        named = [i.path for i in infos if any(h in (i.by_id or "").lower() for h in NAME_HINTS)]
        candidates.extend(named)
        candidates.extend(i.path for i in infos if i.path not in named)
    seen = set()
    tried: list[str] = []
    busy: list[str] = []
    for port in candidates:
        if port in seen:
            continue
        seen.add(port)
        tried.append(port)
        client = AtClient(port)
        t0 = time.monotonic()
        try:
            client.open()
            if client.probe(timeout=probe_timeout):
                log("AT 口: %s (%.2fs)" % (port, time.monotonic() - t0))
                return port
        except PortBusy as exc:
            busy.append(port)
            log("  %s 被占用: %s" % (port, exc))
        except Exception as exc:
            log("  跳过 %s: %s" % (port, exc))
        finally:
            client.close()
    if busy and len(busy) == len(tried):
        raise PortBusy("AT 口 %s 已被其他进程占用（是不是另一个 usb4g 进程在跑，比如 sms watch？"
                       "同一时刻只允许一个进程用 AT 口）" % ", ".join(busy))
    busy_note = "（其中 %s 被其他进程占用）" % ", ".join(busy) if busy else ""
    raise PortNotFound("未找到可响应 AT 的串口（已尝试: %s）%s。可用串口: %s"
                       % (", ".join(tried) or "无", busy_note,
                          ", ".join(i.path for i in infos) or "无"))
