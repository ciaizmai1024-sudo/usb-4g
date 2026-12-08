# LAN SIP Registrar increment (2026-12-08)

## Implemented

`experiments/diago-gateway` now has an authenticated, in-memory SIP registrar prototype:

- `REGISTER` is restricted to the configured LAN CIDRs and protected by the existing Digest challenge (`qop=auth`, nonce/source-IP binding and replay counter). Each account has its own private password file; the existing single `sip.user` / `sip.password_file` configuration remains compatible. The optional `sip.accounts` array supports up to 32 accounts.
- AORs are keyed by case-sensitive user and lower-cased host. The authenticated account, `From` and `To` users must agree.
- Stores up to eight Contacts per AOR, accepts multiple Contact values, honors Contact-level and request-level expiry, clamps expiry to 120 seconds, supports authenticated `Contact: *` unregistration, and rejects stale CSeq updates. Contact bindings expire in memory and are discarded on gateway restart.
- The loopback status endpoint exposes only an active binding count, not contact URIs or received addresses.
- `Contact` source address is retained internally for future routing/NAT work. It is not yet used to route calls.

## Evidence

- `GOWORK=off go test ./...` in `experiments/diago-gateway`: passes (see current test run in the working session).
- `cmd/gateway` loopback UDP integration test exercises unauthenticated challenge → Digest-authenticated multi-contact REGISTER → wildcard unregistration.
- Registrar unit tests cover multiple bindings, expiry/clamping, unregister, stale CSeq, atomic contact-limit failure and AOR normalization.
- Configuration tests cover multiple accounts, duplicate users and invalid account definitions.
- No hardware, modem, or real-call test was run for this increment.

## Explicitly not implemented

This is not yet end-to-end cellular incoming-call support. A later increment added a read-only polling snapshot (`call.incoming`) for normalized modem events; details are in `docs/diago/40-broker-incoming-event-snapshot-2026-12-08.md`. The broker still has no `call.answer` operation or incoming-call lease, and the gateway does not route the snapshot to a registered Contact. There is no proven path from `RING/CRING/CLIP` through `ATA`/cellular media to SIP INVITE. Do not interpret successful `REGISTER` as a working inbound route.

Also not implemented: durable registrar persistence, TLS/SIPS, public Internet exposure, complete NAT/Path/Outbound (RFC 5626) behavior, registration refresh scheduling in the gateway, or production account provisioning. The service remains LAN-only; SIP Digest and RTP are not encryption. Next, add broker-owned answer/reject and lease transitions, then test ownership, cancellation and media cleanup with PTY fixtures before considering hardware.
