import hashlib
from http.server import BaseHTTPRequestHandler, HTTPServer
import json
from pathlib import Path
import struct
import tempfile
import threading
import unittest
from unittest.mock import patch

import update


class SelectionTests(unittest.TestCase):
    def test_filters_and_orders_versions(self):
        rows = [
            ("v1.1.0", False, False), ("v1.10.0", False, False),
            ("v1.11.0-beta.2", True, False), ("v1.11.0-beta.10", True, False),
            ("v1.12.0", False, True), ("v8.0.0-beta.1", False, False),
        ]
        releases = [dict(tag_name=t, prerelease=p, draft=d) for t, p, d in rows]
        self.assertEqual(update.choose_release(releases, "stable")["tag_name"], "v1.10.0")
        self.assertEqual(update.choose_release(releases, "beta")["tag_name"], "v1.11.0-beta.10")
        self.assertGreater(update.version_key("v1.11.0"), update.version_key("v1.11.0-beta.10"))
        with self.assertRaises(update.UpdateError):
            update.version_key("v1.2.3-dev.0011223")

    def test_arch_uses_running_userspace(self):
        self.assertEqual(update.architecture("armv7l", 32), "armv7")
        self.assertEqual(update.architecture("aarch64", 32), "armv7")
        self.assertEqual(update.architecture("aarch64", 64), "arm64")
        self.assertEqual(update.architecture("x86_64", 64), "amd64")
        with self.assertRaises(update.UpdateError):
            update.architecture("armv6l", 32)

    def test_checksum_and_binary_verification(self):
        name = "usb4g-linux-arm64"
        blob = bytearray(b"\x7fELF\x02\x01" + bytes(58))
        struct.pack_into("<H", blob, 18, 183)
        expected = hashlib.sha256(blob).hexdigest()
        checks = f"{expected}  {name}\n".encode()
        self.assertEqual(update.checksum(checks, name), expected)
        with self.assertRaises(update.UpdateError):
            update.checksum(checks * 2, name)
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "binary"
            path.write_bytes(blob)
            update.check_binary(path, "arm64", expected)
            with self.assertRaisesRegex(update.UpdateError, "architecture"):
                update.check_binary(path, "amd64", expected)
            with self.assertRaisesRegex(update.UpdateError, "checksum"):
                update.check_binary(path, "arm64", "0" * 64)

    def test_asset_url_and_redirect_allowlist(self):
        name = "SHA256SUMS"
        tag = "v1.0.0"
        url = f"https://github.com/{update.REPO}/releases/download/{tag}/{name}"
        release = dict(tag_name=tag, assets=[dict(name=name, browser_download_url=url)])
        self.assertEqual(update.asset_url(release, name), url)
        release["assets"][0]["browser_download_url"] = "https://example.org/file"
        with self.assertRaises(update.UpdateError):
            update.asset_url(release, name)
        for bad in ("http://github.com/", "https://github.com.evil.invalid/",
                    "https://github.com@evil.invalid/", "file:///etc/passwd"):
            self.assertFalse(update.valid_url(bad))
        self.assertTrue(update.valid_url("https://release-assets.githubusercontent.com/example"))


class Service:
    def __init__(self, runtime, fail_on):
        self.runtime = runtime
        self.fail_on = set(fail_on)
        self.restarts = []

    def restart(self):
        self.restarts.append(self.runtime.read_bytes() if self.runtime.exists() else None)

    def wait_healthy(self, mode, path):
        if len(self.restarts) in self.fail_on:
            raise update.UpdateError("unhealthy")
        if path != self.runtime and self.runtime.exists():
            raise AssertionError("unexpected executable")
        if mode != "echo":
            raise AssertionError("mode changed")


class UpdateTransactionTests(unittest.TestCase):
    def test_success_and_failure_paths(self):
        for had_override, fail_on, error, restarts in (
            (True, [], None, [b"new"]),
            (True, [1], "restored and healthy", [b"new", b"old"]),
            (False, [1], "restored and healthy", [b"new", None]),
            (True, [1, 2], "recovery health check failed", [b"new", b"old"]),
        ):
            with self.subTest(had_override=had_override, fail_on=fail_on):
                with tempfile.TemporaryDirectory() as directory:
                    state = Path(directory)
                    active = state / "gateway"
                    if had_override:
                        active.write_bytes(b"old")
                    stage = state / "stage"
                    stage.mkdir()
                    candidate = stage / "candidate"
                    candidate.write_bytes(b"new")
                    config = state / "config"
                    config.write_text("untouched")
                    service = Service(active, fail_on)
                    if error:
                        with self.assertRaisesRegex(update.UpdateError, error):
                            update.activate(state, candidate, service, "echo")
                    else:
                        update.activate(state, candidate, service, "echo")
                    self.assertEqual(service.restarts, restarts)
                    self.assertEqual(config.read_text(), "untouched")
                    self.assertEqual(active.read_bytes() if active.exists() else None, restarts[-1])

    def test_process_must_use_managed_binary(self):
        service = update.Systemd(8898)
        with patch.object(update.subprocess, "check_output", return_value="123\n"), patch.object(
                update.os.path, "samefile", return_value=False):
            with self.assertRaisesRegex(update.UpdateError, "managed executable"):
                service.verify_executable(Path("/var/lib/usb4g/gateway"))

    def test_loopback_http_health_and_broker_failure(self):
        class Handler(BaseHTTPRequestHandler):
            failure = ""
            def log_message(self, *_args):
                pass
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(json.dumps(
                    dict(mode="echo", uptime_s=1, broker_failure=self.failure)).encode())
        with HTTPServer(("127.0.0.1", 0), Handler) as server:
            worker = threading.Thread(target=server.serve_forever, daemon=True)
            worker.start()
            try:
                service = update.Systemd(server.server_port)
                with patch.object(update.subprocess, "run") as systemctl:
                    self.assertEqual(service.mode(), "echo")
                    systemctl.assert_called_once()
                    Handler.failure = "mock-broker-error"
                    with self.assertRaises(update.UpdateError):
                        service.mode()
            finally:
                server.shutdown()
                worker.join()


if __name__ == "__main__":
    unittest.main()
