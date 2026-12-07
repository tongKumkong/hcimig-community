#!/bin/sh
# Test internal/track (write tracking through the kernel's block trace
# events) against the real kernel of the Docker host, in a privileged
# container:   scripts/test-track-linux.sh
# The container needs tracefs (mounted here if it is not) and loop devices;
# the test attaches a 64 MiB file as a loop device, writes to known places
# and checks what the tracker reports. It uses its own tracing instance
# (hcimig-test) and removes it. The kernel is the Docker host's: the result
# says nothing about other kernels.
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
img=${HCIMIG_GO_IMAGE:-golang:alpine}
exec docker run --rm --privileged -v "$root":/src -v hcimig-gocache:/root/.cache -w /src \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "$img" sh -c '
    set -e
    echo "kernel: $(uname -r)"
    [ -d /sys/kernel/tracing/instances ] || mount -t tracefs nodev /sys/kernel/tracing 2>/dev/null || true
    go test ./internal/track/ -count=1 -v -run "RealKernel|ReadFilters" 2>&1 | tee /tmp/out.txt
    grep -q "^--- SKIP" /tmp/out.txt && { echo "SKIPPED: the real-kernel test did not run"; exit 1; }
    grep -q "^ok" /tmp/out.txt'
