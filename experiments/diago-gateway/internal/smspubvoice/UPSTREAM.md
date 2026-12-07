# Upstream provenance

Files in this directory are copied without modification from `internal/voice` at
https://github.com/fierywing/smspub commit `f917fa2e6b13a95a8a41e29eaa3cdf5894c78863`.
They are distributed under the upstream GNU AGPL-3.0 license, included in LICENSE.
The tests are upstream tests. No full smspub service, web application, USB reset
or SMS management code is copied. Importing/linking these files can entail
AGPL obligations; consult legal counsel before redistribution/network use.

The new gateway adapter using this package has NOT been exercised against
hardware. Upstream firmware checks do not guarantee safety. Opening Duplex
writes management handshakes and firmware-specific runtime audio RAM; cleanup
may fail if USB disconnects. Never run it on the current unstable device.
