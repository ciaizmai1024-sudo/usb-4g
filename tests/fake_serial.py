"""测试用的假串口对象: 同步模拟模块的响应时序(不需要线程配合)。

用法:
    fake = FakeSerial()                        # 未登记的命令默认回 OK
    at = AtClient("/dev/fake", serial_factory=lambda port, baud: fake)
    at.open()
    fake.expect("AT+CMGS", "\\r\\n> ")          # 命令行前缀匹配 -> 提示符
    fake.expect("\\x1a", "\\r\\n+CMGS: 1\\r\\n")  # 收到 Ctrl-Z -> 发送结果
    fake.feed('\\r\\n+CMTI: "SM",35\\r\\n')      # 主动上报
"""
from __future__ import annotations

import io


class FakeSerial:
    def __init__(self, name: str = "fake", default_ok: bool = True) -> None:
        self.name = name
        self.default_ok = default_ok
        self._rx = bytearray()          # 等待被 AtClient 读取的数据
        self.tx = bytearray()           # AtClient 写入的数据
        self.closed = False
        self.auto: list[tuple[str, str]] = []
        self.commands: list[str] = []   # 记录收到的 AT 命令行

    # ---- 测试辅助 --------------------------------------------------------
    def feed(self, data: bytes | str) -> None:
        if isinstance(data, str):
            data = data.encode("latin-1")
        self._rx.extend(data)

    def written(self) -> bytes:
        return bytes(self.tx)

    def written_text(self) -> str:
        return self.tx.decode("latin-1", "replace")

    def expect(self, needle: str, reply: str) -> None:
        """needle: 完整命令行(含 \\r\\n)或命令行前缀, 或者写入的数据块(如 "\\x1a")。"""
        self.auto.append((needle, reply))

    def _match_line(self, line: str) -> str | None:
        for item in list(self.auto):
            if item[0] == line:
                self.auto.remove(item)
                return item[1]
        for item in list(self.auto):
            if not item[0].endswith("\r\n") and line.startswith(item[0]):
                self.auto.remove(item)
                return item[1]
        return None

    def _match_chunk(self, chunk: str) -> str | None:
        for item in list(self.auto):
            if item[0] in chunk:
                self.auto.remove(item)
                return item[1]
        return None

    # ---- pyserial 接口 ---------------------------------------------------
    @property
    def in_waiting(self) -> int:
        return len(self._rx)

    def read(self, size: int = 1) -> bytes:
        if not self._rx:
            import time

            time.sleep(0.005)
            return b""
        out = bytes(self._rx[:size])
        del self._rx[:size]
        return out

    def write(self, data: bytes) -> int:
        self.tx.extend(data)
        text = data.decode("latin-1", "replace")
        if text.endswith("\r\n") and text.upper().startswith("AT"):
            self.commands.append(text.strip())
            reply = self._match_line(text)
            if reply is None and self.default_ok:
                reply = "\r\nOK\r\n"
            if reply:
                self.feed(reply)
        else:
            reply = self._match_chunk(text)
            if reply:
                self.feed(reply)
        return len(data)

    def flush(self) -> None:
        pass

    def reset_input_buffer(self) -> None:
        self._rx.clear()

    def reset_output_buffer(self) -> None:
        self.tx.clear()

    def fileno(self) -> int:
        raise io.UnsupportedOperation()

    def close(self) -> None:
        self.closed = True
