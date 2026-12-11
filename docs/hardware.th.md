# เซิร์ฟเวอร์จริง: boot image ครอบคลุมอะไรบ้าง

> hcimig เป็นเครื่องมือที่ชุมชนผู้ใช้ดูแลกันเอง ไม่ใช่ผลิตภัณฑ์ทางการของ Sangfor และไม่อยู่ในขอบเขตการสนับสนุนของ Sangfor
> (hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.)

boot image (`hcimig-boot.iso`) ใช้เปิดได้ทั้ง VM และเซิร์ฟเวอร์จริง เซิร์ฟเวอร์จริงเปิดจาก image ได้ในฐานะ **ต้นทาง**
(อ่านดิสก์ขณะที่ระบบของเครื่องปิดอยู่) หรือ **ปลายทาง** (เขียนสำเนาลงดิสก์ของเครื่อง เช่น เครื่องที่จะรับระบบไปใช้
หรือเครื่องเดิมที่ระบบถูกย้ายกลับ) เอกสารนี้บอกว่า image มีไดรเวอร์และ firmware ของฮาร์ดแวร์อะไร ตรวจอย่างไร
อะไรที่รันจริงแล้วและอะไรที่ยังไม่ได้รัน วิธีเปิดเซิร์ฟเวอร์จาก image และการย้ายคงระบบที่คัดลอกมาไว้ตามเดิมบนปลายทางแบบนี้อย่างไร
ภาษาอังกฤษ: [hardware.md](hardware.md)

## 1. สิ่งที่อยู่ใน image และวิธีเปิดเซิร์ฟเวอร์จาก image

image คือ kernel 64-bit ของ Ubuntu พร้อมไดรเวอร์ storage และการ์ดเครือข่ายแบบสายทั้งหมด (ไม่มีไดรเวอร์เสียง กราฟิก
wireless, Bluetooth และ InfiniBand) การ build จะล้มเหลวถ้าไดรเวอร์ในตารางด้านล่าง หรือสิ่งที่ไดรเวอร์นั้นต้องใช้
ไม่อยู่ใน image (`bootimg/hardware/check.sh`)

| | ไดรเวอร์ที่การ build ตรวจ |
|---|---|
| ดิสก์และตัวควบคุม | SATA และ NVMe (`ahci`, `ata_piix`, `nvme`, Intel VMD `vmd`); Broadcom/LSI MegaRAID และ SAS HBA (`megaraid_sas`, `mpt3sas`, `mpi3mr`, `mptsas`, `mptspi`, `megaraid_mbox`); HPE Smart Array (`hpsa`, `smartpqi`); Adaptec/Microchip (`aacraid`, `smartpqi`, `aic7xxx`, `pm80xx`); Areca (`arcmsr`); Intel C600 SAS (`isci`); Marvell (`mvsas`); 3ware (`3w_9xxx`, `3w_sas`); Fibre Channel HBA (`qla2xxx`, `lpfc`); USB stick และ virtual media (`usb_storage`, `uas`) |
| การ์ดเครือข่าย | Intel (`e1000`, `e1000e`, `igb`, `igc`, `ixgbe`, `i40e`, `ice` และ virtual function `igbvf`, `ixgbevf`, `iavf`); Broadcom (`tg3`, `bnx2`, `bnx2x`, `bnxt_en`); Mellanox/NVIDIA (`mlx4_en`, `mlx5_core`); QLogic/Marvell (`qede`, `qlcnic`); Emulex (`be2net`); Cisco VIC (`enic`); Solarflare (`sfc`); Netronome (`nfp`); Chelsio (`cxgb4`); Realtek (`r8169`); Aquantia (`atlantic`) |
| ฮาร์ดแวร์เสมือน | VirtIO, VMware (`vmw_pvscsi`, `vmxnet3`), Hyper-V (`hv_storvsc`, `hv_netvsc`), Xen |
| ส่วนเสริม | `bonding`, `8021q` (VLAN), `dm_multipath`, md RAID 1/5/6/10, LVM; คีย์บอร์ด USB และคีย์บอร์ดเสมือนของ remote console (`xhci_pci`, `ehci_pci`, `uhci_hcd`, `ohci_pci`, `usbhid`) |

**Firmware** การ์ดบางรุ่นใช้งานไม่ได้ หรือใช้ได้ไม่ครบ ถ้าไม่มีไฟล์ที่ไดรเวอร์ต้องโหลด: Broadcom NetXtreme II
(`bnx2`, `bnx2x`) และ QLogic FastLinQ (`qed`/`qede`) จะไม่มี link, Intel E810 (`ice`) จะอยู่ใน "safe mode",
QLogic Fibre Channel บางรุ่น (`qla2xxx`) จะไม่เริ่มทำงาน image มีไฟล์ที่ไดรเวอร์ storage และเครือข่ายของตัวเองระบุชื่อไว้
และมีเฉพาะไฟล์เหล่านั้น: 136 ไฟล์สำหรับ 34 ไดรเวอร์ ประมาณ 10 MB นำมาจากแพ็กเกจ firmware ของ Ubuntu เองตอน build image
(`bootimg/hardware/pick-firmware.sh`) รายการอยู่ใน image ที่ `/usr/share/hcimig/hardware-firmware.txt`
การ build จะล้มเหลวถ้าขาดไฟล์ของ `bnx2`, `bnx2x`, `tg3`, `qed`, `ice`, `qla2xxx`, `cxgb4`, `r8169` หรือ `nfp`

**firmware เป็นชุดแยกต่างหาก และโหลดเฉพาะเมื่อจำเป็น** เป็นไฟล์เดียวบนสื่อ (`boot/hardware.img` ขนาด 9 MB)
ไม่ได้เป็นส่วนหนึ่งของระบบที่ทุกการเปิดเครื่องโหลดเข้าหน่วยความจำ

- บน **เครื่องจริง** (processor ไม่ได้บอกว่ามี hypervisor รันอยู่) จะโหลดเองและแจ้งบนจอว่า
  "this is a physical machine: loading the firmware ..."
- บน **VM** จะไม่โหลด VM จึงไม่ต้องใช้หน่วยความจำมากกว่าเดิม
- รายการในเมนูบูต **"PHYSICAL SERVER: start with the hardware firmware loaded"** จะโหลดเสมอ (สำหรับเครื่องที่ตรวจไม่พบว่าเป็นเครื่องจริง
  หรือ VM ที่ส่งการ์ดจริงเข้าไปแบบ passthrough) ส่วน `hcimig.hardware=0` ใน kernel command line จะไม่โหลดเลย
- ถ้าโหลดไม่ได้ (หน่วยความจำไม่พอ หรือสำเนาเสียหาย) การเปิดเครื่องจะทำต่อโดยไม่มีชุดนี้ และแจ้งให้ทราบ
- สำหรับ network boot ให้ใส่ `hardware.img` เป็น initrd ตัวที่สองต่อจาก `initrd.img`

ตัวไดรเวอร์อยู่ในระบบเหมือนที่เคยเป็นมา ไดรเวอร์จะถูกโหลดเข้า kernel ก็ต่อเมื่อมีอุปกรณ์ของมันอยู่จริง

- firmware ถูกโหลดเข้าหน่วยความจำของการ์ดเฉพาะช่วงที่ image ทำงาน ไม่มีการเขียนลง flash ของการ์ด ไม่อัปเดต firmware
  ไม่อ่านและไม่เปลี่ยนการตั้งค่าของ RAID controller
- ตั้งใจไม่ใส่: firmware ของกราฟิก wireless และ Bluetooth (หลายร้อย MB ในขณะที่ image ทำงานจากหน่วยความจำ)
  และ firmware ของชิป *switch* เครือข่าย (Mellanox Spectrum)
- ไดรเวอร์ระบุชื่อไว้แต่ Ubuntu ไม่ได้แจกไฟล์ จึงไม่อยู่ใน image: `aic94xx` (Adaptec 94xx SAS sequencer), `wd719x`,
  `qt2025` และไฟล์ PHY หนึ่งไฟล์ของ `tn40xx` (Tehuti 10G ที่ใช้ PHY ดังกล่าว), ตัวโหลดของ USB 3 controller Renesas uPD72020x
  ถ้ามีช่องว่างแบบนี้เกิดขึ้นใหม่ การ build จะล้มเหลวจนกว่าจะมีคนตรวจ
- ไดรเวอร์ของตัวควบคุมดิสก์และ RAID ของเซิร์ฟเวอร์ (`megaraid_sas`, `mpt3sas`, `mpi3mr`, `hpsa`, `smartpqi`, `aacraid`,
  `ahci`, `nvme`, `lpfc`) ไม่ต้องใช้ไฟล์ firmware เช่นเดียวกับ `e1000e`, `igb`, `ixgbe`, `i40e`, `mlx5_core`, `bnxt_en`

**ตัวเครื่อง** ต้องมี processor 64-bit และหน่วยความจำ 1.1 GB ขึ้นไป ใช้ได้ทั้ง UEFI และ BIOS
USB stick หรือดิสก์เสมือนที่ใช้เปิดเครื่อง (label `HCIMIG`) จะถูกเว้นไว้: ไม่อยู่ในดิสก์ที่ต้นทางคัดลอก และไม่อยู่ในดิสก์ที่ปลายทางเขียนทับ **ต้องปิด Secure Boot**
ระหว่างที่ image ทำงาน เพราะ boot loader ของ image ไม่ได้เซ็น hardware RAID controller แสดง logical drive เป็นดิสก์
hcimig คัดลอก logical drive เหล่านั้น ไม่ใช่ดิสก์จริงที่อยู่ข้างหลัง

### เปิดเซิร์ฟเวอร์จาก image

| เซิร์ฟเวอร์เป็น | เปิดจาก |
|---|---|
| **ต้นทาง** | `hcimig-source.iso` จาก web console: เพิ่มเครื่อง > **เครื่องที่ปิดอยู่** เปิดขึ้นมาเป็น SOURCE รายงานตัวกับ manager เอง และอ่านดิสก์อย่างเดียว |
| **ปลายทาง** | image ของการย้ายนั้น: ตั้งการย้ายโดยเลือกปลายทาง **Manual: สร้าง VM เอง** แล้วในหน้าของการย้ายกด **ดาวน์โหลด boot image ของ VM ใหม่เครื่องนี้** (ทำไว้ให้การย้ายนั้นเท่านั้น รหัสในนั้นใช้ได้ครั้งเดียว) |

ทั้งสองแบบมี address ของ manager และรหัสอยู่ในตัว ถ้าเครือข่ายของเซิร์ฟเวอร์ไม่มี DHCP หรือใช้ tagged VLAN หรือ bond:
สำหรับต้นทางให้ใส่ค่าลงใน image ก่อนดาวน์โหลด สำหรับปลายทางให้ตั้งบน console (ปุ่ม **2**; หัวข้อ 5)
ส่วน `hcimig-boot.iso` ธรรมดาของ release (อยู่ใน `hcimig-other-files.zip`) ไม่มี manager และเปิดเป็น DESTINATION:
เลือกบทบาทในเมนูบูต แล้วตั้ง manager บน console (ปุ่ม **3** ใช้ address และ secret จากหน้าเพิ่มเครื่อง)

- **Virtual media** ของ remote console ของเซิร์ฟเวอร์ (iDRAC, iLO, XClarity, BMC): ต่อ ISO เป็น CD เสมือนแล้วบูตจากนั้น
- **USB stick:** เขียน ISO ลง stick แบบไบต์ต่อไบต์ (`dd if=hcimig-source.iso of=/dev/sdX bs=4M` หรือโหมด "DD image"
  ของโปรแกรมเขียน) บูตจาก stick ได้ทั้ง BIOS และ UEFI
- **Network boot (PXE, iPXE):** โฟลเดอร์ `network-boot/` ใน `hcimig-other-files.zip` มี `vmlinuz`, `initrd.img` และ
  `hardware.img` ให้โหลด `vmlinuz` กับ `initrd.img` และบนเซิร์ฟเวอร์จริงให้ใส่ `hardware.img` เป็น initrd ตัวที่สอง
  เพราะทางนี้ไม่มีอะไรโหลดให้เอง ใส่ kernel command line แบบเดียวกับเมนูบูต: `console=tty0 console=ttyS0,115200
  systemd.gpt_auto=0 systemd.swap=0 initramfs_options=size=200%` (ถ้าไม่มีตัวสุดท้าย kernel 7.0 จะสร้าง root ในหน่วยความจำ
  เล็กเกินกว่าระบบ) ใส่บทบาท (`hcimig.mode=source`; ถ้าไม่ใส่จะเป็น DESTINATION) และค่าตั้งที่ปกติอยู่ใน image ในรูป
  `hcimig.<key>=<value>` (`hcimig.manager=`, `hcimig.enroll=`, `hcimig.ip=` ...) หรือตั้ง manager บน console (ปุ่ม **3**)
  ระบบทั้งหมดถูกโหลดในครั้งเดียว เหมือน "compatibility start" ในเมนูบูต

## 2. ตรวจอย่างไร และอะไรที่ยังไม่ได้รัน

| การตรวจ | สิ่งที่ยืนยันได้ |
|---|---|
| การ build (`bootimg/hardware/check.sh`) | ไดรเวอร์ทุกตัวในตารางข้างบนโหลดได้ใน kernel ของ image พร้อมทุกอย่างที่ต้องใช้ และไฟล์ firmware อยู่ใน image |
| ชุดทดสอบบน emulator (`bootimg/test/matrix.sh`, QEMU) | image เปิดได้และเห็นดิสก์กับการ์ดเครือข่ายบน: LSI MegaRAID SAS 1078 และ 2108 (`megaraid_sas`), NVMe, AHCI; Intel 82576 (`igb`), 82574L (`e1000e`), `vmxnet3`; BIOS และ UEFI; เปิดจาก CD (IDE, SATA, VirtIO-SCSI) และจาก USB stick แบบที่ virtual media ของเซิร์ฟเวอร์แสดง (xHCI, EHCI); ด้วยหน่วยความจำ 1024 MB **LSI SAS 1068 (`mptsas`): ไดรเวอร์โหลดได้และ controller ของ emulator ทำงาน แต่ไม่พบดิสก์ที่อยู่หลัง controller** (kernel 7.0 พร้อมคำเตือนของ kernel ในไดรเวอร์) ยังไม่ทราบว่า SAS 1068 ของจริงจะพบดิสก์หรือไม่ |
| แล็บ | เฉพาะ VM บน Sangfor HCI และ VMware ESXi |
| Network boot | ยังไม่ได้รัน |

**โครงการยังไม่เคยเปิดเซิร์ฟเวอร์จริงจาก image นี้** ฮาร์ดแวร์ HPE Smart Array, Broadcom NetXtreme, QLogic, Mellanox, Emulex
และ Fibre Channel ไม่มีรุ่นจำลองใน emulator สำหรับฮาร์ดแวร์เหล่านี้มีเพียงการตรวจตอน build เท่านั้น
การเปิดครั้งแรกบนเซิร์ฟเวอร์แต่ละรุ่นจึงควรรายงานผลกลับมา (หัวข้อ 3)

## 3. เมื่อไม่พบดิสก์หรือการ์ด

เปิด shell จากเมนูบน console ของ image (ปุ่ม **s**) แล้วตรวจ

```
lspci -nnk | grep -A3 -E 'RAID|SAS|SATA|Non-Volatile|Ethernet|Fibre'   # อุปกรณ์แต่ละตัวและไดรเวอร์ที่ใช้
dmesg | grep -i -E 'firmware|failed to load'                          # ไฟล์ที่ไดรเวอร์ขอแต่ไม่ได้
lsblk -o NAME,SIZE,TYPE,TRAN,MODEL                                     # ดิสก์ที่ image เห็น
```

อุปกรณ์ที่ไม่มีบรรทัด "Kernel driver in use" คืออุปกรณ์ที่ image ไม่มีไดรเวอร์ ส่วนบรรทัด "firmware ... failed to load"
บอกชื่อไฟล์ที่ขาด ส่งผลลัพธ์ทั้งสองพร้อมรุ่นของเซิร์ฟเวอร์มา แล้วไดรเวอร์หรือไฟล์นั้นจะถูกเพิ่มในรายการใน `bootimg/hardware/`
ระหว่างนั้นให้ใช้พอร์ตอื่น (พอร์ต Intel บนเมนบอร์ดไม่ต้องใช้ firmware) หรือแสดงดิสก์ผ่านโหมดของ controller ที่ image รู้จัก

## 4. ปลายทางที่เป็นเครื่องจริง: คงระบบที่คัดลอกมาไว้ตามเดิม

สิ่งที่ hcimig เพิ่มเข้าไปในระบบที่คัดลอกมานั้นมีไว้สำหรับฮาร์ดแวร์เสมือนของแพลตฟอร์ม: ไดรเวอร์ VirtIO, ramdisk ที่หาดิสก์ VirtIO เจอ,
ชื่อและการตั้งค่าของการ์ดเครือข่ายใหม่, เครื่องมือของแพลตฟอร์ม, boot entry บนเซิร์ฟเวอร์จริง และสำหรับระบบที่ย้ายกลับไปที่เดิม
สิ่งเหล่านี้ผิดหรือไม่ต้องการ ดังนั้น

- **ค่าเริ่มต้นคือปรับระบบ** ปลายทางทุกแบบจะถูกปรับระบบ เว้นแต่เข้าข้อใดข้อหนึ่งในสองข้อถัดไป
- **ฮาร์ดแวร์จริงจะถูกคงไว้ตามเดิมเป็นค่าเริ่มต้น:** เครื่องปลายทางที่รายงานว่าเป็นเครื่องจริง (processor ไม่มี flag ของ hypervisor
  และ firmware ไม่ได้ระบุชื่อแพลตฟอร์มเสมือน บันทึกจะระบุผู้ผลิตกับรุ่น)
- **เลือกเองได้กับปลายทางทุกแบบ:** "คงระบบที่คัดลอกมาไว้ตามเดิม" ในฟอร์มตั้งค่า (ใต้ "ตัวเลือกขั้นสูง" ปิดไว้เป็นค่าเริ่มต้น)
  หรือ `adapt=off` ด้วย `hcimig ctl create --set adapt=off` หรือ API
- **ในทางกลับกัน:** `adapt=on` สั่งให้ปรับระบบแม้ปลายทางเป็นเครื่องจริง (ปรับเหมือน VM ของแพลตฟอร์ม แต่ไม่วางเครื่องมือของแพลตฟอร์ม)

คงไว้ตามเดิมหมายความว่า: ไม่ใส่ไดรเวอร์ ไม่สร้าง ramdisk ใหม่ ไม่เปลี่ยนชื่ออุปกรณ์หรือชื่อการ์ดเครือข่าย ไม่ตั้งค่าเครือข่าย
ไม่วางเครื่องมือ ไม่เขียน boot entry และ software RAID ถูกคัดลอกตามเดิม สิ่งที่ยังทำ: อ่าน partition table ใหม่,
ย้าย backup header ของ GPT ไปท้ายดิสก์ที่ใหญ่กว่า และลบ agent ของ hcimig ออกจากสำเนาเมื่อต้นทางรัน agent และการย้ายไม่ได้เลือกเก็บไว้
รายการที่แน่นอนอยู่ใน [changes.th.md](changes.th.md) หัวข้อ 4.2a

ข้อยกเว้นหนึ่งข้อของ "โดยอัตโนมัติ": การย้ายที่เปลี่ยน software RAID เป็นดิสก์ธรรมดาจะถูกปรับระบบแม้ปลายทางเป็นเครื่องจริง
เพราะต้องบอกระบบเรื่องดิสก์ของมัน ถ้าต้องการส่ง RAID ไปยังเครื่องจริงโดยไม่เปลี่ยน ให้เลือก "คงไว้ตามเดิม" (ชุด RAID จะถูกคัดลอกตามเดิม)

ระบบที่คัดลอกมาต้องมีไดรเวอร์ของตัวควบคุมดิสก์และการ์ดเครือข่ายของปลายทางอยู่ในตัวเอง ซึ่งมีอยู่แล้วเมื่อกลับไปยังเซิร์ฟเวอร์
หรือแพลตฟอร์มที่เคยรันมาก่อน ระบบที่มาจาก VM และไม่เคยรันบนเซิร์ฟเวอร์เครื่องนั้นอาจเปิดไม่ขึ้น hcimig ไม่ใส่ไดรเวอร์ของ controller จริง
ให้ระบบ (ดูหัวข้อ 6)

บน VM ที่ hcimig สร้างบนแพลตฟอร์ม ระบบที่คงไว้ตามเดิมจะได้ดิสก์ IDE เพราะ VM ใหม่จะได้ดิสก์ VirtIO ก็ต่อเมื่อการปรับระบบ
พบไดรเวอร์ของมัน ซึ่งกรณีนี้ไม่ได้ตรวจอะไรเลย ข้อยกเว้นคือเครื่องต้นทางที่ดิสก์ของตัวเองเป็นดิสก์ VirtIO ทั้งหมด (agent ของ
เครื่องบอกเอง เช่น Linux VM บน KVM หรือ HCI): ระบบนั้นทำงานด้วยไดรเวอร์ VirtIO อยู่แล้ว ดิสก์ของ VM ใหม่จึงเป็น VirtIO ด้วย
ระบบที่ ramdisk ไม่มีไดรเวอร์ IDE จะเปิดจาก IDE ไม่ขึ้น ให้ใช้การย้ายแบบปรับระบบ หรือเปลี่ยนชนิดดิสก์ของ VM เองบนแพลตฟอร์ม
เครื่องที่มีดิสก์มากกว่าสามลูกคงไว้ตามเดิมบน IDE ไม่ได้เลย (IDE แสดงให้ระบบเห็นสามลูก ดู
[after-migration.th.md](after-migration.th.md) หัวข้อ 3.3) กรณีนี้ถูกปฏิเสธตั้งแต่ตอนตั้งค่า และจะไม่ใส่ image
เครื่องมือของแพลตฟอร์มในไดรฟ์ CD ของ VM แบบนี้ด้วย

การตั้งค่าเครือข่ายก็เป็นของเครื่องต้นทางเช่นกัน ระบบที่ผูกการตั้งค่ากับ MAC address ของการ์ดเดิม (udev rules หรือ
`HWADDR` บน Linux รุ่นเก่า, IP แบบกำหนดเองบน adapter ของ Windows) จะเปิดขึ้นมาโดยไม่มีเครือข่ายบนการ์ดใหม่
รายงานของการย้ายบอกเรื่องนี้ไว้ในหัวข้อ "สิ่งที่ต้องทำต่อ"

รันจริงบนแล็บทดสอบ (CentOS 6.6 ที่มี md RAID สามชุดบนดิสก์สี่ลูก ไปยัง VM บน HCI แบบคงไว้ตามเดิม): ดิสก์ของ VM ใหม่
เป็น VirtIO เพราะดิสก์ของเครื่องต้นทางเป็น VirtIO ระบบเปิดขึ้นเองพร้อมดิสก์ครบสี่ลูกและ RAID ครบทั้งสามชุด และการเทียบไฟล์ทีละไฟล์
กับเครื่องต้นทางไม่พบการเปลี่ยนแปลง (fstab, mdadm.conf, ramdisk, ไฟล์ของ boot loader, ไฟล์เครือข่าย, รายการแพ็กเกจ;
หายไปเฉพาะ agent ของ hcimig เอง) การ์ดใหม่กลายเป็น `eth1` และไม่ทำงาน เพราะ rule ที่คัดลอกมาเก็บชื่อ `eth0` ไว้ให้การ์ดของ
เครื่องต้นทาง เครื่องเดียวกันเมื่อเลือก IDE ถูกปฏิเสธตั้งแต่ตอนตั้งค่า **ยังไม่ได้รัน:** คำเตือนเมื่อเพิ่งรู้ตอน cutover ว่าดิสก์มากกว่า
สามลูกจะอยู่บน IDE และปลายทางที่เป็นเครื่องจริงทุกแบบ

## 5. พอร์ต trunk หรือ port-channel: VLAN tag และ bond

พอร์ตของเซิร์ฟเวอร์มักไม่ใช่ access port ธรรมดา: เครือข่ายที่ manager อยู่อาจมาเป็น tagged VLAN หรือสองพอร์ตรวมเป็น
port-channel เดียว บอก image ได้ทั้งบนหน้าจอ console และในค่าตั้งของ image ส่วนนี้ไม่จำเป็นสำหรับ VM

**บน console:** ปุ่ม **2** ("Address, VLAN, bond") ถามตามลำดับนี้:

1. *Bond these cards* (ถามเฉพาะเครื่องที่มีการ์ดสองใบขึ้นไป): ชื่อการ์ดที่จะรวมเป็นหนึ่ง (`bond0`) แล้วถามโหมด
   **LACP** (802.3ad) เมื่อพอร์ตบนสวิตช์เป็น port-channel เดียวกัน; **active-backup** เมื่อเป็นพอร์ตธรรมดาสองพอร์ต
   (ไม่ต้องตั้งค่าอะไรบนสวิตช์ พอร์ตหนึ่งรับส่งข้อมูล อีกพอร์ตรับช่วงเมื่อพอร์ตแรกหลุด)
2. *VLAN tag* (1 ถึง 4094 เว้นว่างถ้าไม่มี) ถ้าสวิตช์ประกาศตัว (LLDP) คำถามจะแสดง VLAN ที่สวิตช์บอกสำหรับพอร์ตนั้นเป็นคำใบ้
3. *IP address* ถ้ามี tag หรือ bond เว้นว่างได้: จะขอ address ด้วย DHCP บน VLAN หรือ bond นั้น Gateway และ DNS
   เหมือนเดิม

จากนั้นหน้าจอจะแสดงการ์ดแต่ละใบว่าไปอยู่ที่ใด ("in bond0", "carries vlan20") และมีแถวของ bond และ VLAN พร้อม address
ถ้าเลือก LACP แล้วสวิตช์ไม่ตอบ หน้าจอจะบอกและแนะนำ active-backup ปุ่ม **1** ("Retry DHCP") ยกเลิกทั้งหมด:
กลับเป็น DHCP ธรรมดาบนทุกการ์ด

**ในค่าตั้งของ image** (สำหรับเครื่องที่ไม่มีคนนั่งหน้าจอ): `vlan=20`, `bond=eno1,eno2`, `bond_mode=lacp` หรือ `backup`
ใช้คู่กับ `ip=`, `gw=`, `dns=`, `nic=`:

```
hcimig iso --base hcimig-boot.iso --out server7.iso mode=source manager=... enroll=@code.txt \
    bond=eno1,eno2 bond_mode=lacp vlan=20 ip=192.0.2.50/24 gw=192.0.2.1
```

web console เขียนค่าเดียวกันลงใน image ของต้นทางที่ให้ดาวน์โหลด: เพิ่มเครื่อง > **เครื่องที่ปิดอยู่** หัวข้อ "ไม่มี DHCP, ใช้ VLAN tag
หรือ bond? ใส่ไว้ใน ISO" มีช่อง IP และถัดลงมาคือ VLAN tag, การ์ดของ bond, โหมด bond และการ์ด manager จะปฏิเสธการดาวน์โหลด
ที่มีค่าซึ่ง image ใช้ไม่ได้ (`GET /dl/site.iso?vlan=&bond=&bond_mode=&nic=`)

key เดียวกันใช้บน kernel command line ได้ในรูป `hcimig.vlan=20` เป็นต้น (ที่ boot menu กด `e`) ชื่อการ์ดเป็น pattern ได้
(`bond=en*`; pattern เดียวพอสำหรับ bond แต่ชื่อการ์ดใบเดียวไม่พอ) ถ้ามี `vlan=` แต่ไม่มี `nic=` และไม่มี bond tag จะอยู่บนการ์ดใบแรก ค่าที่ใช้ไม่ได้ (tag นอกช่วง 1 ถึง 4094,
bond ที่มีการ์ดใบเดียว) จะไม่ถูกใช้เลย: เครื่องเริ่มด้วย DHCP บนทุกการ์ด

**สิ่งที่ถูกเก็บไว้:** manager ที่มี data disk เก็บค่าที่ตั้งบน console รวมทั้ง tag และ bond ส่วนต้นทางหรือปลายทางที่เริ่มจาก
image ไม่เก็บอะไรข้ามการเริ่มเครื่อง: ค่าตั้งมาจาก image หรือพิมพ์ใหม่

**ตรวจอย่างไร:** ตรวจไฟล์ที่ image เขียนในแต่ละกรณี (`scripts/test-bootimg-net.sh`) และบน emulator เริ่มเครื่องสองครั้ง
(`bootimg/test/matrix.sh`) `net-bond-vlan`: การ์ดสองใบเป็น bond แบบ active-backup จากค่าตั้งของ image มี tag 20 บน bond
และ address แบบกำหนดเองบน tag; อุปกรณ์ถูกสร้าง address อยู่บน VLAN และ bond ใช้ MAC address ของการ์ดใบแรก
(ไม่เช่นนั้น systemd จะสร้าง MAC ขึ้นเอง ซึ่ง DHCP reservation หรือ port security ของสวิตช์ไม่รู้จัก) `net-console-dialog`:
ทำแบบเดียวกันผ่านหน้าจอ console บนเครื่องที่เริ่มด้วย DHCP ธรรมดา แล้วกดปุ่ม 1 หลังจากนั้นไม่เหลือ bond หรือ VLAN
และการ์ดได้ address จาก DHCP อีกครั้ง **ยังไม่ได้รัน:** การรับส่งข้อมูลผ่านพอร์ต tagged จริง และ LACP กับสวิตช์จริง
emulator ไม่มีทั้งสองอย่าง

## 6. สิ่งที่ยังไม่ครอบคลุม

- **การปรับระบบ*สำหรับ*เซิร์ฟเวอร์จริง** (ใส่ไดรเวอร์ของ controller ปลายทางลงใน ramdisk ของ Linux หรือเปิดใช้ไดรเวอร์ storage
  ที่มากับ Windows): ยังไม่ได้สร้าง ระบบจะถูกปรับสำหรับแพลตฟอร์ม หรือคงไว้ตามเดิม
- **VLAN หรือ bond มากกว่าหนึ่งชุด, bridge, jumbo frame ที่ตั้งจาก console:** console และค่าตั้งของ image รองรับ bond
  หนึ่งชุด tag หนึ่งค่า และ address หนึ่งค่า (หัวข้อ 5) นอกเหนือจากนั้นให้พิมพ์เองใน shell ของ image (`ip link`)
  หรือใช้พอร์ตธรรมดาในช่วงที่คัดลอก
- **LSI SAS 1068 และรุ่นใกล้เคียง (`mptsas`: Dell SAS 5/6, HBA รุ่นเก่าของ HP และ IBM):** ไม่พบดิสก์บน emulator กับ kernel นี้
  (หัวข้อ 2) ถ้า controller แบบนี้ไม่แสดงดิสก์ ให้ส่งผลลัพธ์ตามหัวข้อ 3 มา controller รุ่นเดียวกันที่อยู่ในโหมด RAID มักเป็น MegaRAID
  (`megaraid_sas`) ซึ่งพบดิสก์ได้
- **SAN multipath:** LUN ที่เห็นผ่านหลาย path จะปรากฏเป็นหลายดิสก์ hcimig ไม่รวม path เข้าด้วยกัน ให้เหลือ path เดียวระหว่างคัดลอก
- **Secure Boot:** ปิดในช่วงที่ image ทำงาน (หัวข้อ 1)
