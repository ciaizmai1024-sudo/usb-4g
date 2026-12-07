"""Offline AT scheduler model; not installed in the running serial bridge.

The state machine has one writer. It never starts an injected command until a
whole PTY command, including any SMS payload and its final response, completes.
A timeout or ambiguous prompt fails closed: reconnect/resynchronization must be
performed by the operator rather than passing commands across transactions.
"""
from __future__ import annotations

from collections import deque
from dataclasses import dataclass
import re
import time


class UnsafeState(RuntimeError):
    pass


@dataclass(frozen=True)
class Action:
    kind: str
    data: bytes = b""
    request_id: str = ""


class Scheduler:
    MAX_COMMAND = 512
    MAX_QUEUE = 16
    MAX_SMS = 8192
    _read_addresses = frozenset((
        0x802B06A8, 0x802EE5B4, 0x802EE5B8, 0x802EE5BC,
        0x802B06AC, 0x802B06B0, 0x8030F2B8, 0x8030EA0C, 0x8030F2D4,
        0x802B0EFC, 0x802B0F04, 0x802B111C, 0x802B1124,
    ))
    _finals = frozenset((b"OK", b"ERROR", b"NO CARRIER", b"BUSY", b"NO ANSWER", b"NO DIALTONE"))

    def __init__(self, number: str, *, timeout: float = 15.0, queue_timeout: float = 5.0):
        if not re.fullmatch(r"\+?[0-9]{3,15}", number):
            raise ValueError("explicit authorized number required")
        self.number = number
        self.timeout = timeout
        self.queue_timeout = queue_timeout
        self.queue = deque()
        self.pty_buffer = bytearray()
        self.partial_pty_priority = False
        self.modem_buffer = bytearray()
        self.owner = None
        self.current = None
        self.deadline = None
        self.sms_bytes = 0
        self.mode = "ready"
        self.dial_used = False
        self.hangup_allowed = False
        self.ipc_sms_payload = False
        self.pty_guard_until = 0.0
        self.pty_unattributed_final = False
        self.partial_pty_deadline = None
        self.actions = []

    def _action(self, kind, data=b"", request_id=""):
        self.actions.append(Action(kind, data, request_id))

    def take_actions(self):
        actions, self.actions = self.actions, []
        return actions

    def _fail(self, reason):
        self.mode = "failed"
        self._action("fail", reason.encode("ascii"))

    def _allow_ipc(self, cmd):
        if cmd in ("AT+CPAS", "AT+CLCC", "AT+CGMR"):
            return True
        match = re.fullmatch(r"AT\*REGRW=r,([0-9A-F]{8})", cmd)
        if match:
            return int(match.group(1), 16) in self._read_addresses
        if cmd == "ATD" + self.number + ";":
            return not self.dial_used
        if cmd == "AT+CHUP":
            return self.hangup_allowed
        return False

    def submit_ipc(self, request_id, cmd, now=None):
        now = time.monotonic() if now is None else now
        if self.mode == "failed":
            raise UnsafeState("scheduler is desynchronized")
        if not isinstance(request_id, str) or not request_id or len(request_id) > 64 or not isinstance(cmd, str) or not self._allow_ipc(cmd):
            raise ValueError("command not permitted")
        if len(self.queue) >= self.MAX_QUEUE:
            raise UnsafeState("queue full")
        if any(item[1] == request_id for item in self.queue) or self.current and self.current[1] == request_id:
            raise ValueError("duplicate request id")
        self.queue.append(("ipc", request_id, cmd.encode("ascii") + b"\r", now))
        self._pump(now)

    def feed_pty(self, data: bytes, now=None):
        now = time.monotonic() if now is None else now
        if self.mode == "failed":
            raise UnsafeState("scheduler is desynchronized")
        for byte in data:
            # During CMGS data entry all bytes, including CR and Ctrl-Z, belong
            # to the active SMS transaction, not the command queue.
            if self.mode in ("sms_prompt", "sms_data"):
                if self.mode != "sms_data":
                    self._fail("SMS data before prompt")
                    return
                self.sms_bytes += 1
                if self.sms_bytes > self.MAX_SMS:
                    self._fail("SMS payload too long")
                    return
                self._action("modem_write", bytes((byte,)))
                if byte in (0x1A, 0x1B):
                    self.mode = "wait_final"
                continue
            if not self.pty_buffer:
                self.partial_pty_deadline = now + self.timeout
                if self.owner is None:
                    self.partial_pty_priority = True
            self.pty_buffer.append(byte)
            if len(self.pty_buffer) > self.MAX_COMMAND:
                self._fail("PTY command too long")
                return
            if byte not in (10, 13):
                continue
            cmd = bytes(self.pty_buffer).strip()
            self.pty_buffer.clear()
            self.partial_pty_deadline = None
            if not cmd:
                self.partial_pty_priority = False
                continue
            if len(self.queue) >= self.MAX_QUEUE:
                self._fail("PTY command queue overflow")
                return
            item = ("pty", "", cmd + b"\r", now)
            if self.partial_pty_priority:
                self.queue.appendleft(item)
            else:
                self.queue.append(item)
            self.partial_pty_priority = False
            self._pump(now)

    def _pump(self, now):
        if self.owner or self.mode != "ready" or self.pty_buffer or now < self.pty_guard_until or self.pty_unattributed_final:
            return
        while self.queue:
            item = self.queue.popleft()
            owner, request_id, command, queued = item
            if owner == "ipc" and now - queued > self.queue_timeout:
                self._action("ipc_error", b"queue timeout", request_id)
                continue
            if owner == "pty" and command.strip().upper().startswith(b"AT+CMGD"):
                self._action("pty_write", b"\r\nOK\r\n")
                continue
            if owner == "ipc" and not self._allow_ipc(command.strip().decode("ascii")):
                self._action("ipc_error", b"authorization no longer valid", request_id)
                continue
            if owner == "ipc" and self.ipc_sms_payload:
                self.queue.appendleft(item)
                return
            self.owner, self.current, self.deadline = owner, item, now + self.timeout
            if owner == "ipc" and command.startswith(b"ATD"):
                self.dial_used = True
                self.hangup_allowed = True
            self.mode = "sms_prompt" if owner == "pty" and command.upper().startswith(b"AT+CMGS=") else "wait_final"
            self.sms_bytes = 0
            self._action("modem_write", command, request_id)
            return

    def feed_modem(self, data: bytes, now=None):
        now = time.monotonic() if now is None else now
        if self.mode == "failed":
            raise UnsafeState("scheduler is desynchronized")
        self.modem_buffer.extend(data)
        if len(self.modem_buffer) > 65536:
            self._fail("modem buffer overflow")
            return
        # Preserve the prompt byte and whitespace for SMSATBOX. It is not a
        # final; scheduler must wait for Ctrl-Z plus a final response.
        if self.mode == "sms_prompt" and b">" in self.modem_buffer:
            pos = self.modem_buffer.index(b">")
            self._action("pty_write", bytes(self.modem_buffer[:pos+1]))
            del self.modem_buffer[:pos+1]
            self.mode = "sms_data"
        while b"\n" in self.modem_buffer:
            raw, _, remaining = self.modem_buffer.partition(b"\n")
            self.modem_buffer = bytearray(remaining)
            raw = bytes(raw)
            line = raw.strip().upper()
            wire = raw + b"\n"
            final = line in self._finals or line.startswith((b"+CME ERROR", b"+CMS ERROR"))
            # SMS firmware may finish with +CMGS and no OK; retaining it as a
            # complete transaction is necessary to avoid starving requests.
            sms_done = bool(self.owner == "pty" and self.current and self.current[2].upper().startswith(b"AT+CMGS=") and self.mode == "wait_final" and line.startswith(b"+CMGS:"))
            # No final OK is observed on some firmware after +CMGS. A later OK
            # cannot safely be attributed to any new command, so IPC must
            # stay blocked until an explicit reconnect/recovery is designed.
            if self.pty_unattributed_final and self.owner is None and final:
                self.pty_unattributed_final = False
            if self.owner == "ipc":
                cmd = self.current[2].strip().decode("ascii")
                if self.ipc_sms_payload:
                    self.ipc_sms_payload = False
                    self._action("pty_write", wire)
                    continue
                if line.startswith((b"+CMT:", b"+CDS:", b"+CBM:")):
                    self.ipc_sms_payload = True
                    self._action("pty_write", wire)
                    continue
                if line.startswith((b"RING", b"+CRING", b"+CLIP", b"+CLCC", b"+CEND")) or line == b"NO CARRIER":
                    self._action("pty_write", wire)
                allowed = (final or (cmd == "AT+CPAS" and line.startswith(b"+CPAS:")) or
                           (cmd == "AT+CLCC" and line.startswith(b"+CLCC:")) or
                           (cmd == "AT+CGMR" and line.startswith(b"ML307A-")) or
                           (cmd.startswith("AT*REGRW=r,") and line.startswith(b"*REGRW:")))
                if allowed:
                    self._action("ipc_line", wire, self.current[1])
            else:
                self._action("pty_write", wire)
            if self.owner and (final or sms_done):
                owner, rid = self.owner, self.current[1]
                # A bare NO CARRIER during CHUP can be a URC before final OK.
                # Treat it as non-final for this command; timeout fails closed.
                if owner == "ipc" and self.current[2] == b"AT+CHUP\r" and line == b"NO CARRIER":
                    continue
                if owner == "ipc":
                    self._action("ipc_done", line, rid)
                self.owner = self.current = self.deadline = None
                self.mode = "ready"
                # +CMGS may be followed by OK; do not let a delayed final
                # satisfy a later injected command.
                if sms_done:
                    self.pty_guard_until = now + 0.5
                    self.pty_unattributed_final = True
                self._pump(now)

    def tick(self, now=None):
        now = time.monotonic() if now is None else now
        if self.partial_pty_deadline is not None and now >= self.partial_pty_deadline:
            self._fail("partial PTY command timeout")
        elif self.deadline is not None and now >= self.deadline:
            self._fail("transaction timeout")
        elif self.mode != "failed":
            self._pump(now)
