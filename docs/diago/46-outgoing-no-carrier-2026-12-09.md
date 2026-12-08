# Outgoing remote release and audio telemetry — 2026-12-09

## Audio inspection

No audio recording was created. The gateway stores only RTP/bridge counts and PCM peak/silence counters; it does not retain speech.

The logs for the user's test window contained two media-bridge sessions:

- In the first, modem capture peaked at 19049 and SIP injection peaked at 7642. The bridge also reported nonzero packets in both directions (`bridge_in=446`, `bridge_out=501`). This is evidence that non-silent samples traversed both directions at some point. It does not establish that the speech was intelligible.
- In the second, SIP injection peaked at 13259, while modem capture peaked at 7 with 499 silent frames. That session had no measurable modem-to-SIP audio during the observed window.

These peak values are diagnostic indicators, not a substitute for listening to a recording. No post-fix hardware call has been placed.

## Failure and fix

The second session ended with modem `NO CARRIER` after an outgoing call had been confirmed by CLCC and bound to a broker lease. The broker treated that owned remote release as an orphan final, exited, and the gateway stopped (`Restart=no`). A later read-only `AT+CLCC` check returned an empty list.

The broker now treats `NO CARRIER` as a remote-end hint only when an outgoing lease and CLCC call index already identify the owned call. The gateway then polls CLCC under the same lease and generation. An empty CLCC marks the call ended; the gateway stops media and asks the broker to confirm idle without sending `AT+CHUP` to an already-ended remote leg. Any mismatched/nonempty state remains fail-closed. The call-duration watchdog, lease ownership, and idle confirmation remain unchanged.

## Validation / limits

- Added PTY broker coverage for the owned outgoing `NO CARRIER` → empty CLCC → lease release sequence.
- Added Go coverage that accepts only lease-bound, generation-checked empty CLCC as a confirmed outgoing remote end; ambiguous empty status locks the controller.
- Go and Python unit tests pass.
- This is simulation/PTY evidence. Hardware call behavior after this fix is unverified; no call was placed during this change.
- The updated broker and gateway were installed at 00:56 CST. `usb4g-gateway.service` is active, firmware verification matched, and SIP is listening on `172.22.22.131:5060/UDP`; startup made no call. `Restart=no` remains in place to avoid an unbounded restart storm.
