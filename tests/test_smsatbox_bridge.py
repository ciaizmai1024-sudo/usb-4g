"""Unit tests for the SMSATBOX bridge's incoming-call compatibility."""
import importlib.util
from pathlib import Path
import unittest


spec = importlib.util.spec_from_file_location(
    "smsatbox_bridge", Path(__file__).resolve().parents[1] / "deploy" / "smsatbox-serial-bridge.py"
)
bridge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bridge)


class ClccCallerTest(unittest.TestCase):
    def test_incoming_number(self):
        self.assertEqual(
            bridge.clcc_caller(b'+CLCC: 1,1,4,0,0,"13888888888",129,"",0,0'),
            b"13888888888",
        )

    def test_international_number(self):
        self.assertEqual(bridge.clcc_caller(b'+CLCC: 1,1,5,0,0,"8613812345678",145'),
                         b"+8613812345678")

    def test_ignore_outgoing_connected_or_missing_number(self):
        for line in (b'+CLCC: 1,0,4,0,0,"12345",129',
                     b'+CLCC: 1,1,0,0,0,"12345",129',
                     b'+CLCC: 1,1,4,0,0,"",129',
                     b'+CLIP: "12345",129'):
            self.assertIsNone(bridge.clcc_caller(line))


if __name__ == "__main__":
    unittest.main()
