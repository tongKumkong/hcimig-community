# Builds the hcimig boot image: an Ubuntu 26.04 LTS system that runs entirely
# from RAM, packed as a BIOS+UEFI bootable ISO. Build with bootimg/build.sh.
# Everything is linux/amd64.
#
# The whole root is one archive, /boot/initrd.img. The boot loader does not
# load it by default: it loads the kernel and a small first stage
# (/boot/stage1.img, see stage1/init), which reads the archive from the
# medium with Linux's own drivers. Boot loaders on some hypervisors read a
# CD at well under 1 MB/s. The "compatibility start" entries hand the same
# archive to the kernel as its initrd, as network boot does.
FROM --platform=linux/amd64 ubuntu:26.04 AS rootfs
ENV DEBIAN_FRONTEND=noninteractive
#
# The kernel packages are unpacked with busybox tar, installed for this step
# only: GNU tar in 26.04 fails with "Function not implemented" under Docker's
# x86 emulation on Apple silicon (Rosetta), so "dpkg-deb -x" cannot be used
# there. Since 7.0 all modules are in linux-modules (no linux-modules-extra);
# its extra dependencies (ZFS, v4l2loopback modules) are not taken.
RUN apt-get update && apt-get install -y --no-install-recommends \
      systemd systemd-sysv udev kmod dbus iproute2 iputils-ping netbase ca-certificates \
      util-linux fdisk gdisk parted e2fsprogs xfsprogs btrfs-progs dosfstools mtools \
      ntfs-3g libhivex-bin libwin-hivex-perl lvm2 mdadm kpartx ldmtool \
      jq attr less nano curl pciutils lsscsi file lldpd ethtool zstd xz-utils cpio pv psmisc procps bsdextrautils \
      busybox-static \
 && mkdir /tmp/k && cd /tmp/k \
 && KPKG=$(apt-cache depends linux-image-generic | awk '/Depends: linux-image-[0-9]/{print $2}') \
 && KVER=${KPKG#linux-image-} \
 && apt-get download "linux-image-$KVER" "linux-modules-$KVER" \
 && if apt-cache show "linux-modules-extra-$KVER" >/dev/null 2>&1; then apt-get download "linux-modules-extra-$KVER"; fi \
 && mkdir x && for d in *.deb; do dpkg-deb --fsys-tarfile "$d" | busybox tar -x -C x; done \
 && dpkg --purge busybox-static \
 && install -m 0644 x/boot/vmlinuz-"$KVER" /boot/vmlinuz \
 && MODSRC=$(find x -type d -path "*/modules/$KVER" | head -1) \
 && mkdir -p /usr/lib/modules && cp -a "$MODSRC" /usr/lib/modules/ \
 && cd /usr/lib/modules/"$KVER"/kernel \
 && rm -rf sound drivers/gpu drivers/media drivers/net/wireless drivers/bluetooth drivers/infiniband \
           drivers/iio drivers/staging drivers/isdn drivers/nfc drivers/comedi drivers/video \
           drivers/usb/gadget drivers/usb/serial drivers/input/joystick drivers/input/touchscreen \
           drivers/input/tablet drivers/net/can drivers/net/wwan drivers/net/ieee802154 drivers/hwmon \
           drivers/leds drivers/mtd drivers/soundwire drivers/accessibility drivers/android \
           net/wireless net/mac80211 net/bluetooth net/nfc net/can net/ieee802154 net/mac802154 \
           fs/ocfs2 fs/gfs2 fs/ceph fs/afs fs/coda fs/orangefs fs/9p fs/smb fs/nfsd \
 && depmod -a "$KVER" && echo "$KVER" > /etc/hcimig-kernel \
 && mkdir -p /hcimig-licences/doc \
 && (cd /tmp/k && ls *.deb | sed -e 's/_amd64\.deb$//' -e 's/_/ /' > /hcimig-licences/kernel-packages.txt) \
 && (cd /tmp/k/x/usr/share/doc && find . -name copyright | cpio -pdm --quiet /hcimig-licences/doc) \
 && (cd /usr/share/doc && find . -name copyright | cpio -pdm --quiet /hcimig-licences/doc) \
 && cd / && rm -rf /tmp/k /var/lib/apt/lists/* /var/cache/apt/* /usr/share/doc /usr/share/man /usr/share/locale \
 && systemctl set-default multi-user.target \
 && systemctl mask systemd-remount-fs.service systemd-fsck-root.service e2scrub_all.timer e2scrub_reap.service \
      fstrim.timer apt-daily.timer apt-daily-upgrade.timer dpkg-db-backup.timer motd-news.timer \
      mdmonitor.service mdcheck_start.timer mdcheck_continue.timer mdmonitor-oneshot.timer lvm2-monitor.service \
      xfs_scrub_all.timer systemd-networkd-wait-online.service
# (Above: the licence texts of every package are collected under
# /hcimig-licences before the documentation is removed from the root; they
# are put on the ISO, outside the system that is held in RAM. See
# licences/mknotice.sh.)
# Physical servers: the firmware files that the storage and network drivers
# ask for (hardware/pick-firmware.sh says which and why not all), collected
# under /hcimig-hardware and packed below as boot/hardware.img, which is
# loaded only on a physical machine; and a check that fails the build when
# a driver or a file of the hardware hcimig covers is missing
# (hardware/check.sh, docs/hardware.md).
COPY hardware/ /tmp/hw/
RUN apt-get update && cd /tmp && apt-get download busybox-static && dpkg -i busybox-static_*.deb \
 && bash /tmp/hw/pick-firmware.sh && bash /tmp/hw/check.sh \
 && dpkg --purge busybox-static \
 && rm -rf /tmp/hw /tmp/busybox-static_*.deb /var/lib/apt/lists/* /var/cache/apt/*
# Python comes in only because xfsprogs depends on it (for xfs_scrub_all,
# which this image never runs; its timer, enabled by default since 26.04, is
# masked above); nothing hcimig uses needs it. 35 MB less to load and to keep
# in RAM. Its removal scripts need Python themselves. Every python3 package
# goes, whatever its version (python3-dbus came with xfsprogs in 26.04).
# The same for ICU (37 MB): only xfs_scrub links it, so xfs_scrub goes too.
# Since 26.04 the system is 54 MB larger, and every MB is held in RAM.
RUN rm -f /var/lib/dpkg/info/*python3*.prerm /var/lib/dpkg/info/*python3*.postrm \
 && dpkg --purge --force-depends $(dpkg-query -W -f '${Package}\n' | grep -E '^(lib)?python3|^libicu[0-9]') \
 && rm -rf /usr/lib/python3 /usr/lib/python3.* /usr/share/python3 /usr/local/lib/python3* \
      /usr/sbin/xfs_scrub /usr/sbin/xfs_scrub_all
COPY rootfs/ /
COPY hcimig /usr/bin/hcimig
COPY agents/ /usr/share/hcimig/dist/
COPY report/ /usr/lib/hcimig/report/
RUN chmod 0755 /usr/bin/hcimig /usr/bin/hcimig-menu /usr/lib/hcimig/* && chmod 0644 /usr/share/hcimig/dist/* \
 && systemctl enable systemd-networkd.service hcimig-config.service hcimig-receiver.service hcimig-manager.service hcimig-collector.service hcimig-source.service \
 && systemctl enable serial-getty@ttyS0.service lldpd.service \
 && passwd -d root \
 && dpkg-query -W -f '${binary:Package} ${Version} ${source:Package} ${source:Version}\n' > /hcimig-licences/packages.txt

# The first stage's files, taken from the finished root (see stage1/mkstage1).
FROM rootfs AS stage1
# (Installed rather than unpacked with dpkg-deb -x: see the tar note above.)
RUN apt-get update && cd /tmp && apt-get download busybox-static && dpkg -i busybox-static_*.deb \
 && rm -rf /var/lib/apt/lists/* /tmp/busybox-static_*.deb
COPY stage1/mkstage1 /tmp/mkstage1
RUN bash /tmp/mkstage1 /stage1

FROM --platform=linux/amd64 ubuntu:26.04 AS pack
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends \
      grub-pc-bin grub-efi-amd64-bin grub-common xorriso mtools cpio zstd xz-utils \
 && rm -rf /var/lib/apt/lists/*
# SECURE_BOOT=1 (see build.sh): Ubuntu's signed boot loaders, which secureboot.sh
# puts into the image. Installed rather than unpacked: see the tar note above.
ARG SECURE_BOOT=0
RUN if [ "$SECURE_BOOT" = 1 ]; then apt-get update && apt-get install -y --no-install-recommends shim-signed grub-efi-amd64-signed && rm -rf /var/lib/apt/lists/*; fi
COPY secureboot.sh /tmp/secureboot.sh
COPY --from=rootfs / /rootfs
COPY --from=stage1 /stage1 /stage1
COPY stage1/init /stage1/hcimig-stage1/init
COPY rootfs/usr/lib/hcimig/config-rules /stage1/hcimig-stage1/config-rules
COPY grub.cfg /iso/boot/grub/grub.cfg
COPY licences/mknotice.sh /tmp/mknotice.sh
ARG VERSION=dev
# The agent the manager hands out for Linux is the very binary in /usr/bin: a
# hard link stores it once. The archive is compressed harder and with a
# 32 MB window (-19 --long=25): 18 MB smaller than with -15; the kernel
# (compatibility start, network boot) and zstd in the first stage need 32 MB
# of memory to decompress it, which is nothing next to the root it unpacks.
# stage1/init reads the size and checksum written next to the archive, and
# the same values inside the first stage tie the two to one build.
# The hardware pack is taken out of the root first: its own archive, with
# size, checksum and unpacked size for the first stage, as for the system.
RUN set -e; cd /rootfs \
 && mkdir -p /iso/boot /hw && cp -a hcimig-hardware/. /hw/ && rm -rf hcimig-hardware \
 && (cd /hw && find . -print0 | cpio --null -o -H newc -R 0:0 --quiet | zstd -T0 -19 -q > /iso/boot/hardware.img) \
 && echo "$(stat -c %s /iso/boot/hardware.img) $(sha256sum /iso/boot/hardware.img | cut -d' ' -f1) $(du -sk /hw | cut -f1)" > /stage1/hcimig-stage1/expect-hardware \
 && mkdir -p /lic && cp -a hcimig-licences/. /lic/ && rm -rf hcimig-licences \
 && loaders="grub-pc-bin grub-efi-amd64-bin grub-common" && if [ "$SECURE_BOOT" = 1 ]; then loaders="$loaders shim-signed grub-efi-amd64-signed"; fi \
 && for p in $loaders; do mkdir -p /lic/doc/$p && cp -L /usr/share/doc/$p/copyright /lic/doc/$p/copyright; done \
 && dpkg-query -W -f '${binary:Package} ${Version} ${source:Package} ${source:Version}\n' $loaders > /lic/bootloader-packages.txt \
 && sh /tmp/mknotice.sh /lic /iso/licences "$VERSION" \
 && rm -f .dockerenv && mv boot/vmlinuz /iso/boot/vmlinuz \
 && rm -f etc/resolv.conf etc/hostname etc/hosts \
 && echo hcimig > etc/hostname && printf '127.0.0.1 localhost hcimig\n' > etc/hosts && : > etc/resolv.conf \
 && echo "$VERSION" > etc/hcimig-version \
 && ln -sf usr/lib/systemd/systemd init \
 && if cmp -s usr/bin/hcimig usr/share/hcimig/dist/hcimig-linux-amd64; then ln -f usr/bin/hcimig usr/share/hcimig/dist/hcimig-linux-amd64; fi \
 && find . -xdev -print0 | cpio --null -o -H newc --quiet | zstd -T0 -19 --long=25 -q > /iso/boot/initrd.img \
 && size=$(stat -c %s /iso/boot/initrd.img) && sum=$(sha256sum /iso/boot/initrd.img | cut -d' ' -f1) \
 && echo "$size $sum" > /iso/boot/initrd.img.sum \
 && echo "$size $sum $(du -skx . | cut -f1) $VERSION" > /stage1/hcimig-stage1/expect \
 && chmod 0755 /stage1/hcimig-stage1/init \
 && cd /stage1 && find . -print0 | cpio --null -o -H newc -R 0:0 --quiet | xz -9e --check=crc32 > /iso/boot/stage1.img \
 && mkdir -p /iso/hcimig \
 && { printf '#HCIMIG-CONFIG-SLOT-v1#\n'; head -c 16360 /dev/zero | tr '\0' ' '; } > /iso/hcimig/config.json \
 && sed -i "s/@VERSION@/$VERSION/" /iso/boot/grub/grub.cfg \
 && mkdir /out && grub-mkrescue $(if [ "$SECURE_BOOT" = 1 ]; then echo --xorriso=/tmp/secureboot.sh; fi) -o /out/hcimig-boot.iso /iso -- -volid HCIMIG \
 && n=$(grep -aoF '#HCIMIG-CONFIG-SLOT-v1#' /out/hcimig-boot.iso | wc -l) \
 && if [ "$n" != 1 ]; then echo "the config slot marker occurs $n times in the ISO (must be exactly once)" >&2; exit 1; fi \
 && cp /iso/boot/vmlinuz /iso/boot/initrd.img /iso/boot/hardware.img /iso/licences/THIRD-PARTY-PACKAGES.txt /iso/licences/THIRD-PARTY-LICENSES.txt /out/ && ls -la /out /iso/boot

FROM scratch AS out
COPY --from=pack /out/ /
