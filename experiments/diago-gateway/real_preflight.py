#!/usr/bin/env python3
"""Read-only real-device precheck: device identity plus exclusive-lock probe.

Never sends AT, never configures the modem, and never starts call work. A busy
result is the expected safe outcome while the SMSATBOX bridge owns the port.
Requested by-id names (which contain a modem serial) are not echoed.
"""
import json
import re
import sys

import atbroker


def public_identity(identity, requested):
    """Identity fields safe to log: char device plus USB topology tail."""
    usb = identity["usb"]
    if usb:
        parts = [p for p in usb.split("/") if p and not re.fullmatch(r"[0-9a-f]{8,}", p, re.I)]
        usb = "/".join(parts[-2:]) if len(parts) >= 2 else parts[-1] if parts else None
    return {
        "path": identity["path"],
        "rdev": identity["rdev"],
        "usb": usb,
        "resolved_from_requested": requested != identity["path"],
    }


def main(argv):
    if len(argv) != 2:
        print("usage: real_preflight.py DEVICE_PATH", file=sys.stderr)
        return 2
    requested = argv[1]
    try:
        identity = atbroker.device_identity(requested)
    except ValueError as exc:
        print("precheck unavailable: %s" % exc, file=sys.stderr)
        return 1
    result = public_identity(identity, requested)
    broker = None
    try:
        broker = atbroker.Broker(identity["path"], "/run/usb4g-preflight.sock",
                                 authorized_number="000", real=True)
        broker.start()
    except RuntimeError as exc:
        result["lock"] = "busy"
        print(json.dumps(result, sort_keys=True))
        print("precheck: existing AT owner still holds the port (%s)" % exc, file=sys.stderr)
        return 4
    except (OSError, ValueError) as exc:
        result["lock"] = "unavailable"
        print(json.dumps(result, sort_keys=True))
        print("precheck failed: %s" % exc, file=sys.stderr)
        return 1
    finally:
        if broker is not None:
            broker.close()
    result["lock"] = "free"
    print(json.dumps(result, sort_keys=True))
    print("precheck: port free; broker did not run and no AT was sent", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
