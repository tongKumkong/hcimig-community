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
คู่มือปฏิบัติงาน: [docs/operations.th.md](docs/operations.th.md)

## ทำไมต้อง hcimig

- **ไม่มี driver ในเครื่องต้นทาง** hcimig หาส่วนที่เปลี่ยนด้วยการเทียบ hash ของ block ระหว่างต้นทางกับ VM ใหม่
  จึงไม่ต้องรอ patch ให้ตรงกับ kernel หรือ Windows build ใหม่ และถ้า platform หรือระบบมีบันทึกการเขียนอยู่แล้ว
  (VMware changed-block tracking, block trace ของ Linux kernel, disk trace ของ Windows, change tracking
  ของ Hyper-V และ SCP) hcimig จะใช้บันทึกนั้นเพื่ออ่านให้น้อยลง พร้อมตรวจสอบว่าบันทึกถูกต้อง
- **เครื่องต้นทางใช้งานได้ตลอดการคัดลอก** หยุดเฉพาะช่วง cutover
- **รองรับทุกระบบปฏิบัติการ** เครื่องที่รัน agent ไม่ได้ให้ boot จาก ISO เดียวกันแล้วส่ง disk ขณะปิดเครื่อง
  ครอบคลุม Windows XP / Server 2003, Linux ที่เก่ากว่า kernel 2.6.32 และ appliance
- **ปรับระบบที่คัดลอกมาให้ start บน hardware ใหม่ได้** ทั้ง Linux และ Windows: driver ตอน boot, VirtIO,
  ชื่อ disk และ network card, UEFI loader, ค่า IP แบบ fixed และ guest tools
- **ออกแบบสำหรับเครื่องหลักพัน** batch, mapping rule, wave, cutover window, account พร้อม scope
  และ limit ที่ปรับตามกำลังของ host และ link
- **ไม่มี licence key ไม่จำกัดจำนวน VM ไม่มีวันหมดอายุ**
- **ค่าเริ่มต้นคือไม่เปลี่ยนแปลงเครื่องต้นทาง** hcimig อ่าน disk ต้นทางอย่างเดียว ผู้ปฏิบัติงานเป็นผู้เลือกว่าหลัง
  cutover จะทำอะไรกับต้นทาง (ไม่ทำอะไร, ปิด network card, หรือ shutdown) และทุกการเปลี่ยนแปลงที่ hcimig ทำ
  อยู่ใน [docs/changes.th.md](docs/changes.th.md)

## ย้ายอะไรได้บ้าง

| ต้นทาง | วิธีอ่าน | สิ่งที่อยู่ในเครื่องต้นทาง | ผ่านการใช้งานจริงแล้ว |
|---|---|---|---|
| **Linux server** (kernel 2.6.32 ขึ้นไป ทั้ง VM และ physical) | hcimig agent คำสั่งเดียว | ไฟล์โปรแกรมหนึ่งไฟล์ ลบออกหลัง cutover ไม่มี driver ไม่ต้อง restart | Debian 12, Rocky Linux 9.6, CentOS 6.6 |
| **Windows** (Windows 7 / Server 2008 R2 ขึ้นไป) | hcimig agent ใช้ VSS shadow copy คำสั่ง PowerShell บรรทัดเดียว | ไฟล์โปรแกรมหนึ่งไฟล์ ลบออกหลัง cutover ไม่มี driver ไม่ต้อง restart | Windows Server 2019, 2022 และ Windows 7 SP1 |
| **เครื่องใดก็ได้ที่ปิดอยู่** (Windows และ Linux รุ่นเก่า, appliance, เครื่อง physical) | boot จาก ISO ในโหมด SOURCE หรือส่งไฟล์ disk image | ไม่มี | Windows Server 2003 R2, CentOS 3.9 / 4.8 / 5.4, Ubuntu, Fedora, openSUSE |
| **VM บน VMware vSphere** (vCenter หรือ ESXi) | agentless: snapshot, อ่านผ่าน HTTPS, changed-block tracking | ไม่มี | ESXi 6.5 และ vCenter 6.7 |
| **VMware site ที่ link ช้าหรืออยู่ไกล** | collector VM ขนาดเล็กที่ site นั้นเป็นผู้อ่าน | ไม่มี | ผ่าน vCenter 6.7 |
| **VM บน Microsoft Hyper-V** | agentless: service บน Hyper-V host, checkpoint, ตัวอ่าน VHDX/VHD ในตัว | ไม่มี | host Windows Server 2022 หนึ่งเครื่อง: guest Windows Server 2022 และ Linux ที่เปิดอยู่ ทั้ง generation 1 และ 2 พร้อมการติดตามการเปลี่ยนแปลง และการปิดเครื่องต้นทางหรือนำออกจากเครือข่ายก่อนการคัดลอกรอบสุดท้าย |
| **VM บน Nutanix AHV** | agentless ผ่าน Prism Element | ไม่มี | cluster จริง 1 แห่ง (AOS 7.3): VM Windows Server 2022 ที่เปิดอยู่ พร้อมการติดตามการเปลี่ยนแปลง |
| **VM บน Sangfor HCI / SCP ที่กำลังทำงาน** (SCP และ HCI 6.11.3 ขึ้นไป) | agentless ผ่าน backup interface ของ platform | ไม่มี | SCP 6.12: VM ของ SCP ที่เปิดอยู่เป็นต้นทาง และการปิดเครื่องต้นทางหรือนำออกจากเครือข่ายก่อนการคัดลอกรอบสุดท้าย |
| **VM บน Sangfor HCI ที่ปิดอยู่** (HCI อย่างเดียว) | manager start VM จาก boot image แล้วคืนค่าเดิมให้ | ไม่มี | *Untested* บน HCI จริง |

## ย้ายไปที่ไหนได้บ้าง

| ปลายทาง | สิ่งที่ hcimig ทำ |
|---|---|
| **Sangfor HCI** (sign in โดยตรง) | upload boot image, สร้าง VM ใหม่ให้ CPU, memory, disk, firmware (BIOS หรือ UEFI) และ network card ตรงกับต้นทาง, start, คัดลอก และสลับไป boot จาก disk ของตัวเองตอน cutover |
| **Sangfor SCP** (cloud platform แบบมี tenant) | สร้าง VM ผ่าน SCP หรือบน HCI ของ pool, ตรวจ quota และ pool ก่อนคัดลอก และตอน cutover ส่งมอบ VM ให้ **tenant, VM group และ network** ที่เลือก (VPC subnet หรือ classic network, IP แบบ fixed) |
| **Manual: platform ใดก็ได้** | บอกว่าต้องสร้าง VM แบบใด ผู้ใช้สร้างเองแล้ว start จาก ISO ของ hcimig ที่เหลือทำงานอัตโนมัติ |
| **เครื่อง physical** | boot เครื่องจาก boot image เป็นปลายทาง ค่าเริ่มต้นคือไม่ปรับระบบที่คัดลอกมา |

## ความสามารถทั้งหมด

**การคัดลอก**

- เทียบ hash ของ block: การคัดลอกครั้งแรก ครั้งถัดไป การทำต่อหลังขาดตอน และการซ่อม เป็นกระบวนการเดียวกัน
- ส่งเฉพาะ block ที่ต่างกัน ไม่ส่ง block ที่เป็นศูนย์ มีการบีบอัด และจำกัดความเร็วต่อเครื่องได้
- ใช้บันทึกการเขียนของ platform หรือระบบเมื่อมี พร้อม check block นอกบันทึกเพื่อจับบันทึกที่ผิด
- **Verify**: คัดลอกแบบอ่านและเทียบทุก block ของ VM ใหม่ แล้วซ่อมส่วนที่ต่าง
- คัดลอกตามตารางเวลา (เช่นทุก 30 นาที) จนถึง cutover
- ส่งข้อมูลตรงจากต้นทางไป VM ใหม่ หรือผ่าน relay ของ manager เมื่อทางตรงถูกปิด
- เมื่อ connection หลุด ระบบลองใหม่เองและทำต่อจากจุดเดิม ไม่ส่งซ้ำ
- ส่ง boot disk ก่อนเสมอ

**Cutover**

- กดครั้งเดียว หรือ **ตั้งวันและเวลาล่วงหน้า** มี wave และ cutover window สำหรับเครื่องจำนวนมาก
- **กลุ่มแอปพลิเคชัน (application group)**: เครื่องของบริการเดียวกัน cutover ด้วยคำสั่งเดียว ปิดต้นทางย้อนลำดับการเริ่ม
  ไม่มี VM ใหม่ถูกเริ่มจนกว่าการคัดลอกครั้งสุดท้ายของทุกเครื่องจะสำเร็จ แล้วเริ่ม VM ใหม่ทีละลำดับ ถ้ามีเครื่องล้มเหลว
  กลุ่มจะหยุดรอและถาม (สร้างและทดสอบกับแพลตฟอร์มจำลองแล้ว ยังไม่ได้ทดสอบกับบริการจริง)
- การคัดลอกครั้งสุดท้ายทำขณะต้นทางนิ่ง: freeze filesystem ของ Linux พร้อมตัว thaw อัตโนมัติ, VSS ของ Windows,
  quiesced snapshot ของ VMware, production checkpoint ของ Hyper-V
- **เลือกได้ว่าจะทำอะไรกับต้นทาง**: ปล่อยให้ทำงานต่อ (ค่าเริ่มต้น), ปิด network card, หรือ shutdown
- **Test start ก่อน cutover**: clone VM ใหม่ ปรับระบบ แล้ว start โดยถอด network card ต้นทางไม่ถูกแตะต้อง (Sangfor HCI)
- ขั้นตอนย้อนกลับหลัง cutover อยู่ในคู่มือปฏิบัติงาน

**การปรับระบบที่คัดลอกมา (ทำแบบ offline โดย boot image ตอน cutover)**

- Linux: สร้าง initramfs ใหม่เฉพาะที่ขาด driver VirtIO หรือ IDE/AHCI, เปลี่ยน `fstab` และ boot loader เป็น
  `UUID=`, ผูกชื่อ network interface กับ card ใหม่, รักษา SELinux label, รองรับระบบเก่าที่ใช้ kudzu
- Windows: ตั้ง driver IDE/AHCI ให้ start ตอน boot ใน registry แบบ offline, ใส่ **VirtIO disk driver** จาก
  tools image ของ platform, **คืนค่า IPv4 แบบ fixed** ให้ card ใหม่ตอน start ครั้งแรก, ทำให้ disk online เหมือนต้นทาง
- UEFI: ติดตั้ง fallback loader เมื่อไม่มี, ตั้ง display adapter ให้ระบบ UEFI start บน Sangfor HCI และ SCP ได้
- **ติดตั้ง Sangfor guest tools (vmTools) เอง** ตอน start ครั้งแรก ทั้ง Linux และ Windows
- Software RAID (Linux md, Windows dynamic disk) กลายเป็น disk ธรรมดาโดยค่าเริ่มต้น เลือกคงแบบเดิมได้
- volume ที่เข้ารหัส (BitLocker, LUKS) ถูกคัดลอกตามสภาพและมีรายงานแจ้ง
- **TPM 2.0 เสมือนบน VM ใหม่** เมื่อเครื่องต้นทางมี TPM (หรือสั่งเปิดเอง): เป็น TPM ใหม่ที่ว่างเปล่า
  จึงควร suspend BitLocker บนต้นทางก่อนการคัดลอกรอบสุดท้าย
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
- **Account, role และ scope** พร้อมบันทึก audit
- **ตรวจ connection**: ลองทุก call ที่ hcimig ต้องใช้ทันทีที่ sign in และมี deep check ให้เลือก
- backup และ restore ของ manager, manager หลายตัว, รับช่วงต่อจาก manager ที่หายไป
- การ upgrade: เปลี่ยน ISO แล้ว restart; collector และ VM ใหม่ถูกปรับให้ตรงกับ build ของ manager

**Site ระยะไกลและผู้ให้บริการ (WAN)**

- ต้นทางและ VM ใหม่เป็นฝ่ายต่อ **ออก** ไปหา manager เสมอ ไม่ต้องเปิด inbound ที่ site ต้นทาง
- ใช้ **TCP port สาธารณะเพียงหนึ่ง port** (เช่น 443): การลงทะเบียนด้วย **join code** แบบใช้ครั้งเดียว,
  control และ relay ข้อมูลใช้ port เดียวกัน รองรับ HTTP proxy
- รูปแบบผู้ให้บริการ: manager อยู่บน public address, ต้นทางอยู่ที่ site ลูกค้า, VM ใหม่อยู่ใน network ของ tenant
- มี threat model, การ lockout และ allow-list สำหรับ port สาธารณะ

**บันทึกและการแก้ปัญหา**

- **Trail** ของแต่ละเครื่อง: ทุกขั้นตอนจาก manager, ต้นทาง และ VM ใหม่ ด้วยชื่อ step ที่คงที่
- **Diagnostics bundle** สำหรับแนบ ticket โดยลบ secret ออกแล้ว
- **รายงาน migration** รายเครื่องหรือทั้งหมด (HTML พิมพ์เป็น PDF ได้, CSV, ภาษาอังกฤษหรือไทย, ใส่ logo ได้)

**การลบ hcimig ออก**

- hcimig ลบสิ่งที่ตัวเองวางไว้ทุกที่ (agent, snapshot, checkpoint, boot image ใน CD drive, collector VM และ ISO)
  และแจ้งว่าลบอะไร ไม่พบอะไร และเหลืออะไร

**Automation**

- `hcimig ctl` ทำได้ทุกอย่างที่ console ทำ พิมพ์ JSON และมี exit code ที่ทดสอบได้
- มี REST API ([docs/api.md](docs/api.md))
- console และเอกสารมีทั้ง **ภาษาอังกฤษและภาษาไทย**

## เริ่มใช้งาน

รายละเอียดทุกขั้น: [docs/quick-start.th.md](docs/quick-start.th.md)

1. **Start manager** วาง `hcimig-manager.iso` ในที่เก็บ ISO ของ platform สร้าง VM ขนาด 2 vCPU, memory 4 GB,
   ใส่ ISO เป็น CD, disk เปล่าขนาดเล็กหนึ่งลูก (5 GB) และ network card บน network ที่ต้นทางและ VM ใหม่เข้าถึงได้
   ปิด Secure Boot แล้ว start
2. **เปิด console** หน้าจอ VM แสดง address และ setup code 8 หลัก เปิด `https://<address>:8443`
   ใส่ code แล้วตั้งรหัสผ่าน
3. **กำหนดปลายทาง** ที่ *Where machines go* ให้ sign in เข้า Sangfor HCI หรือเพิ่ม SCP ด้วย access key
4. **เพิ่มเครื่อง** กด *Add a machine* แล้วเลือกประเภท:
   - Linux หรือ Windows: รันคำสั่งบรรทัดเดียวที่ console แสดงบนเครื่องต้นทาง
   - VMware หรือ Nutanix: sign in เข้า platform แล้วเลือก VM จากรายการ
   - Hyper-V: รันคำสั่งบรรทัดเดียวบน Hyper-V host แล้วเลือก VM จากรายการ
   - เครื่องเก่าหรือเครื่องที่ปิดอยู่: boot จาก ISO แล้วเลือก SOURCE
5. **คัดลอก** กด *Save and start* manager จะสร้าง VM ใหม่และเริ่มคัดลอกครั้งแรก จากนั้นคัดลอกตามตารางเวลา
6. **Cutover** ในช่วง maintenance window กด *Cut over…*

## สิ่งที่ต้องมีและ port

| การเชื่อมต่อ | Port |
|---|---|
| ต้นทางและ VM ใหม่ → manager (control) | TCP 8443 ต่อออกจากเครื่องเหล่านั้น |
| ต้นทาง → VM ใหม่ (ข้อมูล) หรือทั้งคู่ → relay ของ manager | TCP 7443 |
| เครื่องที่ site อื่น → manager | TCP port สาธารณะหนึ่ง port ที่เลือกเอง (เช่น 443) |
| manager → Sangfor HCI / SCP, vCenter / ESXi | TCP 443 |
| manager → Prism Element | TCP 9440 |

สำหรับ VMware ตัว manager เป็นผู้ sign in เข้า vCenter หรือ ESXi เอง (เพื่อดูรายการ VM และวาง collector)
จึงต้องเข้าถึง address นั้นได้ ส่วน VM ที่ถูกอ่านไม่ต้องเชื่อมต่อกับ manager เลย

## คำถามที่พบบ่อย

**hcimig เป็นผลิตภัณฑ์ทางการของ Sangfor หรือไม่** ไม่ใช่ เป็นเครื่องมือของชุมชนผู้ใช้ Sangfor ไม่ได้ support

**downtime นานเท่าใด** เครื่องที่ใช้ agent หรืออ่านแบบ agentless ทำงานได้ตลอดการคัดลอก หยุดเฉพาะช่วง cutover
ซึ่งปกติเป็นหลักนาที เครื่องที่ย้ายด้วย boot ISO ต้องปิดตลอดการคัดลอก

**ต้องติดตั้งอะไรในเครื่องต้นทางหรือไม่** VM ที่อ่านจาก platform ไม่ต้องติดตั้งอะไร ส่วน agent เป็นไฟล์โปรแกรมหนึ่งไฟล์
ไม่มี driver ไม่ต้อง restart และถูกลบหลัง cutover

**ย้าย Windows Server 2003, Windows XP หรือ CentOS 5 ได้หรือไม่** ได้ โดยปิดเครื่องแล้ว boot จาก ISO ในโหมด SOURCE

**ย้ายเครื่อง physical (P2V) ได้หรือไม่** ได้ ใช้ agent บนเครื่องที่ทำงานอยู่ หรือ boot จาก ISO
([docs/hardware.th.md](docs/hardware.th.md))

**ทดสอบเครื่องที่ย้ายแล้วก่อน cutover ได้หรือไม่** ได้ บน Sangfor HCI ด้วย *Test start*

**ใช้กับผู้ให้บริการที่มีหลาย tenant ได้หรือไม่** ได้ manager อยู่หลัง port สาธารณะเดียว ต้นทางต่อออกจาก site ลูกค้าด้วย
join code และแต่ละเครื่องถูกส่งมอบให้ tenant, VM group และ network ของตนบน SCP ตอน cutover

**มีค่าใช้จ่ายหรือ licence key หรือไม่** ไม่มี code เป็น open source ภายใต้ Apache License 2.0 ไม่มี licence key ไม่จำกัดจำนวน VM และไม่มีวันหมดอายุ

## สถานะและข้อจำกัด

hcimig ระบุชัดเจนว่าส่วนใดผ่านการใช้งานบนระบบจริงแล้ว และส่วนใดเพิ่งสร้างและทดสอบกับตัวจำลอง ดูตารางใน
[README.md](README.md#what-has-been-proven-on-real-systems) และตารางแยกตามส่วนใน [docs/reference.md](docs/reference.md#status--read-this-first)
การทดสอบทั้งหมดทำบน lab เดียว version ของ platform ที่ไม่อยู่ในรายการให้ถือว่ายังไม่ได้ทดสอบ
และควรลองกับเครื่องทดสอบก่อนเสมอ การออกแบบด้าน security **ยังไม่ผ่านการ review จากบุคคลที่สาม**
อย่าเปิด console สู่ internet

## เอกสาร

| เอกสาร | เนื้อหา |
|---|---|
| [docs/quick-start.th.md](docs/quick-start.th.md) | จาก ISO ถึง cutover ครั้งแรก |
| [docs/operations.th.md](docs/operations.th.md) | การวางแผน, sizing, account, mapping rule, wave, SCP, คืน cutover, upgrade, backup, การแก้ปัญหา |
| [docs/after-migration.th.md](docs/after-migration.th.md) | สิ่งที่ต่างไปบน VM ใหม่ และสิ่งที่ต้องตรวจ |
| [docs/changes.th.md](docs/changes.th.md) | ทุกการเปลี่ยนแปลงที่ hcimig ทำ สำหรับทีม OS และ application ตรวจสอบ |
| [docs/hardware.th.md](docs/hardware.th.md) | เครื่อง physical |
| [docs/security.md](docs/security.md), [docs/api.md](docs/api.md), [docs/reference.md](docs/reference.md) | security, API และข้อมูลอ้างอิง (ภาษาอังกฤษ) |

## Support, licence และผู้จัดทำ

- **Support:** จากชุมชนผู้ใช้เท่านั้น ผ่าน issue ของ repository นี้ ไม่มีการรับประกัน ให้ทดสอบกับเครื่องที่ไม่สำคัญก่อน
  และเก็บเครื่องต้นทางไว้จนกว่าจะตรวจ VM ใหม่เรียบร้อย
  **อย่าแนบ diagnostics bundle ใน issue** เพราะ issue เปิดให้ทุกคนอ่านได้ ใน bundle ไม่มีรหัสผ่านหรือ token
  แต่มี host name, address, ชื่อเครื่อง และ layout ของ disk ให้คัดเฉพาะบรรทัดที่เกี่ยวข้อง และเปลี่ยนชื่อกับ address ก่อน
- **Licence:** [Apache License 2.0](LICENSE) และดู [NOTICE](NOTICE) ประกอบ ครอบคลุมเฉพาะ code ของ hcimig และไม่ให้สิทธิ์ใน
  เครื่องหมายการค้าใด ๆ ส่วน boot image มี package ของ Ubuntu, kernel, firmware และ GRUB ซึ่งใช้ licence ของแต่ละตัว
  รายชื่อ ที่มาของ source และข้อความ licence อยู่ใน image (folder `licences`) และแนบกับทุก release
  (`THIRD-PARTY-PACKAGES.txt`, `THIRD-PARTY-LICENSES.txt`)
- **ผู้จัดทำ:** community build โดย ต๋ง คุ้มคง
