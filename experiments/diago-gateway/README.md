# Diago migration experiment — LAN gateway, not yet a working phone gateway

This isolated Go module is pinned to **Diago v0.42.2** (checksums in `go.sum`).
`cmd/usb4g` is the unified Go CLI (`gateway`, read-only `scan`, offline `sms-pdu`, `version`); `cmd/gateway` remains a compatibility entry point for the **runnable** LAN gateway with three modes (`echo`, `mock-modem`, `real-modem`). `cmd/brokercheck` is a read-only broker status probe. Loopback tests join real Diago
SIP/RTP, the digest boundary, the coordinator, the AT broker and an audio
bridge. **One bounded real `10010` call has been dialled through this code
(2026-12-08 window): the line was verified idle afterwards, but the cellular
to SIP direction carried media while the SIP to cellular direction starved, so
real-time full duplex is still unproven.** It
does not replace `../sip-gateway`; do not install it as a service or expose it
to a WAN.

- `ModemAudio` documents the measured format; `OpenVerifiedAudio` wraps
  AGPL-licensed upstream code and can write runtime RAM. The adapter has not
  been exercised on hardware by this gateway. USB loss may leave restoration
  unconfirmed.
- `NewNegotiatedPCMU` uses the v0.42.2 returned `*diago.DialogMedia`;
  `AudioReader/AudioWriter` carry **encoded audio**, not PCM. `AudioBridge`
  converts fixed PCM/PCMU frames; real-time hardware timing, jitter, full
  duplex and recovery are not validated.
- 16 kHz capture is two planar channels rearranged into interleaved stereo
  s16le; uplink is mono 4 kHz s16le. The audible direction of the capture
  channels is not mapped, so `audio.capture_channel` must be set explicitly.
- Go `internal/atbroker.Controller` is an un-deployed prototype. In-memory fake transport tests and a Linux OS PTY + Unix IPC roundtrip cover outgoing and event-bound incoming call flows; the PTY modem is simulated, not hardware. Incoming ATA/CHUP requires explicit `AllowIncomingActions`; no production CLI sets it. Linux owner-death/deadline cleanup has fake-transport coverage but no hardware validation; Python behavior parity remains pending. Production remains `atbroker.py`.
- Go `internal/sms` contains pure GSM-7, UTF-16BE, numeric address/SMSC, UDH concat and SMS-SUBMIT builder helpers. `usb4g sms-pdu` prints an offline PDU only; it does not send. The Go code does not parse incoming DELIVER/status reports, reassemble UDH, issue AT, or replace Python SMS. Its 16-bit concat header limits UCS-2 parts to 66 code units to stay within 140 TP-UD octets; Python currently splits at 67, a parity difference to resolve.
- `atbroker.py` fake mode accepts only a PTY. Opt-in **real device mode**
  (`--real-device --acknowledge-real-device`) takes the exclusive lock, refuses
  to run while another AT owner holds the port, re-checks device identity,
  exposes only read-only `at.query`, and issues a call lease bound to this
  broker start plus the device generation. It runs no SMS initialization and no
  SMS application protocol, so it is not yet a production replacement.
  `AT+CMGS` without a final `OK` stays unresolved.
- `real_preflight.py` is a read-only precheck (identity plus lock state); it
  sends no AT. `scripts/real_call_window.sh check` runs the read-only window
  prechecks and writes a verified backup; `apply` is the only mode that stops
  SMS services, and it always restores them.
- SIP registration uses Digest authentication and an in-memory Registrar
  supporting configured accounts, multiple Contacts, expiry, and CSeq checks.
  Incoming cellular events are polled; the gateway sends an INVITE to the first
  allowed literal-IP UDP Contact for `sip.incoming_user` (default: primary SIP
  account), answers the modem only after SIP accepts, and bridges media. Missing
  route or SIP timeout uses the broker's confirmed reject path. These paths have
  loopback/PTy evidence only; no hardware incoming call was tested. Real-modem
  answer/reject actions are disabled unless explicitly enabled with
  `-allow-real-incoming`. Bindings remain memory-only and NAT routing is not
  implemented. See `../../docs/diago/39-lan-sip-registrar-2026-12-08.md`,
  `../../docs/diago/41-broker-incoming-answer-lease-2026-12-08.md`, and
  `../../docs/diago/42-broker-incoming-reject-2026-12-08.md` and
  `../../docs/diago/43-sip-incoming-loopback-2026-12-08.md`.

```sh
# offline checks on this host (Pi 3B: expect several minutes)
export CGO_ENABLED=0 GOMAXPROCS=1
go test -p 1 ./...
python3 -m unittest test_atbroker test_real_preflight test_at_compatibility

# unified CLI and read-only inventory
go build -o usb4g ./cmd/usb4g
./usb4g help
./usb4g scan
./usb4g sms-pdu -number 10010 -text 'hello'       # offline only; never sends
# startup checks only, then serving (gateway subcommand)
./usb4g gateway -config /etc/usb4g/gateway.json -dry-run
./usb4g gateway -config /etc/usb4g/gateway.json            # echo or mock-modem
./usb4g gateway -config /etc/usb4g/gateway.json -mode real-modem \
  -allow-real-dial -oneshot-number 10010                  # outbound only
# Incoming ATA/CHUP in real-modem mode needs the separate -allow-real-incoming opt-in
```

Call policy has two modes. The default pins one destination
(`call.authorized_number`) and caps each answered call
(`call.max_duration_seconds`, 15..120). For a trusted LAN the open policy is
selected by leaving `call.authorized_number` empty (any dialable number, calls
may repeat) and setting `call.max_duration_seconds` to 0 (no gateway-side
timeout); the broker must then be started with `--allow-any-number`, and it
keeps a hard `--call-max-seconds` watchdog (1..7200) so a stuck gateway cannot
hold the line forever. Digest authentication, `sip.lan_cidrs`, the single-line
lock, pre-dial idle confirmation, leases, confirmed hangup and the disabled
automatic redial are unchanged. See
`../../docs/diago/44-open-destinations-unlimited-call-2026-12-08.md`.

Minimum Go version in Diago's tagged module and its selected dependencies is
1.24.0; tested here with Go 1.27.4 and cross-built for linux/arm v6/v7 and
linux/arm64. See `../../docs/STATUS-MATRIX.md` for what is real versus
simulated, and `../../docs/diago/33-gateway-command.md`,
`../../docs/diago/34-call-lease.md`. A compiler or unit-test pass is not
cellular, full-duplex, TLS/SRTP or DTMF acceptance.

## Speech file as test input

`cmd/sipdial` accepts `-wav` instead of `-tone`. Convert a short, synthetic
or consented clip locally:

```sh
ffmpeg -i input.wav -ar 8000 -ac 1 -c:a pcm_s16le test-speech.wav
```

Set `-wav test-speech.wav` and choose `-seconds` long enough for the clip.
The probe checks the WAV header before sending a SIP INVITE. It sends one
20 ms G.711 μ-law frame at a time, pads the final frame, then sends silence
until the call budget expires. It never opens a modem directly. Start with
the loopback echo gateway, not a real-modem gateway. A successful echo
does not prove cellular uplink or full duplex; any real call needs separate
authorization and an audible check on the receiving phone.
