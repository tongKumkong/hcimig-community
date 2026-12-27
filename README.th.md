# hcimig: ย้ายเครื่องจาก VMware, Hyper-V, Nutanix, Sangfor, เครื่อง physical และระบบรุ่นเก่า ไปยัง Sangfor HCI และ SCP

> **hcimig เป็นเครื่องมือของชุมชนผู้ใช้ ไม่ใช่ผลิตภัณฑ์ทางการของ Sangfor และไม่อยู่ในการ support ของ Sangfor**
> Sangfor, VMware, Hyper-V, Nutanix และ Windows เป็นเครื่องหมายการค้าของเจ้าของแต่ละราย

**hcimig** เป็นเครื่องมือ migration แบบ open source (Apache 2.0) ที่ใช้ได้ฟรี คัดลอกเครื่องที่กำลังทำงานหรือปิดอยู่ไปยัง **Sangfor HCI** และ
**Sangfor Cloud Platform (SCP)** ได้แก่ VM บน VMware vSphere, Microsoft Hyper-V, Nutanix AHV, server
Linux และ Windows (ทั้ง VM และเครื่อง physical) รวมถึงระบบเก่าอย่าง Windows Server 2003 และ CentOS 3
รองรับทั้ง V2V และ P2V ใช้เวลา cutover สั้น และ **ไม่ติดตั้ง driver ในเครื่องต้นทาง**

**Sangfor ไป Sangfor** ก็ทำได้: VM ที่ทำงานอยู่บน Sangfor HCI หรือ SCP ย้ายไปยัง HCI cluster อื่นหรือ SCP อื่นได้
โดยอ่านแบบ agentless ผ่าน backup interface ของ platform ระหว่างที่ VM ยังทำงานอยู่

**ดาวน์โหลด: [`hcimig-manager.iso`](https://github.com/tongKumkong/hcimig-community/releases/latest/download/hcimig-manager.iso)** (ประมาณ 200 MB, release ล่าสุด) ใช้ไฟล์นี้ไฟล์เดียวก็พอ
ส่วน agent แบบแยกไฟล์และไฟล์สำหรับ boot อยู่ใน zip ที่[หน้า release](https://github.com/tongKumkong/hcimig-community/releases/latest)

เริ่มได้ด้วยไฟล์เดียว: boot VM จาก `hcimig-manager.iso` เปิด web console เพิ่มเครื่อง ปล่อยให้คัดลอกระหว่างที่เครื่อง
ยังใช้งานอยู่ แล้ว cutover ในช่วง maintenance window

![console ของ hcimig: เพิ่ม VM จาก VMware คัดลอกระหว่างใช้งาน แล้ว cutover ไป Sangfor HCI จากนั้นย้าย VM ไป Sangfor SCP แบบไม่มี tenant และแบบเข้า tenant](docs/img/demo.gif)

*เดโมราวหนึ่งนาทีจากแล็บ (เร่งความเร็ว): เพิ่ม VM จาก VMware คัดลอกครั้งแรกระหว่างที่เครื่องยังใช้งาน มี order ใหม่เข้าเครื่องต้นทาง วางแผน cutover แล้ว cutover เริ่มเอง VM ใหม่บน HCI แสดง order เดียวกัน จากนั้นย้ายไป SCP สองแบบ: **ไม่มี tenant** และ **เข้า tenant** (เลือก tenant, group และ VPC subnet ในฟอร์ม)*

English: [README.md](README.md) · เริ่มใช้งาน: [docs/quick-start.th.md](docs/quick-start.th.md) ·
คู่มือปฏิบัติงาน: [docs/operations.th.md](docs/operations.th.md) · ข้อมูลอ้างอิง (ภาษาอังกฤษ): [docs/reference.md](docs/reference.md)

## สารบัญ

- [ทำไมต้อง hcimig](#ทำไมต้อง-hcimig)
- [ย้ายอะไรได้บ้าง](#ย้ายอะไรได้บ้าง)
- [ย้ายไปที่ไหนได้บ้าง](#ย้ายไปที่ไหนได้บ้าง)
- [เริ่มใช้งาน](#เริ่มใช้งาน)
- [ความสามารถทั้งหมด](#ความสามารถทั้งหมด)
- [ทำงานอย่างไร](#ทำงานอย่างไร)
- [สิ่งที่ต้องมีและ port](#สิ่งที่ต้องมีและ-port)
- [Command line และ API](#command-line-และ-api)
- [สิ่งที่ผ่านการใช้งานบนระบบจริงแล้ว](#สิ่งที่ผ่านการใช้งานบนระบบจริงแล้ว)
- [คำถามที่พบบ่อย](#คำถามที่พบบ่อย)
- [เอกสาร](#เอกสาร)
- [Build จาก source](#build-จาก-source)
- [Security](#security)
- [Support, licence และผู้จัดทำ](#support-licence-และผู้จัดทำ)

## ทำไมต้อง hcimig

- **ไม่มี driver ในเครื่องต้นทาง** hcimig หาส่วนที่เปลี่ยนด้วยการเทียบ hash ของ block ระหว่างต้นทางกับ VM ใหม่
  ไม่ใช้ changed-block driver ใน kernel ของต้นทาง จึงไม่ต้องรอ patch ให้ตรงกับ kernel หรือ Windows build ใหม่
  ถ้า platform หรือระบบมีบันทึกการเขียนอยู่แล้ว (VMware changed-block tracking, block trace ของ Linux kernel,
  disk trace ของ Windows, change tracking ของ Hyper-V และ SCP) hcimig ใช้บันทึกนั้นเพื่ออ่านให้น้อยลง และตรวจว่าบันทึกถูกต้อง
- **เครื่องต้นทางใช้งานได้ตลอด** การคัดลอกครั้งแรกและทุกครั้งต่อมาทำระหว่างที่เครื่องทำงาน หยุดสั้น ๆ เฉพาะตอน cutover
- **รองรับทุกระบบปฏิบัติการ** เครื่องที่รัน agent ไม่ได้ให้ boot จาก boot image ขนาดเล็กตัวเดียวกันแล้วส่ง disk ขณะปิดเครื่อง
  ครอบคลุม Windows XP / Server 2003, Linux ที่เก่ากว่า kernel 2.6.32, appliance และอะไรก็ได้ที่มี disk
- **ปรับระบบที่คัดลอกมาให้ start บน hardware ใหม่ได้** boot image ปรับ Linux และ Windows แบบ offline: driver ตอน boot,
  VirtIO, ชื่อ disk และ network card, UEFI loader, ค่า IP แบบ fixed และ guest tools ระบบอื่น (FreeBSD, pfSense, appliance)
  ถูกคัดลอกตามเดิมและ start ด้วย disk แบบ IDE และการ์ด E1000 ซึ่ง hcimig จะบอกตั้งแต่ตอนตั้งค่าพร้อมสิ่งที่ต้องเตรียม
- **ออกแบบสำหรับเครื่องหลักพัน** batch, mapping rule, wave, cutover window, account พร้อม scope
  และ limit ที่ปรับตามกำลังของแต่ละ host และ link
- **ไม่มี licence key ไม่จำกัดจำนวน VM ไม่มีวันหมดอายุ**
- **ค่าเริ่มต้นคือไม่เปลี่ยนแปลงเครื่องต้นทาง** hcimig อ่าน disk ต้นทางอย่างเดียว ผู้ปฏิบัติงานเป็นผู้เลือกว่าตอน
  cutover จะทำอะไรกับต้นทาง (ไม่ทำอะไร, ปิด network card, หรือ shutdown) และทุกการเปลี่ยนแปลงที่ hcimig ทำ
  ไม่ว่าที่ใด อยู่ใน [docs/changes.th.md](docs/changes.th.md)

## ย้ายอะไรได้บ้าง

| ต้นทาง | วิธีอ่าน | สิ่งที่อยู่ในเครื่องต้นทาง | ผ่านการใช้งานจริงแล้ว |
|---|---|---|---|
| **Linux server** (kernel 2.6.32 ขึ้นไป ทั้ง VM และ physical) | hcimig agent คำสั่งเดียว | ไฟล์โปรแกรมหนึ่งไฟล์ ลบออกหลัง cutover ไม่มี driver ไม่ต้อง restart | Debian 12, Ubuntu 16.04 / 18.04 / 20.04 / 22.04 / 24.04 / 26.04, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 / 7, Oracle Linux 9.4, Anolis OS 8.9, openEuler 24.03 |
| **Windows server หรือ PC** (Windows 7 / Server 2008 R2 ขึ้นไป) | hcimig agent ใช้ VSS shadow copy คำสั่ง PowerShell บรรทัดเดียว | ไฟล์โปรแกรมหนึ่งไฟล์ ลบออกหลัง cutover ไม่มี driver ไม่ต้อง restart | Windows Server 2008 R2, 2016, 2019, 2022, 2025, Windows 7 SP1, Windows 10 22H2 และ Windows 11 24H2 |
| **เครื่องใดก็ได้ที่ปิดอยู่** (เครื่อง physical รุ่นเก่า, appliance; ถ้าเป็น VM รุ่นเก่าบนแพลตฟอร์มด้านล่าง คัดลอกได้ขณะเปิดอยู่) | boot จาก ISO ในโหมด SOURCE หรือส่งไฟล์ disk image | ไม่มี | Windows Server 2003 R2 และ 2008 SP2, Windows Server 2012 R2 (ไฟล์ disk image), CentOS 3.9 / 4.8 / 5.4, Ubuntu, Fedora, openSUSE |
| **VM บน VMware vSphere** (vCenter หรือ ESXi) | agentless: snapshot, อ่านผ่าน HTTPS, changed-block tracking | ไม่มี | ESXi 6.5 และ vCenter 6.7 |
| **VMware site ที่ link ช้าหรืออยู่ไกล** | collector VM ขนาดเล็กที่ site นั้นเป็นผู้อ่าน VM | ไม่มี | ผ่าน vCenter 6.7 |
| **VM บน Microsoft Hyper-V** | agentless: service บน Hyper-V host, checkpoint, ตัวอ่าน VHDX/VHD ในตัว | ไม่มี | host Windows Server 2022 หนึ่งเครื่อง: guest Windows Server 2022 และ Linux ที่เปิดอยู่ ทั้ง generation 1 และ 2 พร้อม change tracking |
| **VM บน Nutanix AHV** | agentless ผ่าน Prism Element | ไม่มี | cluster จริง 1 แห่ง (AOS 7.3): VM Windows Server 2022 ที่เปิดอยู่ พร้อม change tracking |
| **VM บน Sangfor HCI / SCP ที่กำลังทำงาน** (SCP และ HCI 6.11.3 ขึ้นไป) | agentless ผ่าน backup interface ของ platform | ไม่มี | SCP 6.12 |
| **VM บน Sangfor HCI ที่ปิดอยู่** (HCI อย่างเดียว) | manager start VM จาก boot image แล้วคืนค่าเดิมให้ | ไม่มี | รันแล้วบน HCI 6.12: Windows XP SP3, Vista SP2 และ Server 2008 เครื่องละหนึ่ง disk |

console ติดป้าย **Untested** ให้ทุกเส้นทางที่ยังไม่ได้ทดสอบ เครื่องสำคัญบน platform ที่ยังไม่ได้ทดสอบ
ให้ใช้ agent ในเครื่องแทน ซึ่งใช้ได้กับทุก platform

## ย้ายไปที่ไหนได้บ้าง

| ปลายทาง | สิ่งที่ hcimig ทำ |
|---|---|
| **Sangfor HCI** (sign in โดยตรง) | upload boot image, สร้าง VM ใหม่ให้ CPU, memory, disk, firmware (BIOS หรือ UEFI) และ network card ตรงกับต้นทาง, start, คัดลอก และสลับไป boot จาก disk ของตัวเองตอน cutover |
| **Sangfor SCP** (cloud platform แบบมี tenant) | สร้าง VM ผ่าน SCP หรือบน HCI ของ pool, ตรวจ quota และ pool ก่อนคัดลอก และตอน cutover ส่งมอบ VM ให้ **tenant, VM group และ network** ที่เลือก (VPC subnet หรือ classic network, IP แบบ fixed) |
| **Manual: platform ใดก็ได้** | บอกว่าต้องสร้าง VM แบบใด ผู้ใช้สร้างเองแล้ว start จาก ISO ของ hcimig ที่เหลือทำงานอัตโนมัติ |
| **เครื่อง physical** | boot เครื่องจาก boot image เป็นปลายทาง ค่าเริ่มต้นคือไม่ปรับระบบที่คัดลอกมา |

## เริ่มใช้งาน

ขั้นตอนเดียวกันพร้อมคำอธิบายทุกตัวเลือก: [docs/quick-start.th.md](docs/quick-start.th.md)
ชื่อปุ่มด้านล่างเป็นตามหน้าจอภาษาไทยของ console (สลับภาษาได้ที่ปุ่ม EN / ไทย มุมขวาบน)

1. **Start manager** [ดาวน์โหลด `hcimig-manager.iso`](https://github.com/tongKumkong/hcimig-community/releases/latest/download/hcimig-manager.iso)
   แล้ววางในที่เก็บ ISO ของ platform สร้าง VM ขนาด 2 vCPU, memory 4 GB, ใส่ ISO เป็น CD, disk เปล่าขนาดเล็กหนึ่งลูก (5 GB)
   และ network card บน network ที่ต้นทางและ VM ใหม่เข้าถึงได้ ปิด Secure Boot แล้ว start
2. **เปิด console** หน้าจอ VM แสดง address และ setup code 8 หลัก เปิด `https://<address>:8443`
   ใส่ code แล้วตั้งรหัสผ่าน
3. **กำหนดปลายทาง** ที่หน้า *ปลายทาง* กด *เพิ่ม Sangfor HCI* แล้ว sign in หรือ *เพิ่ม SCP* ด้วย access key
   manager ตรวจ connection และ upload boot image ให้เอง
4. **เพิ่มเครื่อง** กด *เพิ่มเครื่อง* แล้วเลือกประเภท:
   - Linux หรือ Windows: รันคำสั่งบรรทัดเดียวที่ console แสดงบนเครื่องต้นทาง
   - VMware หรือ Nutanix: sign in เข้า platform แล้วเลือก VM จากรายการ
   - Hyper-V: รันคำสั่งบรรทัดเดียวบน Hyper-V host แล้วเลือก VM จากรายการ
   - เครื่องเก่าหรือเครื่องที่ปิดอยู่: boot จาก `hcimig-source.iso` ที่หน้านั้นให้ดาวน์โหลด
5. **คัดลอก** กด *บันทึกและเริ่ม* manager สร้าง VM ใหม่และเริ่มคัดลอกครั้งแรก จากนั้นคัดลอกตามตารางเวลาที่เลือก
6. **Cutover** ในช่วง maintenance window กด *Cutover…* ระบบคัดลอกส่วนที่เปลี่ยนครั้งสุดท้าย ปรับระบบ
   แล้ว VM ใหม่ start จาก disk ของตัวเอง

ถ้าไม่มีสิทธิ์ sign in เข้า platform ปลายทางแบบ **manual** ใช้ได้ทุกที่: สร้าง VM ตามที่ hcimig บอก
แล้ว start จาก `hcimig-site.iso`

manager รันเป็นโปรแกรมบน Linux, macOS หรือ Windows ก็ได้:

```sh
./hcimig manager --advertise 10.0.0.5 --dist dist
#   To set up: open https://10.0.0.5:8443 and enter the setup code it prints
```

## ความสามารถทั้งหมด

**การคัดลอก**

- เทียบ hash ของ block: การคัดลอกครั้งแรก ครั้งถัดไป การทำต่อหลังขาดตอน และการซ่อม เป็นกระบวนการเดียวกัน
- ส่งเฉพาะ block ที่ต่างกัน ไม่ส่ง block ที่เป็นศูนย์ มีการบีบอัด และจำกัดความเร็วต่อเครื่องได้
- ถ้ามีบันทึกการเขียน การคัดลอกครั้งต่อไปจะสั้นลง: VMware changed-block tracking, block trace ของ Linux kernel,
  disk trace ของ Windows, change tracking ของ Hyper-V และ SCP พร้อม check block นอกบันทึกเพื่อจับบันทึกที่ผิด
- **Verify**: คัดลอกแบบอ่านและเทียบทุก block ของ VM ใหม่ แล้วซ่อมส่วนที่ต่าง
- คัดลอกตามตารางเวลา (เช่นทุก 30 นาที) จนถึง cutover
- ส่งข้อมูลตรงจากต้นทางไป VM ใหม่ หรือผ่าน relay ของ manager เมื่อทางตรงถูกปิด
- เมื่อ connection หลุด ระบบลองใหม่เองและทำต่อจากจุดเดิม ไม่ส่งซ้ำ การคัดลอกที่ถูก pause หรือ stop กลางทาง
  จะทำต่อจากจุดนั้นในการคัดลอกครั้งถัดไป
- ระหว่างคัดลอก agent ทำงานด้วยลำดับความสำคัญต่ำกว่าโปรแกรมของเครื่องเอง (CPU และบน Linux รวมถึงดิสก์) มีเพียงการคัดลอกรอบสุดท้าย
  ที่ใช้ลำดับปกติ agent ยังวัดด้วยว่าโปรแกรมเหล่านั้นรอดิสก์นานแค่ไหน และอ่านพร้อมกันน้อยลงเมื่อการคัดลอก
  ทำให้ต้องรอนานขึ้น เครื่องที่คัดลอกช้าเกินไปเพราะเหตุนี้ตั้งเป็นลำดับปกติได้ (*ลำดับความสำคัญของการคัดลอกบนต้นทาง*)
  แต่การคัดลอกแบบนั้นไม่หลีกทางให้ใคร ถ้าดิสก์ช้า โปรแกรมของเครื่องอาจต้องรอหลายนาที จึงใช้เฉพาะตอนที่ไม่มีคนใช้เครื่อง
- vCenter และ ESXi รุ่นเก่าที่รับเฉพาะค่า TLS แบบเก่า (RSA cipher suite, TLS 1.0/1.1) เชื่อมต่อได้: hcimig ลดระดับเอง
  โดยยังตรวจ certificate และแจ้งว่าได้ทำ
- ส่ง boot disk ก่อนเสมอ และวางไว้ที่ช่อง disk แรกของ VM

**Cutover**

- กดครั้งเดียว หรือ **ตั้งวันและเวลาล่วงหน้า** มี wave และ cutover window สำหรับเครื่องจำนวนมาก
- **กลุ่มแอปพลิเคชัน (application group)**: เครื่องของบริการเดียวกัน cutover เป็นคำสั่งเดียว ปิดต้นทางย้อนลำดับการเริ่ม
  ไม่มี VM ใหม่ถูกเริ่มจนกว่าการคัดลอกครั้งสุดท้ายของทุกเครื่องจะสำเร็จ แล้วเริ่ม VM ใหม่ทีละ tier ถ้ามีเครื่องล้มเหลว
  กลุ่มจะหยุดรอและถาม หลังจากนั้นทั้งกลุ่มย้อนกลับไปต้นทางได้ด้วยคำสั่งเดียว
- การคัดลอกครั้งสุดท้ายทำขณะต้นทางนิ่ง: freeze filesystem ของ Linux พร้อมตัว thaw อัตโนมัติ, VSS ของ Windows,
  quiesced snapshot ของ VMware, production checkpoint ของ Hyper-V
- **เลือกได้ว่าจะทำอะไรกับต้นทาง**: ปล่อยให้ทำงานต่อ (ค่าเริ่มต้น), ปิด network card, หรือ shutdown
- **Test start ก่อน cutover**: clone VM ใหม่ ปรับระบบ แล้ว start โดยถอด network card ต้นทางไม่ถูกถามอะไรเลย (Sangfor HCI)
- **สิ่งที่จะทำให้ cutover ไม่สำเร็จ พบก่อนแตะต้นทาง**: ปลายทางไม่ตอบหรือยังไม่ได้ sign in, มีเครื่องอื่นใช้ IP นั้นอยู่แล้ว,
  disk ต้นทางใหญ่ขึ้น และบอกสิ่งที่ไม่ตามไปเอง เช่น licence ที่ผูกกับ hardware เดิม
- **เปลี่ยน IP ของ VM ใหม่ได้** เลือกก่อน cutover สำหรับเครื่องเดียวหรือหลายเครื่องพร้อมกัน
- **ตรวจหลัง cutover**: เทียบ VM ใหม่กับต้นทาง ทั้ง port ที่เปิด, เว็บไซต์, service, drive และนาฬิกา แล้วบอกว่าขาดอะไร
- **ดูว่าทำไมไม่ start**: hcimig อ่าน disk ของ VM ใหม่ที่ไม่ขึ้น แล้วบอกว่าติดที่อะไรและต้องทำอะไร
- **ต้นทางเสียก่อน cutover**: start VM ใหม่จากการคัดลอกครั้งล่าสุดได้
- **ย้อนกลับ** หลัง cutover: ปิด VM ใหม่ (ไม่ลบ) แล้วคืนต้นทางกลับมาตามวิธีที่ hcimig นำออกไป

**การปรับระบบที่คัดลอกมา (ทำแบบ offline โดย boot image ตอน cutover)**

- Linux: เติม driver VirtIO หรือ IDE/AHCI ที่ initramfs ขาดลงในตัวเดิม หรือสร้างใหม่ (dracut, update-initramfs, mkinitrd, mkinitcpio,
  mkinitfs), เปลี่ยน `fstab` และ boot loader เป็น `UUID=`, ผูกชื่อ network interface กับ card ใหม่, รักษา SELinux label,
  รองรับระบบเก่าที่ใช้ kudzu kernel ที่ระบบเริ่มเป็นตัวตัดสินเรื่อง VirtIO ไฟล์ที่ค้างของ kernel ที่ถูกลบแล้ว
  (ไม่มี package เป็นเจ้าของ) จะถูกย้ายออกแบบย้อนกลับได้ เพื่อให้ tools ของ platform ติดตั้งได้
- Windows: ตั้ง driver IDE/AHCI ให้ start ตอน boot ใน registry แบบ offline, ใส่ **VirtIO disk driver** จาก
  tools image ของ platform, **คืนค่า IPv4 แบบ fixed** ให้ card ใหม่ตอน start ครั้งแรก, ทำให้ disk online เหมือนต้นทาง
- UEFI: ติดตั้ง fallback loader เมื่อไม่มี, ตั้ง display adapter ให้ระบบ UEFI start บน Sangfor HCI และ SCP ได้,
  ย้าย GPT backup header เมื่อ disk ใหม่ใหญ่กว่า
- **ติดตั้ง Sangfor guest tools (vmTools) เอง** ตอน start ครั้งแรก ทั้ง Linux และ Windows
- ถอน tools ของ platform เดิม (VMware Tools, open-vm-tools) ออกจาก VM ใหม่ ด้วย uninstaller ของผู้ผลิตเองและไม่ต้อง
  restart ต้นทางยังมีครบ รันแล้วในแล็บทั้ง Linux (Red Hat Enterprise Linux 9.4, Ubuntu 20.04 ถึง 26.04, CentOS 7) และ
  Windows (Server 2016, Windows 7)
- Software RAID (Linux md, Windows dynamic disk) กลายเป็น disk ธรรมดาโดยค่าเริ่มต้น เลือกคงแบบเดิมได้
- volume ที่เข้ารหัส (BitLocker, LUKS) ที่อ่านผ่าน platform หรือ boot image ถูกคัดลอกตามสภาพและระบุไว้ในบันทึก
  แยก BitLocker ที่ล็อกอยู่กับที่ suspend ไว้ได้ system volume ที่เปิด BitLocker จะถาม recovery key ตอน VM ใหม่
  start ครั้งแรก (เป็นเรื่องปกติ) ถ้าคัดลอกผ่าน agent ใน Windows volume BitLocker จะมาถึงแบบถอดรหัสแล้ว
  บันทึกระบุว่า volume ใด และผู้ใช้เปิด BitLocker อีกครั้งบน VM ใหม่เอง
- **TPM 2.0 เสมือนบน VM ใหม่** เมื่อเครื่องต้นทางมี TPM (หรือสั่งเปิดเอง): เป็น TPM ใหม่ที่ว่างเปล่า
  ถ้า suspend BitLocker บนต้นทางก่อนการคัดลอกครั้งสุดท้าย VM ใหม่จะ start ได้โดยไม่ถามกุญแจ แล้ว resume กับ TPM นี้
- ตัวเลือก: คง MAC address ของต้นทาง, ให้ VM ใหม่อยู่บน IDE disk, ไม่ปรับระบบเลย

**ขนาดงานและการปฏิบัติงาน**

- web console และ **manager** ตัวเดียวสำหรับเครื่องหลักพัน มีตาราง sizing ในคู่มือปฏิบัติงาน
- **เพิ่มเป็น batch** จากรายการ VM ของ platform, ตัวกรอง หรือไฟล์ CSV
- **วางแผนจากรายการที่มีอยู่แล้ว** (ไฟล์ export ของ RVTools หรือ CSV): ประเมินได้ก่อนเชื่อมต่อ platform
  จากนั้นจับคู่รายการเดิมกับ VM ดู preview แล้วนำไปใช้เป็น wave สร้างจากไฟล์ตัวอย่างสาธารณะ
  ยังไม่เคยรันกับไฟล์ export จริงหรือ vCenter จริง
- **Mapping rule** กำหนดปลายทางของแต่ละเครื่อง (destination, datastore, tenant, network) พร้อม dry run
- **Wave** และ cutover window, สั่งงานกับหลายเครื่องพร้อมกันและแจ้งว่ารายการใดถูกปฏิเสธเพราะอะไร
- **Limit ที่ปรับเอง**: จำนวนการคัดลอกพร้อมกันต่อ host ต้นทาง ต่อ datastore ต่อ site และทั้งหมด วัดขณะทำงานจริง
  และลดลงก่อนที่ production จะได้รับผลกระทบ
- **Account, role และ scope** เลือกให้ขอรหัสจากโทรศัพท์ตอน sign in เพิ่มได้ พร้อมบันทึก audit ว่าใครทำอะไร
- **ข้อความแจ้ง** ทางอีเมล แชต และ LINE: เมื่อต้องมีคนจัดการ และก่อนถึงเวลา cutover ที่ตั้งไว้
- **ตรวจ connection**: ลองทุก call ที่ hcimig ต้องใช้ทันทีที่ sign in และมี deep check ให้เลือก ซึ่งสร้างแล้วลบ VM
  หรือ snapshot ทดสอบ
- backup และ restore ของ manager, manager หลายตัวทำงานคู่กัน, รับช่วงต่อจาก manager ที่หายไป
- การ upgrade: เปลี่ยน ISO แล้ว restart; collector, service บน Hyper-V host และ VM ใหม่ถูกปรับให้ตรงกับ build ของ manager

**Site ระยะไกลและผู้ให้บริการ (WAN)**

- ต้นทางและ VM ใหม่เป็นฝ่ายต่อ **ออก** ไปหา manager เสมอ ไม่ต้องเปิด inbound ที่ site ต้นทาง
- ใช้ **TCP port สาธารณะเพียงหนึ่ง port** (เช่น 443): การลงทะเบียนด้วย **join code** แบบใช้ครั้งเดียว,
  control และ relay ข้อมูลใช้ port เดียวกัน รองรับ HTTP proxy
- รูปแบบผู้ให้บริการ: manager อยู่บน public address, ต้นทางอยู่ที่ site ลูกค้า, VM ใหม่อยู่ใน network ของ tenant
  ที่เข้าถึง address ภายในของ manager ไม่ได้
- มี threat model, การ lockout และ allow-list ให้เลือกใช้สำหรับ port สาธารณะ

**บันทึกและการแก้ปัญหา**

- **Trail** ของแต่ละเครื่อง: ทุกขั้นตอนจาก manager, ต้นทาง และ VM ใหม่ ด้วยชื่อ step ที่คงที่
- **Diagnostics bundle** สำหรับแนบ ticket โดยลบ secret ออกแล้ว
- **รายงาน migration** รายเครื่อง รายเวฟ รายกลุ่ม หรือทั้งหมด พร้อมส่งมอบ (หน้าเว็บที่พิมพ์หรือบันทึกเป็น PDF ได้ และไฟล์ Excel
  ไฟล์เดียว ภาษาอังกฤษหรือไทย ใส่ logo ได้) บอกว่ายังมีอะไรค้างอยู่ และทำเครื่องหมายว่าทำแล้วพร้อมหมายเหตุได้
- agent รายงานสิ่งที่ทำบนระบบที่ยังไม่มีใครทดสอบ ผลจากหน้างานจึงใช้เป็นหลักฐานได้

**การเก็บกวาด**

- hcimig ลบสิ่งที่ตัวเองวางไว้ทุกที่ (agent, snapshot, checkpoint, boot image ใน CD drive, collector VM และ ISO)
  และแจ้งว่าลบอะไร ไม่พบอะไร และเหลืออะไร

**Automation**

- `hcimig ctl` ทำได้ทุกอย่างที่ console ทำ พิมพ์ JSON และมี exit code ที่ทดสอบได้
- มี REST API ([docs/api.md](docs/api.md))
- console และเอกสารมีทั้ง **ภาษาอังกฤษและภาษาไทย**

## ทำงานอย่างไร

```
 source                                   manager                        Sangfor HCI / SCP
 ┌──────────────────────┐   control    ┌──────────────┐   control   ┌──────────────────────┐
 │ hcimig agent         │◄────────────►│ web console  │◄───────────►│ new VM, started from │
 │  Linux / Windows     │              │ schedule     │             │ hcimig-boot.iso      │
 │  or platform reader  │              │ relay        │             │  writes the disks,   │
 │  or boot ISO (cold)  │              └──────┬───────┘             │  then adapts guest   │
 └──────────┬───────────┘      only if direct │ is blocked          └──────────────────────┘
            └──────────── disk blocks, TLS ───┴────────────────────►
```

1. ต้นทางรายงาน inventory: CPU, memory, disk, network card, BIOS หรือ UEFI และ boot disk
2. สร้าง VM ที่ hardware ตรงกันบนปลายทาง แล้ว start จาก boot image ซึ่งทำงานใน memory ทั้งหมด
3. VM ใหม่ส่ง hash ของทุก block ที่มีให้ฝั่งส่ง หรือส่งเฉพาะ block ที่ต้องเทียบเมื่อมีบันทึกการเขียนบอกว่าส่วนไหนเปลี่ยน
   ฝั่งส่งอ่าน disk ของตัวเองแล้วส่งเฉพาะ block ที่ต่างกัน
4. ทำซ้ำตามตารางเวลา แต่ละครั้งส่งเฉพาะส่วนที่เปลี่ยน
5. **Cutover:** ทำให้ต้นทางนิ่ง คัดลอกส่วนที่เปลี่ยนครั้งสุดท้าย boot image ปรับระบบที่คัดลอกมาให้เข้ากับ hardware ใหม่
   ต้นทางได้รับสิ่งที่คุณเลือกไว้ แล้ว VM start จาก disk ของตัวเอง

## สิ่งที่ต้องมีและ port

| ส่วน | ต้องมี |
|---|---|
| Manager | VM ที่ start จาก `hcimig-manager.iso` (2 vCPU, memory 2 ถึง 4 GB, data disk 5 GB) หรือโปรแกรมบน Linux, macOS หรือ Windows |
| VM ใหม่ | hcimig สร้างให้ memory 2 GB ระหว่างคัดลอก ปิด Secure Boot ระหว่างที่ boot image ทำงาน |
| Linux agent | kernel 2.6.32 ขึ้นไป, สิทธิ์ root |
| Windows agent | Windows 7 / Server 2008 R2 ขึ้นไป, สิทธิ์ administrator |
| VMware | vCenter หรือ ESXi ที่ licence อนุญาตให้ทำ snapshot (licence ESXi ฟรีทำไม่ได้) |
| Hyper-V | host Windows Server 2012 R2 ขึ้นไป, PowerShell ด้วยสิทธิ์ administrator |
| Build | Docker เท่านั้น |

| การเชื่อมต่อ | Port |
|---|---|
| ต้นทางและ VM ใหม่ → manager (control) | TCP 8443 ต่อออกจากเครื่องเหล่านั้น |
| ต้นทาง → VM ใหม่ (ข้อมูล) หรือทั้งคู่ → relay ของ manager | TCP 7443 |
| เครื่องที่ site อื่นหรือใน[เครือข่ายปิด](docs/operations.th.md) (หัวข้อ 2.5) → manager | TCP port หนึ่ง port ที่เลือกเอง (เช่น 443) ต่อออกจากเครื่องเหล่านั้น |
| manager → Sangfor HCI / SCP, vCenter / ESXi | TCP 443 |
| manager หรือ collector → ESXi host สำหรับ VM ที่เปิดอยู่บน ESXi 7 ขึ้นไป | TCP 902 |
| manager → Prism Element | TCP 9440 |
| ตัวอ่าน (manager หรือ collector) → Data Services IP ของ Nutanix cluster ซึ่งส่งต่อไปยัง controller VM | TCP 3260 ไปที่ Data Services IP และ TCP 3205 ไปที่ controller VM ทุกตัว (ถ้าขาดอันใดอันหนึ่ง จะอ่าน disk ผ่าน Prism ซึ่งช้ากว่า) iSCSI ไม่เข้ารหัส: [ทำอย่างไรเมื่อไม่อนุญาต](docs/operations.th.md#26-ข้อมูลดิสก์บนเครือข่าย) |
| manager → node ของ Sangfor cluster เมื่อต้นทางเป็น VM บน Sangfor ที่เปิดอยู่ | port ของ disk ที่ SCP แจ้งในแต่ละการคัดลอก |

สำหรับ VMware ตัว manager เป็นผู้ sign in เข้า vCenter หรือ ESXi เอง (เพื่อดูรายการ VM และวาง collector)
จึงต้องเข้าถึง address นั้นได้ ส่วน VM ที่ถูกอ่านไม่ต้องเชื่อมต่อกับ manager เลย

## Command line และ API

```sh
export HCIMIG_MANAGER='https://10.0.0.5:8443#sha256=<fingerprint>'
hcimig ctl status
hcimig ctl create --source web01 --interval 30
hcimig ctl provision web01 && hcimig ctl wait web01 --state ready
hcimig ctl sync web01      && hcimig ctl wait web01 --state synced
hcimig ctl cutover web01 --yes && hcimig ctl wait web01 --state done
hcimig ctl trail web01                 # every step, from every component
hcimig ctl bundle web01 -o web01.tar.gz   # diagnostics for a support ticket
```

`hcimig ctl` อ่าน admin token จาก `hcimig-data/admin-token` หรือไฟล์ที่ระบุด้วย `--token-file`
บน manager VM กดปุ่ม **7** ที่หน้าจอของ VM เพื่อดู token
Exit code: 0 สำเร็จ, 1 ผิดพลาด, 3 หมดเวลารอ, 4 job ล้มเหลว, 5 มีบางเครื่องถูกปฏิเสธ `--json` พิมพ์เป็น JSON
สรุปคำสั่งอยู่ใน [docs/operations.th.md](docs/operations.th.md) ส่วน HTTP API อยู่ใน [docs/api.md](docs/api.md)

คัดลอกครั้งเดียวโดยไม่มี manager ก็ได้:

```sh
# new VM: start it from hcimig-boot.iso; its screen shows a one-time token
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443                    # repeat as you like
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443 --final --freeze   # cutover copy
```

## สิ่งที่ผ่านการใช้งานบนระบบจริงแล้ว

hcimig บอกตรง ๆ ว่าส่วนใดรันบนระบบจริงแล้ว และส่วนใดเพียงสร้างและทดสอบกับตัวจำลอง
ตารางแยกตามส่วนอยู่ใน [docs/reference.md](docs/reference.md#status--read-this-first) โดยสรุป:

| ส่วน | รันบนระบบจริงแล้ว | ยังไม่ได้ |
|---|---|---|
| VMware → Sangfor HCI | ESXi 6.5 และ vCenter 6.7 ไป HCI 6.12: Ubuntu และ Windows Server ครบทุกขั้น, changed-block tracking, collector | distributed port group, vSphere version อื่น |
| Agent | Debian 12, Ubuntu 16.04 / 18.04 / 20.04 / 22.04 / 24.04 / 26.04, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 / 7, Oracle Linux 9.4, Anolis OS 8.9, openEuler 24.03, SUSE Linux Enterprise 11 / 12 / 15 / 16.1, Ubuntu 14.04 (32-bit); Windows Server 2008 R2, 2016, 2019, 2025, Windows 7, 8, 8.1, 10 และ 11, Windows Server 2022 (domain controller ที่มี SQL Server ทำงานหนัก: VSS writer, หยุด service ก่อนการคัดลอกครั้งสุดท้าย) | Windows Server 2012 / 2012 R2 |
| Application group | Rocky Linux 9.6 สามเครื่องที่ใช้ agent (database, application, web): ลำดับ, เริ่มทีละ tier, ยกเลิก, ลองใหม่, เริ่มเฉพาะเครื่องที่พร้อม; ไม่มี request ที่ยืนยันแล้วหายไป | เครื่องที่อ่านโดยไม่มี agent, สมาชิกที่อยู่บน SCP |
| ระบบเก่าที่ปิดเครื่อง | Windows XP SP3, Vista SP2, Server 2003 R2 และ 2008 SP2, CentOS 3.9 / 4.8 / 5.4 | distribution อื่นในยุคเดียวกัน |
| Hyper-V | host Windows Server 2022 หนึ่งเครื่อง: guest Windows Server 2022 ที่เปิดอยู่ (generation 2 สอง disk และ generation 1) ย้ายครบระหว่างมีการเขียนต่อเนื่อง, guest Linux generation 1 และ 2, service บน host (อัปเดตตัวเองตาม manager), change tracking, การคัดลอกที่ถูก pause หรือ stop ทำต่อจากจุดเดิม, reference point ที่ค้างอยู่ถูกแสดงและลบออก, การปิดต้นทางหรือนำออกจากเครือข่ายก่อนการคัดลอกครั้งสุดท้าย | failover cluster และ shared storage, host version อื่น, guest Windows รุ่นเก่าที่อ่านด้วยวิธีนี้ |
| Sangfor SCP | SCP 6.12: tenant, VPC subnet, IP แบบ fixed, การส่งมอบ, ระบบ UEFI, VM บน SCP ที่เปิดอยู่เป็นต้นทาง, การปิดต้นทางนั้นหรือนำออกจากเครือข่ายก่อนการคัดลอกครั้งสุดท้าย | SCP version อื่น, pool ที่สอง |
| Site ระยะไกล | ผ่าน address translation จริงในแล็บ: agent, Hyper-V host, VMware collector, VM ใหม่ใน network ของ tenant, สอง tenant เป็นลูกค้าสองราย, link ขาดกลางการคัดลอก | internet จริง, อุปกรณ์ proxy, VMware site ที่ manager เข้าไม่ถึง |
| Nutanix AHV | cluster หนึ่งแห่ง AOS 7.3 ผ่าน Prism Element: VM Windows Server 2022 ที่เปิดอยู่ (BIOS, disk 200 GiB หนึ่งลูก) ย้ายครบ อ่านโดย collector บน cluster, change tracking ผ่าน protection domain ของ hcimig เอง | guest Linux, UEFI, หลาย disk หรือหลาย storage container, VM ที่อยู่ใน protection domain อยู่แล้ว, AOS version อื่น |
| BitLocker และ TPM | Windows Server ที่ C: และ D: เปิด BitLocker: ผ่าน agent volume มาถึงแบบถอดรหัสแล้ว; ผ่าน Hyper-V ขึ้นหน้า recovery ตอน start ครั้งแรก และถ้า suspend บนต้นทางแล้ว resume บน VM ใหม่ จะ start ได้โดยไม่ถามกุญแจ; แยกสถานะล็อกกับ suspend ได้ TPM 2.0 เสมือนถูกสร้างบน VM ใหม่ทั้งบน HCI และผ่าน SCP 6.12 | การสร้าง TPM เพราะต้นทางมี TPM แบบครบทุกขั้น, ขั้นหลังพิมพ์ recovery key, การอ่าน TPM บน VMware, Nutanix, SCP และ agent |
| Sangfor HCI ที่ปิดอยู่เป็นต้นทาง | HCI 6.12: VM Windows Server 2008 ถูกแสดงในรายการ, start จาก boot image, ย้าย และคืนสภาพเดิม (ปิดอยู่, CD และลำดับ boot เดิม) | HCI version อื่น, VM ที่มีหลาย disk |
| การปรับ Linux | Debian, Ubuntu, Red Hat Enterprise Linux 9.4, Rocky, AlmaLinux, Oracle Linux, CentOS 3 ถึง 7, Fedora, openSUSE และ SUSE Linux Enterprise 11 ถึง 16.1 (BIOS และ UEFI, Btrfs) | Arch, Secure Boot, unified kernel image |

ทั้งหมดนี้รันในแล็บเดียว version ของ platform ที่ไม่อยู่ในรายการให้ถือว่ายังไม่ได้ทดสอบ ใช้การตรวจ connection
ที่มีในตัว และลองกับเครื่องทดสอบก่อนเสมอ

## คำถามที่พบบ่อย

### hcimig เป็นผลิตภัณฑ์ทางการของ Sangfor หรือไม่

ไม่ใช่ เป็นเครื่องมือของชุมชนผู้ใช้ Sangfor ไม่ได้ support ถ้าต้องการ migration ที่มีการ support อย่างเป็นทางการ
ให้ใช้เครื่องมือและบริการของ Sangfor เอง

### hcimig ต่างจากเครื่องมือ migration ที่ใช้ driver อย่างไร

เครื่องมือแบบใช้ driver ติดตั้ง kernel driver ในต้นทางเพื่อบันทึก block ที่เปลี่ยน และ driver นั้นต้องตรงกับ kernel
และ Windows build แต่ละรุ่น hcimig ไม่ติดตั้ง driver: เทียบ hash ของ block ระหว่างต้นทางกับ VM ใหม่
และใช้บันทึกการเปลี่ยนแปลงเฉพาะเมื่อ platform หรือระบบมีอยู่แล้ว

### downtime นานเท่าใด

เครื่องที่ใช้ agent หรืออ่านแบบ agentless ผ่าน platform ทำงานได้ตลอดการคัดลอก หยุดเฉพาะช่วง cutover:
การคัดลอกส่วนที่เปลี่ยนครั้งสุดท้าย การปรับระบบ และการ start ครั้งแรก ปกติเป็นหลักนาที
เครื่องที่ย้ายด้วย boot ISO ต้องปิดตลอดการคัดลอก

### ต้องติดตั้งอะไรในเครื่องต้นทางหรือไม่

VM บน VMware, Hyper-V, Nutanix และ Sangfor ที่อ่านจาก platform: ไม่ต้องติดตั้งอะไรใน VM (Hyper-V มี service บน host)
ส่วน agent เป็นไฟล์โปรแกรมหนึ่งไฟล์ start ด้วยคำสั่งเดียว ไม่มี driver ไม่ต้อง restart และถูกลบหลัง cutover

### ต้นทางต้องเข้าถึง internet หรือ manager หรือไม่

เครื่องที่ใช้ agent ต่อออกไปหา manager ส่วน VM ที่อ่านโดยไม่มี agent ไม่ต้องเชื่อมต่ออะไรเลย ผู้อ่าน (manager,
collector ที่ VMware site หรือ Hyper-V host) เป็นผู้ติดต่อเอง สำหรับ VMware ตัว manager ต้องเข้าถึง vCenter หรือ ESXi ได้

### ย้าย Windows Server 2003, Windows XP หรือ CentOS 5 ได้หรือไม่

ได้ ถ้าเป็น VM บน VMware, Hyper-V, Nutanix หรือ SCP จะคัดลอกได้ขณะเปิดใช้งานอยู่ ไม่ว่าข้างในเป็นระบบอะไร เพราะ hcimig
อ่านผ่านแพลตฟอร์มและไม่ติดตั้งอะไรใน VM ถ้าเป็นเครื่อง physical ต้องปิดเครื่องแล้ว boot จาก ISO ในโหมด SOURCE หรือส่งไฟล์
disk image ถ้าต้องปิดเครื่องนานเกินไป ให้[คัดลอกสองรอบ](docs/hardware.th.md#ปิดเครื่อง-physical-ให้สั้นลง-คัดลอกสองรอบ)
ระบบที่คัดลอกมาถูกปรับเหมือนเครื่องอื่น รวมถึง VirtIO driver สำหรับ Windows Server 2003 รันในแล็บแล้วกับ Windows Server 2003 R2,
Windows XP, Vista และ CentOS 3 ถึง 5

### ย้ายเครื่อง physical (P2V) ได้หรือไม่

ได้ ใช้ agent บนเครื่อง Linux หรือ Windows ที่ทำงานอยู่ หรือ boot เครื่องจาก ISO ซึ่งมี driver และ firmware
ของ controller และ network card ที่ใช้กันทั่วไป ([docs/hardware.th.md](docs/hardware.th.md))

### ทดสอบเครื่องที่ย้ายแล้วก่อน cutover ได้หรือไม่

ได้ บน Sangfor HCI: *ทดสอบเปิดเครื่อง* จะ clone VM ใหม่ ปรับระบบของ clone แล้ว start โดยถอด network card
ต้นทางและงานย้ายไม่ถูกแตะต้อง

### hcimig เปลี่ยนอะไรบนต้นทางและ platform ของฉันบ้าง

อ่าน disk ต้นทางอย่างเดียว สิ่งอื่นที่ทำ (ไฟล์ agent, snapshot และ checkpoint ชั่วคราว, การเปิด changed-block tracking
ใน VMware VM, สิ่งที่คุณเลือกให้ทำกับต้นทางตอน cutover) มีรายการให้ตรวจสอบอยู่ใน [docs/changes.th.md](docs/changes.th.md)

### ย้อนกลับหลัง cutover ได้หรือไม่

ได้ *ย้อนกลับ* ที่หน้าเครื่อง (`hcimig ctl go-back`) จะปิด VM ใหม่ (ไม่ลบ) แล้วคืนต้นทางกลับมาตามวิธีที่ hcimig
นำออกไป ข้อมูลที่เขียนบน VM ใหม่หลังจากนั้นยังอยู่บน VM ใหม่ รายละเอียดของแต่ละตัวเลือกอยู่ในคู่มือปฏิบัติงาน

### ใช้กับผู้ให้บริการที่มีหลาย tenant ได้หรือไม่

ได้ manager อยู่หลัง port สาธารณะเดียว ต้นทางต่อออกจาก site ลูกค้าด้วย join code แบบใช้ครั้งเดียว
และแต่ละเครื่องถูกส่งมอบให้ tenant, VM group และ network ของตนบน SCP ตอน cutover คู่มือการใช้งาน หัวข้อ 4.5
บอกวิธีแยกลูกค้าหลายรายที่อยู่บน vCenter เดียวกัน

### manager ตัวเดียวรับได้กี่เครื่อง

ออกแบบสำหรับเครื่องหลักพันและ cluster หลักร้อย ตาราง sizing อยู่ใน [docs/operations.th.md](docs/operations.th.md)
จำนวนที่คัดลอกพร้อมกันวัดและปรับต่อ host, datastore และ site

### มีค่าใช้จ่ายหรือ licence key หรือไม่

ไม่มี code เป็น open source ภายใต้ Apache License 2.0 ไม่มี licence key ไม่จำกัดจำนวน VM และไม่มีวันหมดอายุ

### ขอความช่วยเหลือได้ที่ไหน

เปิด issue ใน repository นี้ พร้อม version ของ hcimig, ต้นทางและปลายทาง และขั้นตอนที่ล้มเหลว (หน้าเครื่องแสดงไว้
และ `steps.txt` ใน diagnostics bundle มีทุกขั้นตอนพร้อม error แรก)

**อย่าแนบ diagnostics bundle ใน issue** เพราะ issue เปิดให้ทุกคนอ่านได้ ใน bundle ไม่มีรหัสผ่านหรือ token
แต่มี host name, address, ชื่อเครื่อง และ layout ของ disk ให้คัดเฉพาะบรรทัดที่เกี่ยวข้อง และเปลี่ยนชื่อกับ address ก่อน

## เอกสาร

| เอกสาร | เนื้อหา |
|---|---|
| [docs/quick-start.th.md](docs/quick-start.th.md) · [English](docs/quick-start.md) | จาก ISO ถึง cutover ครั้งแรก |
| [docs/operations.th.md](docs/operations.th.md) · [English](docs/operations.md) | การวางแผน, sizing, account, mapping rule, wave, SCP, คืน cutover, upgrade, backup, การแก้ปัญหาตามอาการ, สรุปคำสั่ง |
| [docs/after-migration.th.md](docs/after-migration.th.md) · [English](docs/after-migration.md) | สิ่งที่ต่างไปบน VM ใหม่ แยกตามระบบปฏิบัติการ, สิ่งที่ต้องตรวจ, guest tools, disk ที่เข้ารหัส, software RAID |
| [docs/changes.th.md](docs/changes.th.md) · [English](docs/changes.md) | ทุกการเปลี่ยนแปลงที่ hcimig ทำบนต้นทาง, platform และ VM ใหม่ สำหรับทีม OS และ application ตรวจสอบ |
| [docs/hardware.th.md](docs/hardware.th.md) · [English](docs/hardware.md) | เครื่อง physical: สิ่งที่อยู่ใน boot image, VLAN tag และ bond, ปลายทางที่เป็นเครื่อง physical |
| [docs/security.md](docs/security.md) (ภาษาอังกฤษ) | อะไรเก็บไว้ที่ไหน, ใครทำอะไรได้, credential, การป้องกันการ sign in |
| [docs/api.md](docs/api.md) (ภาษาอังกฤษ) | HTTP API ของ manager: เริ่มต้นอย่างไร ตัวอย่างด้วย curl และตารางรวมทุก call |
| [docs/api-reference.md](docs/api-reference.md) (ภาษาอังกฤษ) | รายละเอียดของทุก call, object ที่ได้กลับมา และกติกาเบื้องหลังคำตอบ |
| [docs/reference.md](docs/reference.md) (ภาษาอังกฤษ) | สถานะแยกตามส่วน, ชื่อ step ใน trail, collector, site ระยะไกลและ threat model, boot image, ความสอดคล้องของข้อมูล, การถอน hcimig, log |

## Build จาก source

ใช้ Docker อย่างเดียว

```sh
make            # agents and manager for Linux, Windows, macOS (and legacy builds) into dist/
make iso        # dist/hcimig-boot.iso, dist/hcimig-manager.iso, vmlinuz + initrd.img for network boot
make test       # unit tests
make e2e SRC=/path/to/some-linux-disk.raw    # a full rehearsal in QEMU, no HCI needed
```

| โปรแกรม | ใช้บน |
|---|---|
| `hcimig-linux-amd64`, `-arm64` | Linux kernel 3.2 ขึ้นไป |
| `hcimig-linux-amd64-legacy`, `-386-legacy` | Linux kernel 2.6.32 ขึ้นไป (RHEL / CentOS 6, SLES 11 SP1) |
| `hcimig-windows-amd64.exe` | Windows 10 / 11, Server 2016 ถึง 2025 |
| `hcimig-windows-amd64-legacy.exe`, `-386-legacy.exe` | Windows 7, Server 2008 R2, 2012, 2012 R2 |
| `hcimig-darwin-arm64`, `-amd64` | macOS (manager และ `hcimig ctl`) |

binary ตัวเดียวมีทุกบทบาท: `agent`, `receiver`, `manager`, `collector`, `hyperv-host`, `ctl`

## Security

- control และข้อมูลใช้ TLS ทุก node pin fingerprint ของ certificate ของ manager และทั้งสองฝั่งของการคัดลอก
  พิสูจน์ job token ด้วย HMAC ที่ผูกกับ certificate
- รหัสผ่าน platform ไม่ถูกส่งกลับผ่าน API และเก็บแบบเข้ารหัสบน data disk ของ manager หรือเก็บใน memory อย่างเดียวถ้าเลือก
- รหัสผ่าน console เก็บเป็น hash แบบ PBKDF2 การ sign in ผิดถูก lockout ตาม address
- log และ diagnostics bundle ถูกลบข้อมูลลับก่อนเก็บ
- การออกแบบ **ยังไม่ผ่านการ review จากบุคคลที่สาม** อย่าเปิด console สู่ internet
  port สาธารณะสำหรับ site ระยะไกลให้บริการเฉพาะสิ่งที่เครื่องระยะไกลต้องใช้

รายละเอียด: [docs/security.md](docs/security.md) และ threat model ใน
[docs/reference.md](docs/reference.md#threat-model-machines-at-other-sites) ปัญหาด้าน security
ให้แจ้งผู้ดูแลเป็นการส่วนตัว ไม่ใช่ใน issue สาธารณะ

## Support, licence และผู้จัดทำ

- **Support:** จากชุมชนผู้ใช้เท่านั้น ผ่าน issue ของ repository นี้ ไม่มีการรับประกัน ให้ทดสอบกับเครื่องที่ไม่สำคัญก่อน
  และเก็บเครื่องต้นทางไว้จนกว่าจะตรวจ VM ใหม่เรียบร้อย
- **Licence:** [Apache License 2.0](LICENSE) และดู [NOTICE](NOTICE) ประกอบ ครอบคลุมเฉพาะ code ของ hcimig และไม่ให้สิทธิ์ใน
  เครื่องหมายการค้าใด ๆ ส่วน boot image มี package ของ Ubuntu, kernel ของ Ubuntu, firmware และ GRUB ซึ่งใช้ licence ของแต่ละตัว
  รายชื่อ ที่มาของ source และข้อความ licence อยู่ใน image (folder `licences`) และแนบกับทุก release
  (`THIRD-PARTY-PACKAGES.txt`, `THIRD-PARTY-LICENSES.txt`)
- **ผู้จัดทำ:** community build โดย ต๋ง คุ้มคง
