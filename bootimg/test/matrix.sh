#!/bin/sh
# Boot the image in every way it is started in the field and print one line
# per case: seconds to the console menu and the bytes the firmware and boot
# loader read (what decides the time on a hypervisor whose boot loader reads
# the CD slowly). Needs qemu-system-x86_64 and the build outputs:
#   bootimg/test/matrix.sh <dir with hcimig-boot.iso and vmlinuz> [hcimig binary for this Mac]
# Right after bootimg/build.sh: stage1.img (not a build output) and a copy of
# the ISO with a damaged archive are made from the build image in Docker.
# The MANAGER ISO is hcimig-manager.iso of the build; with the hcimig binary
# it is made here when missing. Files made here are made again when they are
# older than the image (a test of an older image's files proves nothing).
# Cases run one after the other, so the times compare. ONLY="case case" runs
# just those.
set -u
d=$(cd "$1" && pwd); hcimig=${2:-}
t=$(dirname "$0")/boottest.py
logs=$d/logs; mkdir -p "$logs"
receiver='Stand-alone: no manager'                     # the receiver's menu, waiting for a sender
manager='(?s)\|  MANAGER.*(READY TO SET UP|RUNNING)'
run() { # name, then boottest.py arguments
  n=$1; shift
  if [ -n "${ONLY:-}" ]; then case " $ONLY " in *" $n "*) ;; *) return ;; esac; fi
  printf '%-28s %s\n' "$n" "$(python3 "$t" --log "$logs/$n.log" "$@" 2>&1 | tail -1)"
}

older() { [ ! -f "$1" ] || [ "$1" -ot "$d/hcimig-boot.iso" ]; }
mgr=$d/hcimig-manager.iso
if older "$d/stage1.img"; then
  id=$(docker create --platform linux/amd64 hcimig-bootimg:build true)
  docker cp "$id:/iso/boot/stage1.img" "$d/stage1.img"; docker rm "$id" >/dev/null
fi
if older "$d/damaged.iso"; then
  # 8 KB of noise in the middle of the archive, as a bad copy or a bad CD read.
  lba=$(docker run --rm --platform linux/amd64 -v "$d:/d:ro" hcimig-bootimg:build \
        xorriso -indev /d/hcimig-boot.iso -find /boot/initrd.img -exec report_lba -- 2>&1 |
        awk -F, '/File data lba/{print $2+0}')
  cp "$d/hcimig-boot.iso" "$d/damaged.iso"
  head -c 8192 /dev/urandom | dd of="$d/damaged.iso" bs=1 seek=$((lba * 2048 + 60000000)) conv=notrunc 2>/dev/null
fi
if [ -n "$hcimig" ] && older "$mgr"; then
  "$hcimig" iso --base "$d/hcimig-boot.iso" --out "$mgr" mode=manager >/dev/null
fi
older "$mgr" && [ -f "$mgr" ] && echo "manager cases skipped: $mgr is older than the image" && mgr=/nonexistent

run ide-bios                --iso "$d/hcimig-boot.iso" --bus ide --expect "$receiver"
run sata-ahci               --iso "$d/hcimig-boot.iso" --bus sata --expect "$receiver"
run virtio-scsi             --iso "$d/hcimig-boot.iso" --bus virtio-scsi --expect "$receiver"
run usb-xhci                --iso "$d/hcimig-boot.iso" --bus usb-xhci --expect "$receiver"
run usb-ehci                --iso "$d/hcimig-boot.iso" --bus usb-ehci --expect "$receiver"
run uefi-sata               --iso "$d/hcimig-boot.iso" --bus sata --uefi --expect "$receiver"
run ram-1536                --iso "$d/hcimig-boot.iso" --bus ide --mem 1536 --expect "$receiver"
run ram-1024                --iso "$d/hcimig-boot.iso" --bus ide --mem 1024 --expect "$receiver"
run ram-896-refused         --iso "$d/hcimig-boot.iso" --bus ide --mem 896 --expect '(?s)TOO LITTLE MEMORY.*hcimig-rescue#'
run compat-ide              --iso "$d/hcimig-boot.iso" --bus ide --entry 1 --expect "$receiver"
if [ -f "$mgr" ]; then
  run manager-ide           --iso "$mgr" --bus ide --expect "$manager"
  run manager-usb-xhci-uefi --iso "$mgr" --bus usb-xhci --uefi --expect "$manager"
fi
# Server hardware, as far as the emulator has it: the disk controller and the
# network card are found and the disk is seen through them (the image is
# started from a USB stick, as a server's virtual media is). What QEMU has
# no model of (HPE Smart Array, Broadcom NetXtreme, QLogic, Mellanox) is
# covered by the build's hardware check only: see docs/hardware.md.
# The hardware pack (firmware, boot/hardware.img) is loaded only on a
# physical machine or when the menu's entry for one is chosen: not on a VM,
# where it would only take memory.
fw() { # name, expected count pattern, then boottest.py arguments
  n=$1 want=$2; shift 2
  run "$n" --iso "$d/hcimig-boot.iso" --expect "$receiver" "$@" \
    --after 'echo FW-$(ls /usr/lib/firmware 2>/dev/null | wc -l)-files' --after-expect "FW-$want-files"
}
fw pack-not-on-a-vm         0            --bus ide
fw pack-on-physical-1024    '[1-9][0-9]*' --bus usb-xhci --disk-bus megasas --nic igb --cpu max,hypervisor=off --mem 1024
fw pack-by-menu-entry       '[1-9][0-9]*' --bus ide --entry 6
hw() { # name disk-bus nic driver-of-the-disk driver-of-the-card [more boottest.py arguments]
  n=$1 db=$2 nic=$3 dd=$4 nd=$5; shift 5
  run "$n" --iso "$d/hcimig-boot.iso" --bus usb-xhci --disk-bus "$db" --nic "$nic" --expect "$receiver" "$@" \
    --after "lsmod | awk '\$1==\"$dd\"||\$1==\"$nd\"{print \"LOADED-\"\$1}'; lsblk -dn -o SIZE,TYPE | awk '{print \"DISK-\"\$1\"-\"\$2}'" \
    --after-expect "(?s)(?=.*LOADED-$dd)(?=.*LOADED-$nd)(?=.*DISK-8G-disk)"
}
hw hw-megaraid-igb          megasas      igb     megaraid_sas igb
hw hw-megaraid2-uefi        megasas-gen2 e1000e  megaraid_sas e1000e --uefi
hw hw-nvme-igb-uefi         nvme         igb     nvme         igb --uefi
hw hw-ahci-vmxnet3          ahci         vmxnet3 ahci         vmxnet3
hw hw-lsisas-e1000e        mptsas       e1000e  mptsas       e1000e
# A disk in a USB case is somebody's backup: the receiver opens the machine's own
# disk (8 GB) and leaves that one (4 GB) alone, whatever the case speaks.
for p in storage uas; do
  run "usb-disk-$p"         --iso "$d/hcimig-boot.iso" --bus ide --disk-bus ahci --usb-disk "$p" --expect "$receiver" \
    --after 'journalctl -fu hcimig-receiver -n 50 -o cat' \
    --after-expect '(?s)on USB: sd. \(4\.0 GiB\).*destination disk 0: /dev/sd. \(8\.0 GiB\).*\D1 destination disk\(s\) ready'
done
# A physical server's ports are often a trunk or a port-channel: the image's
# settings can carry a VLAN tag and a bond (load-config, net-files). Here
# two cards become bond0 (active-backup: the emulator's network speaks no
# LACP), the tag 20 sits on it and carries a fixed address. No peer answers
# on that VLAN in the emulator: the case shows that the devices are made
# and the address is where it belongs, not that packets pass.
if [ -n "$hcimig" ]; then
  "$hcimig" iso --base "$d/hcimig-boot.iso" --out "$d/net-test.iso" 'bond=en*,eth*' bond_mode=backup vlan=20 ip=192.0.2.10/24 >/dev/null
  run net-bond-vlan         --iso "$d/net-test.iso" --bus ide --nics 2 --expect "$receiver" \
    --after "ip -d link show vlan20 | awk '/vlan protocol/{print \"TAG-\"\$5}'; awk '{print \"CARDS-\"NF}' /sys/class/net/bond0/bonding/slaves; awk '{print \"MODE-\"\$1}' /sys/class/net/bond0/bonding/mode; ip -4 -o addr show dev vlan20 | awk '{print \"ADDR-\"\$4}'; cat /sys/class/net/*/bonding_slave/perm_hwaddr /sys/class/net/bond0/address | sort | uniq -d | awk '{print \"BONDMAC-\"NR\"-card\"}'" \
    --after-expect '(?s)(?=.*TAG-20)(?=.*CARDS-2)(?=.*MODE-active-backup)(?=.*ADDR-192\.0\.2\.10/24)(?=.*BONDMAC-1-card)'
  rm -f "$d/net-test.iso"
fi
# The same from the console's dialog (key 2), on a machine that started with
# plain DHCP: two cards as an active-backup bond, the tag 30, DHCP on it
# (nobody answers there, so the dialog waits its 15 seconds and says so);
# then key 1 takes it all back and a card has its DHCP address again.
run net-console-dialog      --iso "$d/hcimig-boot.iso" --bus ide --nics 2 --expect "$receiver" --after-timeout 180 \
  --after "source /usr/bin/hcimig-menu; mode=receiver; printf '%s\\n2\\n30\\n\\n\\n' \"\$(nics | tr '\\n' ' ')\" | set_static > /tmp/dlg.out 2>&1; ip -d link show vlan30 | awk '/vlan protocol/{print \"DLG-TAG-\"\$5}'; awk '{print \"DLG-MODE-\"\$1}' /sys/class/net/bond0/bonding/mode; awk '/No DHCP answer on vlan30/{print \"DLG-SAID-\" 1}' /tmp/dlg.out; printf '\\n' | retry_dhcp > /tmp/dhcp.out 2>&1; ls /sys/class/net | awk '/^(bond0|vlan[0-9]+)\$/{n++} END{print \"DLG-LEFT-\"n+0}'; ip -4 -o addr show scope global | awk '{print \"DLG-DHCP-\"\$2}'" \
  --after-expect '(?s)(?=.*DLG-TAG-30)(?=.*DLG-MODE-active-backup)(?=.*DLG-SAID-1)(?=.*DLG-LEFT-0)(?=.*DLG-DHCP-e)'
run no-medium               --kernel "$d/vmlinuz" --initrd "$d/stage1.img" --timeout 240 \
  --append 'console=tty0 console=ttyS0,115200 systemd.gpt_auto=0 systemd.swap=0 rdinit=/hcimig-stage1/init' \
  --expect 'hcimig-rescue#'
if [ -f "$d/damaged.iso" ]; then
  run damaged-archive       --iso "$d/damaged.iso" --bus ide --timeout 400 --expect 'hcimig-rescue#'
fi
