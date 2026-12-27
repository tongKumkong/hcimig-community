#!/bin/sh
# Final copies of running Linux machines, on the real kernel of the Docker
# host, in a privileged container:   scripts/test-live-linux.sh [machines, default 1]
# Each machine has an ext4, an XFS and a Btrfs disk (loop devices of the
# container's own files) with programs at work on them. hcimig's own code copies
# it, at 2 MB/s or as fast as the programs write, and what arrives is mounted and
# checked. Six ways, three side by side: without a pause; with the writes of those
# three disks paused for the last moment; with the programs stopped when little is
# left to read, which has to bring over every file as they left it; with their free
# space given back to the disks again and again (fstrim); as it was done before
# 2026-12-24, which has to be found damaged, so that the check is known to see it;
# and with a final copy that compares whole disks. Last, what the kernel calls free,
# and what hcimig itself finds free on an NTFS volume, is tested: a copy of a disk
# with rubbish in all of it has to be whole. Uses tracing instances of its own
# (hcimig-live...); nothing else on the host is read, written or paused. Six
# machines at a time take 6 to 8 GB of the container's /tmp; where that is memory,
# give a folder on a disk: HCIMIG_LIVE_TMP=/folder scripts/test-live-linux.sh
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
img=${HCIMIG_GO_IMAGE:-golang:alpine}
exec docker run --rm --privileged -v "$root":/src -v hcimig-gocache:/root/.cache -w /src \
  ${HCIMIG_LIVE_TMP:+-v "$HCIMIG_LIVE_TMP":/tmp} \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e HCIMIG_LIVE="${1:-1}" "$img" sh -c '
    set -e
    echo "kernel: $(uname -r)"
    apk add -q --no-progress btrfs-progs xfsprogs xfsprogs-extra e2fsprogs e2fsprogs-extra util-linux device-mapper ntfs-3g ntfs-3g-progs >/dev/null 2>&1
    [ -d /sys/kernel/tracing/instances ] || mount -t tracefs nodev /sys/kernel/tracing 2>/dev/null || true
    # Where other containers use loop devices too, a free one can be newer than this /dev.
    i=0; while [ $i -lt 256 ]; do [ -b /dev/loop$i ] || mknod -m 600 /dev/loop$i b 7 $i; i=$((i+1)); done
    go test -c -o /tmp/live.test ./internal/source/
    copies() { HCIMIG_LIVE_AS=$1 /tmp/live.test -test.v -test.run "^TestRealKernelFinalCopyOfLiveFileSystems\$" > /tmp/out$1 2>&1 && echo 0 > /tmp/rc$1 || echo 1 > /tmp/rc$1; }
    for as in "" paused services; do copies "$as" & done
    wait
    for as in trimmed before whole; do copies "$as" & done
    wait
    bad=0
    for as in "" paused services trimmed whole before; do
      echo "== ${as:-not paused}"; grep -E "machine [0-9]|damaged|panic|^---" /tmp/out$as
      [ "$(cat /tmp/rc$as)" = 0 ] || bad=1
    done
    /tmp/live.test -test.v -test.run "^(TestRealKernelFreeSpace|TestRealKernelNothingReads|TestForeignNTFSFreeSpace|TestForeignNTFSRights)" > /tmp/free 2>&1 || bad=1
    grep -E "^ *--- |is not read|_test.go|panic" /tmp/free
    exit $bad'
