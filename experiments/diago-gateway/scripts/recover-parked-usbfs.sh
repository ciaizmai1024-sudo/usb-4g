#!/bin/sh
# ImmortalWrt: one operator-confirmed restart of an already parked service.
# Never sends AT itself, clears a media marker, resets USB, or replays a call.
set -eu
fail() { echo "$1" >&2; exit 1; }
[ "${1:-}" = --both-legs-ended ] || fail 'Confirm both endpoints are idle first. Usage: recover-parked-usbfs.sh --both-legs-ended'
base=/mnt/mmcblk0p19/usb4g
usb=/sys/bus/usb/devices/1-1
status() { wget -T 2 -qO- http://127.0.0.1:18898/status; }
field() { printf '%s' "$snapshot" | jsonfilter -e "@$1"; }
parked() {
    snapshot=$(status) || fail 'Gateway status unavailable'
    [ "$(field .mode)" = usbfs ] && [ "$(field .voice_service_enabled)" = true ] &&
    [ "$(field .modem_ready)" = false ] && [ "$(field .broker.state)" = disconnected ] &&
    [ "$(field .broker.resync_required)" = true ] && [ "$(field .broker.lease_present)" = false ] || fail 'Not parked; refusing restart'
    [ "$(field .broker.generation)" = "$old" ] || fail 'Generation changed'
    [ ! -L "$usb:1.2/driver" ] && [ ! -L "$usb:1.4/driver" ] || fail 'USB interface still owned'
    [ -d "$base/media-fence" ] && [ ! -e "$base/media-fence/restore-required" ] && [ ! -L "$base/media-fence/restore-required" ] || fail 'Media restoration needs separate verification'
}
mount | grep -F '/dev/mmcblk0p19 on /mnt/mmcblk0p19 type ext4 (rw,' >/dev/null || fail 'Persistent mount unavailable'
block info /dev/mmcblk0p19 | grep -F 'UUID="437e1303-d333-49d9-8411-df809103ea87"' >/dev/null || fail 'Unexpected persistent volume'
[ "$(head -n 1 "$usb/idVendor")" = 2ecc ] && [ "$(head -n 1 "$usb/idProduct")" = 3012 ] || fail 'Expected modem not present'
snapshot=$(status); old=$(field .broker.generation); [ -n "$old" ] || fail 'Missing generation'
parked
sleep 3
parked
/etc/init.d/usb4gd restart
for i in $(seq 1 25); do
    sleep 1
    snapshot=$(status 2>/dev/null) || continue
    new=$(field .broker.generation)
    if [ -n "$new" ] && [ "$new" != "$old" ] && [ "$(field .modem_ready)" = true ] &&
       [ "$(field .broker.resync_required)" = false ] && [ "$(field .broker.lease_present)" = false ]; then
        echo 'New generation reconciled; re-register SIP clients.'; exit 0
    fi
done
fail 'Idle not confirmed. No second restart; do not redial.'
