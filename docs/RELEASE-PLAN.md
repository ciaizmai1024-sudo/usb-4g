# Release and device update plan

Baseline c371983 (refactor/go-core): CI already tests isolated Go
modules and compiles multiple architectures. There is no artifact
publication or device upgrade contract. The release uses the unified
Go CLI; the existing AT broker/SMS services and tty policy are not
replaced by this packaging change.

1. Build CGO-free Linux amd64, arm64, arm/v7 with the isolated Go
   dependency graph. Generate standalone binaries, tarballs, Debian
   packages, SHA-256, build metadata and Git-derived notes.
2. Attach development artifacts to Actions. Reuse the full CI gate for
   tags. Beta is a prerelease, Stable is a draft requiring the owner to
   explicitly publish from GitHub. No PAT in scripts.
3. Keep the packaged binary as fallback. The opt-in updater stages
   one verified binary, restarts only the gateway, verifies health
   over loopback and restores the previous binary if checks fail.
   Preserve /etc, Debian ownership, broker and SMS files. Do not
   schedule upgrades.
4. Validate packaging and rollback on disposable runners; actual
   release publication and authorized Pi acceptance are separate.
   Future OpenWrt packaging and procd service control are separate
   from the artifact selection and update transaction.
