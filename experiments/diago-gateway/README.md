# Diago migration experiment — not a phone gateway

This is an isolated Go module pinned to **Diago v0.42.2**, with checksums in `go.sum`. It contains an **untested-on-hardware** adapter for the firmware-specific upstream diagnostic audio implementation, plus a fake-tested PCMU bridge. Real Diago SIP/RTP, a simulated cellular coordinator, and the PTY broker have been joined in loopback tests; there is no runnable SIP registrar, no real-modem controller process, and it cannot yet place or answer real calls. `atbroker.py` fake mode accepts only a PTY; real device mode is opt-in and incomplete. It does not replace `../sip-gateway`; do not expose or install it as a service.

- `ModemAudio` documents the measured format; `OpenVerifiedAudio` wraps AGPL-licensed upstream code and can write runtime RAM. No real gateway calls it; the adapter has not been tested on hardware. USB loss may leave restoration unconfirmed; the user has accepted the observed power risk for a bounded future test, not a production cutover.
- `NewNegotiatedPCMU` uses the v0.42.2 returned `*diago.DialogMedia`; `AudioReader/AudioWriter` carry **encoded audio**, not PCM. `AudioBridge` converts fixed PCM/PCMU frames and has fake-device tests, but real-time hardware timing, jitter, full duplex and recovery are not validated.
- 16 kHz capture is two planar channels in native diagnostic records, rearranged by the upstream extractor into interleaved stereo s16le frames; uplink is mono 4 kHz s16le. The audible direction of capture channels has not been independently mapped.
- The existing SMS bridge remains the only owner of the modem AT port. The Python IPC experiment now has a separate opt-in **real device mode** (`--real-device` plus `--acknowledge-real-device`) that takes an exclusive lock, re-checks device identity, and refuses to run while another AT owner holds the port. It performs no SMS initialization and no SMS application protocol, so it is still not a production replacement; see `../../docs/diago/32-real-mode-first-steps.md`. `AT+CMGS` without final `OK` keeps cross-transaction synchronization unresolved; see `../../docs/diago/22-late-response-and-cleanup.md`.
- `real_preflight.py` is a read-only hardware precheck: it prints the masked char device and USB topology tail, then reports whether the port lock is free or busy. It sends no AT and starts no broker.

```sh
export CGO_ENABLED=0
GOMAXPROCS=1 go test -p 1 ./...
```

Minimum Go version in Diago's tagged module and its selected dependencies is 1.24.0; tested here with Go 1.27.4. Building the dependency graph can take many minutes on a Pi 3B. See `../../docs/diago/` for audit, staged plan and measured results. Do not confuse a compiler/unit-test pass with LAN, cellular, Internet, TLS/SRTP, DTMF or full-duplex acceptance.
