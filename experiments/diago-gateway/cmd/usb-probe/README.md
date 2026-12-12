# Linux USBFS ML307A probe (experimental)

An isolated discovery and AT probe; **not** connected to the gateway, broker,
serial transport, SMS or diagnostic audio. It never claims interfaces 0, 1 or 4,
never detaches drivers, and sends only the literal `AT\r` on interface 2 or 3.
Interface 4 is only a diagnostic interface; its audio capabilities are not
established by this tool. No vendor SDK has been audited in this work.

## Build

```sh
cd experiments/diago-gateway
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -o usb-probe-linux-arm64 ./cmd/usb-probe
GOWORK=off go test -race ./internal/usbfsprobe
```

## ImmortalWrt (maintenance window)

The USBFS node generally requires root. First stop/coordinate any AT owners;
USB node `flock` only coordinates other users of the **same lock**, not tty
clients, other USB interfaces, other apps or ModemManager. Do not use during a
call, SMS, data setup or a firmware operation. The tool never unbinds a driver.
No RNDIS interface is claimed. Descriptors only:

```sh
scp usb-probe-linux-arm64 root@172.22.22.1:/tmp/usb-probe-linux-arm64
ssh root@172.22.22.1 'chmod 700 /tmp/usb-probe-linux-arm64; /tmp/usb-probe-linux-arm64'
ssh root@172.22.22.1 '/tmp/usb-probe-linux-arm64 -at 2 -timeout 5s'
# Only if interface 2 failed and it is safe to try:
ssh root@172.22.22.1 '/tmp/usb-probe-linux-arm64 -at 3 -timeout 5s'
```

`-wait 30s` polls sysfs for a device after a disconnect. Each invocation
opens a fresh device; it does **not** resume interrupted operations or silently
resend `AT`. If multiple devices match, select exactly one with `-topology`.
USB bulk writes are not retried: a timed-out write has an uncertain outcome.
A hot-unplug closes the in-flight session; rerun after re-enumeration. Partial
or erroneous USB reads/writes and claims return errors; cancellation latency is
bounded by the 100ms synchronous USBFS read timeout. Output includes raw AT
response and hex, which may include unsolicited modem messages; handle logs as
sensitive. Device/interface identity is checked but physical hot-swap between
discovery and open cannot be eliminated without a stable serial number.

## Test evidence (2026-12-13)

* ImmortalWrt 6.18.60 aarch64, USB VID/PID 2ecc:3012, discovered `1-1` and
  `/dev/bus/usb/001/003`. Sysfs descriptors match the advertised AT endpoints.
* Interface 2 was claimed and released. One `AT\r` returned `\r\nOK\r\n`
  (`0d0a4f4b0d0a`). No interface 3 probe was needed.
* No option/usbserial kernel interface drivers were present on the router.
* Simulated sysfs disconnect/re-enumeration and USBFS ioctl tests passed; a
  **physical unplug/replug has not been tested**.
* Ubuntu production tty/broker code is unchanged. This is not an end-to-end
  validation of audio, SIP, SMS, live reattach, or concurrent modem ownership.
