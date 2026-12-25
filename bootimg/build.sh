#!/bin/sh
# Build dist/hcimig-boot.iso (plus vmlinuz, initrd.img and hardware.img for network boot)
# and dist/hcimig-manager.iso (the same image, starting as the manager).
# Needs only Docker. The image is linux/amd64.
# SECURE_BOOT=1 puts Ubuntu's signed boot loaders into the image, so that a
# UEFI machine starts it with Secure Boot on (secureboot.sh). Off until an image
# built this way has started on a real server.
# DIST=<dir> reads the agents from, and writes the image to, another folder
# (to prepare a release next to a manager that is serving dist/).
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
version=${VERSION:-$(date -u +%Y.%m.%d.%H%M)}
dist=${DIST:-dist}
cd "$root"
GOOS=linux GOARCH=amd64 scripts/go.sh build -trimpath -ldflags "-s -w -X main.Version=$version" -o bootimg/hcimig ./cmd/hcimig
# Agents the manager mode hands out (built by "make"; missing ones are skipped).
rm -rf bootimg/agents; mkdir -p bootimg/agents
cp bootimg/hcimig bootimg/agents/hcimig-linux-amd64
for f in hcimig-windows-amd64.exe hcimig-linux-amd64-legacy hcimig-linux-386-legacy hcimig-windows-amd64-legacy.exe hcimig-windows-386-legacy.exe; do
  [ -f "$dist/$f" ] && cp "$dist/$f" bootimg/agents/
done
# The small program a migrated system sends its first-start report with, for
# systems back to Windows 7 / Server 2008 R2 and Linux 2.6.32.
rm -rf bootimg/report; mkdir -p bootimg/report
for p in windows/amd64 windows/386 linux/amd64 linux/386; do
  GOOS=${p%/*} GOARCH=${p#*/} CGO_ENABLED=0 scripts/go.sh -legacy build -trimpath -ldflags "-s -w" -o "bootimg/report/${p%/*}-${p#*/}" ./cmd/hcimig-report
done
# Windows Vista and Server 2008 run nothing built with a newer Go than 1.10.
for a in amd64 386; do
  docker run --rm -v "$root":/src -w /src -e GOOS=windows -e GOARCH=$a -e CGO_ENABLED=0 golang:1.10-alpine \
    go build -ldflags "-s -w" -o "bootimg/report/windows60-$a" ./cmd/hcimig-report
done
docker build --platform linux/amd64 --build-arg VERSION="$version" --build-arg SECURE_BOOT="${SECURE_BOOT:-0}" --target pack -t hcimig-bootimg:build bootimg
mkdir -p "$dist"
id=$(docker create --platform linux/amd64 hcimig-bootimg:build true)
docker cp "$id":/out/hcimig-boot.iso "$dist/hcimig-boot.iso"
docker cp "$id":/out/vmlinuz "$dist/vmlinuz"
docker cp "$id":/out/initrd.img "$dist/initrd.img"
# The hardware pack (firmware for physical servers): on the ISO already;
# for network boot it is given as a second initrd after initrd.img.
docker cp "$id":/out/hardware.img "$dist/hardware.img"
# What the image holds from other projects, and their licence texts (also on the ISO, folder licences).
docker cp "$id":/out/THIRD-PARTY-PACKAGES.txt "$dist/THIRD-PARTY-PACKAGES.txt"
docker cp "$id":/out/THIRD-PARTY-LICENSES.txt "$dist/THIRD-PARTY-LICENSES.txt"
docker rm "$id" >/dev/null
# The same image prepared to start as the MANAGER by itself: the one file
# to hand to someone who sets up hcimig (a VM started from it is the
# manager; it hands out the agents and the image for new VMs itself).
distabs=$(cd "$dist" && pwd)
docker run --rm --platform linux/amd64 -v "$distabs":/d -v "$root/bootimg/hcimig":/hcimig:ro hcimig-bootimg:build \
  /hcimig iso --base /d/hcimig-boot.iso --out /d/hcimig-manager.iso mode=manager >/dev/null
# The short instructions that go with it.
cp docs/quick-start.md "$dist/README.md"; cp docs/quick-start.th.md "$dist/README.th.md"
cp LICENSE NOTICE "$dist/"
sed -i.bak -e 's|(quick-start.th.md)|(README.th.md)|' "$dist/README.md" && sed -i.bak -e 's|(quick-start.md)|(README.md)|' "$dist/README.th.md" && rm -f "$dist/README.md.bak" "$dist/README.th.md.bak"
rm -rf bootimg/hcimig bootimg/agents bootimg/report
ls -la "$dist/hcimig-boot.iso" "$dist/hcimig-manager.iso" "$dist/vmlinuz" "$dist/initrd.img" "$dist/hardware.img"
