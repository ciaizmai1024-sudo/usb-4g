#!/usr/bin/python3
"""Provide smsatbox a PTY while preventing its destructive SIM deletes.

SMSATBOX 4.1.0 deletes a SIM record before decoding/persisting it.  Until
upstream makes that transactional, block AT+CMGD and keep SIM originals.
The bridge owns the real serial port exclusively; it does not log SMS data.
"""
import fcntl
import os
import pty
import re
import selectors
import signal
import sqlite3
import sys
import termios
import time
from datetime import datetime

import serial

DEVICE = os.environ.get("SMSATBOX_REAL_PORT", "/dev/ttyUSB2")
LINK = os.environ.get("SMSATBOX_BRIDGE_PORT", "/run/smsatbox/modem")
BAUD = 115200
DATABASE = os.environ.get("SMSATBOX_DB_PATH", "/var/lib/smsatbox/smsatbox.db")
running = True


def stop(_signum, _frame):
    global running
    running = False


def save_unknown_missed_call(started, ended):
    """Preserve a completed incoming call when the modem supplied no CLIP.

    SMSATBOX discards calls without a number. Only synthesize a record for a
    witnessed ring followed by a terminal event, never infer a caller number.
    """
    timestamp = datetime.fromtimestamp(started).astimezone().isoformat()
    with sqlite3.connect(DATABASE, timeout=5) as db:
        db.execute(
            "INSERT INTO messages (kind,number,content,occurred_at,is_read,"
            "call_outcome,ring_seconds,dedup_key,slot_id,send_status,retry_count,has_rich_media) "
            "VALUES (1,?,'未接来电',?,0,'Missed',?,?,0,0,0,0)",
            ("未知号码", timestamp, max(0.0, ended - started),
             "bridge-unknown-call-" + str(time.time_ns())),
        )
    print("saved missed call without caller ID", flush=True)


def clcc_caller(line):
    """Extract the caller from an incoming/waiting +CLCC record, if present."""
    match = re.match(
        rb'^\+CLCC:\s*\d+\s*,\s*1\s*,\s*[45]\s*,\s*\d+\s*,\s*\d+\s*,\s*"(\+?[0-9]+)"\s*,\s*(\d+)',
        line, re.IGNORECASE,
    )
    if not match:
        return None
    number = match.group(1)
    if int(match.group(2)) == 145 and not number.startswith(b"+"):
        number = b"+" + number
    return number


def main():
    global running
    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    port = serial.Serial(DEVICE, BAUD, timeout=0, write_timeout=5)
    try:
        fcntl.flock(port.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        port.close()
        raise RuntimeError("serial port is in use: " + DEVICE)

    master, slave = pty.openpty()
    slave_name = os.ttyname(slave)
    os.makedirs(os.path.dirname(LINK), mode=0o700, exist_ok=True)
    try:
        os.unlink(LINK)
    except FileNotFoundError:
        pass
    os.symlink(slave_name, LINK)
    print("serial bridge ready; SIM deletion is blocked", flush=True)
    selector = selectors.DefaultSelector()
    selector.register(master, selectors.EVENT_READ, "app")
    selector.register(port.fileno(), selectors.EVENT_READ, "modem")
    pending = bytearray()
    entering_sms = False
    modem_line = bytearray()
    ringing_since = None
    has_clip = False
    answered = False
    try:
        while running:
            # System.IO.Ports sets TIOCEXCL. Since the bridge intentionally
            # holds the PTY open, a daemon restart would otherwise leave the
            # PTY permanently exclusive and prevent reconnecting.
            fcntl.ioctl(slave, termios.TIOCNXCL)
            for key, _ in selector.select(timeout=0.5):
                if key.data == "modem":
                    data = os.read(port.fileno(), 4096)
                    if not data:
                        raise OSError("serial device disconnected")
                    # Translate incoming +CLCC caller ID into the +CLIP URC
                    # that SMSATBOX understands; do not log the number.
                    synthetic = []
                    for byte in data:
                        if byte in (10, 13):
                            line = bytes(modem_line).strip().upper()
                            modem_line.clear()
                            number = clcc_caller(line) if ringing_since is not None and not has_clip else None
                            if number:
                                synthetic.append(b'\r\n+CLIP: "' + number + b'",129\r\n')
                                has_clip = True
                                print("caller ID recovered from +CLCC", flush=True)
                            for prefix in (b"RING", b"+CRING", b"+CLIP", b"+CEND",
                                           b"NO CARRIER", b"BUSY", b"NO ANSWER"):
                                if line == prefix or (prefix.startswith(b"+") and line.startswith(prefix + b":")):
                                    print("call URC: " + prefix.decode("ascii"), flush=True)
                                    if prefix in (b"RING", b"+CRING") and ringing_since is None:
                                        ringing_since = time.time()
                                        has_clip = False
                                        answered = False
                                    elif prefix == b"+CLIP" and ringing_since is not None:
                                        has_clip = True
                                    elif prefix in (b"+CEND", b"NO CARRIER", b"BUSY", b"NO ANSWER"):
                                        ended = time.time()
                                        if ringing_since is not None and not has_clip and not answered:
                                            try:
                                                save_unknown_missed_call(ringing_since, ended)
                                            except (OSError, sqlite3.Error) as exc:
                                                print("could not save call: " + str(exc), file=sys.stderr, flush=True)
                                        ringing_since = None
                                    break
                        elif len(modem_line) < 1024:
                            modem_line.append(byte)
                    os.write(master, data)
                    for notification in synthetic:
                        os.write(master, notification)
                    continue
                data = os.read(master, 4096)
                if not data:
                    continue
                for byte in data:
                    if entering_sms:
                        port.write(bytes([byte]))
                        if byte in (0x1a, 0x1b):
                            entering_sms = False
                        continue
                    pending.append(byte)
                    if byte in (0x1a, 0x1b) and not pending[:-1].strip():
                        port.write(pending)
                        pending.clear()
                    elif byte in (10, 13):
                        command = bytes(pending).strip().upper()
                        if command.startswith(b"AT+CMGD"):
                            # Claim success only for this local retention policy;
                            # the message remains on the SIM for recovery.
                            os.write(master, b"\r\nOK\r\n")
                        else:
                            if command in (b"ATA", b"ATH", b"AT+CHUP") and ringing_since is not None:
                                answered = True
                            port.write(pending)
                            if command.startswith(b"AT+CMGS="):
                                entering_sms = True
                        pending.clear()
                    elif len(pending) > 8192:
                        raise RuntimeError("serial command exceeded safe limit")
    finally:
        selector.close()
        try:
            if os.path.islink(LINK) and os.readlink(LINK) == slave_name:
                os.unlink(LINK)
        except OSError:
            pass
        os.close(master)
        os.close(slave)
        port.close()


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print("serial bridge failed: " + str(exc), file=sys.stderr, flush=True)
        sys.exit(1)
