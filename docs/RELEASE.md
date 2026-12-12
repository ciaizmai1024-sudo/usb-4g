# Build, release and update

## Artifacts and channels

- Development: PRs and `dot/feature-*` pushes attach a 14-day Actions
  artifact. No tag, no public Release and no device update.
- Beta: after review, the repository owner tags a commit already on
  `refactor/go-core` as `vX.Y.Z-beta.N`. Release requires successful CI.
  It is published as a prerelease, never Latest. The updater's beta
  channel opts into beta releases and also accepts newer stable releases.
- Stable: after review, the owner tags `vX.Y.Z` on that same reviewed branch.
  Actions uploads a **draft**; the owner must review the CI result, notes,
  hashes, and license/source material and click **Publish release**.
  A draft is not returned to public update clients. Tag creation and
  publication are separate approvals. Do not move existing tags.

Linux AMD64 / ARM64 / ARMv7 hard-float (Debian amd64 / arm64 / armhf)
each receive a static raw Go binary, a tar.gz and a deb. Each release
also has `SHA256SUMS`, `version.json`, Git-derived `CHANGELOG.md`, and a
corresponding project source archive; dependency versions are locked in
`go.mod` and `go.sum`. Review [third-party notices](../THIRD-PARTY.md)
and supply any additional corresponding source required by the licenses
before approving a public release. Publishing uses the Actions job's
`GITHUB_TOKEN` with `contents: write`; branch/PR builds are read-only.
A repository policy can still deny this permission; verify before rollout.
Do not upload with a personal token copied into a command or workflow.

Run `tools/release/build.sh v0.0.0-dev.1234567 dist` and
`tools/release/smoke.sh v0.0.0-dev.1234567 dist` on Linux AMD64 with
Go 1.27.4, Bash, GNU tar, gzip, binutils and dpkg-deb. Use an empty output
directory. On a Pi, install a prebuilt package; no Go toolchain is needed.

## First install and online update

These are **operator instructions** for a separately approved install
or maintenance window. The deb does not create or replace a config,
enable/start a service, modify the SIP listener, claim an AT port or
replace the Python broker. It installs a new service unit; verify there
is no existing competing gateway. Create/retain the owner's
`/etc/usb4g/gateway.json` (0600), retain existing broker permissions and
owner boundaries, and configure `status_listen` on
`127.0.0.1:8898`. Enable/start the packaged service only once the
existing config and broker are ready. The tar and raw binaries are
manual deployment formats; the packaged launcher/service is the
supported OTA layout.

```sh
usb4g-update check
# After approval, an idle maintenance window, and verifying the exact
# version from check (example only):
sudo usb4g-update apply --version v1.2.3 --maintenance-confirmed
```

`check` is read-only. Add `--channel beta` to both commands to opt in;
use `--status-port` for a different loopback-only port. The updater
checks the local executable version, refuses same-version/downgrades,
checks the release's HTTPS origin, SHA-256/ELF architecture/embedded
version, and stages a single binary using bounded memory and disk.
SHA-256 verifies the downloaded bytes; it is not independent signing
against compromise of the upstream GitHub account.

The updater only restarts `usb4g-gateway.service`, checks systemd,
confirms its MainPID runs the expected binary, checks three consecutive
healthy loopback status responses, and restores the
previous binary on restart/health failure. This checks service startup,
not VoLTE or call quality. The operator must stop traffic and confirm
no active calls before applying; there is no unattended update timer.
Configuration, credentials, broker and SMS files stay untouched.
Updated runtime lives in `/var/lib/usb4g/gateway`; without it the
launcher uses the dpkg-owned binary. Upgrading the deb itself does not
replace an active OTA override; manage that deliberately. A hard
power loss/process kill mid-transaction is not covered by automatic
rollback. For supervisory integration, the updater isolates restart
and health in its systemd adapter; OpenWrt/procd and target validation
are future work.
