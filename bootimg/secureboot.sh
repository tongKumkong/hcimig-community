#!/bin/sh
# Called by grub-mkrescue in place of xorriso (Dockerfile, SECURE_BOOT=1): puts
# signed boot loaders into the image before it is written, so that a UEFI
# machine starts it with Secure Boot on:
#
#   shim, signed by Microsoft -> Ubuntu's GRUB for CDs, signed by Canonical
#   -> /boot/vmlinuz, Ubuntu's own kernel, signed by Canonical
#
# The loader that grub-mkrescue builds is signed by nobody. The signed GRUB has
# its modules built in and takes none from the medium; it finds the medium by
# the file /.disk/info and reads the same menu, /boot/grub/grub.cfg. A start
# with BIOS is not touched.
set -e
for d in "$@"; do
  [ -f "$d/efi.img" ] || continue
  b=$d/efi/boot; mkdir -p "$b" "$d/.disk"
  [ -e "$d/.disk/info" ] || echo hcimig > "$d/.disk/info"
  rm -f "$b"/*.efi "$d/efi.img"
  cp -L /usr/lib/shim/shimx64.efi.signed.latest "$b/bootx64.efi"
  cp -L /usr/lib/shim/mmx64.efi "$b/mmx64.efi"
  cp -L /usr/lib/grub/x86_64-efi-signed/gcdx64.efi.signed "$b/grubx64.efi"
  # The EFI partition: the same three files, on a FAT file system of 8 MB.
  mformat -C -i "$d/efi.img" -T 16384 -h 16 -s 32 ::
  mcopy -s -i "$d/efi.img" "$d/efi" ::/
done
exec xorriso "$@"
