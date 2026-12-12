import contextlib
import importlib.util
import io
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('esim', Path(__file__).with_name('usb4g-esim.py'))
esim = importlib.util.module_from_spec(spec)
spec.loader.exec_module(esim)


class ActivationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.file = Path(self.tmp.name) / 'activation'
        self.file.write_text('LPA:1$example.com$ABC-123\n')
        self.file.chmod(0o600)

    def test_full_and_separate(self):
        self.assertEqual(esim.read_activation(self.file, None), ('example.com', 'ABC-123'))
        self.file.write_text('ABC-123\n')
        self.assertEqual(esim.read_activation(self.file, 'example.com'), ('example.com', 'ABC-123'))

    def test_reject_unsafe_files_and_input(self):
        self.file.chmod(0o644)
        with self.assertRaises(ValueError): esim.read_activation(self.file, None)
        self.file.chmod(0o600)
        with self.assertRaises(ValueError): esim.read_activation(self.file, 'other.example')
        self.file.write_text('LPA:1$example.com$ABC$secret')
        with self.assertRaises(ValueError): esim.read_activation(self.file, None)
        symlink = self.file.with_name('link')
        symlink.symlink_to(self.file)
        with self.assertRaises(OSError): esim.read_activation(symlink, None)

    def test_download_secret_not_in_arguments_or_output(self):
        prefix = Path(self.tmp.name) / 'lpac'
        (prefix / 'bin').mkdir(parents=True)
        (prefix / 'bin/lpac').write_text('')
        (prefix / 'usb4g-lpac-version').write_text(esim.VERSION)
        trust = Path(self.tmp.name) / 'ca'
        trust.write_text('test')
        args = type('Args', (), dict(lpac_prefix=str(prefix), device='/dev/null', activation_file=str(self.file), server=None, trust_store=str(trust), interface='eth0', timeout=300))()
        class Result:
            returncode = 0
            stdout = '{"type":"progress","payload":{"code":0,"message":"es10b_prepare_download","data":"ABC-123"}}\n{"type":"lpa","payload":{"code":0,"message":"success"}}\n'
        with patch.object(esim.subprocess, 'run', return_value=Result()) as call, contextlib.redirect_stdout(io.StringIO()) as out:
            esim.run(args)
        self.assertNotIn('ABC-123', str(call.call_args.args))
        self.assertEqual(call.call_args.kwargs['input'], 'ABC-123\n')
        self.assertNotIn('ABC-123', out.getvalue())
        self.assertEqual(call.call_args.kwargs['env']['USB4G_LPAC_INTERFACE'], 'if!eth0')
        self.assertEqual(call.call_args.kwargs['env']['LPAC_HTTP_SSL_VERIFY'], 'true')


if __name__ == '__main__': unittest.main()
