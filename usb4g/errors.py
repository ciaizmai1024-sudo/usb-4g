"""usb4g 异常定义。"""


class Usb4gError(Exception):
    """所有 usb4g 异常的基类。"""


class PortNotFound(Usb4gError):
    """未找到 4G 模块的 AT 串口。"""


class PortBusy(PortNotFound):
    """串口被其他进程占用。"""


class AtTimeout(Usb4gError):
    """AT 命令等待响应超时。"""


class AtError(Usb4gError):
    """AT 命令返回 ERROR / +CME ERROR / +CMS ERROR。"""

    def __init__(self, cmd: str, final: str, code: int | None = None):
        self.cmd = cmd
        self.final = final
        self.code = code
        detail = " (%s)" % code if code is not None else ""
        super().__init__("AT 命令失败: %s -> %s%s" % (cmd, final, detail))


class SmsNotSupported(Usb4gError):
    """模块不支持短信功能（例如 ML307A-DL 纯数据版本）。"""


class SmsEncodeError(Usb4gError):
    """短信内容无法用指定编码表示。"""
