#!/bin/bash
# Run while the boot image is built (Dockerfile), after pick-firmware.sh:
# the build fails when the image could not start a kind of machine it is
# meant for. It checks, for the image's own kernel:
#   - every driver below can be loaded (it is in the image with everything
#     it depends on, or built into the kernel);
#   - every firmware file the drivers under FIRMWARE name is in the
#     hardware pack (/hcimig-hardware at this point of the build).
# The lists are the hardware hcimig says it covers (docs/hardware.md): a
# line is added here when a machine in the field needed something else.
set -u
KVER=$(cat /etc/hcimig-kernel)
LIST=/usr/share/hcimig/hardware-firmware.txt
FW=/hcimig-hardware/usr/lib/firmware
fails=0

# Disks and their controllers.
STORAGE="ahci ata_piix nvme vmd sd_mod sr_mod usb_storage uas
  megaraid_sas mpt3sas mpi3mr mptsas mptspi hpsa smartpqi aacraid arcmsr isci mvsas pm80xx 3w_9xxx 3w_sas megaraid_mbox aic7xxx
  qla2xxx lpfc
  virtio_blk virtio_scsi vmw_pvscsi hv_storvsc xen_blkfront
  dm_mod dm_multipath raid1 raid456 raid10"
# Wired network cards, and what a server's port may need on top.
NETWORK="e1000 e1000e igb igc ixgbe i40e ice iavf tg3 bnx2 bnx2x bnxt_en mlx4_en mlx5_core be2net qede qlcnic enic sfc nfp cxgb4 r8169 atlantic igbvf ixgbevf
  virtio_net vmxnet3 hv_netvsc xen_netfront
  bonding 8021q"
# Keyboard at the console (also a remote console's virtual keyboard) and the
# sticks and virtual drives the image is started from.
CONSOLE="xhci_pci ehci_pci uhci_hcd ohci_pci usbhid hid_generic isofs vfat"
# For links that lose packets (modules-load.d/hcimig-net.conf).
LINK="tcp_bbr"
# Drivers whose cards do not work, or only partly, without their files.
FIRMWARE="bnx2 bnx2x tg3 qed ice qla2xxx cxgb4 r8169 nfp"
# Named by a driver, but not in Ubuntu's packages (seen 2026-12-06); these do
# not fail the build. Old revisions of a card whose current file is there.
KNOWN_MISSING="tn40xx qt2025 xhci-pci-renesas wd719x aic94xx"

for m in $STORAGE $NETWORK $CONSOLE $LINK; do
  if ! out=$(modprobe -S "$KVER" --show-depends --ignore-install "$m" 2>&1); then
    echo "hardware check: driver $m cannot be loaded in this image: $(echo "$out" | tail -1)"; fails=$((fails+1)); continue
  fi
  # Every file the load would read must be there.
  for f in $(echo "$out" | awk '$1=="insmod"{print $2}'); do
    [ -f "$f" ] || { echo "hardware check: driver $m needs $f, which is not in the image"; fails=$((fails+1)); }
  done
done
[ -s "$LIST" ] || { echo "hardware check: $LIST is missing or empty (pick-firmware.sh did not run)"; fails=$((fails+1)); }
for m in $FIRMWARE; do
  grep -q "^present $m " "$LIST" || { echo "hardware check: no firmware file at all for $m"; fails=$((fails+1)); }
  while read -r _ _ f; do
    echo "hardware check: $m names firmware $f, which is not in the image"; fails=$((fails+1))
  done < <(grep "^missing $m " "$LIST")
done
# A driver that newly lacks a file is said, not hidden: the list of known
# gaps is exact.
while read -r _ m f; do
  case " $KNOWN_MISSING " in *" $m "*) ;; *) echo "hardware check: $m names firmware $f, which Ubuntu's packages do not hold (add the package to pick-firmware.sh, or the driver to KNOWN_MISSING with the reason)"; fails=$((fails+1)) ;; esac
done < <(grep '^missing ' "$LIST" | grep -v -E "^missing ($(echo $FIRMWARE | tr ' ' '|')) ")
# A present file must be a real file with content.
while read -r _ _ f; do
  ok=0; for g in $FW/$f $FW/$f.zst $FW/$f.xz; do [ -s "$g" ] && ok=1; done
  [ "$ok" = 1 ] || { echo "hardware check: firmware $f is listed as present but is not a file with content"; fails=$((fails+1)); }
done < <(grep '^present ' "$LIST")
# The pack must not have slipped into the system itself.
[ -z "$(ls -A /usr/lib/firmware 2>/dev/null)" ] || { echo "hardware check: /usr/lib/firmware of the system is not empty: the firmware belongs in the hardware pack"; fails=$((fails+1)); }
if [ "$fails" -gt 0 ]; then echo "hardware check: FAILED, $fails problem(s)"; exit 1; fi
echo "hardware check: ok ($(echo $STORAGE $NETWORK $CONSOLE | wc -w) drivers, firmware for: $FIRMWARE)"
