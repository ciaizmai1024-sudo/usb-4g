# Diago migration experiment — not a phone gateway

This is an isolated Go module pinned to **Diago v0.42.2**, with checksums in `go.sum`. It contains an **untested-on-hardware** adapter for the firmware-specific upstream diagnostic audio implementation, plus a fake-tested PCMU bridge. It has no SIP registrar, dialer, call integration or production AT broker and cannot place/answer calls. `atbroker.py` only accepts a fake PTY. It does not replace `../sip-gateway`; do not expose or install it as a service.

- `ModemAudio` documents the measured format; `OpenVerifiedAudio` wraps AGPL-licensed upstream code and can write runtime RAM. No real gateway calls it; the adapter has not been tested on hardware. Never run it on unstable equipment.
- `NewNegotiatedPCMU` uses the v0.42.2 returned `*diago.DialogMedia`; `AudioReader/AudioWriter` carry **encoded audio**, not PCM. The small fixed-frame codec functions use Diago's G.711 conversion API. They are **not** a real-time audio pipeline.
- 16 kHz capture is two planar channels in native diagnostic records, rearranged by the upstream extractor into interleaved stereo s16le frames; uplink is mono 4 kHz s16le. The audible direction of capture channels has not been independently mapped.
- The existing SMS bridge remains the only owner of the modem AT port. The new Python IPC experiment is restricted to fake PTYs, not a production broker. Optional fake-PTY-only one-shot dialing exercises the full loopback path and does not access hardware. `AT+CMGS` without final `OK` makes cross-transaction synchronization unresolved; see `../../docs/diago/09-pty-end-to-end.md`.

```sh
export CGO_ENABLED=0
GOMAXPROCS=1 go test -p 1 ./...
```

Minimum Go version in Diago's tagged module and its selected dependencies is 1.24.0; tested here with Go 1.27.4. Building the dependency graph can take many minutes on a Pi 3B. See `../../docs/diago/` for audit, staged plan and measured results. Do not confuse a compiler/unit-test pass with LAN, cellular, Internet, TLS/SRTP, DTMF or full-duplex acceptance.
