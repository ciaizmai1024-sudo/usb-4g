# SIP incoming route loopback (2026-12-08)

## Implemented

- The gateway now polls the broker's read-only `call.incoming` snapshot and deduplicates by event ID. It serializes incoming work against outbound calls on the same line.
- `sip.incoming_user` selects the configured SIP account (defaults to the primary account); `call.incoming_ring_timeout_seconds` bounds the SIP ringing wait (default 20 s, allowed 5–60 s).
- It routes to the first active Contact that passes strict target policy: literal IP in configured LAN CIDRs, `sip` over UDP, no userinfo password, no URI request headers, and no routing-override URI parameters. DNS contacts, public addresses, TCP, SIPS, and `maddr`-style overrides are refused. Registrar remains in-memory; there is no NAT rewriting or parallel/forked ringing.
- If no permitted contact exists or the SIP INVITE fails/times out, the gateway uses broker `call.reject`. A read-only event watcher cancels SIP routing if the cellular caller ends or the event generation changes. If the SIP leg disappears before cellular answer, the gateway rejects the still-current event. It sends `ATA` only after the SIP UAS has accepted the INVITE. The broker-owned lease is then used for media-end monitoring, hangup, and idle confirmation.
- Media is bounded by `call.max_duration_seconds`; a SIP BYE cancels the bridge, and a cellular remote-end is monitored through lease-bound CLCC status. On real-modem mode, answer/reject actions remain disabled unless the operator explicitly supplies `-allow-real-incoming` at startup. This flag is separate from outbound dialing authorization.

## Evidence and limits

`TestGatewayBinaryWithPTYBroker` starts the actual gateway binary, registers a local Digest-authenticated SIP UAS, injects a fake incoming modem event, observes the SIP INVITE and ATA ordering, then sends BYE and verifies CHUP cleanup. This is a local SIP/PTY simulation only. The Go module tests/vet and Python broker regressions passed; no hardware incoming call, SMS, or real modem action was performed.

Only the first permitted Contact is attempted; if it does not answer, later registered Contacts do not ring. Contact NAT/`received` routing, parallel forking, push wakeup, persistence, TLS/SRTP, and remote-LAN interoperability are not implemented. Do not claim real incoming-call or full-duplex acceptance.
