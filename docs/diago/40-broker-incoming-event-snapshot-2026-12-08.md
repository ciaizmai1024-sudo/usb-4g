# Broker incoming-call event snapshot (2026-12-08)

## Implemented

The Python AT broker now exposes read-only `call.incoming` over its same-UID Unix socket. It returns a validated snapshot with the broker generation and one state: `none`, `ringing`, `ended`, or `busy`. The snapshot is polling-based, not a push subscription or event history.

- `RING`, `+CRING: VOICE`, `+CCWA` and `+CLIP` create/update an in-memory event ID. A later `+CEND` / terminal call URC marks the pending event ended.
- Caller ID is returned only when `+CLIP` contains a strictly numeric 3–15 digit value (optional `+`); arbitrary/raw URC text is never included in the RPC result. The ended snapshot is discarded after 30 seconds. Neither Python nor Go logs the caller number.
- Go `BrokerClient.IncomingCall` rejects malformed state, ID, caller and generation values. The PTY tests exercise `RING → +CRING/+CLIP → +CEND`; Go tests validate the response schema and exercise a real Python-broker RPC smoke path.
- This increment performs no AT query/write in response to polling. URCs continue to be forwarded to the existing PTY application as before.

## Evidence and limits

The read-only snapshot increment was PTY-only. A later increment added a broker-owned `call.answer` transaction (see `docs/diago/41-broker-incoming-answer-lease-2026-12-08.md`), also tested only with PTYs. No physical modem, incoming answer, SMS, or real-call operation was performed.

At this increment the Go gateway did not poll/act on incoming events. Later work connected the broker answer/reject controller to a LAN-only Registrar Contact and media bridge in PTY/loopback tests; see `docs/diago/43-sip-incoming-loopback-2026-12-08.md`. Hardware incoming calls, NAT routing, and parallel forking remain untested/unimplemented. See `docs/diago/39-lan-sip-registrar-2026-12-08.md` for Registrar boundaries. Do not run this against a live modem for validation without explicit authorization.
