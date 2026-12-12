#!/bin/sh
# Build the tested lpac revision with the usb4g ML307A and secret-input patches.
set -eu
if [ "$#" -ne 1 ]; then
    echo "usage: sh tools/esim/build-lpac.sh /absolute/new/install-directory" >&2; exit 2
fi
case "$1" in /*) prefix=$1;; *) echo 'install directory must be absolute' >&2; exit 2;; esac
if [ -e "$prefix" ]; then echo 'install directory already exists; refusing to overwrite' >&2; exit 1; fi
scriptdir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
git clone https://github.com/estkme-group/lpac.git "$tmp/lpac"
git -C "$tmp/lpac" checkout --detach 2b8cfbcd2cd1c42e6ca05997706bd7eabbebaf4d
git -C "$tmp/lpac" apply --unidiff-zero --check "$scriptdir/lpac.patch"
git -C "$tmp/lpac" apply --unidiff-zero "$scriptdir/lpac.patch"
cmake -S "$tmp/lpac" -B "$tmp/build" -DBUILD_TESTING=OFF -DLPAC_WITH_APDU_PCSC=OFF -DLPAC_WITH_APDU_AT=ON -DCMAKE_BUILD_TYPE=Release -DCMAKE_INSTALL_PREFIX="$prefix"
cmake --build "$tmp/build" --parallel
cmake --install "$tmp/build"
printf '%s\n' '2b8cfbcd2cd1c42e6ca05997706bd7eabbebaf4d-usb4g-v1' > "$prefix/usb4g-lpac-version"
echo "Installed patched lpac in $prefix"
