#!/usr/bin/env python3
"""Experimental ML307A eUICC installer. Never enables or deletes profiles."""
import argparse
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import sys

VERSION = '2b8cfbcd2cd1c42e6ca05997706bd7eabbebaf4d-usb4g-v1'
DOMAIN = re.compile(r'(?=.{1,253}\Z)(?:[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?\.)+[A-Za-z]{2,63}\Z')
MATCHING = re.compile(r'[A-Za-z0-9-]{1,255}\Z')


def read_activation(path, server):
    # Open first, then validate the actual file, avoiding symlink/stat races.
    fd = os.open(path, os.O_RDONLY | os.O_CLOEXEC | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, 'rb') as f:
        st = os.fstat(f.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_uid != os.geteuid() or st.st_mode & 0o077:
            raise ValueError('activation file must be owned by this user and inaccessible to group/others (chmod 600)')
        raw = f.read(1025)
    if len(raw) > 1024:
        raise ValueError('activation file is too large')
    text = raw.decode('ascii').strip()
    if text.startswith('LPA:1$'):
        fields = text.split('$')
        if len(fields) != 3:
            raise ValueError('expected LPA:1$server$matching-id without confirmation code')
        if server and server.lower() != fields[1].lower():
            raise ValueError('server does not match activation file')
        server, text = fields[1], fields[2]
    if not server or not DOMAIN.fullmatch(server) or not MATCHING.fullmatch(text):
        raise ValueError('invalid SM-DP+ hostname or matching ID')
    return server, text


def run(args):
    prefix = Path(args.lpac_prefix).resolve()
    if (prefix / 'usb4g-lpac-version').read_text().strip() != VERSION:
        raise ValueError('unsupported lpac build; use tools/esim/build-lpac.sh')
    binary = prefix / 'bin/lpac'
    if not binary.is_file():
        raise ValueError('lpac binary not found under prefix/bin')
    if not Path(args.device).is_char_device():
        raise ValueError('AT device is not a character device')
    server, matching = read_activation(args.activation_file, args.server)
    if not Path(args.trust_store).is_file():
        raise ValueError('GSMA CI trust store not found')
    if not re.fullmatch(r'[A-Za-z0-9_.:-]{1,15}', args.interface):
        raise ValueError('invalid network interface')
    # Never inherit lpac debug settings, proxies, or other user-selected backends.
    env = {'PATH': '/usr/bin:/bin', 'HOME': str(Path.home()),
           'LPAC_APDU': 'at', 'LPAC_HTTP': 'curl',
           'LPAC_APDU_AT_DEVICE': args.device, 'LPAC_HTTP_SSL_VERIFY': 'true',
           'LPAC_HTTP_TRUST_STORE': str(Path(args.trust_store).resolve()),
           'USB4G_LPAC_INTERFACE': 'if!' + args.interface}
    try:
        result = subprocess.run([str(binary), 'profile', 'download', '-s', server, '-m', '@stdin'],
                                input=matching + '\n', text=True, capture_output=True,
                                env=env, timeout=args.timeout, check=False)
    except subprocess.TimeoutExpired:
        raise RuntimeError('download timed out; outcome may be uncertain: inspect profile list before retrying') from None
    # lpac JSON can contain identifiers or activation details. Print only stage names.
    final = None
    for line in result.stdout.splitlines():
        try:
            item = json.loads(line)
            payload = item.get('payload', {})
            stage, code = payload.get('message'), payload.get('code')
            if item.get('type') == 'progress' and isinstance(stage, str) and re.fullmatch(r'[a-z0-9_]+', stage):
                print('stage:', stage)
            if item.get('type') == 'lpa':
                final = (code, stage)
        except (ValueError, AttributeError):
            continue
    if result.returncode != 0 or final is None or final[0] != 0:
        stage = final[1] if final and isinstance(final[1], str) and re.fullmatch(r'[a-z0-9_]+', final[1]) else 'unknown'
        raise RuntimeError(f'download failed at {stage}; outcome may be uncertain; inspect profile list before retrying')
    print('Download succeeded. Profile is not automatically enabled; no existing profile was deleted.')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--lpac-prefix', required=True, help='patched lpac installation prefix')
    parser.add_argument('--device', required=True, help='exclusive modem AT serial device')
    parser.add_argument('--activation-file', required=True, help='private file containing LPA:1$host$id or matching ID')
    parser.add_argument('--server', help='SM-DP+ hostname when file contains only matching ID')
    parser.add_argument('--trust-store', required=True, help='verified GSMA CI PEM trust store')
    parser.add_argument('--interface', required=True, help='host network interface used for HTTPS')
    parser.add_argument('--timeout', type=int, default=300)
    args = parser.parse_args()
    if not 30 <= args.timeout <= 900:
        parser.error('timeout must be between 30 and 900 seconds')
    try:
        run(args)
    except (OSError, UnicodeError, ValueError, RuntimeError) as exc:
        print('usb4g-esim:', exc, file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
