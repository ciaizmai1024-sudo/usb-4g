#!/bin/sh
# Upload alongside usb4g-usb-probe-arm64; run manually in an approved window.
set -eu
umask 077
probe=${USB4G_PROBE:-/tmp/usb4g-usb-probe-arm64}
topology=1-1
mode=${1:-}
[ "$#" -eq 1 ] || mode=
case "$mode" in
    inventory|once|watch) ;;
    *) printf '%s\n' 'usage: sh immortalwrt-check.sh inventory|once|watch' >&2; exit 2 ;;
esac
[ -x "$probe" ] || { printf 'probe is not executable: %s\n' "$probe" >&2; exit 1; }
printf 'time_utc=%s kernel=%s architecture=%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$(uname -r)" "$(uname -m)"
sha256sum "$probe"
case "$mode" in
    inventory) exec "$probe" -topology "$topology" ;;
    once) exec "$probe" -topology "$topology" -at=2 -wait=15s -timeout=5s ;;
    watch) exec "$probe" -topology "$topology" -at=2 -watch -timeout=5s ;;
esac
