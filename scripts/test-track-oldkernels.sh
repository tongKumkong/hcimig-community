#!/bin/sh
# Run the real-kernel tests of internal/track on older x86_64 kernels, each
# booted in QEMU (TCG, no hardware help needed) with a 64 MiB scratch
# virtio disk:   scripts/test-track-oldkernels.sh [workdir]
#   c6: CentOS 6.10  2.6.32-754.el6 (no tracing instances: perf events)
#   c7: CentOS 7.9   3.10.0-1160.el7 (loop devices keep no I/O counters
#       there, so the virtio disk is used)
#   r8: Rocky 8      the current 4.18 kernel of the Rocky 8 repositories
# The emulated CPU has no AVX: with it (-cpu max) programs on kernel 2.6.32 got
# wrong checksums of memory that nobody had changed.
# The kernels are downloaded once from the public CentOS vault and Rocky
# mirrors into the Docker volume hcimig-kern. The test binary is built with
# Go 1.20 for amd64; a static busybox from Alpine runs it as /init. Nothing
# of the host is written outside workdir and that volume.
set -e
root=$(cd "$(dirname "$0")/.." && pwd)
work=${1:-${TMPDIR:-/tmp}/hcimig-track-vm}
mkdir -p "$work"
docker volume create hcimig-kern >/dev/null 2>&1 || : # podman refuses one that exists

docker run --rm -v hcimig-kern:/out rockylinux:8 sh -c '
  set -e
  if [ -d /out/c6/boot ] && [ -d /out/c7/boot ] && [ -d /out/r8/lib ]; then exit 0; fi
  dnf -q -y install dnf-plugins-core cpio >/dev/null 2>&1
  if [ ! -d /out/c6/boot ]; then
    mkdir -p /out/c6 && cd /out/c6
    curl -fsSLO https://vault.centos.org/6.10/os/x86_64/Packages/kernel-2.6.32-754.el6.x86_64.rpm
    rpm2cpio kernel-*.rpm | cpio -idm 2>/dev/null; cp boot/vmlinuz-* vmlinuz
  fi
  if [ ! -d /out/c7/boot ]; then
    mkdir -p /out/c7 && cd /out/c7
    curl -fsSLO https://vault.centos.org/7.9.2009/os/x86_64/Packages/kernel-3.10.0-1160.el7.x86_64.rpm
    rpm2cpio kernel-*.rpm | cpio -idm 2>/dev/null; cp boot/vmlinuz-* vmlinuz
  fi
  if [ ! -d /out/r8/lib ]; then
    mkdir -p /out/r8 && cd /out/r8
    dnf -q download --forcearch x86_64 kernel-core kernel-modules >/dev/null
    for r in *.rpm; do rpm2cpio $r | cpio -idm 2>/dev/null; done; cp lib/modules/*/vmlinuz vmlinuz
  fi'

docker run --rm -v "$root":/src:ro -v hcimig-gocache-legacy:/root/.cache -v hcimig-kern:/out -w /src \
  -e CGO_ENABLED=0 -e GOARCH=amd64 -e GOFLAGS=-buildvcs=false golang:1.20-alpine go test -c -o /out/track.test ./internal/track/

docker run --rm --platform linux/amd64 -v hcimig-kern:/out alpine sh -c '
  set -e
  apk add -q busybox-static xz cpio >/dev/null 2>&1
  mk() { k=$1; shift; r=/tmp/root-$k; rm -rf $r; mkdir -p $r/bin $r/proc $r/sys $r/dev $r/tmp $r/mod
    cp /bin/busybox.static $r/bin/busybox; cp /out/track.test $r/track.test
    i=0; for m in "$@"; do f=$(find /out/$k/lib/modules -name "$m.ko.xz" -o -name "$m.ko" | head -1); [ -n "$f" ] || continue
      i=$((i+1)); case $f in *.xz) xz -dc $f;; *) cat $f;; esac > $r/mod/$i-$m.ko; done
    cat > $r/init <<EOF
#!/bin/busybox sh
/bin/busybox --install -s /bin
mount -t proc proc /proc; mount -t sysfs sys /sys; mount -t devtmpfs dev /dev; mount -t tmpfs tmp /tmp
for m in \$(ls /mod | sort -n); do insmod /mod/\$m; done
sleep 2
echo "kernel: \$(uname -r)"
[ -d /sys/block/vda ] && export HCIMIG_TRACK_TEST_DISK=vda
/track.test -test.v -test.run "RealKernel|OldKernel|PerfEvents|ReadFilters" -test.count=1
echo "TESTS-EXIT \$?"
poweroff -f
EOF
    chmod +x $r/init
    (cd $r && find . | cpio -o -H newc 2>/dev/null | gzip > /out/$k/initrd.gz); }
  for k in c6 c7 r8; do mk $k virtio virtio_ring virtio_pci virtio_blk loop dm-mod; done'

docker run --rm -v hcimig-kern:/out alpine tar -C /out -c c6/vmlinuz c6/initrd.gz c7/vmlinuz c7/initrd.gz r8/vmlinuz r8/initrd.gz | tar -C "$work" -x
# All kernels side by side; without QEMU on this machine it runs in a container.
boot() {
  python3 -c "
import struct,sys
size=64<<20; f=open(sys.argv[1],'wb'); f.truncate(size)
mbr=bytearray(512); mbr[446+4]=0x83
mbr[446+8:446+16]=struct.pack('<II',2048,size//512-2048); mbr[510:512]=b'\x55\xaa'
f.seek(0); f.write(mbr)" "$work/$1/scratch.img"
  set -- "$work/$1" -machine pc -cpu Westmere -smp 2 -m 1536 -accel tcg,thread=multi \
    -kernel "$work/$1/vmlinuz" -initrd "$work/$1/initrd.gz" -append "console=ttyS0 rdinit=/init panic=-1 quiet" \
    -drive file="$work/$1/scratch.img",if=virtio,format=raw,cache=none,discard=unmap \
    -nographic -no-reboot -monitor none
  log=$1/serial.log; shift
  if command -v qemu-system-x86_64 >/dev/null 2>&1; then
    to=""; command -v timeout >/dev/null 2>&1 && to="timeout 900"
    $to qemu-system-x86_64 "$@" </dev/null >"$log" 2>&1 || true
  else
    docker run --rm -v "$work":"$work" alpine sh -c '
      for n in 1 2 3; do apk add -q --no-progress qemu-system-x86_64 >/dev/null 2>&1 && break; sleep 5; done
      command -v qemu-system-x86_64 >/dev/null || { echo "NOT RUN: QEMU could not be downloaded"; exit 1; }
      exec timeout 900 qemu-system-x86_64 "$@"' sh "$@" </dev/null >"$log" 2>&1 || true
  fi
}
boot c6 & boot c7 & boot r8 & wait
fails=0
for k in c6 c7 r8; do
  grep -aE "^kernel:|^--- |_linux_test.go|TESTS-EXIT" "$work/$k/serial.log" || tail -n 20 "$work/$k/serial.log"
  grep -aq "TESTS-EXIT 0" "$work/$k/serial.log" || fails=$((fails+1))
done
[ "$fails" = 0 ] && echo PASS || { echo "$fails kernel(s) FAILED (logs in $work)"; exit 1; }
