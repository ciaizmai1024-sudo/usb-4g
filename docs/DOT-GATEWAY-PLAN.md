# SIP gateway development plan

Baseline reviewed: `refactor/go-core` at `c371983`. The default branch
retains the older SIP echo experiment. The current line uses Go/Diago for
SIP and media, with the Python production AT broker; the Go controller now
has fake/PTY coverage for incoming calls and watchdog cleanup, but is not
a production replacement. The newest experimental eUICC work is separate.

1. **Repeatable uplink probe:** Make the existing `cmd/sipdial` send a known
   speech file over the same paced G.711 PCMU path as live SIP audio. Validate
   WAV framing offline and keep the modem path and its policy unchanged.
2. **Real single-LAN call, with owner approval:** One foreground iPhone
   Contact; a test cellular caller; prove both parties can understand each
   other on the same call and each leg can hang up. Check that CLCC is idle
   and SMS service is back to its pre-test state. Test inbound and outbound
   separately. Non-zero RTP counts are not acceptance.
3. **Sustained audio and recovery:** Verify capture-channel mapping,
   cancellation, remote hangup and USB interruption. Add fake/PTY regressions
   first. The private diagnostic path writes modem runtime RAM and is not
   standard USB Audio; do not assume compatibility across firmware versions.
4. **Platform and remote use:** Preserve the isolated module graph and
   CGO-free Linux ARM64 builds. Test OpenWrt device discovery and `procd`
   separately. After LAN acceptance, tackle authenticated remote access and
   test iOS foreground and lock-screen wakeup separately. Do not expose the
   current LAN-only SIP/RTP listener to the Internet.

Use separate `dot/feature-*` branches and PRs for review, with test results.
No direct main/master changes, force pushes, branch/repository deletion or
security setting edits. Ask the owner before any real hardware access,
calling, firmware flashing or production changes. Keep secrets and actual
call recordings out of Git.

## First change: validation results

- Go 1.27.4: WAV parser/frame tests passed (invalid formats, truncation,
  odd ancillary chunk padding, partial final frame and silence).
- In a localhost-only Digest/SIP echo session, the compiled probe returned
  both distinguishable synthetic WAV sample regions followed by silence
  (7,360 received PCMU bytes). No AT port, cellular system or hardware used.
- `sipdial` and `usb4g` cross-built as static Linux ARM64 executables with
  CGO disabled. These were not run on ARM hardware.
- Full Diago suite is not green in this executor: Unix-socket tests report
  `socket: operation not permitted`. A failing kernel-peer test reproduces
  on the unchanged baseline. Let normal Linux CI validate those tests.
