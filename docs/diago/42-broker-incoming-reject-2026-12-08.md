# Broker incoming-call rejection (2026-12-08)

`call.reject` now consumes a still-ringing broker event ID and requires one incoming/ringing `CLCC` record before `AT+CHUP`. The broker ignores the expected `NO CARRIER` URC while waiting for the command's `OK`, then requires a second `CLCC` with no calls and the same event marked ended before reporting success. Missing/stale events do not issue AT; ambiguous command or confirmation outcomes fail closed.

The Go client validates an empty-call success result and generation; `brokerCell.RejectIncoming` also checks the snapshot generation and locks on uncertainty. Tests cover event binding, stale IDs, `NO CARRIER` plus final `OK`, post-reject idle confirmation, schema failure, and generation mismatch.

Validation at the broker increment: `python3 -m unittest -q test_atbroker` passed 193 tests; focused Go reject client/controller tests passed. No real modem, phone call, SIP INVITE, or SMS was used. The later SIP-to-Registrar loopback route is covered in `docs/diago/43-sip-incoming-loopback-2026-12-08.md`; live incoming-call behavior remains unverified.
