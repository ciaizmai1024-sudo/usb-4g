"""usb4g: USB 4G 模块(ML307A / 移远 / SIMCom 等) 功能库。

目前实现:
  * AT 指令引擎(响应收集 / URC 上报 / '>' 提示 + Ctrl-Z / 串口占用检测)
  * 模块信息、SIM 信息、网络注册、信号质量查询
  * 短信收发: PDU 与文本两种模式, GSM 7bit / UCS-2 / 8bit,
    长短信自动拆分与拼接, 状态报告解析

典型用法:
    from usb4g.modem import Modem

    with Modem.open() as m:            # 自动寻找 AT 口(也可 Modem.open("/dev/ttyUSB2"))
        m.sms.configure()              # 文档 4.1 的默认配置(CNMI/CSCS/CSMP)
        m.sms.send("10086", "cx")
        for msg in m.sms.list():
            print(msg.sender, msg.timestamp, msg.text)
        for msg in m.sms.watch(seconds=60):     # 监听新短信
            print("收到:", msg.text)
"""
from .at import AtClient
from .device import find_at_port, list_serial_ports
from .errors import (
    AtError,
    AtTimeout,
    PortBusy,
    PortNotFound,
    SmsEncodeError,
    SmsNotSupported,
    Usb4gError,
)
from .modem import Modem
from .pdu import (
    SmsPdu,
    build_status_report_pdu,
    build_submit_pdus,
    build_udh_concat,
    decode_sc_timestamp,
    encode_sc_timestamp,
    parse_pdu,
    split_message,
)
from .sms import MessageAssembler, SendResult, Sms, SmsMessage

__all__ = [
    "AtClient",
    "Modem",
    "Sms",
    "SmsMessage",
    "SmsPdu",
    "SendResult",
    "MessageAssembler",
    "parse_pdu",
    "build_submit_pdus",
    "build_status_report_pdu",
    "build_udh_concat",
    "split_message",
    "encode_sc_timestamp",
    "decode_sc_timestamp",
    "find_at_port",
    "list_serial_ports",
    "Usb4gError",
    "AtError",
    "AtTimeout",
    "PortNotFound",
    "PortBusy",
    "SmsNotSupported",
    "SmsEncodeError",
]
__version__ = "0.1.0"
