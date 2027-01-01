#!/bin/sh
# Makes a container image of MOS's own root file system for tests/run.sh:
#   tests/mos-image.sh ROOTFS [IMAGE]
# ROOTFS is the file "rootfs" (an xz-compressed cpio) from a MOS release image.
set -eu
[ $# -ge 1 ] || { echo "usage: $0 ROOTFS [IMAGE]" >&2; exit 2; }
# One step after the other: in a pipe the failure of an earlier one is lost.
# Gigabytes: not into /tmp, which is often in memory.
tmp=$(mktemp -d "${TMPDIR:-/var/tmp}/mos-image.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
xz -dc "$1" >"$tmp/rootfs.cpio"
bsdtar -cf "$tmp/rootfs.tar" @"$tmp/rootfs.cpio"
${DOCKER:-docker} import - "${2:-local/mos-rootfs}" <"$tmp/rootfs.tar"
