#!/bin/sh
# Prove a test guest disk (scripts/guests/build.sh) and the guest adaptation
# on it in QEMU (TCG; no hardware help needed), one run per step:
#
#   scripts/guests/emulate.sh <image.raw> <bios|uefi> <hcimig-boot.iso> <hcimig for this computer> [workdir]
#
#   a  the disk as built, on VMware-like hardware (pvscsi disk, vmxnet3
#      card, OVMF for UEFI): reaches root's automatic login
#   b  the same disk as a VirtIO disk, NOT adapted: must NOT find its root
#      (a ramdisk with VirtIO drivers would leave the adaptation untested)
#   c  the real cutover: the boot image runs as the new VM (VirtIO disk and
#      card, empty NVRAM), "hcimig agent --image ... --final" sends the disk
#      and the receiver adapts it with its own finalize.sh; then the new VM
#      starts from the adapted disk with empty NVRAM again and is checked
#      from inside (data, SELinux, network, ramdisks, boot entries)
#
# STEPS="a b c" picks steps. TOOLS=<iso> puts that image into a second CD
# drive of the new VM during step c, as HCI loads its tools image
# (scripts/guests/fake-tools/make-iso.sh makes a stand-in).
# The image itself is never written (a and b
# boot a qcow2 overlay; c copies into a new disk). Logs and the copy are in
# workdir (default build/guests-run/<name>); the copy is removed at the end
# unless KEEP=1. Each step prints one line "ok|FAIL <step> ..." and the
# outputs of the checks run inside the guest.
set -u
img=$(cd "$(dirname "$1")" && pwd)/$(basename "$1"); fw=$2
iso=$(cd "$(dirname "$3")" && pwd)/$(basename "$3")
agent=$(cd "$(dirname "$4")" && pwd)/$(basename "$4")
name=$(basename "$img" .raw)
root=$(cd "$(dirname "$0")/../.." && pwd)
w=${5:-$root/build/guests-run/$name}; mkdir -p "$w"; w=$(cd "$w" && pwd)
run=$root/scripts/guests/vmrun.py
steps=${STEPS:-a b c}
port=${PORT:-17543}
share=${QEMU_SHARE:-/opt/homebrew/share/qemu}
NEWMAC=fe:fc:fe:5a:0b:01          # the new VM's card (HCI's addresses start fe:fc:fe)
OLDMAC=00:50:56:a1:b2:c3          # the card the guest had on VMware (its ifcfg HWADDR)
prompt='^\[root@[^ ]+ ~\]# '
nofind='Entering emergency mode|dracut:/#|Kernel panic|Could not boot|grub rescue>|No bootable device|Boot Failed'
fails=0
base="-machine pc -cpu max -smp 4 -m 2048 -accel tcg,thread=multi"

firmware() { # a fresh, empty NVRAM for each start (a new VM has no boot entries)
  [ "$fw" = uefi ] || return 0
  cp "$share/edk2-i386-vars.fd" "$w/vars-$1.fd"
  echo "-drive if=pflash,format=raw,readonly=on,file=$share/edk2-x86_64-code.fd -drive if=pflash,format=raw,file=$w/vars-$1.fd"
}
overlay() { rm -f "$w/$1.qcow2"; qemu-img create -q -f qcow2 -b "$img" -F raw "$w/$1.qcow2"; }
field() { python3 -c 'import json,sys; print(json.loads(sys.argv[1] or "{}").get(sys.argv[2],"none"))' "$1" "$2" 2>/dev/null; }
show() { python3 -c '
import json,sys
d=json.loads(sys.argv[1] or "{}")
for o in d.get("outputs",[]):
    print("   $ %s   (exit %s)" % (o["cmd"], o["rc"]))
    for l in o["out"].splitlines(): print("     " + l)' "$1"; }
verdict() { # want step json what
  r=$(field "$3" result); s=$(field "$3" seconds)
  if [ "$r" = "$1" ]; then echo "ok   $2: $4 ($r after $s s)"; else echo "FAIL $2: $4 (got: $r after $s s; log $w/$2.log)"; fails=$((fails+1)); fi
}

cat > "$w/checks-a" <<'EOF'
uname -r; getenforce; cat /proc/cmdline
lsinitrd /boot/initramfs-$(uname -r).img | grep -c virtio; lsinitrd /boot/initramfs-$(uname -r).img | grep -oE '(vmw_pvscsi|vmxnet3|mptspi|mptsas)\.ko' | sort -u | tr '\n' ' '
ip -br link; ip -br addr; nmcli -t -f NAME,DEVICE,STATE con show
systemctl is-enabled sshd chronyd firewalld NetworkManager vmtoolsd; systemctl --failed --no-legend
ausearch -m avc,user_avc,selinux_err -ts boot 2>&1 | grep -c 'type=AVC'; restorecon -nvR /etc /boot /var /root /srv 2>&1 | head -5
ls /etc/ssh/ssh_host_* | wc -l; passwd -S root; cat /etc/motd | head -3
EOF
cat > "$w/checks-c" <<'EOF'
uname -r; getenforce; cat /proc/cmdline
cd / && sha256sum -c --quiet /root/manifest.sha256 && echo DATA-OK $(wc -l < /root/manifest.sha256) files
ip -br link; ip -br addr; ip route; nmcli -t -f NAME,DEVICE,STATE con show; grep nameserver /etc/resolv.conf
cat /etc/udev/rules.d/70-hcimig-net.rules 2>&1; grep -rH -iE '^(HWADDR|mac-address|interface-name|DEVICE)' /etc/sysconfig/network-scripts/ /etc/NetworkManager/system-connections/ 2>/dev/null
ausearch -m avc,user_avc,selinux_err -ts boot 2>&1 | tail -15
restorecon -nvR /etc /boot /var /root /srv 2>&1 | head -20
systemctl --failed --no-legend; journalctl -b -p err --no-pager | tail -15
for f in /boot/initramfs-*; do echo "$f virtio:$(lsinitrd $f | grep -cE 'virtio_(blk|scsi|pci)')"; done; ls -lZ /boot/ | grep initramfs; ls /etc/dracut.conf.d/
lvs --noheadings 2>&1; grep -v '^#' /etc/lvm/devices/system.devices 2>/dev/null
[ -d /sys/firmware/efi ] && efibootmgr -v; ls /boot/efi/EFI/BOOT/ 2>/dev/null; true
for i in $(seq 1 60); do grep -q 'ended with' /var/log/hcimig-vmtools.log 2>/dev/null && break; [ -e /etc/systemd/system/hcimig-vmtools.service ] || break; sleep 5; done; cat /var/log/hcimig-vmtools.log /var/log/hcimig-faketools.log 2>&1; ls /var/lib/hcimig-tools /etc/systemd/system/hcimig-vmtools.service 2>&1; systemctl is-active SangforVMSTool 2>&1; systemctl is-enabled vmtoolsd
grubby --default-kernel; grubby --info=ALL | grep -E '^(kernel|title)'
EOF

# ---------------------------------------------------------------------------
case " $steps " in *" a "*)
  overlay a
  j=$(python3 "$run" --log "$w/a.log" --expect "$prompt" --fail "$nofind" --timeout 1200 --cmds "$w/checks-a" -- \
      $base $(firmware a) -device pvscsi,id=pv -drive if=none,id=d0,format=qcow2,file="$w/a.qcow2" \
      -device scsi-hd,drive=d0,bus=pv.0,bootindex=0 -netdev user,id=n0 -device vmxnet3,netdev=n0,mac=$OLDMAC)
  verdict ok a "$j" "as built, pvscsi disk + vmxnet3 card, reaches root's prompt"
  show "$j"; rm -f "$w/a.qcow2"
  ;; esac

case " $steps " in *" b "*)
  overlay b
  j=$(python3 "$run" --log "$w/b.log" --expect "$nofind" --fail "$prompt" --timeout 1500 -- \
      $base $(firmware b) -drive if=none,id=d0,format=qcow2,file="$w/b.qcow2" -device virtio-blk-pci,drive=d0,bootindex=0 \
      -netdev user,id=n0 -device virtio-net-pci,netdev=n0,mac=$NEWMAC)
  verdict ok b "$j" "not adapted, VirtIO disk: the root is NOT found"
  grep -aE 'Warning: .*does not exist|Could not boot|timeout scheduling' "$w/b.log" | tr -d '\r' | head -3 | sed 's/^/     /'
  rm -f "$w/b.qcow2"
  ;; esac

case " $steps " in *" c "*)
  size=$(wc -c < "$img" | tr -d ' ')
  rm -f "$w/new.raw"; truncate -s "$size" "$w/new.raw"
  # The boot image with a known pairing code in its settings slot.
  token=hcimigguesttest01
  "$agent" iso --base "$iso" --out "$w/recv.iso" token=$token >/dev/null || { echo "FAIL c: cannot write the settings into the image"; exit 1; }
  pidf=$w/recv.pid; rm -f "$pidf" "$w/c-receiver.log"
  tools=""; [ -n "${TOOLS:-}" ] && tools="-drive if=none,id=cd2,media=cdrom,readonly=on,file=$TOOLS -device ide-cd,drive=cd2,bus=ide.1"
  qemu-system-x86_64 $base $(firmware c1) -display none -monitor none -daemonize -pidfile "$pidf" -serial file:"$w/c-receiver.log" \
    -drive if=none,id=d0,format=raw,file="$w/new.raw",cache=unsafe -device virtio-blk-pci,drive=d0,bootindex=1 \
    -drive if=none,id=cd,media=cdrom,readonly=on,file="$w/recv.iso" -device ide-cd,drive=cd,bootindex=0 $tools \
    -netdev user,id=n0,hostfwd=tcp:127.0.0.1:$port-:7443 -device virtio-net-pci,netdev=n0,mac=$NEWMAC
  stop() { [ -f "$pidf" ] && kill "$(cat "$pidf")" 2>/dev/null; rm -f "$pidf"; sleep 2; }
  i=0; until grep -aq 'Stand-alone: no manager' "$w/c-receiver.log" 2>/dev/null; do
    i=$((i+1)); [ $i -gt 300 ] && { echo "FAIL c: the boot image did not come up"; tail -20 "$w/c-receiver.log"; stop; exit 1; }; sleep 3
  done
  t0=$(date +%s); n=0
  while :; do
    HCIMIG_TOKEN=$token "$agent" agent --target 127.0.0.1:$port --image "$img" --final > "$w/c-agent.log" 2>&1
    rc=$?; n=$((n+1))
    { [ $rc = 0 ] || [ $n -ge 10 ] || grep -q 'guest adapted\|FINALIZE' "$w/c-agent.log"; } && break
    sleep 10
  done
  t1=$(date +%s)
  stop
  echo "     final pass and adaptation: $((t1 - t0)) s (agent exit $rc)"
  grep -aE '\[finalize\]' "$w/c-agent.log" "$w/c-receiver.log" 2>/dev/null | sed 's/^[^:]*://' | tr -d '\r' | awk '!seen[$0]++' > "$w/c-finalize.log"
  grep -E 'WARN|RESULT|initramfs|ramdisk|NICs|ESP|guest tools|UEFI|fallback|finished' "$w/c-finalize.log" | sed 's/^/     /'
  j=$(python3 "$run" --log "$w/c.log" --expect "$prompt" --fail "$nofind" --timeout 1500 --cmd-timeout 420 --cmds "$w/checks-c" -- \
      $base $(firmware c2) -drive if=none,id=d0,format=raw,file="$w/new.raw",cache=unsafe -device virtio-blk-pci,drive=d0,bootindex=0 \
      -netdev user,id=n0 -device virtio-net-pci,netdev=n0,mac=$NEWMAC)
  verdict ok c "$j" "adapted, VirtIO disk + VirtIO card, empty NVRAM: reaches root's prompt"
  show "$j"
  [ "${KEEP:-0}" = 1 ] || rm -f "$w/new.raw"
  ;; esac
exit $fails
