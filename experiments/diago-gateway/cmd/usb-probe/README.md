# Linux USBFS ML307A probe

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

See [the Phase 1 runbook](../../../../docs/usbfs-integration.md) for upload,
preflight, expected output and log handling. Do not interrupt an existing AT
owner to run this tool. No RNDIS interface is claimed and no driver is unbound.

`-at=2 -wait=30s` waits for initial discovery and runs one probe. With `-at=2
-watch`, each successful probe releases the interface before waiting for
physical removal/re-enumeration; on reacquisition only one new `AT` is sent.
The watch and one-shot wait flags are mutually exclusive. Select the desired
physical port with `-topology=1-1`. Watch mode does not dump raw URCs; legacy
one-shot output includes raw response and hex and must be treated as sensitive.
An uncertain OUT result is never retried on the same session.

## Historical test evidence (2026-12-13; before Phase 1 changes)

* ImmortalWrt 6.18.60 aarch64, USB VID/PID 2ecc:3012, discovered `1-1` and
  `/dev/bus/usb/001/003`. Sysfs descriptors match the advertised AT endpoints.
* Interface 2 was claimed and released. One `AT\r` returned `\r\nOK\r\n`
  (`0d0a4f4b0d0a`). No interface 3 probe was needed.
* No option/usbserial kernel interface drivers were present on the router.
* Simulated sysfs disconnect/re-enumeration and USBFS ioctl tests passed; a
  **physical unplug/replug has not been tested**.
* Ubuntu production tty/broker code is unchanged. This is not an end-to-end
  validation of audio, SIP, SMS, live reattach, or concurrent modem ownership.
