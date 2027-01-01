#!/bin/sh
# End to end: the built package on MOS's own root file system, started the way MOS
# starts it, with stand-ins for the UPS server, the sensors and the disk's state.
#   DOCKER="docker --context name" MOS_IMAGE=local/mos-rootfs tests/run.sh
# Needs ./build.sh first; the image is made by tests/mos-image.sh.
set -eu
cd "$(dirname "$0")/.."
DOCKER=${DOCKER:-docker}
MOS_IMAGE=${MOS_IMAGE:-local/mos-rootfs}
limits="--memory=500m --memory-swap=500m"
id=history-test-$$
trap '$DOCKER rm -f "$id" >/dev/null 2>&1 || :' EXIT
# /mnt/pool stands for a pool, /mnt/tiny for a full one.
$DOCKER run -d --init --name "$id" $limits --tmpfs /mnt/pool:size=64m,mode=755 --tmpfs /mnt/tiny:size=8k,mode=755 "$MOS_IMAGE" sleep 900 >/dev/null
tar -c tests/inside.sh functions dist/history-*_amd64.deb | $DOCKER exec -i "$id" sh -c 'mkdir -p /root/h && tar -x -C /root/h'
timeout 800 $DOCKER exec "$id" bash /root/h/tests/inside.sh
