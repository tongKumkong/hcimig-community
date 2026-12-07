#!/bin/sh
# Run the Go toolchain in a container so nothing has to be installed on the
# build machine.   scripts/go.sh [-legacy] <go arguments>
# -legacy uses Go 1.20, the last release that runs on Windows 7 / Server
# 2008 R2 / 2012 and on Linux kernels older than 3.2 (RHEL 6).
# The race detector needs cgo and a C compiler: HCIMIG_CGO=1
# HCIMIG_GO_IMAGE=golang:latest scripts/go.sh test -race ./internal/manager/
set -e
img=${HCIMIG_GO_IMAGE:-golang:alpine}
cache=hcimig-gocache
if [ "$1" = "-legacy" ]; then shift; img=${HCIMIG_GO_LEGACY_IMAGE:-golang:1.20-alpine}; cache=hcimig-gocache-legacy; fi
root=$(cd "$(dirname "$0")/.." && pwd)
exec docker run --rm -v "$root":/src -v "$cache":/root/.cache -w /src \
  -e CGO_ENABLED=${HCIMIG_CGO:-0} -e GOOS -e GOARCH -e GO386 -e HCIMIG_SCALE -e HCIMIG_AUDIT -e HCIMIG_SCALE_SIZES -e HCIMIG_SCP_LIVE -e SCP_URL -e SCP_AK -e SCP_SK -e SCP_FINGERPRINT -e SCP_INSECURE -e GOFLAGS=-buildvcs=false "$img" go "$@"
