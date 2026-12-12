#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
cd "$(git rev-parse --show-toplevel)"
version=${1:?usage: build.sh VERSION OUTPUT_DIR [amd64|arm64|armv7]}
out=${2:?output path required}
target=${3:-all}
[[ $version =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-beta\.(0|[1-9][0-9]*)|-dev\.[0-9a-f]{7,40})?$ ]] || { echo 'invalid version' >&2; exit 2; }
mkdir -p "$out"
out=$(realpath "$out")
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
commit=$(git rev-parse HEAD)
export SOURCE_DATE_EPOCH=$(git show -s --format=%ct HEAD)
debversion=${version#v}
debversion=${debversion/-/\~}
case "$version" in
    *-beta.*) channel=beta;;
    *-dev.*) channel=dev;;
    *) channel=stable;;
esac
build() {
    local label=$1 arch=$2 arm=$3 debarch=$4
    local name=usb4g-linux-$label pkg=$tmp/pkg bundle=$tmp/bundle
    rm -rf "$pkg" "$bundle"
    mkdir -p "$pkg/DEBIAN" "$pkg/usr/lib/usb4g" "$pkg/usr/bin" "$pkg/lib/systemd/system" "$bundle"
    (cd experiments/diago-gateway
     env GOOS=linux GOARCH="$arch" GOARM="$arm" GOWORK=off CGO_ENABLED=0 \
         go build -trimpath -mod=readonly -ldflags "-s -w -X main.releaseVersion=$version" \
         -o "$out/$name" ./cmd/usb4g)
    install -m755 "$out/$name" "$pkg/usr/lib/usb4g/usb4g"
    install -m755 deploy/release/launch "$pkg/usr/lib/usb4g/launch"
    install -m755 tools/release/update.py "$pkg/usr/bin/usb4g-update"
    install -m644 deploy/release/usb4g-gateway.service "$pkg/lib/systemd/system/"
    ln -s ../lib/usb4g/usb4g "$pkg/usr/bin/usb4g"
    cat >"$pkg/DEBIAN/control" <<CONTROL
Package: usb4g
Version: $debversion
Section: net
Priority: optional
Architecture: $debarch
Maintainer: usb-4g maintainers <ciaizmai1024-sudo@users.noreply.github.com>
Depends: python3 (>= 3.9), ca-certificates
Description: USB 4G SIP gateway and opt-in updater
 Installs the gateway but does not set up or start its services.
CONTROL
    install -Dm644 THIRD-PARTY.md "$pkg/usr/share/doc/usb4g/THIRD-PARTY.md"
    install -Dm644 docs/RELEASE.md "$pkg/usr/share/doc/usb4g/README.md"
    install -Dm644 experiments/diago-gateway/internal/smspubvoice/LICENSE "$pkg/usr/share/doc/usb4g/AGPL-3.0"
    dpkg-deb --root-owner-group --build "$pkg" "$out/usb4g_${debversion}_${debarch}.deb"
    install -m755 "$out/$name" "$bundle/usb4g"
    install -m755 tools/release/update.py "$bundle/usb4g-update"
    install -m644 docs/RELEASE.md "$bundle/README.md"
    install -m644 THIRD-PARTY.md "$bundle/THIRD-PARTY.md"
    install -m644 experiments/diago-gateway/internal/smspubvoice/LICENSE "$bundle/AGPL-3.0"
    tar --sort=name --mtime="@$SOURCE_DATE_EPOCH" --owner=0 --group=0 --numeric-owner \
        -C "$bundle" -cf - . | gzip -n >"$out/$name.tar.gz"
}
case "$target" in
    amd64) build amd64 amd64 '' amd64;;
    arm64) build arm64 arm64 '' arm64;;
    armv7) build armv7 arm 7,hardfloat armhf;;
    all) build amd64 amd64 '' amd64; build arm64 arm64 '' arm64; build armv7 arm 7,hardfloat armhf;;
    *) exit 2;;
esac
printf '{"version":"%s","commit":"%s","channel":"%s","go":"%s"}\n' \
    "$version" "$commit" "$channel" "$(go env GOVERSION)" >"$out/version.json"
if previous=$(git describe --tags --match 'v[0-9]*' --abbrev=0 HEAD^ 2>/dev/null); then
    range="$previous..HEAD"
else
    range=HEAD
fi
{ printf '# %s\n\n' "$version"; git log -50 --format='- %s (%h)' "$range"; } >"$out/CHANGELOG.md"
git archive --format=tar --prefix="usb4g-$version/" HEAD | gzip -n >"$out/usb4g-source.tar.gz"
(cd "$out"; sha256sum usb4g-linux-* usb4g_*.deb usb4g-source.tar.gz version.json CHANGELOG.md >SHA256SUMS)
