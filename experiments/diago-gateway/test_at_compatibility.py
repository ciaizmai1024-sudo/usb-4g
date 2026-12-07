"""Offline AT surface comparison against the deployed SMSATBOX command set.

No device is opened and no AT is sent. The upstream list was obtained by
inspecting strings in the deployed 4.1.0 binary; several entries are prefixes,
so representative complete forms are also checked.
"""
import unittest

import atbroker


class AtCompatibilityTest(unittest.TestCase):
    def strict_full_forms(self):
        # Prefixes in the binary need an argument before the strict grammar can
        # judge them; these representative forms keep quotes, digits and commas.
        return ('AT+CCHC=0', 'AT+CGACT=1,1', 'AT+CGDCONT=1,"IP","x"', 'AT+CMGR=0', 'AT+CMGS=12',
                'AT+MHTTPCONTENT=1,200', 'AT+MHTTPDEL=1', 'AT+MHTTPHEADER=1,"A","b"',
                'AT+MHTTPREAD=1', 'AT+MHTTPREQUEST=1,2', 'AT+MHTTPTERM=1')

    def test_compat_passes_upstream_except_deletion_radio_and_call_control(self):
        rejected = {c.strip().upper() for c in atbroker.UPSTREAM_AT_COMMANDS
                    if not atbroker.command_allowed(c.strip().upper(), 'compat')}
        self.assertEqual(rejected, {'AT+CMGD=', 'AT+CHUP', 'AT+CFUN=0', 'AT+CFUN=1'})
        for cmd in ('AT+CCHC=0', 'AT+MHTTPREQUEST=1,2', 'AT+CGDCONT=1,"IP","cmnet"', 'AT+CGACT=1,1',
                    'AT+CMGW=1', 'AT+CMSS=1', 'AT+CNMA=1'):
            self.assertTrue(atbroker.command_allowed(cmd, 'compat'), cmd)
        for cmd in ('AT+CEMODE=2', 'AT+REGRW=1', 'AT+CMGD=1,1'):
            self.assertFalse(atbroker.command_allowed(cmd, 'compat'), cmd)

    def test_strict_only_purposely_blocks_cfun_and_deletion(self):
        strict_rejected = {c.strip().upper() for c in atbroker.UPSTREAM_AT_COMMANDS
                           if not atbroker.command_allowed(c.strip().upper(), 'strict')}
        # Binary fixtures ending in '=' are truncated prefixes, not rejections.
        truncated = {c for c in strict_rejected if c.endswith('=')}
        self.assertEqual(strict_rejected - truncated, {'AT+CFUN=0', 'AT+CFUN=1', 'AT+CHUP'})
        self.assertIn('AT+CMGD=', truncated)
        for full in self.strict_full_forms():
            self.assertTrue(atbroker.command_allowed(full, 'strict'), full)

    def test_both_filters_refuse_compounds_and_app_call_control(self):
        for mode in ('strict', 'compat'):
            for cmd in ('AT+CSQ;+CMGD=1', 'ATD10010;', 'ATD10010', 'ATA', 'AT+CHUP'):
                self.assertFalse(atbroker.command_allowed(cmd, mode), (mode, cmd))

    def test_strict_extra_blocks(self):
        for cmd in ('AT+CMGW=1', 'AT+CMSS=1', 'AT+CNMA', 'AT+REGRW=1', 'AT+CEMODE=2', 'AT+CFUN=1'):
            self.assertFalse(atbroker.command_allowed(cmd, 'strict'), cmd)

    def test_compat_still_refuses_control_characters_and_compounds(self):
        for cmd in ('AT\x00', 'AT+X=1\r\n2', 'AT+CSQ\x07', 'AT+CSQ\x0bx', 'AT+CSQ;+COPS?'):
            self.assertFalse(atbroker.command_allowed(cmd, 'compat'), cmd)

    def test_allow_decision_ignores_argument_case(self):
        self.assertTrue(atbroker.command_allowed('at+cgdcont=1,"ip","cmnet"', 'strict'))
        self.assertFalse(atbroker.command_allowed('at+cemode=2', 'strict'))
        self.assertFalse(atbroker.command_allowed('at+cmgd=1', 'compat'))

    def test_default_filter_is_strict_and_rejects_unknown_mode(self):
        self.assertEqual(atbroker.Broker.__init__.__defaults__[4], 'strict')
        with self.assertRaises(ValueError):
            atbroker.Broker('/dev/pts/999', '/tmp/nope.sock', app_filter='bogus')


if __name__ == '__main__':
    unittest.main()
