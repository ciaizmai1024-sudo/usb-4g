# Upstream provenance

Files in this directory are copied from `internal/voice` at
https://github.com/fierywing/smspub commit `f917fa2e6b13a95a8a41e29eaa3cdf5894c78863`,
with local modifications in `pcm.go` (accepting 1600-byte half-length narrowband
IVR PCM records alongside 3200-byte wideband records) and `uplink.go` (silent
double-buffer zero-word reuse, idempotent `command=668` retries, and bounded
shutdown). They are distributed under the upstream GNU AGPL-3.0 license,
included in LICENSE. No full smspub service, web application, USB reset
or SMS management code is copied. Importing/linking these files can entail
AGPL obligations; consult legal counsel before redistribution/network use.

The new gateway adapter using this package has NOT been exercised against
hardware. Upstream firmware checks do not guarantee safety. Opening Duplex
writes management handshakes and firmware-specific runtime audio RAM; cleanup
may fail if USB disconnects. Never run it on the current unstable device.
