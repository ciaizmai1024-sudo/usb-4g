#!/usr/bin/env bash
# Controlled maintenance window for one bounded real cellular call.
#
#   real_call_window.sh check                 read-only checks + backup only
#   real_call_window.sh apply --number 10010 --minutes 2 \
#                             --i-understand-usb-loss --confirm-handoff
#
# apply temporarily hands the AT port from SMSATBOX to the isolated broker and
# the gateway. SMS sending/receiving is unavailable during the window; the
# script always restores the original services afterwards, including on error.
# Nothing here changes APN, PDP contexts, routing, firewall or firmware.
set -euo pipefail

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
LAB=/root/ml307a-volte-lab
BACKUP_ROOT=$LAB/backups/window
AT_BY_ID=/dev/serial/by-id/usb-CMIOT_ML307A_200806006809080000-if02-port0
BRIDGE_UNIT=/etc/systemd/system/smsatbox-bridge.service
APP_UNIT=/etc/systemd/system/smsatbox.service
DB=/var/lib/smsatbox/smsatbox.db
SECRET=/etc/smsatbox/secret.env
GATEWAY_CONFIG=${GATEWAY_CONFIG:-/etc/usb4g/gateway.json}
BROKER_SOCKET=${BROKER_SOCKET:-/run/usb4g-atbroker.sock}
PYTHON=${PYTHON:-python3}
GO=${GO:-/root/ml307a-volte-lab/tools/go/bin/go}

mode=${1:-check}
number="" minutes=2 understand=0 confirm=0 run_cmd=""
shift || true
while [ $# -gt 0 ]; do
  case $1 in
    --number) number=${2:?}; shift 2 ;;
    --minutes) minutes=${2:?}; shift 2 ;;
    --config) GATEWAY_CONFIG=${2:?}; shift 2 ;;
    --run) echo "--run is disabled: unattended handoff and client execution are not verified" >&2; exit 2 ;;
    --i-understand-usb-loss) understand=1; shift ;;
    --confirm-handoff) confirm=1; shift ;;
    *) echo "unknown option $1" >&2; exit 2 ;;
  esac
done
case $mode in check|apply) ;; *) echo "mode must be check or apply" >&2; exit 2 ;; esac
case $minutes in (*[!0-9]*|'') echo "--minutes must be a positive integer" >&2; exit 2 ;; esac
[ "$minutes" -ge 1 ] && [ "$minutes" -le 20 ] || { echo "--minutes must be 1..20" >&2; exit 2; }

fail() { echo "BLOCK: $*" >&2; blockers=$((blockers+1)); }
note() { echo "  $*"; }
blockers=0
sleeper=""

# wait_window keeps the window open interactively (ENTER closes early) or, when
# stdin is not a terminal, in short sleep steps: bash only runs a pending trap
# once the current foreground command finishes, so one long sleep would ignore
# SIGINT for the whole window.
wait_window() {
  local secs=$1 step=5
  if [ -t 0 ]; then
    read -r -t "$secs" _ || true
    return
  fi
  echo "  non-interactive window: it closes by itself after ${secs}s; send SIGINT to close early"
  while [ "$secs" -gt 0 ]; do
    sleep "$step" || return
    secs=$((secs-step))
  done
}

require_root() { [ "$(id -u)" -eq 0 ] || fail "root is required to stop and start the SMS services"; }

power_state() {
  if command -v vcgencmd >/dev/null 2>&1; then
    t=$(vcgencmd get_throttled 2>/dev/null || echo unavailable)
    note "throttled: $t"
    case $t in
      *0x0) note "no power or throttle flags recorded" ;;
      *) note "historical under-voltage/throttle flags are present; a USB drop can leave hangup unconfirmable" ;;
    esac
  else note "vcgencmd unavailable"
  fi
  note "recent under-voltage journal entries (count only, not causation): $(journalctl -k --since '24 hours ago' 2>/dev/null | grep -ci 'under-voltage\|undercurrent' || true)"
}

modem_present() {
  if lsusb 2>/dev/null | grep -qi '2ecc:3012'; then note "modem USB device 2ecc:3012 is visible"; else fail "modem USB device not visible"; fi
  if [ -e "$AT_BY_ID" ]; then
    resolved=$(readlink -f "$AT_BY_ID"); note "AT by-id resolves to $resolved"
    [ -c "$resolved" ] || fail "AT path is not a character device"
  else fail "AT by-id path missing: $AT_BY_ID"; fi
  note "USB errors for the modem in the last hour (count only): $(journalctl --since '1 hour ago' 2>/dev/null | grep -ci 'usb 1-1\|usb 1-1.4' || true)"
}

service_state() {
  for u in smsatbox-bridge.service smsatbox.service; do
    st=$(systemctl is-active "$u" 2>/dev/null || true)
    note "$u: $st"
    [ "$st" = active ] || fail "$u is not active"
  done
  [ -f "$BRIDGE_UNIT" ] || fail "bridge unit file missing"
  [ -f "$APP_UNIT" ] || fail "smsatbox unit file missing"
  [ -f "$DB" ] || fail "SMS database missing"
  [ -f "$GATEWAY_CONFIG" ] || note "gateway config not present yet: $GATEWAY_CONFIG (create it 0600 before apply)"
}

at_owner() {
  note "current AT port owner check:"
  "$PYTHON" "$HERE/real_preflight.py" "$AT_BY_ID" || {
    rc=$?; [ "$rc" -eq 4 ] && note "port is locked by the existing bridge (expected)" || fail "AT port preflight failed with rc=$rc"
  }
}

sip_listeners() {
  note "SIP listeners now: $(ss -lun 2>/dev/null | grep -E ':506[0-9]' | tr '\n' ' ' || true)"
  note "gateway status listeners: $(ss -ltn 2>/dev/null | grep -E ':889[0-9]' | tr '\n' ' ' || true)"
}

backup() {
  stamp=$(date -u +%Y%m%d-%H%M%SZ); dest=$BACKUP_ROOT/$stamp
  install -d -m 700 "$dest"
  cp -p "$BRIDGE_UNIT" "$APP_UNIT" "$dest/" 2>/dev/null || fail "cannot copy unit files"
  cp -p /opt/smsatbox/smsatbox-serial-bridge.py "$dest/" 2>/dev/null || fail "cannot copy bridge script"
  if [ -f "$DB" ]; then
    if command -v sqlite3 >/dev/null 2>&1; then sqlite3 "$DB" ".backup '$dest/smsatbox.db'" || fail "sqlite backup failed"; else cp -p "$DB" "$dest/smsatbox.db" || fail "cannot copy database"; fi
  fi
  [ -f "$GATEWAY_CONFIG" ] && cp -p "$GATEWAY_CONFIG" "$dest/gateway.json"
  # The secret value is never printed; only its presence and permissions.
  if [ -f "$SECRET" ]; then note "secret file present, mode $(stat -c %a "$SECRET")"; else fail "secret file missing"; fi
  ( cd "$dest" && sha256sum ./* > SHA256SUMS && chmod 600 SHA256SUMS )
  note "backup written to $dest"
  if ! ( cd "$dest" && sha256sum -c SHA256SUMS >/dev/null ); then fail "backup verification failed"; fi
  for f in smsatbox-serial-bridge.py smsatbox.db; do
    [ -s "$dest/$f" ] || fail "backup file $f is empty"
  done
  note "restore procedure: systemctl stop smsatbox smsatbox-bridge; cp $dest/smsatbox-serial-bridge.py /opt/smsatbox/;"
  note "  cp $dest/$(basename "$BRIDGE_UNIT") $(basename "$APP_UNIT") /etc/systemd/system/; systemctl daemon-reload;"
  note "  restore $dest/smsatbox.db over $DB only after stopping both services; systemctl start smsatbox-bridge smsatbox"
  RESTORE_DIR=$dest
}

check() {
  echo "== window prechecks (read-only) =="
  power_state; modem_present; service_state; at_owner; sip_listeners
  echo "== call policy =="
  note "authorized destination (one shot, must be given with --number at apply): ${number:-none}"
  note "maximum window minutes: $minutes"
  note "manual hangup plan: if the gateway is unreachable, hang up from the iPhone;"
  note "  if USB drops, the cellular call may continue until the network or the carrier ends it;"
  note "  never assume the broker released the call after a USB loss."
  echo "== backup =="
  backup
  if [ "$blockers" -gt 0 ]; then echo "not ready: $blockers blocker(s)"; return 1; fi
  echo "ready: prechecks and backup passed; no AT was sent and no service changed"
}

apply() {
  # A previous real call outlived a failed SIP request and needed manual
  # hangup. Keep this manual: an operator watches the window and the line.
  require_root
  [ -n "$number" ] || { echo "--number is required for apply" >&2; exit 2; }
  [ "$understand" -eq 1 ] || { echo "--i-understand-usb-loss is required: a USB drop can leave hangup and audio restoration unconfirmed" >&2; exit 2; }
  [ "$confirm" -eq 1 ] || { echo "--confirm-handoff is required: the SMS bridge will stop and SMS will be unavailable during the window" >&2; exit 2; }
  check || { echo "prechecks failed; nothing was stopped" >&2; exit 1; }
  [ -f "$GATEWAY_CONFIG" ] || { echo "gateway config missing: $GATEWAY_CONFIG" >&2; exit 1; }
  command -v "$GO" >/dev/null 2>&1 || { echo "go tool missing: $GO" >&2; exit 1; }
  binary=$(mktemp -t usb4g-gateway.XXXXXX)
  CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 "$GO" build -C "$HERE" -o "$binary" ./cmd/gateway

  echo "stopping SMS services (bridge releases the AT lock)"; systemctl stop smsatbox.service smsatbox-bridge.service
  restore() {
    rc=$?
    echo "restoring SMS services"
    [ -n "${gateway_pid:-}" ] && kill -INT "$gateway_pid" 2>/dev/null || true
    [ -n "${broker_pid:-}" ] && kill -TERM "$broker_pid" 2>/dev/null || true
    sleep 2
    [ -n "${gateway_pid:-}" ] && kill -KILL "$gateway_pid" 2>/dev/null || true
    [ -n "${broker_pid:-}" ] && kill -KILL "$broker_pid" 2>/dev/null || true
    systemctl start smsatbox-bridge.service smsatbox.service
    sleep 3
    for u in smsatbox-bridge.service smsatbox.service; do
      st=$(systemctl is-active "$u" 2>/dev/null || true)
      echo "  $u: $st"; [ "$st" = active ] || echo "WARNING: $u is not active; verify manually" >&2
    done
    [ -n "${binary:-}" ] && rm -f "$binary"
    echo "restore complete (rc=$rc); verify live SMS separately with explicit authorization"
  }
  trap restore EXIT INT TERM

  echo "starting isolated AT broker on the real device"
  "$PYTHON" -u "$HERE/atbroker.py" --real-device "$AT_BY_ID" --socket "$BROKER_SOCKET" \
    --authorized-test-number "$number" --acknowledge-real-device &
  broker_pid=$!
  sleep 2
  kill -0 "$broker_pid" 2>/dev/null || { echo "broker did not stay running" >&2; exit 1; }
  "$GO" build -C "$HERE" -o /dev/null ./cmd/brokercheck >/dev/null 2>&1 || true
  echo "starting gateway (real-modem mode, one call to $number)"
  "$binary" -config "$GATEWAY_CONFIG" -mode real-modem -allow-real-dial -oneshot-number "$number" &
  gateway_pid=$!
  if [ -n "$run_cmd" ]; then
    # A driven window (for example the wake-call script) runs its own client
    # instead of waiting, then the trap restores the services.
    port=$("$PYTHON" -c 'import json,sys;print(json.load(open(sys.argv[1]))["sip"]["port"])' "$GATEWAY_CONFIG")
    for _ in $(seq 1 30); do
      ss -lun 2>/dev/null | grep -q ":$port" && break
      sleep .5
    done
    ss -lun 2>/dev/null | grep -q ":$port" || { echo "gateway never listened on $port" >&2; exit 1; }
    echo "window open; running the requested client"
    echo "automated client execution disabled" >&2
    exit 1
    exit 0
  fi
  echo "window open for $minutes minutes; place the call from the LAN softphone."
  wait_window "$((minutes * 60))"
}

case $mode in
  check) check ;;
  apply) apply ;;
esac
