import os
import pty
import tty
import unittest

import atbroker
import real_preflight


class PreflightTest(unittest.TestCase):
    def test_identity_output_masks_serial_like_components(self):
        identity = {"path": "/dev/ttyUSB2", "rdev": 48130,
                    "usb": "usb1/1-1/1-1.4/1-1.4:1.2/ttyUSB2"}
        out = real_preflight.public_identity(identity, "/dev/serial/by-id/usb-CMIOT_ML307A_0123456789abcdef0-if02-port0")
        self.assertEqual(out["usb"], "1-1.4:1.2/ttyUSB2")
        self.assertTrue(out["resolved_from_requested"])
        joined = repr(out)
        self.assertNotIn("0123456789abcdef0", joined)
        self.assertNotIn("by-id", joined)

    def test_serial_like_usb_component_is_dropped(self):
        identity = {"path": "/dev/ttyUSB9", "rdev": 1, "usb": "usb1/1-1/deadbeefdeadbeef/1-1:1.2/ttyUSB9"}
        self.assertEqual(real_preflight.public_identity(identity, "/dev/ttyUSB9")["usb"], "1-1:1.2/ttyUSB9")

    def test_non_device_and_pty_paths_fail_closed(self):
        self.assertEqual(real_preflight.main(["x", "/nonexistent-port"]), 1)
        master, slave = pty.openpty()
        tty.setraw(slave)
        self.addCleanup(os.close, master)
        self.addCleanup(os.close, slave)
        self.assertEqual(real_preflight.main(["x", os.ttyname(slave)]), 1)

    def test_busy_lock_reports_dedicated_exit(self):
        class Busy:
            def __init__(self, *a, **k):
                pass

            def start(self):
                raise RuntimeError("device busy: an existing AT owner still holds it")

            def close(self):
                pass

        original = atbroker.Broker
        original_identity = atbroker.device_identity
        atbroker.Broker = Busy
        atbroker.device_identity = lambda path, allow_pty=False: {"path": "/dev/ttyUSB2", "rdev": 1, "usb": None}
        try:
            self.assertEqual(real_preflight.main(["x", "/dev/ttyUSB2"]), 4)
        finally:
            atbroker.Broker = original
            atbroker.device_identity = original_identity

    def test_usage_error(self):
        self.assertEqual(real_preflight.main(["x"]), 2)


if __name__ == "__main__":
    unittest.main()
