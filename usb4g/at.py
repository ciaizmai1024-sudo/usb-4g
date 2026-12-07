"""AT 指令引擎: 串口读写、响应收集、URC(主动上报)分发、Ctrl-Z 数据结束符。"""
from __future__ import annotations

import queue
import re
import threading
import time

from .errors import AtError, AtTimeout

# 需要转交给 URC 处理器的上报前缀（不属于任何 AT 命令的响应）
URC_PREFIXES = (
    "+CMTI", "+CMT", "+CDS", "+CBM", "+CBS", "+CGEV", "+CPIN", "+CREG",
    "+CGREG", "+CEREG", "+C5GREG", "+NMI", "+WIND", "+QIND", "+IND",
    "RING", "+CRING", "NO CARRIER", "BUSY", "NO ANSWER", "VOICE",
    "+SYSINFO", "^SYSINFO", "+MDPI", "+MDEVT", "+MSMSGRPT", "+MMIW",
)

FINAL_OK = "OK"
FINAL_ERR = "ERROR"
FINAL_PREFIXES = ("+CME ERROR", "+CMS ERROR", "+ERR", "+MSM ERROR")

# 这些上报的 PDU/内容可能不在同一行(模块会折行)，需要接受后续行
URC_DATA_PREFIXES = ("+CMT", "+CDS", "+CBM", "+CBS")


def _is_hex_blob(line: str) -> bool:
    import re as _re

    return bool(_re.fullmatch(r"[0-9A-Fa-f]{8,}", line.strip()))


def _urc_expects_data(line: str) -> bool:
    up = line.upper()
    if not any(up.startswith(p) for p in URC_DATA_PREFIXES):
        return False
    payload = up.split(":", 1)[1].strip() if ":" in up else ""
    return not _is_hex_blob(payload)


class AtResponse:
    """一条 AT 命令的响应。"""

    def __init__(self, cmd: str, lines: list[str], final: str):
        self.cmd = cmd
        self.lines = lines
        self.final = final

    @property
    def ok(self) -> bool:
        return self.final == FINAL_OK

    @property
    def error_code(self) -> int | None:
        m = re.search(r":\s*(\d+)", self.final)
        return int(m.group(1)) if m else None

    def value(self) -> str | None:
        """取第一条中间响应行（去掉 +XXX: 前缀后的内容）。"""
        if not self.lines:
            return None
        line = self.lines[0]
        if ":" in line:
            return line.split(":", 1)[1].strip()
        return line

    def values(self) -> list[str]:
        return self.lines

    def __repr__(self) -> str:  # pragma: no cover
        return "AtResponse(cmd=%r, final=%r, lines=%r)" % (self.cmd, self.final, self.lines)


class AtClient:
    """通过串口与模块交互。一个端口只能有一个实例（内部串口独占打开）。

    reader 线程持续读取串口数据:
      * 完整的响应行放入 _resp_q（供 command() 消费）
      * URC 上报放入 _urc_q
      * '>' 提示符通过 _prompt_evt 通知（AT+CMGS 等需要）
    """

    def __init__(self, port: str, baudrate: int = 115200, name: str | None = None,
                 serial_factory=None):
        self.port = port
        self.baudrate = baudrate
        self.name = name or port
        self._serial_factory = serial_factory
        self._ser = None
        self._lock = threading.RLock()      # 串行化命令，防止并发交错
        self._cmd_active = 0
        self._resp_q: queue.Queue[str] = queue.Queue()
        self._urc_q: queue.Queue[str] = queue.Queue()
        self._prompt_evt = threading.Event()
        self._buf = bytearray()
        self._waiting_prompt = False
        self._current_cmd = ""
        self._urc_pending = False          # 上一条 URC 的数据可能在下一行(如 +CMT 的 PDU)
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._echo = True

    # ---- 生命周期 ---------------------------------------------------------
    def open(self) -> "AtClient":
        with self._lock:
            if self._ser is not None:
                return self
            factory = self._serial_factory
            if factory is None:
                import serial  # 延迟导入，方便单测/仿真

                factory = lambda *a, **kw: serial.Serial(*a, timeout=0.2, write_timeout=5,
                                                        rtscts=False, dsrdtr=True, **kw)
            self._ser = factory(self.port, self.baudrate)
            self._lock_port()
            try:
                self._ser.reset_input_buffer()
                self._ser.reset_output_buffer()
            except Exception:
                pass
            self._stop.clear()
            self._thread = threading.Thread(target=self._read_loop, name="at-read-%s" % self.name,
                                            daemon=True)
            self._thread.start()
        return self

    def _lock_port(self) -> None:
        """对串口加文件锁(flock)，避免两个进程同时读写同一个 AT 口。"""
        try:
            import fcntl

            fd = self._ser.fileno()
        except Exception:
            return                       # 仿真/不支持 flock 的设备，不加锁
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except OSError as exc:
            try:
                self._ser.close()
            except Exception:
                pass
            self._ser = None
            from .errors import PortBusy

            raise PortBusy("串口 %s 已被其他进程占用(%s)" % (self.port, exc)) from exc

    def close(self) -> None:
        with self._lock:
            if self._ser is None:
                return
            self._stop.set()
            try:
                self._ser.close()
            except Exception:
                pass
            self._ser = None
            self._thread = None

    def __enter__(self) -> "AtClient":
        return self.open()

    def __exit__(self, *exc) -> None:
        self.close()

    # ---- 读取线程 ---------------------------------------------------------
    def _read_loop(self) -> None:
        while not self._stop.is_set():
            ser = self._ser
            if ser is None:
                break
            try:
                n = ser.in_waiting
                data = ser.read(n if n else 1)
            except Exception as exc:                    # 拔出等异常，退出线程
                if not self._stop.is_set():
                    self._urc_q.put("\x00serial-error: %s" % exc)
                break
            if not data:
                continue
            self._feed(data)

    def _feed(self, data: bytes) -> None:
        self._buf.extend(data)
        # '>' 提示符（可能在行中间，也可能不带换行）
        if self._waiting_prompt and b">" in self._buf:
            idx = self._buf.index(b">")
            self._buf = self._buf[idx + 1:]
            self._prompt_evt.set()
        while True:
            nl = self._buf.find(b"\n")
            if nl < 0:
                break
            line = self._buf[:nl].decode("latin-1", "replace").rstrip("\r").strip()
            self._buf = self._buf[nl + 1:]
            if not line:
                continue
            self._dispatch(line)

    def _dispatch(self, line: str) -> None:
        if self._echo and self._cmd_active and line.upper().startswith("AT"):
            return                                    # 命令回显
        if self._urc_pending and _is_hex_blob(line):
            # +CMT/+CDS 上报的 PDU 可能换行续传，归到 URC 里
            self._urc_q.put(line)
            return
        self._urc_pending = False
        if self._cmd_active and self._is_command_response(line):
            self._resp_q.put(line)
            return
        if any(line.upper().startswith(p) for p in URC_PREFIXES) or line.startswith("\x00"):
            self._urc_q.put(line)
            self._urc_pending = _urc_expects_data(line)
            return
        if self._cmd_active:
            self._resp_q.put(line)
        else:
            self._urc_q.put(line)                     # 无命令在跑，按 URC 处理

    def _is_command_response(self, line: str) -> bool:
        """响应行与当前命令同名(如 AT+CPIN? -> +CPIN: ...)时归入响应。"""
        m = re.search(r"^AT\+?([A-Za-z0-9]+)", self._current_cmd or "")
        if not m:
            return False
        return line.upper().startswith("+" + m.group(1).upper())

    # ---- 命令 -------------------------------------------------------------
    def command(self, cmd: str, timeout: float = 5.0, prompt_data: bytes | None = None,
                ctrl_z: bool = True, raise_error: bool = True,
                treat_final: tuple[str, ...] = ()) -> AtResponse:
        """发送一条 AT 命令并等待最终结果(OK/ERROR/...)。

        prompt_data 不为空时: 等到 '>' 提示符后把数据写入串口（默认附 Ctrl-Z），
        用于 AT+CMGS 这类需要输入内容的命令。
        treat_final: 出现这些前缀的行就视为成功结束（ML307A 在 PDU 模式下
        只回 "+CMGS: n"，不再回 OK）。
        """
        with self._lock:
            self.open()
            self._flush_queues()
            self._prompt_evt.clear()
            self._waiting_prompt = prompt_data is not None
            self._current_cmd = cmd
            self._cmd_active += 1
            try:
                self._write(cmd + "\r\n")
                lines: list[str] = []
                final = self._collect(lines, timeout, prompt_data, ctrl_z, cmd, treat_final)
                resp = AtResponse(cmd, lines, final)
                if raise_error and final != FINAL_OK:
                    raise AtError(cmd, final, resp.error_code)
                return resp
            finally:
                self._cmd_active -= 1
                self._waiting_prompt = False
                self._prompt_evt.clear()

    def _collect(self, lines: list[str], timeout: float, prompt_data, ctrl_z: bool,
                 cmd: str, treat_final: tuple[str, ...] = ()) -> str:
        deadline = time.monotonic() + timeout
        waiting_prompt = prompt_data is not None
        while True:
            if waiting_prompt:
                if not self._prompt_evt.wait(timeout=0.2):
                    if time.monotonic() > deadline:
                        raise AtTimeout("等待 '>' 提示超时: %s" % cmd)
                    continue
                self._write(bytes(prompt_data))
                if ctrl_z:
                    self._write(b"\x1a")
                waiting_prompt = False
                self._waiting_prompt = False
            remain = deadline - time.monotonic()
            if remain <= 0:
                raise AtTimeout("等待响应超时: %s (已收到 %r)" % (cmd, lines))
            try:
                line = self._resp_q.get(timeout=min(0.2, remain))
            except queue.Empty:
                continue
            if self._is_final(line):
                return line
            if treat_final and any(line.upper().startswith(p) for p in treat_final):
                lines.append(line)
                self._drain_late_final(0.6)      # 迟到的 OK 会在下一次命令前丢弃
                return FINAL_OK
            lines.append(line)

    def _drain_late_final(self, wait: float) -> None:
        """丢弃命令结束后迟到的尾随响应(如 PDU 发送后补发的 OK)。"""
        deadline = time.monotonic() + wait
        while time.monotonic() < deadline:
            try:
                self._resp_q.get(timeout=0.15)
            except queue.Empty:
                return

    def _is_final(self, line: str) -> bool:
        up = line.upper()
        return up == FINAL_OK or up == FINAL_ERR or any(up.startswith(p) for p in FINAL_PREFIXES)

    def write_data(self, data: bytes, ctrl_z: bool = True) -> None:
        """在收到 '>' 提示后写入数据（AT+CMGS 的 PDU/文本内容）。"""
        with self._lock:
            self._write(bytes(data))
            if ctrl_z:
                self._write(b"\x1a")

    def send_raw(self, data: bytes) -> None:
        with self._lock:
            self._write(bytes(data))

    def _write(self, data: bytes | str) -> None:
        if self._ser is None:
            raise AtTimeout("串口未打开")
        if isinstance(data, str):
            data = data.encode("latin-1")
        self._ser.write(data)
        self._ser.flush()

    def _flush_queues(self) -> None:
        for q in (self._resp_q, self._urc_q):
            while True:
                try:
                    q.get_nowait()
                except queue.Empty:
                    break

    # ---- URC --------------------------------------------------------------
    def poll_urc(self, timeout: float | None = None) -> str | None:
        """取一条 URC（没有则返回 None）。"""
        try:
            if timeout is None:
                return self._urc_q.get_nowait()
            return self._urc_q.get(timeout=timeout)
        except queue.Empty:
            return None

    def urc_queue(self) -> queue.Queue:
        return self._urc_q

    # ---- 健康探测 ---------------------------------------------------------
    def probe(self, timeout: float = 1.5) -> bool:
        """发 AT 看是否有响应，用于判断该串口是否为 AT 口。

        如果模块正处在“等待短信数据”(已给 '>' 但未收到 Ctrl-Z) 状态，
        先发 ESC-X / Ctrl-C / Ctrl-Z 退出该状态再试一次。
        """
        try:
            if self.command("AT", timeout=timeout, raise_error=False).ok:
                return True
            self.send_raw(b"\x18\x1b\x18\x03\x1a\r\n")
            time.sleep(0.3)
            return self.command("AT", timeout=timeout, raise_error=False).ok
        except (AtTimeout, AtError):
            return False
