# Diago migration experiment — not a phone gateway

This is an isolated Go module pinned to **Diago v0.42.2**, with checksums in `go.sum`. It exports compile-tested contracts and PCMU helpers only. It contains **no executable, listener, SIP registrar, dialer, modem/AT/USB implementation or live audio bridge**. It does not replace `../sip-gateway` and cannot place/answer calls. Do not expose it to a network or install it as a service.

- `ModemAudio` documents the measured format and forces explicit selection between capture channels; there is no implementation.
- `NewNegotiatedPCMU` uses the v0.42.2 returned `*diago.DialogMedia`; `AudioReader/AudioWriter` carry **encoded audio**, not PCM. The small fixed-frame codec functions use Diago's G.711 conversion API. They are **not** a real-time audio pipeline.
- 16 kHz capture is two planar channels in native diagnostic records, rearranged by the upstream extractor into interleaved stereo s16le frames; uplink is mono 4 kHz s16le. The audible direction of capture channels has not been independently mapped.
- The existing SMS bridge remains the only owner of the modem AT port. The separate AT scheduler is a simulation, not an IPC broker. `AT+CMGS` without final `OK` makes cross-transaction synchronization unresolved.

```sh
export CGO_ENABLED=0
GOMAXPROCS=1 go test -p 1 ./...
```

Minimum Go version in Diago's tagged module and its selected dependencies is 1.24.0; tested here with Go 1.27.4. Building the dependency graph can take many minutes on a Pi 3B. See `../../docs/diago/` for audit, staged plan and measured results. Do not confuse a compiler/unit-test pass with LAN, cellular, Internet, TLS/SRTP, DTMF or full-duplex acceptance.
