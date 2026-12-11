#!/bin/bash
# Runs inside a privileged linux/amd64 rockylinux:<el> container started by
# scripts/guests/build.sh:   inside.sh <el> <bios|uefi> <name>
# Makes /work/<name>.raw the way Anaconda lays out a default install on a
# VMware VM, and copies it to /out/<name>.raw as a sparse file.
set -euo pipefail
EL=$1 FW=$2 NAME=$3
IMG=/work/$NAME.raw
T=/mnt/sysimage
VG=rl
MAC=00:50:56:a1:b2:c3            # a VMware-assigned address (OUI 00:50:56)
say() { echo "[$(date +%H:%M:%S)] $*"; }

# ---------------------------------------------------------------------------
# Packages come from dl.rockylinux.org only (no mirror list).
mkdir -p /etc/yum.repos.hcimig
for r in BaseOS AppStream; do
  cat > /etc/yum.repos.hcimig/$r.repo <<EOF
[$r]
name=Rocky Linux $EL $r (dl.rockylinux.org)
baseurl=https://dl.rockylinux.org/pub/rocky/$EL/$r/x86_64/os/
gpgcheck=1
gpgkey=file:///etc/pki/rpm-gpg/RPM-GPG-KEY-Rocky-$EL
EOF
done
DNF="dnf -y -q --setopt=reposdir=/etc/yum.repos.hcimig --setopt=keepcache=0"
say "build tools"
$DNF install lvm2 xfsprogs dosfstools gdisk util-linux >/dev/null

# LVM without udev in this container: it makes its own device nodes.
LVMCFG='activation { udev_sync=0 udev_rules=0 verify_udev_operations=1 monitoring=0 } devices { obtain_device_list_from_udev=0'
[ "$EL" -ge 9 ] && LVMCFG="$LVMCFG use_devicesfile=0"
LVMCFG="$LVMCFG }"
lvm_() { local c=$1; shift; "$c" --config "$LVMCFG" "$@"; }

LOOP=
cleanup() {
  set +e
  for m in run dev/pts dev sys proc; do umount -l "$T/$m" 2>/dev/null; done
  umount -R "$T" 2>/dev/null
  vgchange --config "$LVMCFG" -an $VG >/dev/null 2>&1
  [ -n "$LOOP" ] && losetup -d "$LOOP" 2>/dev/null
}
trap cleanup EXIT

# ---------------------------------------------------------------------------
say "disk: 12 GiB, $FW"
rm -f "$IMG"; truncate -s 12G "$IMG"
if [ "$FW" = uefi ]; then
  # Anaconda on UEFI: 600 MiB ESP, 1 GiB /boot, the rest LVM.
  sgdisk -Z -n 1:2048:+600M -t 1:ef00 -c 1:"EFI System Partition" \
            -n 2:0:+1G -t 2:8300 \
            -n 3:0:0 -t 3:8e00 "$IMG" >/dev/null
  PBOOT=2 PLVM=3 PESP=1
else
  # Anaconda on BIOS (EL8): MBR, /boot first and marked active, then LVM.
  printf 'label: dos\nstart=2048, size=1GiB, type=83, bootable\ntype=8e\n' | sfdisk -q "$IMG"
  PBOOT=1 PLVM=2 PESP=
fi
LOOP=$(losetup -fP --show "$IMG")
sleep 1
# The container's /dev was filled when it started: add the partitions.
for p in /sys/block/${LOOP#/dev/}/${LOOP#/dev/}p*; do
  n=/dev/$(basename "$p"); [ -b "$n" ] || mknod "$n" b $(tr ':' ' ' < "$p/dev")
done
part() { echo "${LOOP}p$1"; }

mkfs.xfs -q -f "$(part $PBOOT)"
lvm_ pvcreate -q -ff -y "$(part $PLVM)" >/dev/null
lvm_ vgcreate -q $VG "$(part $PLVM)" >/dev/null
lvm_ lvcreate -q -y -L 2G -n swap $VG >/dev/null
lvm_ lvcreate -q -y -l 100%FREE -n root $VG >/dev/null
lvm_ vgmknodes $VG >/dev/null 2>&1 || true
mkfs.xfs -q -f /dev/mapper/$VG-root
mkswap -q /dev/mapper/$VG-swap 2>/dev/null || mkswap /dev/mapper/$VG-swap >/dev/null
if [ -n "$PESP" ]; then mkfs.vfat -F 32 "$(part $PESP)" >/dev/null; fi

mkdir -p $T
mount /dev/mapper/$VG-root $T
mkdir -p $T/boot; mount "$(part $PBOOT)" $T/boot
if [ -n "$PESP" ]; then mkdir -p $T/boot/efi; mount -o umask=0077,shortname=winnt "$(part $PESP)" $T/boot/efi; fi
uuid() { blkid -s UUID -o value "$1"; }

# ---------------------------------------------------------------------------
# What Anaconda writes before the packages go in.
mkdir -p $T/etc/kernel/install.d $T/etc/default $T/etc/sysconfig $T/proc $T/sys $T/dev $T/run
MID=$(echo "hcimig-$NAME" | sha256sum | cut -c1-32)
echo "$MID" > $T/etc/machine-id
echo "hcimig-$NAME.example.test" > $T/etc/hostname
{
  echo "/dev/mapper/$VG-root     /                       xfs     defaults        0 0"
  echo "UUID=$(uuid "$(part $PBOOT)") /boot                   xfs     defaults        0 0"
  [ -n "$PESP" ] && echo "UUID=$(uuid "$(part $PESP)")          /boot/efi               vfat    umask=0077,shortname=winnt 0 2"
  echo "/dev/mapper/$VG-swap     none                    swap    defaults        0 0"
} > $T/etc/fstab
# console=ttyS0 as well as tty0 (tty0 last: the console stays the screen):
# the emulator runs read the start on the serial line. Nothing else differs
# from an installer's command line.
CMDLINE="crashkernel=1G-4G:192M,4G-64G:256M,64G-:512M resume=/dev/mapper/$VG-swap rd.lvm.lv=$VG/root rd.lvm.lv=$VG/swap console=ttyS0,115200 console=tty0"
cat > $T/etc/default/grub <<EOF
GRUB_TIMEOUT=5
GRUB_DISTRIBUTOR="\$(sed 's, release .*\$,,g' /etc/system-release)"
GRUB_DEFAULT=saved
GRUB_DISABLE_SUBMENU=true
GRUB_TERMINAL_OUTPUT="console"
GRUB_CMDLINE_LINUX="$CMDLINE"
GRUB_DISABLE_RECOVERY="true"
GRUB_ENABLE_BLSCFG=true
EOF
# EL9 writes the kernel command line for new kernels here; EL8 uses
# $kernelopts from grubenv (set by grub2-mkconfig below).
[ "$EL" -ge 9 ] && echo "root=/dev/mapper/$VG-root ro $CMDLINE" > $T/etc/kernel/cmdline
# The packages' own scripts build no ramdisk while installing: the
# ramdisks are made below, host-only, for the VMware hardware.
ln -sf /dev/null $T/etc/kernel/install.d/50-dracut.install
for m in proc sys dev; do mount --bind /$m $T/$m; done
mount -t tmpfs tmpfs $T/run

# ---------------------------------------------------------------------------
say "kernels available"
KERNELS=$($DNF --releasever=$EL repoquery --qf '%{version}-%{release}' kernel 2>/dev/null | sort -uV | tail -2)
echo "$KERNELS"
[ "$(echo "$KERNELS" | wc -l)" = 2 ] || { echo "need two kernel versions in BaseOS"; exit 1; }
KOLD=$(echo "$KERNELS" | head -1); KNEW=$(echo "$KERNELS" | tail -1)

PKGS="@core kernel-$KOLD kernel-$KNEW lvm2 xfsprogs NetworkManager chrony openssh-server firewalld open-vm-tools
      selinux-policy-targeted policycoreutils audit dracut-config-rescue glibc-langpack-en grub2-tools sudo tar"
if [ "$FW" = uefi ]; then PKGS="$PKGS grub2-efi-x64 shim-x64 efibootmgr dosfstools mokutil"; else PKGS="$PKGS grub2-pc grub2-pc-modules"; fi
say "installing (the older kernel $KOLD first, then $KNEW)"
# Firmware blobs for physical hardware are left out (about 600 MB); a
# VMware guest has no use for them. Rocky 8's kernel-core requires
# linux-firmware outright (since 4.18.0-553.x), so there only the wireless
# card sets stay out.
FWX="--exclude=*-firmware --exclude=linux-firmware"
[ "$EL" = 8 ] && FWX="--exclude=iwl*-firmware --exclude=libertas*-firmware"
$DNF --releasever=$EL --installroot=$T --setopt=install_weak_deps=False $FWX \
  install kernel-core-$KOLD kernel-modules-$KOLD kernel-$KOLD grub2-tools >/dev/null
$DNF --releasever=$EL --installroot=$T --setopt=install_weak_deps=False $FWX \
  install $PKGS >/dev/null
# The older kernel came in alone, before the boot loader tools: its
# kernel-install step (vmlinuz into /boot, boot entry) may have failed. Run
# it again now for any kernel that has no entry.
for k in $KOLD $KNEW; do
  [ -e $T/boot/vmlinuz-$k.x86_64 ] && ls $T/boot/loader/entries/*-$k.x86_64.conf >/dev/null 2>&1 && continue
  say "boot entry for $k.x86_64"
  chroot $T kernel-install add $k.x86_64 /lib/modules/$k.x86_64/vmlinuz
done
rm -f $T/etc/kernel/install.d/50-dracut.install
for k in $KOLD $KNEW; do
  [ -e $T/boot/vmlinuz-$k.x86_64 ] && ls $T/boot/loader/entries/*-$k.x86_64.conf >/dev/null || { echo "kernel $k has no boot entry"; exit 1; }
done
say "installed: $(chroot $T rpm -qa | wc -l) packages, $(du -sxm $T | cut -f1) MiB in /"

# ---------------------------------------------------------------------------
# Ramdisks as Anaconda on VMware leaves them: host-only, with the VMware
# storage and network drivers, and nothing for VirtIO. (This container runs
# on a VirtIO VM, which host-only would pick up: those drivers are omitted.)
WANT=""
for m in vmw_pvscsi mptspi mptsas mptscsih mptbase vmxnet3 sd_mod sr_mod ata_piix xfs dm_mod; do
  for k in $KOLD $KNEW; do
    if [ -n "$(find $T/lib/modules/$k.x86_64 -name "$m.ko*" -print -quit)" ]; then WANT="$WANT $m"; break; fi
  done
done
# Host-only takes the drivers that are loaded: dracut reads them from
# /proc/modules. Here that is this container's VM, so the list a VMware
# guest of this layout has loaded stands in for it while dracut runs.
printf '%s 16384 0 - Live 0x0000000000000000\n' $WANT scsi_transport_spi scsi_transport_sas libata ata_generic cdrom \
  dm_mirror dm_region_hash dm_log libcrc32c crc32c_intel vmw_vmci vmw_balloon vmw_vsock_vmci_transport > /tmp/vmware-modules
mount --bind /tmp/vmware-modules $T/proc/modules
OMIT="virtio virtio_ring virtio_pci virtio_pci_legacy_dev virtio_pci_modern_dev virtio_blk virtio_scsi virtio_net virtio_console virtio_balloon virtio_rng virtio_gpu virtio_input virtio_dma_buf net_failover failover loop"
for k in $KOLD $KNEW; do
  kv=$k.x86_64
  say "ramdisk for $kv (host-only:$WANT)"
  chroot $T dracut -q -f --hostonly --add lvm --add-drivers "$WANT" --omit-drivers "$OMIT" /boot/initramfs-$kv.img $kv
  list=$(chroot $T lsinitrd /boot/initramfs-$kv.img)
  if grep -qE 'virtio[a-z_-]*\.ko' <<< "$list"; then echo "ramdisk of $kv holds a VirtIO driver:"; echo "$list" | grep virtio; exit 1; fi
  grep -q vmw_pvscsi <<< "$list" || { echo "ramdisk of $kv lacks vmw_pvscsi"; exit 1; }
  echo "  $(du -h $T/boot/initramfs-$kv.img | cut -f1), drivers: $(echo "$list" | grep -oE '[a-z0-9_]+\.ko' | sed 's/\.ko//' | sort -u | tr '\n' ' ')"
done
umount $T/proc/modules
for k in $(grep -l virtio_blk $T/lib/modules/*/modules.builtin 2>/dev/null); do echo "virtio_blk built into the kernel: $k"; exit 1; done
ls $T/boot/initramfs-0-rescue-* $T/boot/vmlinuz-0-rescue-* >/dev/null || { echo "no rescue entry"; exit 1; }
say "rescue ramdisk (generic): $(du -h $T/boot/initramfs-0-rescue-*.img | cut -f1)"

# ---------------------------------------------------------------------------
say "boot loader"
if [ "$FW" = uefi ]; then
  # The ESP's grub.cfg only points to /boot/grub2/grub.cfg, as EL9 has it.
  cat > $T/boot/efi/EFI/rocky/grub.cfg <<EOF
search --no-floppy --fs-uuid --set=dev $(uuid "$(part $PBOOT)")
set prefix=(\$dev)/grub2

export \$prefix
configfile \$prefix/grub.cfg
EOF
  ls $T/boot/efi/EFI/BOOT/BOOTX64.EFI $T/boot/efi/EFI/BOOT/fbx64.efi $T/boot/efi/EFI/rocky/shimx64.efi $T/boot/efi/EFI/rocky/grubx64.efi >/dev/null
  mkdir -p $T/boot/grub2
else
  chroot $T grub2-install --target=i386-pc "$LOOP" 2>&1 | grep -v '^Installation finished' || true
fi
chroot $T grub2-mkconfig -o /boot/grub2/grub.cfg >/dev/null 2>&1
[ -f $T/boot/grub2/grubenv ] || chroot $T grub2-editenv /boot/grub2/grubenv create
chroot $T grub2-set-default "$MID-$KNEW.x86_64"
if [ "$EL" = 8 ]; then
  # EL8 entries take the command line from grubenv's kernelopts.
  for e in $T/boot/loader/entries/*.conf; do sed -i 's/^options .*/options $kernelopts $tuned_params/' "$e"; done
  grep -q '^kernelopts=root=/dev/mapper/rl-root' <<< "$(chroot $T grub2-editenv - list)" || { echo "kernelopts not set"; chroot $T grub2-editenv - list; exit 1; }
else
  for e in $T/boot/loader/entries/*.conf; do sed -i "s|^options .*|options root=/dev/mapper/$VG-root ro $CMDLINE|" "$e"; done
fi
grep -H '^options' $T/boot/loader/entries/*.conf

# ---------------------------------------------------------------------------
say "system settings"
echo 'LANG="en_US.UTF-8"' > $T/etc/locale.conf
echo 'KEYMAP="us"' > $T/etc/vconsole.conf
ln -sf ../usr/share/zoneinfo/UTC $T/etc/localtime
sed -i 's/^SELINUX=.*/SELINUX=enforcing/; s/^SELINUXTYPE=.*/SELINUXTYPE=targeted/' $T/etc/selinux/config
chroot $T passwd -l root >/dev/null
rm -f $T/etc/ssh/ssh_host_*
chroot $T systemctl enable sshd chronyd firewalld NetworkManager vmtoolsd auditd >/dev/null 2>&1
chroot $T systemctl set-default multi-user.target >/dev/null 2>&1
# Root is logged in by itself on the first screen and the first serial
# line only, so the system can be looked at without a password.
mkdir -p $T/etc/systemd/system/getty@tty1.service.d $T/etc/systemd/system/serial-getty@ttyS0.service.d
printf '[Service]\nExecStart=\nExecStart=-/sbin/agetty --autologin root --noclear %%I $TERM\n' > $T/etc/systemd/system/getty@tty1.service.d/autologin.conf
printf '[Service]\nExecStart=\nExecStart=-/sbin/agetty --autologin root --keep-baud 115200,57600,38400,9600 %%I $TERM\n' > $T/etc/systemd/system/serial-getty@ttyS0.service.d/autologin.conf
cat > $T/etc/motd <<EOF

  hcimig test guest: $NAME (Rocky Linux $EL, $FW, built $(date -u +%Y-%m-%d))
  NOT a real system. root logs in by itself on tty1 and ttyS0 only.
  Data check:  cd / && sha256sum -c --quiet /root/manifest.sha256 && echo DATA OK
  Network:     ip -br addr; nmcli -f NAME,DEVICE,TYPE con show
  SELinux:     getenforce; ausearch -m avc -ts boot

EOF

# The fixed address on ens192, as the installer on VMware writes it.
if [ "$EL" -ge 9 ]; then
  f=$T/etc/NetworkManager/system-connections/ens192.nmconnection
  cat > $f <<EOF
[connection]
id=ens192
uuid=5b0e3c3e-5f43-4c55-9a8e-1f2d3c4b5a69
type=ethernet
autoconnect-priority=-999
interface-name=ens192

[ethernet]

[ipv4]
address1=192.0.2.50/24,192.0.2.1
dns=192.0.2.53;
method=manual

[ipv6]
addr-gen-mode=eui64
method=auto

[proxy]
EOF
  chmod 600 $f
  # Anaconda on EL9 lists the PV in LVM's devices file. A VMware disk
  # without disk.EnableUUID has no serial number, so the entry is by name.
  pvid=$(pvs --config "$LVMCFG" --noheadings -o pv_uuid "$(part $PLVM)" | tr -d ' -')
  mkdir -p $T/etc/lvm/devices
  printf '# LVM uses devices listed in this file.\n# Created by LVM command vgcreate pid 1312 at %s\nVERSION=1.1.1\nIDTYPE=devname IDNAME=/dev/sda%s DEVNAME=/dev/sda%s PVID=%s PART=%s\n' \
    "$(date -u)" "$PLVM" "$PLVM" "$pvid" "$PLVM" > $T/etc/lvm/devices/system.devices
else
  cat > $T/etc/sysconfig/network-scripts/ifcfg-ens192 <<EOF
TYPE=Ethernet
PROXY_METHOD=none
BROWSER_ONLY=no
BOOTPROTO=none
DEFROUTE=yes
IPV4_FAILURE_FATAL=no
IPV6INIT=yes
IPV6_AUTOCONF=yes
IPV6_DEFROUTE=yes
IPV6_FAILURE_FATAL=no
NAME=ens192
UUID=5b0e3c3e-5f43-4c55-9a8e-1f2d3c4b5a69
DEVICE=ens192
ONBOOT=yes
IPADDR=192.0.2.50
PREFIX=24
GATEWAY=192.0.2.1
DNS1=192.0.2.53
HWADDR=$MAC
EOF
fi

# ---------------------------------------------------------------------------
say "data"
D=$T/srv/hcimig-data
mkdir -p $D/ordinary $D/check
# About 1 GiB of ordinary data: some incompressible, some text.
for i in 1 2; do head -c 256M /dev/urandom > $D/ordinary/blob$i.bin; done
for i in 1 2 3 4; do head -c 96M /dev/urandom | base64 -w 76 > $D/ordinary/text$i.txt; done
# A few hundred MiB in many files of varied size.
i=0; total=0
while [ $total -lt $((320*1024*1024)) ]; do
  i=$((i+1)); sz=$(( (i * 7919) % (3*1024*1024) + 4096 ))
  sub=$D/check/d$((i % 16)); mkdir -p $sub
  head -c $sz /dev/urandom > $sub/f$i.dat; total=$((total+sz))
done
(cd $T && find srv/hcimig-data -type f | sort | xargs sha256sum) > $T/root/manifest.sha256
chmod 600 $T/root/manifest.sha256
say "data: $(du -sm $D | cut -f1) MiB in $(wc -l < $T/root/manifest.sha256) files"

# ---------------------------------------------------------------------------
say "SELinux labels"
# /proc stays mounted: the emulator that runs amd64 programs here needs it.
for m in run dev sys; do umount -l $T/$m; done
chroot $T /sbin/setfiles -F -e /boot/efi -e /proc -e /sys -e /dev -e /run \
  /etc/selinux/targeted/contexts/files/file_contexts /
umount -l $T/proc
rm -f $T/.autorelabel
getfattr -n security.selinux --only-values $T/etc/shadow; echo
getfattr -n security.selinux --only-values $T/boot/initramfs-$KNEW.x86_64.img; echo
getfattr -n security.selinux --only-values $T/srv/hcimig-data/ordinary/blob1.bin; echo

say "finishing"
sync
umount -R $T
vgchange --config "$LVMCFG" -an $VG >/dev/null
losetup -d "$LOOP"; LOOP=
fstrim_hint=$(du -h "$IMG" | cut -f1)
say "image: $fstrim_hint on disk; copying out sparse"
cp --sparse=always "$IMG" /out/$NAME.raw
rm -f "$IMG"
echo "kernels: $KOLD $KNEW" > /out/$NAME.txt
echo "machine-id: $MID" >> /out/$NAME.txt
say "done"
