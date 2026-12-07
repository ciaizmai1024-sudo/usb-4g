#!/usr/bin/env bash
# One scheduled wake call: opens an AT maintenance window, then lets the gateway
# re-dial the same authorized destination until the call is answered.
#
#   wake_call.sh                 uses /etc/usb4g/wake.json (authorized number)
#
# SMS is unavailable for the duration of the window; the window script always
# restores smsatbox and the bridge afterwards. Creating /etc/usb4g/wake.disabled
# suppresses the call (for example while travelling) without removing the timer.
set -euo pipefail

# Development sketch only. A failed/uncertain call must never be retried and
# this prototype does not yet prove answer, lease-bound release or recovery.
# Do not arm a timer or hand off the production AT port with this script.
echo "wake call disabled: unattended dialing and safe retry are not implemented" >&2
exit 1

HERE=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
LAB=/root/ml307a-volte-lab
CONFIG=${WAKE_CONFIG:-/etc/usb4g/wake.json}
SECRET=${SIP_SECRET:-/etc/usb4g/sip-secret}
GO=${GO:-/root/ml307a-volte-lab/tools/go/bin/go}
PYTHON=${PYTHON:-python3}
BIND=${SIP_BIND:-172.20.10.2}
SIPDIAL=/run/usb4g-sipdial

if [ -e /etc/usb4g/wake.disabled ]; then
  echo "wake call suppressed: /etc/usb4g/wake.disabled exists"
  exit 0
fi
[ -f "$CONFIG" ] || { echo "wake config missing: $CONFIG" >&2; exit 1; }

# The destination comes from the config, so the window authorization and the
# gateway policy can never disagree.
NUMBER=$("$PYTHON" - "$CONFIG" <<'PY'
import json,sys,re
c=json.load(open(sys.argv[1]))
n=c.get('call',{}).get('authorized_number','')
if not re.fullmatch(r'\+?[0-9]{3,15}',n): raise SystemExit('wake config has no usable call.authorized_number')
print(n)
PY
)
# The gateway's per-attempt limit is the ring timeout: the cellular call keeps
# alerting until the user picks up or that limit is reached.
RING=$("$PYTHON" -c 'import json,sys;c=json.load(open(sys.argv[1]))["call"];print(c.get("max_duration_seconds",60))' "$CONFIG")
SECONDS_TOTAL=$("$PYTHON" -c 'import json,sys;c=json.load(open(sys.argv[1]))["call"];print(c.get("max_attempts",1)*(c.get("max_duration_seconds",60)+c.get("retry_gap_seconds",20)))' "$CONFIG")
TOTAL=$(( SECONDS_TOTAL / 60 + 4 ))
[ "$TOTAL" -le 20 ] || TOTAL=20

CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 "$GO" build -C "$HERE" -o "$SIPDIAL" ./cmd/sipdial
chmod 700 "$SIPDIAL"

echo "wake call: $NUMBER, ringing budget per attempt ${RING}s, window ${TOTAL} min"
exec bash "$HERE/real_call_window.sh" apply \
  --number "$NUMBER" --minutes "$TOTAL" --config "$CONFIG" \
  --i-understand-usb-loss --confirm-handoff \
  --run "$SIPDIAL -bind $BIND -addr $BIND:5060 -user iphone -password-file $SECRET -to $NUMBER -seconds 60 -wait-seconds $((TOTAL * 60))"
