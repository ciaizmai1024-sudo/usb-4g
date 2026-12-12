#!/usr/bin/env python3
"""Opt-in updater for the packaged systemd gateway; standard library only."""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import struct
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

REPO = "ciaizmai1024-sudo/usb-4g"
HOME = Path("/var/lib/usb4g")
FALLBACK = Path("/usr/lib/usb4g/usb4g")
UNIT = "usb4g-gateway.service"
NUMBER = r"(0|[1-9][0-9]*)"
VERSION = re.compile(rf"v{NUMBER}\.{NUMBER}\.{NUMBER}(?:-beta\.{NUMBER})?")
HEX = re.compile(r"[0-9a-f]{64}")
ELF = {"amd64": (2, 62), "arm64": (2, 183), "armv7": (1, 40)}
MAX_BINARY = 48 * 1024 * 1024
TLS_HOSTS = {"api.github.com", "github.com", "release-assets.githubusercontent.com",
             "objects.githubusercontent.com"}


class UpdateError(Exception):
    pass


def version_key(tag):
    match = VERSION.fullmatch(tag)
    if not match:
        raise UpdateError("invalid Stable/Beta version")
    major, minor, patch, beta = match.groups()
    return int(major), int(minor), int(patch), beta is None, int(beta or 0)


def choose_release(entries, channel):
    candidates = []
    for entry in entries:
        tag = entry.get("tag_name", "")
        if entry.get("draft") or not VERSION.fullmatch(tag):
            continue
        beta = "-beta." in tag
        if beta != bool(entry.get("prerelease")) or (beta and channel == "stable"):
            continue
        candidates.append(entry)
    if not candidates:
        raise UpdateError(f"no eligible {channel} release found")
    return max(candidates, key=lambda item: version_key(item["tag_name"]))


def architecture(machine, bits):
    if machine == "x86_64" and bits == 64:
        return "amd64"
    if machine == "aarch64" and bits == 64:
        return "arm64"
    if machine in {"armv7l", "armv8l", "aarch64"} and bits == 32:
        return "armv7"
    raise UpdateError("unsupported Linux userspace architecture")


def valid_url(url):
    part = urllib.parse.urlsplit(url)
    return (part.scheme == "https" and part.netloc in TLS_HOSTS and
            part.hostname in TLS_HOSTS)


class HTTPSRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if not valid_url(newurl):
            raise UpdateError("untrusted download redirect")
        return super().redirect_request(req, fp, code, msg, headers, newurl)


class GitHub:
    def __init__(self):
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), HTTPSRedirect())

    def fetch(self, url, limit, sink=None):
        if not valid_url(url):
            raise UpdateError("untrusted download host")
        started = time.monotonic()
        request = urllib.request.Request(url, headers={"User-Agent": "usb4g-update"})
        with self.opener.open(request, timeout=12) as response:
            if sink is None:
                data = response.read(limit + 1)
                if len(data) > limit:
                    raise UpdateError("download too large")
                return data
            total = 0
            while True:
                if time.monotonic() - started > 120:
                    raise UpdateError("download deadline exceeded")
                block = response.read(64 * 1024)
                if not block:
                    return
                total += len(block)
                if total > limit:
                    raise UpdateError("download too large")
                sink.write(block)

    def releases(self):
        url = f"https://api.github.com/repos/{REPO}/releases?per_page=50"
        return json.loads(self.fetch(url, 4 * 1024 * 1024))


def asset_url(release, name):
    url = f"https://github.com/{REPO}/releases/download/{release['tag_name']}/{name}"
    matches = [a for a in release["assets"] if a["name"] == name]
    if len(matches) != 1 or matches[0]["browser_download_url"] != url:
        raise UpdateError(f"missing or unexpected release asset: {name}")
    return url


def checksum(checks, name):
    matches = []
    for line in checks.decode("ascii").splitlines():
        parts = line.split()
        if len(parts) == 2 and parts[1].lstrip("*") == name:
            matches.append(parts[0])
    if len(matches) != 1 or not HEX.fullmatch(matches[0]):
        raise UpdateError("missing, duplicate or invalid binary checksum")
    return matches[0]


def check_binary(path, arch, expected):
    sha = hashlib.sha256()
    with path.open("rb") as stream:
        first = stream.read(64)
        sha.update(first)
        for block in iter(lambda: stream.read(64 * 1024), b""):
            sha.update(block)
    if sha.hexdigest() != expected:
        raise UpdateError("binary checksum mismatch")
    bits, machine = ELF[arch]
    if (len(first) < 52 or first[:4] != b"\x7fELF" or
            first[4] != bits or first[5] != 1 or
            struct.unpack_from("<H", first, 18)[0] != machine):
        raise UpdateError("downloaded binary architecture mismatch")


class Systemd:
    """Service adapter; a future procd adapter can implement the same interface."""
    def __init__(self, port):
        self.url = f"http://127.0.0.1:{port}/status"
        class NoRedirect(urllib.request.HTTPRedirectHandler):
            def redirect_request(self, *args):
                raise UpdateError("status endpoint redirected")
        self.opener = urllib.request.build_opener(
            urllib.request.ProxyHandler({}), NoRedirect())

    def mode(self):
        subprocess.run(["/usr/bin/systemctl", "is-active", "--quiet", UNIT],
                       check=True, timeout=8)
        with self.opener.open(self.url, timeout=2) as response:
            state = json.loads(response.read(8193))
        if (state.get("mode") not in {"echo", "mock-modem", "real-modem"} or
                not isinstance(state.get("uptime_s"), int) or
                state.get("broker_failure") != ""):
            raise UpdateError("gateway status unhealthy")
        return state["mode"]

    def restart(self):
        subprocess.run(["/usr/bin/systemctl", "restart", UNIT],
                       check=True, timeout=35)

    def verify_executable(self, path):
        pid = subprocess.check_output(
            ["/usr/bin/systemctl", "show", "--property=MainPID", "--value", UNIT],
            text=True, timeout=8).strip()
        if not pid.isdecimal() or int(pid) < 2 or not os.path.samefile(f"/proc/{pid}/exe", path):
            raise UpdateError("gateway service is not running the managed executable")

    def wait_healthy(self, mode, path):
        deadline = time.monotonic() + 30
        successes = 0
        while time.monotonic() < deadline:
            try:
                self.verify_executable(path)
                successes = successes + 1 if self.mode() == mode else 0
                if successes == 3:
                    return
            except (UpdateError, ValueError, OSError, subprocess.SubprocessError):
                successes = 0
            time.sleep(1)
        raise UpdateError("gateway did not become healthy")


def read_version(path):
    out = subprocess.check_output([str(path), "version"], text=True, timeout=8).strip()
    if not out.startswith("usb4g "):
        raise UpdateError("unexpected binary version output")
    tag = out[6:]
    version_key(tag)
    return tag


def activate(state, candidate, service, mode, fallback=FALLBACK):
    active = state / "gateway"
    backup = candidate.parent / "previous"
    had_override = active.exists()
    if had_override:
        os.link(active, backup)
    os.replace(candidate, active)
    try:
        service.restart()
        service.wait_healthy(mode, active)
    except (Exception, KeyboardInterrupt) as first:
        if had_override:
            os.replace(backup, active)
        else:
            active.unlink()
        try:
            service.restart()
            service.wait_healthy(mode, active if had_override else fallback)
        except (Exception, KeyboardInterrupt) as rollback:
            raise UpdateError("previous binary restored, but recovery health check failed") from rollback
        raise UpdateError("upgrade failed; previous gateway restored and healthy") from first


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("operation", choices=["check", "apply"])
    parser.add_argument("--channel", choices=["stable", "beta"], default="stable")
    parser.add_argument("--version", help="exact version printed by check; required for apply")
    parser.add_argument("--maintenance-confirmed", action="store_true",
                        help="operator confirms an authorized maintenance window with no active calls")
    parser.add_argument("--status-port", type=int, default=8898)
    args = parser.parse_args()
    if not 1 <= args.status_port <= 65535:
        parser.error("invalid status port")
    if args.operation == "apply" and (
            os.geteuid() != 0 or not args.maintenance_confirmed or not args.version):
        parser.error("apply requires root, --version and --maintenance-confirmed")
    if platform.system() != "Linux":
        raise UpdateError("Linux required")
    client = GitHub()
    arch = architecture(platform.machine(), struct.calcsize("P") * 8)
    release = choose_release(client.releases(), args.channel)
    selected = release["tag_name"]
    active = HOME / "gateway"
    if args.operation == "check":
        current = read_version(active if active.exists() else FALLBACK)
        print(json.dumps({"current": current, "available": selected, "channel": args.channel,
                          "architecture": arch, "upgrade": version_key(selected) > version_key(current)}))
        return
    if selected != args.version:
        raise UpdateError("selected version has changed; run check again")
    HOME.mkdir(mode=0o755, exist_ok=True)
    info = HOME.lstat()
    if HOME.is_symlink() or info.st_uid != 0 or info.st_mode & 0o022:
        raise UpdateError("unsafe updater state directory")
    with (HOME / "update.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        current = read_version(active if active.exists() else FALLBACK)
        if version_key(selected) <= version_key(current):
            raise UpdateError("refusing same version or downgrade")
        name = f"usb4g-linux-{arch}"
        checks = client.fetch(asset_url(release, "SHA256SUMS"), 64 * 1024)
        expected = checksum(checks, name)
        with tempfile.TemporaryDirectory(prefix=".update-", dir=HOME) as temp:
            candidate = Path(temp) / "candidate"
            with candidate.open("xb") as stream:
                client.fetch(asset_url(release, name), MAX_BINARY, stream)
                stream.flush()
                os.fsync(stream.fileno())
            check_binary(candidate, arch, expected)
            candidate.chmod(0o755)
            if read_version(candidate) != selected:
                raise UpdateError("binary version does not match release")
            service = Systemd(args.status_port)
            mode = service.mode()
            service.verify_executable(active if active.exists() else FALLBACK)
            activate(HOME, candidate, service, mode)
        print(f"updated {current} -> {selected}")


if __name__ == "__main__":
    try:
        main()
    except (UpdateError, ValueError, KeyError, OSError, subprocess.SubprocessError) as error:
        sys.exit(f"usb4g-update: {error}")
