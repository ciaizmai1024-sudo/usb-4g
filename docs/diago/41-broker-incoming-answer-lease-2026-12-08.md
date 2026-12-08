# Broker-owned incoming answer lease (2026-12-08)

## Implemented

- `call.answer` accepts only the current 32-character broker event ID in the `ringing` state. It requires the broker's existing same-UID Unix IPC and refuses a conflicting/uncertain call state.
- Before sending `ATA`, the broker requires exactly one `CLCC` record for the incoming direction in ringing state, then rechecks the same event at the serial write boundary. After `ATA`, a second `CLCC` must show the same call index and hashed identity tag, incoming direction, active state, and no multiparty/mode flags. Raw subscriber identifiers are not returned; call records are normalized before IPC replies.
- A successful answer creates a random lease tied to the broker process/device generation and the IPC owner. The Go `BrokerClient.AnswerIncoming` validates the lease and active incoming `CLCC`; `brokerCell.AnswerIncoming` verifies generation and retains the lease. Uncertain answers lock the controller rather than permitting blind retry.
- `call.status` can report a matching remote-end event. Lease-owning `call.hangup` reconciles an already-ended inbound call with `CLCC`, then release still requires a later idle confirmation. The same lease lifecycle is tested for broker-issued hangup.
- Follow-up: `call.reject` binds the same ringing event, verifies incoming CLCC before `CHUP`, ignores a `NO CARRIER` URC until the command's `OK`, then requires an empty CLCC and matching ended event. Go client/controller and PTY tests cover this explicit reject path.
- Added tests for stale event IDs, non-ringing/wrong-direction `CLCC`, ATA uncertainty, event identity, remote end, lease ownership, and release. A Go binary loopback drives a PTY modem to exercise the Python broker and Go client/controller together.

## Validation and limits

Evidence is simulation/PTY only. `python3 -m unittest -q test_atbroker` passed 193 tests (including new answer, remote-end, and failure cases); targeted Go tests passed, including the Go/Python broker PTY loopback. This does not show hardware behavior.

At this broker increment the SIP gateway did not yet poll incoming events. The later PTY/loopback route is documented in `docs/diago/43-sip-incoming-loopback-2026-12-08.md`; it does not establish hardware behavior. NAT/forking are not implemented, and real-modem ATA/CHUP actions require the separate `-allow-real-incoming` opt-in. No live call was placed or answered.
