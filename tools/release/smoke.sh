#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C
version=${1:?version required}
cd "${2:?artifact path required}"
sha256sum --strict --check SHA256SUMS
actual=$(./usb4g-linux-amd64 version)
[[ $actual == "usb4g $version" ]]
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
for row in 'amd64 amd64 X86-64' 'arm64 arm64 AArch64' 'armv7 armhf ARM'; do
    read -r target debarch machine <<<"$row"
    binary="usb4g-linux-$target"
    readelf -h "$binary" | grep -F "Machine:" | grep -F "$machine"
    ! readelf -l "$binary" | grep -q INTERP || { echo "$binary is dynamic"; exit 1; }
    packages=(*"_${debarch}.deb")
    [[ ${#packages[@]} == 1 && $(dpkg-deb -f "${packages[0]}" Architecture) == "$debarch" ]]
    dpkg-deb -x "${packages[0]}" "$tmp/$debarch"
    cmp "$binary" "$tmp/$debarch/usr/lib/usb4g/usb4g"
    test -x "$tmp/$debarch/usr/bin/usb4g-update"
    test -f "$tmp/$debarch/lib/systemd/system/usb4g-gateway.service"
    test ! -e "$tmp/$debarch/etc/usb4g/gateway.json"
    tar -xOzf "$binary.tar.gz" ./usb4g >"$tmp/$target.bin"
    cmp "$binary" "$tmp/$target.bin"
done
go version -m usb4g-linux-armv7 | grep -Eq 'GOARM=7,hardfloat$'
tar -tzf usb4g-source.tar.gz >"$tmp/source-list"
grep -q "/go.work$" "$tmp/source-list"
