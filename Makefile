# hcimig build. Needs only Docker (the Go toolchain and the image build run in
# containers).   make            all agent/manager binaries
#                make iso        the boot image (dist/hcimig-boot.iso) and
#                                the manager's (dist/hcimig-manager.iso)
#                make test       unit tests
#                make uitest     web console tests (needs node, no packages)
#                make e2e SRC=disk.raw   local rehearsal in QEMU
# Year.month.day.time (UTC): a later build is always a higher version, also on
# the same day; the manager compares versions to offer collector updates.
# Evaluated once, so every binary of one build carries the same version.
VERSION := $(or $(VERSION),$(shell date -u +%Y.%m.%d.%H%M))
LD      := -trimpath -ldflags "-s -w -X main.Version=$(VERSION)"
GO      := scripts/go.sh
GOL     := scripts/go.sh -legacy

all: modern legacy
	@ls -la dist | awk 'NR>1{printf "%10d  %s\n", $$5, $$9}'

# Current Go: Linux kernel 3.2+, Windows 10 / Server 2016 and newer.
modern:
	GOOS=linux   GOARCH=amd64 $(GO) build $(LD) -o dist/hcimig-linux-amd64 ./cmd/hcimig
	GOOS=linux   GOARCH=arm64 $(GO) build $(LD) -o dist/hcimig-linux-arm64 ./cmd/hcimig
	GOOS=windows GOARCH=amd64 $(GO) build $(LD) -o dist/hcimig-windows-amd64.exe ./cmd/hcimig
	GOOS=darwin  GOARCH=arm64 $(GO) build $(LD) -o dist/hcimig-darwin-arm64 ./cmd/hcimig
	GOOS=darwin  GOARCH=amd64 $(GO) build $(LD) -o dist/hcimig-darwin-amd64 ./cmd/hcimig

# Go 1.20, the last release for Windows 7 / Server 2008 R2 / 2012 / 2012 R2
# and Linux kernels from 2.6.32 (RHEL 6). 32-bit builds included.
legacy:
	GOOS=linux   GOARCH=amd64 $(GOL) build $(LD) -o dist/hcimig-linux-amd64-legacy ./cmd/hcimig
	GOOS=linux   GOARCH=386   $(GOL) build $(LD) -o dist/hcimig-linux-386-legacy ./cmd/hcimig
	GOOS=windows GOARCH=amd64 $(GOL) build $(LD) -o dist/hcimig-windows-amd64-legacy.exe ./cmd/hcimig
	GOOS=windows GOARCH=386   $(GOL) build $(LD) -o dist/hcimig-windows-386-legacy.exe ./cmd/hcimig

iso:
	VERSION=$(VERSION) bootimg/build.sh

test:
	$(GO) vet ./...
	GOOS=windows $(GO) vet ./...
	$(GOL) vet ./...
	$(GO) test ./internal/...

uitest:
	node internal/manager/webtest/run.js

e2e:
	scripts/e2e-qemu.sh $(SRC)
	scripts/e2e-managed.sh $(SRC)

.PHONY: all modern legacy iso test uitest e2e
