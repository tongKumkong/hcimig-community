#!/bin/sh
# The standing check: vet, the tests, the race detector over the manager
# and the packages it uses (where a C compiler image is available), the
# legacy build (Go 1.20), a smoke run of the built CLI, the page tests and
# the contract run of the console against the manager. One line per part; the exit
# status is 1 when any part failed. Each part's output is kept in
# $HCIMIG_CHECK_LOG (default: a temporary directory) for reading.
#
#   scripts/check.sh            all parts
#   HCIMIG_CHECK_RACE=0 scripts/check.sh   without the race detector
root=$(cd "$(dirname "$0")/.." && pwd)
cd "$root" || exit 2
log=${HCIMIG_CHECK_LOG:-$(mktemp -d)}
mkdir -p "$log"
failed=0

part() {
	name=$1
	shift
	start=$(date +%s)
	if "$@" >"$log/$name.log" 2>&1; then
		echo "ok    $name ($(($(date +%s) - start)) s)"
	else
		echo "FAIL  $name ($(($(date +%s) - start)) s): see $log/$name.log"
		failed=1
	fi
}

part vet scripts/go.sh vet ./...
part test scripts/go.sh test ./internal/... ./cmd/... -count=1 -timeout 20m
if [ "${HCIMIG_CHECK_RACE:-1}" = 1 ]; then
	part race env HCIMIG_CGO=1 HCIMIG_GO_IMAGE=${HCIMIG_RACE_IMAGE:-golang:latest} \
		scripts/go.sh test -race ./internal/... ./cmd/... -count=1 -timeout 30m
else
	echo "skip  race (HCIMIG_CHECK_RACE=0)"
fi
part legacy-build scripts/go.sh -legacy build ./...
if command -v python3 >/dev/null 2>&1; then
	part cli-smoke scripts/clismoke.sh
else
	echo "skip  cli-smoke (no python3 for the fake manager)"
fi
if command -v node >/dev/null 2>&1; then
	part page-tests node internal/manager/webtest/run.js
	# The console against the real manager (127.0.0.1 only): every field
	# read is sent, no unexpected 4xx/5xx, the demo answers in the same shape.
	part contract node internal/manager/webtest/contract.js
else
	echo "skip  page-tests (no node)"
	echo "skip  contract (no node)"
fi
exit $failed
