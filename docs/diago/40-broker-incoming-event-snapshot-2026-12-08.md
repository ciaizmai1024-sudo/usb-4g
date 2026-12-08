# Broker incoming-call event snapshot (2026-12-08)

## Implemented

The Python AT broker now exposes read-only `call.incoming` over its same-UID Unix socket. It returns a validated snapshot with the broker generation and one state: `none`, `ringing`, `ended`, or `busy`. The snapshot is polling-based, not a push subscription or event history.

- `RING`, `+CRING: VOICE`, `+CCWA` and `+CLIP` create/update an in-memory event ID. A later `+CEND` / terminal call URC marks the pending event ended.
- Caller ID is returned only when `+CLIP` contains a strictly numeric 3–15 digit value (optional `+`); arbitrary/raw URC text is never included in the RPC result. The ended snapshot is discarded after 30 seconds. Neither Python nor Go logs the caller number.
- Go `BrokerClient.IncomingCall` rejects malformed state, ID, caller and generation values. The PTY tests exercise `RING → +CRING/+CLIP → +CEND`; Go tests validate the response schema and exercise a real Python-broker RPC smoke path.
- This increment performs no AT query/write in response to polling. URCs continue to be forwarded to the existing PTY application as before.

## Evidence and limits

The read-only snapshot increment was PTY-only. A later increment added a broker-owned `call.answer` transaction (see `docs/diago/41-broker-incoming-answer-lease-2026-12-08.md`), also tested only with PTYs. No physical modem, incoming answer, SMS, or real-call operation was performed.

The Go gateway still does **not** poll/act on incoming events or route them to SIP. Broker answer and reject APIs exist, but there is no SIP INVITE to a registered Contact or incoming media bridge. See `docs/diago/39-lan-sip-registrar-2026-12-08.md` for Registrar boundaries.

Next increment: connect broker incoming events to authenticated Registrar Contact routing and media handling, with bounded INVITE cancellation and cleanup. Do not run this against a live modem for validation without explicit authorization.
