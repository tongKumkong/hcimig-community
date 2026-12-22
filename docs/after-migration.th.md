# หลังการย้าย: อะไรบ้างที่ต่างไปใน VM ใหม่

> hcimig เป็นเครื่องมือที่ชุมชนผู้ใช้ดูแลกันเอง ไม่ใช่ผลิตภัณฑ์ทางการของ Sangfor และไม่อยู่ในขอบเขตการสนับสนุนของ Sangfor
> (hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.)

เอกสารนี้เขียนสำหรับวิศวกรที่ใช้ hcimig ย้ายเครื่อง และสำหรับลูกค้าที่ต้องตกลงเรื่อง maintenance window
โดยตอบสี่คำถาม:

- เครื่องต้นทางกับ VM ใหม่บน Sangfor HCI ต่างกันตรงไหน ทั้ง Linux และ Windows
- hcimig เปลี่ยนอะไรให้เองบ้าง และเปลี่ยนที่ไหน
- เครื่องมือของ HCI (vmTools) เป็นอย่างไร เมื่อเปิดหรือปิดการติดตั้งอัตโนมัติ
- หลังการย้าย ต้องตรวจหรือทำอะไรเองบ้าง

ทุกข้อในเอกสารนี้มาจากโค้ดใน repository นี้ (สคริปต์ปรับระบบ `bootimg/rootfs/usr/lib/hcimig/finalize.sh`,
ไดรเวอร์ HCI `internal/dest/hci/hci.go` และ manager ใน `internal/manager/`) สิ่งที่ทำงานบนระบบจริงแล้ว
กับสิ่งที่สร้างและทดสอบในเครื่องเท่านั้น ดูได้ที่ท้ายเอกสาร (หัวข้อ 10) และในตารางสถานะของ
[reference.md](reference.md#status--read-this-first) ถ้าเอกสารนี้กับตารางนั้นไม่ตรงกัน ให้ถือตารางเป็นหลัก

คำที่ใช้ในเอกสารนี้:

- **เครื่องต้นทาง**: เครื่องที่กำลังย้าย (เครื่องจริง หรือ VM บน VMware, Hyper-V, Nutanix หรือ HCI อีกชุดหนึ่ง)
- **VM ใหม่**: VM บน HCI ที่รับข้อมูล manager ตั้งชื่อเป็น `mig_<ชื่อเครื่องต้นทาง>_<วันที่>-<เวลา>`
  ถ้าไม่ได้พิมพ์ชื่ออื่นไว้ในช่อง "ชื่อ VM ใหม่"
- **Cut over**: ปุ่มใน console ที่ทำการคัดลอกรอบสุดท้าย ปรับระบบที่คัดลอกมาให้เข้ากับ HCI (เรียกในเอกสารนี้ว่า
  "การปรับระบบ") แล้วสลับ VM ใหม่ให้บูตจากดิสก์ของตัวเอง
- **บันทึกของงาน**: ในหน้าของเครื่อง ส่วน "เกิดอะไรขึ้นบ้าง ทีละขั้นตอน" แสดงทุกขั้นตอนพร้อมรหัสขั้นตอน
  (เช่น `finalize.initramfs`) และ Activity log เก็บบรรทัดที่การปรับระบบเขียนไว้ ไฟล์ diagnostics ที่ดาวน์โหลดได้
  ก็มีข้อมูลเดียวกัน

ทุกอย่างที่ hcimig เปลี่ยน รวมถึงบนต้นทางและแพลตฟอร์มของมัน พร้อมการข้ามข้อป้องกันและรายการตรวจสอบ: [changes.th.md](changes.th.md)

## 1. สรุป

| เรื่อง | เครื่องต้นทาง | VM ใหม่บน HCI | hcimig ทำให้เองไหม | สิ่งที่คุณต้องทำ |
|---|---|---|---|---|
| ดิสก์และข้อมูล | ดิสก์ของเครื่อง | เนื้อหาเหมือนกันทุก block จนถึงจังหวะที่รอบสุดท้ายอ่านไป ไฟล์ที่การปรับระบบแก้ (หัวข้อ 3 และ 4) คือส่วนต่างเพียงอย่างเดียว | ทำให้ | หยุดบริการบนเครื่องต้นทาง หรือถือว่าบริการหยุดแล้ว ตั้งแต่เริ่มรอบสุดท้ายจนกว่า VM ใหม่จะทำงาน เพราะข้อมูลที่เครื่องต้นทางเขียนหลังจากรอบสุดท้ายอ่านไปแล้วจะไม่ไปถึง VM ใหม่ |
| ขนาดดิสก์ | ตามต้นทาง | ปัดขึ้นเป็น GiB เต็ม ดิสก์ GPT ที่ใหญ่ขึ้นจะถูกย้าย backup header ไปไว้ท้ายดิสก์ใหม่ แต่ partition และ file system **ไม่ถูกขยาย** | บางส่วน | ขยาย partition เองถ้าต้องการใช้พื้นที่ที่เพิ่ม |
| Disk controller | ตามต้นทาง (VMware PVSCSI/LSI, Hyper-V, RAID ของเครื่องจริง ฯลฯ) | ดิสก์ VirtIO (ตัวเลือก "Support VirtIO" ของ HCI) เมื่อพบว่าระบบที่คัดลอกมามีไดรเวอร์ดิสก์ VirtIO ถ้าไม่มีจะเป็น IDE แบบจำลอง | ทำให้ | ถ้า VM อยู่บน IDE ดูหัวข้อ 3 และ 4 เพราะจะบูตช้ามาก (จอดำหลายนาทีในขั้น boot loader) |
| รุ่นการ์ดเครือข่าย | ตามต้นทาง | VirtIO ทุกใบ เมื่อพบว่าระบบที่คัดลอกมามีไดรเวอร์เครือข่าย VirtIO (Linux: `virtio_net` ในทุก kernel; Windows: มี `netkvm` ติดตั้งอยู่แล้ว หรือใส่จาก image เครื่องมือของ HCI แล้วติดตั้งตอนเปิดเครื่องครั้งแรก) นอกนั้นเป็น Intel e1000 (Server 2003, Linux รุ่นเก่ามาก) หรือ Realtek RTL8139 สำหรับ Windows ที่มีไดรเวอร์ของการ์ดนั้นแต่ไม่มีของ e1000 (Windows XP) หน้าของเครื่องและรายงานบอกว่าได้รุ่นไหนและเพราะอะไร | ทำให้ | ไม่ต้องทำอะไร กำหนดรุ่นตายตัวให้เครื่องหนึ่งได้ผ่าน API (`nic_model`) |
| เครือข่ายที่การ์ดต่ออยู่ | เครือข่ายของต้นทาง | การ์ด **ทุกใบ** ของ VM ใหม่ต่อกับเครือข่ายเดียวที่เลือกไว้ในปลายทาง | ทำให้ | ย้ายการ์ดไปเครือข่ายอื่นใน HCI เอง ถ้าต้นทางมีการ์ดอยู่หลายเครือข่าย |
| MAC address | ของต้นทาง | MAC ใหม่ที่ HCI สร้าง ถ้าเลือก "ให้ VM ใหม่ใช้ MAC address เดียวกับต้นทาง" จะได้ MAC ของต้นทาง บน HCI นั้น VM ใหม่ใช้ MAC ของตัวเองระหว่างการคัดลอก และได้ MAC ของต้นทางตอน Cutover เมื่อถูกตั้งให้บูตจากดิสก์ของตัวเอง ส่วนปลายทางที่คุณจัดการเอง จะได้ตั้งแต่ตอนที่คุณสร้าง VM | ทำให้ | บน HCI: เลือก "ถอดออกจากเครือข่าย" หรือ "ปิดเครื่อง" ให้เครื่องต้นทางตอน Cutover ค่าเริ่มต้นคือ hcimig ไม่ทำอะไรกับเครื่องต้นทาง (ดูแถว "เครื่องต้นทาง" ด้านล่าง): VM ใหม่จะเริ่มทำงานคู่กับเครื่องต้นทางด้วย MAC เดียวกัน คุณจึงต้องถอดเครื่องต้นทางออกจากเครือข่ายเองก่อน หรือ Cutover โดยไม่เปิด VM ใหม่ ปลายทางที่คุณจัดการเอง: ต้องให้ VM ใหม่อยู่ในเครือข่ายที่ไม่มีเครื่องต้นทาง จนกว่าเครื่องต้นทางจะปิด |
| การตั้งค่า IP | Linux และ Windows: ตามการตั้งค่าในระบบเอง | Linux: ใช้การตั้งค่าเดิมของระบบ ไม่เปลี่ยน ยกเว้น MAC เดิมที่เขียนอยู่ในไฟล์จะถูกแทนด้วย MAC ใหม่ Windows: การ์ดใหม่เป็นฮาร์ดแวร์ใหม่และเริ่มด้วย DHCP **ค่า IPv4 แบบ static จะถูกตั้งกลับให้การ์ดใหม่เมื่อเปิดเครื่องครั้งแรก** เมื่อรู้แน่ว่าค่าเป็นของการ์ดใบไหน (หัวข้อ 4.4 รันใน lab แล้ว) ไม่ใช้ระบบใส่ IP ของ HCI เอง (ส่งค่าเหล่านั้นเป็นค่าว่าง) | Windows: ทำให้ เมื่อรู้แน่ว่าเป็นการ์ดใบไหน (ปิดได้) | ระบบที่ใช้ DHCP จะได้ IP จาก DHCP ตาม MAC ใหม่ (การจอง IP ตาม MAC จะไม่ตรงอีก เว้นแต่ใช้ MAC เดิม) ระบบ **Windows** ที่ใช้ IP fixed: ดูหน้าของเครื่อง ถ้าแจ้ง "fixed IP settings: given back" ให้ตรวจ IP หลังเปิดเครื่องครั้งแรก ถ้าแจ้ง "NOT given back" ให้พิมพ์ค่าที่บันทึกแสดงไว้ (หัวข้อ 4.4) |
| ชื่อ interface (Linux) | `ens160`, `eth0` ฯลฯ | ชื่อเดิม ผูกกับ MAC ใหม่ด้วยกฎ udev | ทำให้ | ตรวจด้วย `ip addr` หลังเปิดเครื่องครั้งแรก (หัวข้อ 3.5) |
| Hostname | ตามต้นทาง | ไม่เปลี่ยน | ไม่ทำ (คัดลอกแบบ block) | ไม่ต้องทำอะไร |
| ตัวตนของเครื่อง (SID ของ Windows, `/etc/machine-id` ของ Linux, SSH host key, certificate) | ตามต้นทาง | ไม่เปลี่ยน เพราะคัดลอกทุก block และการปรับระบบไม่แตะส่วนนี้ | ไม่ทำ | ห้ามเปิด VM ใหม่กับเครื่องต้นทางบนเครือข่ายเดียวกันพร้อมกัน |
| Firmware | BIOS หรือ UEFI | ตามที่ต้นทางรายงาน (ถ้าไม่ทราบใช้ BIOS) ถ้าเป็น UEFI จะเพิ่ม fallback loader `EFI/BOOT/BOOTX64.EFI` ให้เมื่อยังไม่มี ต้องปิด Secure Boot | ทำให้ | ไม่ต้องทำอะไร (การย้าย Linux และ Windows แบบ UEFI ไป HCI รันใน lab แล้ว) |
| Boot loader | ตามต้นทาง | ตัวเดิม Linux: ชื่อ `/dev/sdX` และ `/dev/disk/by-id`, `by-path` ถูกแทนด้วย `UUID=` ไม่มีการติดตั้ง boot loader ใหม่ | ทำให้ | ไม่ต้องทำอะไร เว้นแต่บันทึกมีบรรทัด WARN |
| CPU | ตามจำนวนของต้นทาง | จำนวน core เท่าเดิม 1 socket ชนิด CPU: ค่าที่คลัสเตอร์ตั้งไว้สำหรับ VM ใหม่ ("vCPU type" ของ HCI ซึ่งถามจาก HCI; ในแล็บคือ `Haswell-noTSX`) เว้นแต่พารามิเตอร์ `cpu` ของปลายทางระบุชนิดอื่น | ทำให้ | ปรับใน HCI ถ้าต้องการ |
| Memory | ตามต้นทาง | เท่าเดิม แต่อย่างน้อย 2048 MB (boot image ต้องใช้ระหว่างคัดลอก) | ทำให้ | เครื่องต้นทางที่มี memory น้อยกว่า 2 GB จะได้ 2 GB ลดลงใน HCI ได้ถ้าต้องการ |
| เวลาและนาฬิกา | ตามต้นทาง | การปรับระบบไม่เปลี่ยน time zone, NTP หรือการตั้งค่านาฬิกา | ไม่ทำ | ตรวจเวลาหลังเปิดเครื่องครั้งแรก |
| เครื่องมือของแพลตฟอร์มเดิม (VMware Tools, open-vm-tools, Hyper-V integration services) | ติดตั้งอยู่ | VMware Tools และ open-vm-tools ถูกถอนออกจาก VM ใหม่ (หัวข้อ 5.5; รันแล้วใน lab): บน Linux ระหว่างการปรับระบบ บน Windows ตอนเปิดเครื่องครั้งแรก เครื่องมือของแพลตฟอร์มอื่นยังอยู่และมีการบอกชื่อ ต้นทางยังมีเครื่องมือครบ | ทำให้ ตามค่าเริ่มต้น (Settings หรือ `remove_old_tools=off`) | อ่านแถว "Old platform tools" ในหน้าของเครื่อง ถอนเองเฉพาะที่แถวนั้นบอกว่าเหลือให้คุณทำ |
| เครื่องมือของ HCI (vmTools) | ไม่มี (เว้นแต่ต้นทางเป็น VM บน HCI) | ติดตั้งเองเมื่อเปิดเครื่องครั้งแรก ถ้าเปิดตัวเลือก "ติดตั้งเครื่องมือของ HCI (vmTools) ในระบบที่ย้ายมา" (ค่าเริ่มต้นคือเปิด) | ทำให้ (ปิดได้) | ถ้าหน้าของเครื่องแจ้ง "guest tools: NOT running" ให้ติดตั้งเอง (หัวข้อ 5) |
| ไลเซนส์และ activation ที่ผูกกับฮาร์ดแวร์หรือ MAC | ใช้ได้บนต้นทาง | hcimig ไม่ตรวจ VM ใหม่มีฮาร์ดแวร์ต่างไป (ชนิด CPU, disk controller, การ์ดเครือข่าย) และ MAC ต่างไปถ้าไม่ได้เลือกใช้ MAC เดิม | ไม่ทำ | ตรวจ activation ของ Windows และไลเซนส์ของแอปพลิเคชันที่ผูกกับฮาร์ดแวร์หรือ MAC |
| hcimig agent | อยู่บนต้นทาง ถ้าใช้ agent | สำเนาของ agent ถูกลบออกจาก VM ใหม่ระหว่างการปรับระบบ และ agent ถอนตัวเองออกจากต้นทางหลัง Cut over (ต้นทางที่ปล่อยให้ทำงานต่อ: เมื่อเปิด VM ใหม่แล้ว เพื่อให้ cutover ที่รอคนตัดสินใจยังคัดลอกใหม่ได้) ทั้งสองอย่างนี้ทำเว้นแต่ไม่ได้เลือก "ถอน agent ออกจากเครื่องต้นทางหลัง Cutover" | ทำให้ | ดูส่วน "เก็บกวาด" ในหน้าของเครื่อง |
| เครื่องต้นทาง | ทำงานอยู่ | เป็นไปตามที่คุณเลือกใน "เครื่องต้นทางตอน Cutover": ปล่อยไว้ตามเดิม (ค่าเริ่มต้น hcimig ไม่ทำอะไรกับเครื่อง), นำออกจากเครือข่าย (ปิดการ์ดเครือข่าย เครื่องยังทำงานต่อ ไม่มีการถอดหรือย้ายการเชื่อมต่อ) หรือปิดเครื่อง ไม่มีการลบเครื่องต้นทาง | เฉพาะสิ่งที่คุณเลือก | ปล่อยไว้ตามเดิม: ต้องนำออกจากเครือข่ายหรือปิดเครื่องเองก่อนใช้งาน VM ใหม่ นำออกจากเครือข่าย: ถ้าต้องการย้อนกลับ ให้เปิดการ์ดเครือข่ายอีกครั้ง ปิดเครื่อง: ถ้าต้องการย้อนกลับ ให้เปิดเครื่องอีกครั้ง ลบเครื่องต้นทางเมื่อพอใจกับ VM ใหม่แล้วเท่านั้น |

## 2. VM ใหม่ถูกสร้างอย่างไร

manager สร้าง VM ผ่าน API ของ HCI (`internal/dest/hci/hci.go` ฟังก์ชัน `createVM`) และแก้อีกครั้งตอน Cut over
(`BootDisk`)

| การตั้งค่า | ระหว่างคัดลอก | หลัง Cut over |
|---|---|---|
| ชื่อ | `mig_<ชื่อต้นทาง>_<วันที่>-<เวลา>` (console ใช้นาฬิกาของ browser) หรือชื่อที่พิมพ์ในช่อง "ชื่อ VM ใหม่" | ไม่เปลี่ยน |
| CPU | จำนวน core เท่าต้นทาง (2 ถ้าไม่ทราบ) 1 socket ชนิด = vCPU type ของคลัสเตอร์ เว้นแต่ปลายทางกำหนด `cpu` (`Haswell-noTSX` เฉพาะเมื่อ HCI ไม่บอก) | ไม่เปลี่ยน |
| Memory | เท่าต้นทาง อย่างน้อย 2048 MB | ไม่เปลี่ยน |
| Firmware | BIOS หรือ UEFI เมื่อต้นทางบูตแบบ UEFI | ไม่เปลี่ยน |
| ดิสก์ | หนึ่งดิสก์ต่อดิสก์ต้นทาง ดิสก์บูตเป็นลูกแรก (slot `ide0`, `ide1`, `ide3`, ... ส่วน `ide2` คือไดรฟ์ CD) แบบ qcow2, thin โดย preallocate metadata อยู่บน datastore และ storage policy ของปลายทาง | ไม่เปลี่ยน |
| ชนิดดิสก์ | VirtIO (เปิด "Support VirtIO") guest type เป็น Linux (`l2664`) เพราะสิ่งที่ทำงานใน VM คือ boot image | VirtIO เมื่อการปรับระบบรายงาน `RESULT virtio=yes` ไม่เช่นนั้นเป็น IDE สำหรับระบบ Windows นั้น HCI แสดง "Support VirtIO" เป็นปิดจนกว่าจะติดตั้ง tools แม้ดิสก์จะเป็น VirtIO อยู่แล้ว: อย่าบันทึกการแก้ไขค่าของ VM บน HCI ก่อนถึงตอนนั้น มิฉะนั้น HCI จะย้ายดิสก์ไป IDE (บันทึกบอกไว้ที่ `boot.switch-to-disk`) ถ้า HCI ไม่ยอมให้ใช้ VirtIO กับ guest type นั้น จะใช้ IDE (บันทึกจะบอกไว้ในขั้นตอน `boot.switch-to-disk`) |
| Guest type | Linux 64-bit | ชนิดของระบบที่ย้ายมา ดูจากชื่อระบบที่ต้นทางรายงาน (เช่น "Windows Server 2016" จะได้ `ws1664`) |
| การ์ดเครือข่าย | VirtIO หนึ่งใบต่อการ์ดของต้นทาง (หนึ่งใบถ้าต้นทางไม่รายงานการ์ด) ทุกใบต่อกับเครือข่ายของปลายทาง และเชื่อมต่ออยู่: boot image มีไดรเวอร์ และการ์ด VirtIO ไม่ถูกจำกัดที่ link จำลอง 1 Gbit | VirtIO เมื่อการปรับระบบรายงาน `RESULT virtio_net=yes` นอกนั้น e1000 การ์ดแต่ละใบคง MAC address, เครือข่าย และสถานะการเชื่อมต่อไว้ (เปลี่ยนในการแก้ไขแยกต่างหากขณะ VM ปิดอยู่ บันทึกบอกไว้ที่ `boot.switch-to-disk` และ `boot.nic-model`) ค่า `nic_model` ของงานกำหนดรุ่นเดียวให้ทั้งสองช่วง |
| MAC address | HCI สร้างให้ หรือใช้ของต้นทางถ้าเลือก "ให้ VM ใหม่ใช้ MAC address เดียวกับต้นทาง" | ไม่เปลี่ยน |
| ไดรฟ์ CD `ide2` | ISO ของ hcimig ลำดับบูต CD ก่อน | ถูกนำ ISO ออก ลำดับบูตเป็นดิสก์ก่อน |
| ไดรฟ์ CD ที่สอง (image เครื่องมือของ HCI) | โหลดตอนเริ่ม Cut over (ขั้นตอน `tools.load`) ดูหัวข้อ 5 | VM ถูกปิดระหว่าง Cut over และ HCI ระบุว่า image นี้จะหายไปเมื่อปิด VM (ยังไม่ได้ตรวจใน lab) |
| สถานะเครื่อง | บูตจาก ISO | ปิด สลับไปบูตจากดิสก์ แล้วเปิดใหม่ถ้าเลือก "เปิด VM ใหม่หลัง Cutover" (ค่าเริ่มต้นคือเลือก) |

ค่าอื่นที่ใช้ตอนสร้าง VM ตามชื่อฟิลด์ใน API (ยังไม่ได้ตรวจว่า console ของ HCI เรียกแต่ละค่าว่าอะไร):
`onboot=0`, `ha_enable=1`, `balloon_memory=1`, `numa=1`, `hotplug=3` (เพิ่ม CPU และหน่วยความจำได้ขณะ VM ทำงาน),
`timing_sync_vm_clock_enable=0`, `tpm_enabled=0` (เป็น `1` คือ "Enable TPM 2.0" เมื่อต้นทางมี TPM หรือค่าของเครื่องสั่งให้มี ดู "TPM ของ VM ใหม่" ในหัวข้อ 11), `graphic_type=cirrus` (VM แบบ UEFI: `std` คือ Standard VGA ดู docs/changes.md), `mouse_type=usb`
และ BIOS UUID ใหม่ (ไม่ใช่ของต้นทาง) ถ้ามาตรฐานขององค์กรต่างจากนี้ ให้แก้ใน HCI

**ถ้าย้ายผ่าน SCP (pool ที่ไม่มีการ sign in เข้า HCI) SCP เป็นผู้สร้าง VM และมีบางค่าต่างออกไป**
(`internal/scp/config.go`): หน่วยความจำและดิสก์ปัดขึ้นเป็น GB เต็ม; ปิด memory ballooning, NUMA
และ hot-add ของ CPU และหน่วยความจำ; board เป็น Q35 (ค่าเดียวที่ call ของ SCP 6.12 รับ);
CPU model เป็นค่าที่ SCP และ HCI ของ pool นั้นให้กับ VM ใหม่ (hcimig ไม่ได้ส่ง); BIOS UUID ใหม่เช่นกัน การ์ดเครือข่ายเป็น VirtIO ระหว่างคัดลอก และเป็น VirtIO หรือ e1000 หลัง Cut over ทั้งสองเส้นทาง (รุ่นถูกตั้งด้วยการแก้ไขการ์ดของ VM ผ่าน SCP ซึ่งคง address และเครือข่ายของการ์ดแต่ละใบไว้) ทีมที่ต้องการมาตรฐานเดียวสำหรับ VM ที่ย้ายมาทุกตัว
ให้ตั้งค่าเหล่านี้ใน HCI หรือ SCP หลัง Cutover ใน HCI 6.12 ของแล็บที่มี VM สร้างด้วยมือ 60 ตัว
พบการใช้ทั้งสองค่าของแต่ละการตั้งค่านี้ ค่าที่แต่ละเส้นทางเลือกจึงไม่ใช่ค่าแปลก

ถ้าใช้ปลายทางแบบ **สร้าง VM เอง** ("manual") คุณสร้าง VM เองตามรายการที่ manager แสดง และหลังรอบสุดท้าย
ต้องนำ ISO ออก ตั้งให้บูตจากดิสก์ 1 แล้วเปิด VM เอง manager จะบอกให้ใช้ IDE ถ้าระบบไม่มีไดรเวอร์ดิสก์ VirtIO

## 3. Linux: การปรับระบบเปลี่ยนอะไรบ้าง

การปรับระบบทำงานใน VM ใหม่จาก boot image หลังจากเขียน block สุดท้ายของรอบสุดท้ายเสร็จ ทำงานบนดิสก์ที่คัดลอกมา
ใช้เครื่องมือของระบบนั้นเองผ่าน chroot และจะไม่หยุดเพราะขั้นตอนใดล้มเหลว ขั้นตอนที่ทำไม่ได้จะเขียนบรรทัด WARN
แล้วขั้นตอนอื่นทำต่อ ท้ายบันทึกจะเป็น "finished: guest adapted, no warnings" หรือ "finished with N warning(s)"

### 3.1 ขั้นตอน ไฟล์ และกรณีที่ข้าม

| รหัสขั้นตอนในบันทึก | ทำอะไร | ไฟล์ที่เปลี่ยนในระบบที่ย้ายมา | ข้ามเมื่อ |
|---|---|---|---|
| `finalize.partitions` | อ่าน partition table ใหม่ ย้าย backup GPT header ไปท้ายดิสก์ที่ใหญ่ขึ้น | backup header ของ GPT | ไม่ข้าม (ย้าย header เฉพาะดิสก์ GPT ที่ใหญ่ขึ้น) |
| `finalize.scan`, `finalize.detect` | หา file system, LVM, software RAID และ root ของ Linux (file system ที่มี `/etc/fstab`) | ไม่มี | ตัวเลือก `fix_linux=0` (ไม่มีใน console) |
| `finalize.mount` | mount root และ `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var` ตาม fstab ของระบบเอง | ไม่มี | |
| (ระหว่าง `finalize.mount` กับ `finalize.initramfs` เมื่อการย้ายทำให้ชุด software RAID เป็นดิสก์ธรรมดา หัวข้อ 12) | ระบบเลิกมองหาชุด RAID เหล่านั้น | บรรทัด `ARRAY` ใน `/etc/mdadm.conf` หรือ `/etc/mdadm/mdadm.conf` ถูก comment (`# hcimig: this RAID set is a plain disk on this VM:`) ลิงก์ `mdmonitor.service` ใน `/etc/systemd/system/*.wants/` ถูกลบเมื่อไม่เหลือชุด RAID และชื่อ `/dev/mdN`, `/dev/md/NAME` ถูกแทนด้วย `UUID=` (ในสองขั้นตอนถัดไป) | ชุด RAID ถูกคัดลอกตามเดิม |
| `finalize.initramfs` | ทำให้ ramdisk ของทุก kernel หาดิสก์ VirtIO หรือ IDE เจอ (หัวข้อ 3.2) | `/etc/dracut.conf.d/99-hcimig.conf` หรือ `/etc/initramfs-tools/modules` กับ `initramfs.conf` หรือ `/etc/mkinitcpio.conf` หรือ `/etc/sysconfig/kernel` (SUSE) และ ramdisk ใน `/boot` ที่ถูกสร้างใหม่ | ไม่พบเครื่องมือสร้าง ramdisk (WARN) |
| `finalize.fstab` | แทนชื่อแบบ `/dev/sdXN`, ชื่อ `/dev/mdN` ของชุดที่กลายเป็นดิสก์ธรรมดา และ `/dev/disk/by-id`, `by-path` ด้วย `UUID=` | `/etc/fstab`, `/etc/crypttab` | ตัวเลือก `fix_names=0` |
| `finalize.grub` | แทนชื่อแบบเดียวกันในไฟล์ของ boot loader และถ้าเมนูของระบบเก่าเริ่ม kernel ที่ใช้ได้กับ Xen เท่านั้น จะตั้งเป็น kernel ปกติของระบบ เครื่องมือของ HCI ติดตั้งไม่ได้ตราบที่ kernel ของ Xen ยังอยู่ ให้ลบแพ็กเกจนั้นใน VM ใหม่แล้วรีสตาร์ต | `/etc/default/grub`, `/etc/kernel/cmdline`, `/boot/grub/grub.cfg`, `/boot/grub2/grub.cfg`, `menu.lst`, `grub.cfg` และ `grub.conf` ใน EFI partition, `/boot/loader/entries/*.conf`, `/etc/sysconfig/grub` (ไม่แก้ `grubenv`) | ตัวเลือก `fix_names=0` |
| `finalize.nics` | รักษาชื่อ interface (หัวข้อ 3.5) | `/etc/udev/rules.d/70-hcimig-net.rules` (ไฟล์ใหม่) ล้างเนื้อหา `70-persistent-net.rules` และ `30-net_persistent_names.rules` แทน MAC เดิมด้วย MAC ใหม่ใน `ifcfg-*` (รวม `/etc/sysconfig/network/` ของ SUSE และ `/etc/sysconfig/networking/`), netplan, NetworkManager, `/etc/network/interfaces*`, `/etc/systemd/network/*` ระบบเก่า (หัวข้อ 3.8): เขียนรายการการ์ดเครือข่ายใน `/etc/sysconfig/hwconf` ใหม่ให้ตรงกับการ์ดของ VM นี้ (รายการของการ์ดที่ VM นี้ไม่มีจะถูกเอาออก) และแก้บรรทัด `alias ethN` ใน `/etc/modprobe.conf` หรือ `/etc/modules.conf` เพิ่ม `LINKDELAY=30` ใน `ifcfg-*` ของการ์ดที่ใช้ DHCP เมื่อ service network ของระบบรู้จักค่านี้ (หัวข้อ 3.8 ปิดด้วย `fix_linkdelay=0`) และลบ `70-hcimig-net.rules` ที่ค้างจากการรันครั้งก่อนเมื่อ udev เก่าเกินไป | ไม่มีการ์ดให้ผูก ส่วนกฎตั้งชื่อจะไม่เขียนเมื่อระบบไม่มี `/etc/udev/rules.d` หรือ udev เก่ากว่า 098 |
| `finalize.tools` (บรรทัด `tools state`) | วางตัวติดตั้งเครื่องมือของ HCI ไว้สำหรับการเปิดเครื่องครั้งแรก (หัวข้อ 5) | `/var/lib/hcimig-tools/` (มี `report.conf` สิทธิ์ 0600 และ `report.sh`, `hcimig-report` เมื่อ VM ใหม่รายงานกลับไปที่ manager), `/etc/systemd/system/hcimig-vmtools.service` และลิงก์ใน `multi-user.target.wants` หรือสองบรรทัดใน `rc.local` (ถ้าระบบไม่มี `rc.local` จะสร้างใหม่ด้วยสิทธิ์ 0755) | ปิดตัวเลือกไว้, มีเครื่องมืออยู่แล้ว, ไม่มี image เครื่องมือ หรือไม่มีวิธีสั่งให้ทำงานตอนเปิดเครื่องครั้งแรก |
| `finalize.agent-cleanup` | ลบสำเนาของ hcimig agent ที่ติดมากับดิสก์ | path ที่ agent รายงานไว้ (โปรแกรม `hcimig*` และ log spool), รายการเริ่มทำงานของ agent (`hcimig-agent.service` ในโฟลเดอร์ unit ของ systemd, บรรทัด `# hcimig-agent` ใน `rc.local`), โฟลเดอร์ `log-spool-*` แล้วตามด้วยโฟลเดอร์แม่ถ้าว่าง ใน `/tmp/hcimig`, `/var/tmp/hcimig` และ `~/.cache/hcimig` ของ root และของผู้ใช้ทุกคนใน `/etc/passwd` | งานนี้เลือกเก็บ agent ไว้ หรือไม่ได้ใช้ agent |
| `finalize.unmount` | unmount ระบบ | | |
| `finalize.uefi` | เพิ่ม fallback loader `EFI/BOOT/BOOTX64.EFI` (สำเนาของ `shimx64.efi` พร้อมไฟล์อื่นในโฟลเดอร์ของผู้ผลิตนั้น หรือของ `grubx64.efi` พร้อม `grub.cfg`) | EFI system partition | ระบบ BIOS (ไม่มี EFI partition), มี loader นี้อยู่แล้ว หรือตัวเลือก `fix_uefi=0` |
| `finalize.cleanup` | เขียนทุกอย่างลงดิสก์ หยุด LVM และ RAID | | |

ไฟล์ที่การปรับระบบสร้างใหม่จะได้ SELinux label เดียวกับไฟล์ข้างเคียง และไฟล์ที่ถูกแก้จะถูกเขียนทับในที่เดิม
เจ้าของ สิทธิ์ และ label จึงไม่เปลี่ยน (ยกเว้นหนึ่งกรณี: บรรทัดของ agent ใน `rc.local` ถูกลบด้วย `sed -i` ซึ่งเขียนไฟล์ขึ้นใหม่) ไม่มีการสั่ง relabel SELinux ทั้งระบบ

### 3.2 Ramdisk (initramfs)

กับ dracut, update-initramfs และ mkinitrd แบบ Red Hat นั้น ramdisk ที่มี `virtio_blk`, `virtio_scsi`, `virtio_pci`, `ata_piix` และ `sd_mod` อยู่แล้ว (หรือ kernel มีสิ่งเหล่านี้ในตัว
หรือ kernel ไม่มีโมดูลเหล่านี้ให้เลย) จะ **ถูกเก็บไว้ตามเดิม** และบันทึกจะเขียนว่า
"ramdisks kept: all N need nothing more to find the disk of the new hardware"
ถ้าไม่ครบจะสร้างใหม่ด้วยเครื่องมือของระบบเอง:

| เครื่องมือที่พบในระบบ | สิ่งที่เปลี่ยนก่อนสร้างใหม่ |
|---|---|
| dracut (ตระกูล Red Hat, SUSE 12 ขึ้นไป) | `/etc/dracut.conf.d/99-hcimig.conf` ที่มี `hostonly="no"` (ramdisk แบบทั่วไป) ไฟล์นี้ถูกเขียนแม้ ramdisk ทุกตัวจะถูกเก็บไว้ การอัปเดต kernel ครั้งต่อไปจึงสร้าง ramdisk แบบทั่วไปด้วย |
| update-initramfs (Debian, Ubuntu) | เพิ่มโมดูล VirtIO, IDE และ AHCI ใน `/etc/initramfs-tools/modules` และเปลี่ยน `MODULES=dep` เป็น `MODULES=most` ใน `initramfs.conf` เขียนแม้ ramdisk จะถูกเก็บไว้ |
| mkinitcpio (Arch) | เพิ่มบรรทัด `MODULES+=(...)` ใน `/etc/mkinitcpio.conf` และสร้าง ramdisk ใหม่ทั้งหมด |
| mkinitfs (Alpine) | เพิ่ม `virtio scsi ata` ใน `features=` และสร้าง ramdisk ใหม่ทั้งหมด |
| mkinitrd | แบบ SUSE: เพิ่มโมดูลใน `INITRD_MODULES` ของ `/etc/sysconfig/kernel` และสร้าง ramdisk ใหม่ทั้งหมด แบบ Red Hat 4/5: `mkinitrd --with=...` ทีละ kernel โดยเก็บ ramdisk เดิมไว้ข้างกันเป็น `<ชื่อ>.before-hcimig` และทำเฉพาะ kernel 2.6.18 ขึ้นไป หรือ kernel ที่ไม่มีไดรเวอร์ IDE ในตัว (หัวข้อ 3.8) |

ใน lab การสร้าง ramdisk ใหม่หนึ่งตัวใช้ 33 วินาทีจาก 40 วินาทีของการปรับระบบ Linux ถ้าเก็บ ramdisk เดิมไว้จะไม่เสียเวลาส่วนนี้

### 3.3 VirtIO หรือ IDE

ดิสก์ของ VM ใหม่จะเป็น VirtIO ก็ต่อเมื่อการปรับระบบพิสูจน์ได้ครบสามข้อ: ขั้นตอน ramdisk สำเร็จ, ทุก kernel ที่มี ramdisk
มี `virtio_blk` และ `/etc/fstab` ไม่ได้อ้างดิสก์ด้วยชื่อ `/dev/sdX`, `/dev/hdX` หรือ `/dev/xvdX` อีกแล้ว
(บรรทัดของ CD หรือ floppy drive และบรรทัดที่มี `noauto` ไม่นับ) บันทึกจะแสดง
`RESULT virtio=yes` หรือ `RESULT virtio=no (the disk stays on IDE)` และถ้าเป็น no จะบอกเหตุผล (บรรทัด `initramfs virtio`)
ระบบที่อยู่บน IDE จะบูตช้ามากบน HCI (boot loader อ่านดิสก์ได้เพียงไม่กี่ร้อย KB/s) เมื่อทำให้ ramdisk มี `virtio_blk`
แล้ว ให้เปิด "Support VirtIO" ใน advanced settings ของ VM บน HCI ระบบที่ kernel ไม่มีไดรเวอร์ VirtIO เลย
(kernel 2.4 และ 2.6 รุ่นแรก: Red Hat / CentOS 3 และ 4) จะอยู่บน IDE ต่อไป เครื่องมือของแพลตฟอร์มไม่ได้เปลี่ยนเรื่องนี้

**ดิสก์มากกว่าสามลูกบน IDE** บน HCI (และบน SCP ซึ่ง VM ก็คือ VM ของ HCI) VM ที่ใช้ดิสก์ IDE จะแสดงให้ระบบเห็นเพียง
สามลูกแรก: IDE มีสี่ช่อง และไดรฟ์ CD ใช้ไปหนึ่งช่อง ดิสก์ลูกที่สี่อยู่บนแพลตฟอร์มครบถ้วน แต่ระบบมองไม่เห็น file system
บนดิสก์นั้นจะหายไป และ software RAID ที่มีสมาชิกอยู่บนดิสก์นั้นจะเริ่มทำงานแบบ degraded (พบในแล็บ)
hcimig จึง:

- ปฏิเสธตั้งแต่ตอนตั้งค่า ถ้าการย้ายจะจบแบบนั้นแน่นอน: ดิสก์มากกว่าสามลูกพร้อมกับ "ใช้ดิสก์ IDE ต่อไป" (`virtio=off`
  รวมถึงเมื่อเปลี่ยนภายหลัง), `disk_bus=ide` หรือ "คงระบบที่คัดลอกไว้ตามเดิม" เมื่อดิสก์ของเครื่องต้นทางเองไม่ใช่ดิสก์ VirtIO
  ข้อความจะบอกทางออก
- ถ้ารู้ได้ตอน cutover เท่านั้น (การปรับระบบไม่พบไดรเวอร์ VirtIO ในเครื่องที่มีดิสก์มากกว่าสามลูก) จะเตือนก่อนระบบเริ่มทำงาน
  (ขั้นตอน `boot.ide-disks`) บอกในสถานะของเครื่อง ("N of its M disks are NOT visible to its system on IDE";
  ฟิลด์ `ide_hidden` ของงาน) และใส่ไว้เป็นข้อแรกใน "สิ่งที่ต้องทำต่อ" ของรายงาน ไม่มีข้อมูลหาย: เมื่อระบบมีไดรเวอร์ดิสก์ VirtIO
  แล้ว การเปิด "Support VirtIO" ของ VM จะทำให้ระบบเห็นดิสก์ทุกลูก

### 3.4 ชื่อดิสก์

แทนเฉพาะชื่อที่ผูกกับฮาร์ดแวร์เดิม (`/dev/sda2`, `/dev/cciss/c0d0p1`, `/dev/nvme0n1p3`,
`/dev/disk/by-id/...-part2`, `/dev/disk/by-path/...-part2`) ส่วน `UUID=`, `LABEL=`, `PARTUUID=` และชื่อ LVM
ไม่ถูกแตะ เพราะไม่เปลี่ยน ถ้าชื่อ `by-id` หรือ `by-path` ตรงกับดิสก์ได้มากกว่าหนึ่งลูก จะไม่แก้ชื่อนั้น และบันทึกจะมีบรรทัด
WARN "cannot tell which disk ... was" ให้แทนด้วย `UUID=` เองหลังเปิดเครื่องครั้งแรก

ระบบที่โปรแกรมบูตไม่รู้จัก `UUID=` (Red Hat / CentOS 3 และ 4: `nash` อ่านได้แค่ `LABEL=` กับชื่ออุปกรณ์)
จะได้ `LABEL=<label>` เมื่อ file system มี label หรือชื่อ IDE `/dev/hdaN` เมื่ออยู่บนดิสก์ลูกแรกของ VM
และทุก kernel มีไดรเวอร์ IDE ในตัว ถ้าไม่แน่ใจทั้งสองอย่าง ไฟล์เมนูบูตจะคงชื่อเดิมไว้ พร้อมบรรทัด WARN ส่วน `/etc/fstab`
จะได้ `UUID=` (ซึ่ง `mount` และ `fsck` ของระบบแบบนี้อ่านได้ แต่ `swapon` อาจอ่านไม่ได้: ตรวจด้วย `swapon -s`)

### 3.5 การ์ดเครือข่าย

การปรับระบบทำงานบน VM ใหม่เอง จึงเห็นการ์ดของ VM ใหม่ และจับคู่กับการ์ดของต้นทางตามลำดับ (ใบแรกกับใบแรก)
แล้วเขียนกฎ udev ให้ MAC ใหม่แต่ละตัวได้ชื่อที่ระบบเคยใช้ ชื่อมาจากรายงานของต้นทาง แต่ถ้าต้นทางถูกอ่านจากภายนอก
(VM ที่อ่านผ่าน VMware หรือเครื่องที่บูตจาก boot image) ชื่อจะมาจากการตั้งค่าเครือข่ายของระบบเอง (netplan, `ifcfg-*`,
NetworkManager, `/etc/network/interfaces`, systemd-networkd)

- ถ้า VM ใหม่มีจำนวนการ์ดไม่เท่าต้นทาง บันทึกจะมีบรรทัด WARN ให้ตรวจการตั้งค่าเครือข่าย
- ถ้าการตั้งค่าของระบบไม่ได้ระบุการ์ดใดเลย (พบใน lab: netplan ที่เป็น `ethernets: {}`) บันทึกจะบอกไว้
  ระบบแบบนี้ไม่มีการตั้งค่าเครือข่ายที่ใช้งานได้ตั้งแต่ก่อนย้ายอยู่แล้ว
- IP, gateway และ DNS ในไฟล์เหล่านี้ไม่ถูกเปลี่ยน มีเพียง MAC เดิมที่ถูกแทนด้วย MAC ใหม่ในไฟล์ที่ระบุ MAC ไว้

วิธีตรวจ: `ip addr` ต้องแสดงชื่อที่คาดไว้ และ `cat /etc/udev/rules.d/70-hcimig-net.rules` แสดงการผูกชื่อ
ระบบเก่าที่ไม่มีกฎนี้ (หัวข้อ 3.8) ให้ดู `HWADDR=` ใน `ifcfg-ethN` ซึ่งต้องเป็น MAC ใหม่

**รุ่นของการ์ด** VM ใหม่คัดลอกด้วยการ์ด VirtIO การปรับระบบตรวจทุก kernel ที่ระบบอาจบูต (kernel ที่มีไฟล์ kernel หรือ
ramdisk ใน `/boot`): ทุกตัวต้องมี `virtio_net` และ `virtio_pci` จะ built in (`modules.builtin`) หรือเป็น module ก็ได้
ไดรเวอร์เครือข่ายไม่ต้องอยู่ใน ramdisk เพราะการ์ดถูกเปิดหลัง mount root file system แล้ว บันทึกจะแสดง
`RESULT virtio_net=yes (all N kernel(s) carry virtio_net)` หรือ `RESULT virtio_net=no (a kernel lacks the VirtIO network
driver (<kernel>:<module>))` และตอน Cut over การ์ดจะได้ VirtIO หรือ e1000 ตามนั้น ชื่อ interface ไม่ขึ้นกับรุ่นการ์ด:
กฎตั้งชื่อจับคู่ด้วย MAC address ของการ์ด (และ `DRIVERS=="?*"` ซึ่งไดรเวอร์ใดก็ผ่าน) ส่วนชื่อแบบ predictable (`ens18`)
มาจาก PCI slot ของการ์ด ซึ่งแพลตฟอร์มคงไว้ ระบบเก่าที่ระบุไดรเวอร์ของการ์ด (หัวข้อ 3.8: `alias ethN` ใน
`modprobe.conf`, `hwconf` ของ kudzu) การปรับระบบจะเขียนไดรเวอร์และ PCI id ของการ์ดที่ระบบจะพบตอนเปิดเครื่องครั้งแรก
ไม่ใช่ของการ์ดที่ใช้ตอนคัดลอก (e1000, `8086:100e` เมื่อระบบไม่มี `virtio_net`)

### 3.6 อย่างอื่นใน Linux

ไม่มี การปรับระบบไม่แตะ hostname, `/etc/hosts`, `/etc/machine-id`, SSH host key, ผู้ใช้, service, การตั้งค่าเวลา,
cloud-init หรือการตั้งค่าของแอปพลิเคชัน ซอฟต์แวร์เดียวที่ถอนคือเครื่องมือของแพลตฟอร์มเดิม (open-vm-tools, VMware Tools;
หัวข้อ 5.5) เว้นแต่ปิดไว้ ส่วน daemon ของ Hyper-V ที่มากับ distribution ยังอยู่

### 3.7 ระบบ Linux ที่รองรับ

| | สถานะ |
|---|---|
| Ubuntu 22.04 บน LVM, BIOS, systemd, update-initramfs | **รันแล้ว** ใน lab: จาก VMware (ผ่าน collector) และจาก HCI, ramdisk ถูกเก็บไว้, บูตถึง login prompt |
| Ubuntu 16.04, 18.04, 20.04, 22.04 และ 26.04 ผ่าน agent | **รันแล้ว** ใน lab: บูตบน HCI จากดิสก์ VirtIO พร้อมการ์ดเครือข่าย VirtIO, service ทำงาน, เครื่องมือของ HCI ติดตั้งเอง |
| Debian 12, BIOS และ UEFI | **รันแล้ว** ใน lab |
| Red Hat Enterprise Linux 9.4 (SELinux แบบ enforcing) และ Oracle Linux 9.4 (UEFI, UEK) ผ่าน agent | **รันแล้ว** ใน lab |
| dracut: Rocky Linux 9.6 (UEFI, LVM, SELinux แบบ enforcing), AlmaLinux 9.9, Fedora 45 และ openSUSE Leap 16.0 บน Btrfs (คัดลอกแบบปิดเครื่อง, BIOS และ UEFI) | **รันแล้ว** ใน lab |
| dracut บน SUSE: SUSE Linux Enterprise 12, 15 และ 16.1 บน Btrfs (agent, BIOS) | **รันแล้ว** ใน lab |
| mkinitcpio (Arch), mkinitfs (Alpine), mkinitrd แบบ SUSE | สร้างแล้ว ทดสอบกับของจำลองเท่านั้น |
| ระบบที่ไม่มี systemd (CentOS/RHEL 6, SLES 11, Ubuntu 14.04): เครื่องมือ HCI ผ่าน `rc.local` | CentOS 6.6 **รันแล้ว** ใน lab (agent ในเครื่อง): คัดลอก, cutover, บูตจากดิสก์ VirtIO, เครื่องมือติดตั้งผ่าน `rc.local` การเปิดครั้งแรกหลังติดตั้งเครื่องมือดูหัวข้อ 3.8 |
| CentOS 3.9, 4.8 และ 5.4 (เครื่องที่บูตจาก boot ISO) | **รันแล้ว** ใน lab: บูตบน VM ใหม่และตอบบนเครือข่ายได้เองทุกรุ่น (หัวข้อ 3.8) เป็น CentOS ไม่ใช่ RHEL เอง |
| UEFI บน HCI | **รันแล้ว** ใน lab (Debian 12, Rocky Linux 9.6 VM ยังเป็น UEFI หลัง cutover) |
| การ์ดหลายใบ, ระบบที่ใช้ `ifcfg` / NetworkManager / ifupdown / networkd | ทดสอบใน container เท่านั้น นอกเหนือจากระบบข้างบน |

### 3.8 Linux รุ่นเก่า (Red Hat / CentOS 3, 4, 5 และ 6 และระบบรุ่นเดียวกัน)

agent ทำงานบน Linux 2.6.32 ขึ้นไป ระบบที่เก่ากว่า (RHEL/CentOS 5 ลงไป, SLES 10) ต้องย้ายแบบปิดเครื่อง:
*Add a machine → Powered-off machine* แล้วบูตจาก boot ISO ซึ่งต้องการ processor 64-bit และหน่วยความจำราว 1.1 GB
ไม่ว่าระบบบนดิสก์จะเป็นอะไร (VM ที่เล็กกว่านั้นให้เพิ่มเป็น 2 GB และตั้งชนิด processor เป็น 64-bit ระหว่างย้าย
แล้วตั้งหน่วยความจำของ VM ใหม่ในฟอร์มตั้งค่า)
คำสั่งติดตั้งจะบอกเรื่องนี้เองบน kernel แบบนั้น ก่อนดาวน์โหลดอะไร ส่วน RHEL/CentOS 6 ก่อน 6.7 `curl` ของระบบ
ใช้ TLS 1.2 ไม่ได้ คำสั่งจะดาวน์โหลดด้วย `wget` แทน หรือใช้ HTTP ธรรมดาถ้า `wget` ก็ใช้ไม่ได้ และการตรวจ SHA-256 ยังเป็นตัวตัดสินว่าจะรันไฟล์หรือไม่เหมือนเดิม

สิ่งที่การปรับระบบทำต่างออกไปบนระบบเหล่านี้ แต่ละข้อมาจากการรันใน lab และจาก source code ของระบบนั้นเอง
**ด้วยการเปลี่ยนเหล่านี้ CentOS 3.9, 4.8 และ 5.4 บูตบน VM ใหม่ใน lab และตอบบนเครือข่ายได้เองทุกรุ่น** (kudzu ใช้เวลาราวหนึ่งวินาทีและไม่เปลี่ยนอะไร ไม่มี kernel panic บน 4.8
เครื่องมือไม่ถูกตั้งเวลา และบันทึกบอกเหตุผล)

| ลักษณะของระบบ | สิ่งที่เกิดใน lab | สิ่งที่การปรับระบบทำตอนนี้ |
|---|---|---|
| kudzu (Red Hat / CentOS 3 ถึง 5) เก็บรายการฮาร์ดแวร์ไว้ใน `/etc/sysconfig/hwconf` | ถ้าไม่มีการเปลี่ยนนี้ CentOS 5.4: ตอนเปิดเครื่องครั้งแรก kudzu เห็นว่าการ์ดเดิมหายไป จึงเปลี่ยนชื่อ `ifcfg-eth0` เป็น `ifcfg-eth0.bak` และลบบรรทัด `alias eth0`: ไม่มีเครือข่าย | เขียนรายการของการ์ดใน `hwconf` ใหม่ให้ตรงกับการ์ดของ VM นี้ ในช่องที่ kudzu ใช้เทียบ: MAC, ไดรเวอร์, คำอธิบาย (จากตารางของ kudzu เองถ้าระบบมี), หมายเลข PCI vendor, device และ subsystem kudzu จึงเจอฮาร์ดแวร์ตรงกับที่บันทึกไว้และไม่แก้อะไร รายการของการ์ดที่ VM นี้ไม่มีจะถูกเอาออก `HWADDR=` เป็น MAC ใหม่ บรรทัด `alias ethN <driver>` ถูกตั้งเป็นไดรเวอร์ที่ kernel ของระบบนี้มีสำหรับการ์ดใหม่ (ถ้าหาไม่เจอจะคงไว้ และเขียนบรรทัดในบันทึก) (ถ้าเอารายการออกแทน kudzu จะแสดง "Hardware configuration timed out" 30 วินาที**ทุกครั้ง**ที่เปิดเครื่อง: พบบน CentOS 3.9) |
| udev เก่ากว่า 098 (CentOS 5, SLES 10): รู้จัก `SYSFS{}` ไม่รู้จัก `ATTR{}` | CentOS 5.4: กฎตั้งชื่อเสียเงื่อนไขไป และเปลี่ยนชื่อ `lo` เป็น `eth0` | ไม่เขียนกฎตั้งชื่อ ใน `70-persistent-net.rules` หรือ `30-net_persistent_names.rules` ที่มีอยู่ จะแทน MAC เดิมด้วย MAC ใหม่ แทนการล้างเนื้อหาไฟล์ บันทึกเขียนว่า "not written: udev older than 098" |
| ไม่มี udev เลย (kernel 2.4: CentOS 3) | CentOS 3.9: ขั้นเครือข่ายไม่ได้ทำอะไรเลย `ifcfg-eth0` ยังมี `HWADDR` ของต้นทาง และ `ifup` ไม่ยอมใช้การ์ด ("has different MAC address than expected") | แทน MAC ในไฟล์ `ifcfg` โดยไม่เขียนกฎตั้งชื่อ รวมถึงไฟล์ใต้ `/etc/sysconfig/networking/` |
| `mkinitrd` ของ Red Hat / CentOS 4 เมื่อ root อยู่บน LVM | CentOS 4.8: ramdisk ที่สร้างใหม่ตอนปรับระบบขาดขั้น LVM และ VM ใหม่จบที่ kernel panic | kernel ก่อน 2.6.18 ที่มีไดรเวอร์ IDE ในตัวจะเก็บ ramdisk เดิมไว้ (ดิสก์ของ VM ใหม่เป็น IDE ซึ่ง kernel แบบนี้หาเจอเอง) เมื่อมีการสร้าง ramdisk ใหม่ ตัวเดิมจะถูกเก็บเป็น `<ชื่อ>.before-hcimig` และถ้า ramdisk ใหม่ขาดขั้นที่ตัวเดิมมี (`vgscan`, `vgchange`, `raidautorun`, `mdadm`, `cryptsetup`, `mkrootdev`) จะทิ้งตัวใหม่และนำตัวเดิมกลับมา |
| โปรแกรมบูตที่ไม่รู้จัก `UUID=` (CentOS 3 และ 4) | ยังไม่ได้รัน | หัวข้อ 3.4 |
| ไม่มีไดรเวอร์ VirtIO serial ใน kernel ใดเลย (CentOS 3, 4, 5.4) | CentOS 5.4: เครื่องมือถูกตั้งเวลาไว้ ติดตั้งไม่ได้ และ manager รอผลอยู่ | ไม่วางเครื่องมือ บันทึกเขียนว่า "not scheduled: no VirtIO serial driver in this system's kernels" |

CentOS 3.9 และ 4.8 ทำงานบนดิสก์ IDE ของ VM ใหม่ (`hda`) ส่วน CentOS 5.4 บูตจากดิสก์ VirtIO ได้

**RHEL/CentOS 5 และ 6: link ของการ์ดในการเปิดครั้งแรกหลังติดตั้งเครื่องมือ** ระบบที่มี `virtio_net` ได้การ์ด VirtIO
ตั้งแต่ Cut over (หัวข้อ 3.5) จึงไม่มีการเปลี่ยนการ์ดนี้อีก ส่วนที่เหลือของย่อหน้านี้เป็นเรื่องของระบบที่การ์ดเป็น e1000 หลังติดตั้งเครื่องมือของแพลตฟอร์ม
HCI จะเปลี่ยนการ์ดเครือข่ายของ VM จาก e1000 เป็น VirtIO ในการเปิดครั้งถัดไป ในการเปิดครั้งนั้นครั้งเดียว link ของการ์ด
มาช้า 8.1 ถึง 8.5 วินาทีหลังจาก service network ของระบบถามหา (lab, CentOS 6.6, ห้าครั้ง) service รอ 5 วินาที
แล้วเลิกถาวร ("Determining IP information for eth0... failed; no link present") VM จึงไม่มี address จนกว่าจะสั่ง
`ifup eth0` หรือ restart การเปิดครั้งหลัง ๆ link มาทันที การปรับระบบจึงเพิ่ม `LINKDELAY=30` ในไฟล์ของการ์ด
ที่ขอ address ด้วย DHCP (`/etc/sysconfig/network-scripts/ifcfg-*` เป็นค่าของ service เอง และหยุดรอทันทีที่ link มา)
ใน lab เมื่อใส่บรรทัดนี้ด้วยมือ VM ได้ address เอง การที่การปรับระบบเขียนบรรทัดนี้เองพิสูจน์แล้วบน CentOS 5.4
(สองบรรทัดท้าย `ifcfg-eth0`, บรรทัดใน record, การเปิดครั้งแรกไม่ช้าลง) และบน CentOS 6.6 (สองบรรทัดเดียวกัน
mode, owner และ SELinux label ของไฟล์ไม่เปลี่ยน link มาช้า 6.6 วินาทีตอนเปิดด้วยการ์ดที่เปลี่ยน และได้ address เอง)
การ์ดที่ตั้ง address แบบ fixed, bonding master และ bridge ไม่ถูกแก้ เพราะที่นั่นค่านี้คือการ sleep ทุกครั้งที่เปิดเครื่อง
address แบบ fixed ไม่ต้องใช้ค่านี้ (รันบน CentOS 6.6: link มาช้า 7.2 วินาที address และ route ถูกตั้งไว้ก่อนแล้วและใช้ได้ทันทีที่ link มา
การตรวจ address ซ้ำของระบบทำงานตอนยังไม่มี link ในการเปิดครั้งนั้น จึงไม่พบอะไร) อีกทางหนึ่งซึ่งรันใน lab แล้วเช่นกัน: VM ที่สร้างด้วยการ์ด VirtIO
ตั้งแต่ต้น (ค่าของงาน `nic_model=virtio` ผ่าน API) ไม่มีการเปลี่ยนการ์ดและไม่มี link มาช้า ต้องมี `virtio_net` ใน kernel
ของ guest ซึ่ง Red Hat 6 มี

## 4. Windows: การปรับระบบเปลี่ยนอะไรบ้าง

การปรับระบบหา volume ระบบของ Windows (volume ที่มี `Windows\System32\config` หรือ `WINNT\System32\config`) แล้ว mount ด้วยไดรเวอร์ `ntfs3`
ของ kernel ถ้าไดรเวอร์นี้ไม่ยอม หรือ mount ได้แบบอ่านอย่างเดียว ("the volume was not closed cleanly") จะใช้ `ntfs-3g`
พร้อมตัวเลือก `remove_hiberfile` ซึ่ง **ลบไฟล์ hibernation** ของ Windows ที่ hibernate ไว้หรือไม่ได้ปิดเครื่องอย่างถูกต้อง
บันทึกจะบอกไดรเวอร์ที่ใช้ (`finalize.mount` บรรทัด `mount driver`) จากนั้นจึงแก้ registry แบบ offline และคัดลอกไฟล์
ปรับเฉพาะ volume ระบบเท่านั้น (ยกเว้นอย่างเดียว: การลบ store ของ shadow copy ที่ไม่ได้อ่าน ตอนเปิดเครื่องครั้งแรกในหัวข้อ 5.2 ทำกับทุก volume)

### 4.1 ขั้นตอนและสิ่งที่เปลี่ยน

| รหัสขั้นตอน | ทำอะไร | ที่ไหน |
|---|---|---|
| `finalize.mount` | mount volume ระบบแบบอ่านเขียนได้ | |
| `finalize.registry` | ตั้งให้ไดรเวอร์ดิสก์ที่มากับ Windows และมีอยู่ในระบบนี้ (`atapi`, `intelide`, `pciide`, `msahci`, `storahci` และ `viostor`, `vioscsi` ถ้ามี) เริ่มทำงานตอนบูต (`Start` = 0) และลบ key `StartOverride` ของไดรเวอร์เหล่านั้น ถ้า hive มี critical device database (Windows XP/2003 และรุ่นเก่าอื่น) จะเพิ่ม IDE controller (`atapi`, `intelide`, `pciide`) เข้าไปด้วย | `HKLM\SYSTEM\<control set ปัจจุบัน>\Services\...` |
| `finalize.registry` (บรรทัด `registry virtio`) | ใส่ไดรเวอร์ดิสก์ VirtIO ให้ Windows (หัวข้อ 4.2) | `System32\drivers\viostor.sys` (เขียนทับถ้ามีไฟล์แต่ไม่มี service), `%SystemRoot%\Drivers\hcimig-virtio\`, service `viostor`, driver database (Windows 8 ขึ้นไป) หรือ critical device database (รุ่นเก่ากว่า) และ `DevicePath` ใน `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion` |
| `finalize.tools` (บรรทัด `tools state`) | วางตัวติดตั้งเครื่องมือของ HCI (หัวข้อ 5) | `%SystemRoot%\Temp\hcimig-vmtools\` |
| `finalize.network` | อ่านค่า IPv4 แบบ static และถ้ารู้แน่ว่าเป็นการ์ดใบไหน จะวางสคริปต์ที่ตั้งค่ากลับให้เมื่อเปิดเครื่องครั้งแรก (หัวข้อ 4.4) | `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd` |
| (ส่วนหนึ่งของ `finalize.registry`) | service ที่ทำงานครั้งเดียวตอนเปิดเครื่องครั้งแรก มีเพียงตัวเดียว (หัวข้อ 5.2) วางเมื่องานใดงานหนึ่งต้องใช้: ติดตั้งไดรเวอร์เครือข่าย `netkvm`, ค่าเครือข่ายแบบ static, ปิดการถามของอุปกรณ์ที่ไม่มีไดรเวอร์, ลบ store ของ shadow copy ที่ไม่ได้อ่าน, คืนนโยบายดิสก์ใหม่ และติดตั้งเครื่องมือ | `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd` และตามที่ต้องใช้ `hcimig-net.cmd`, `hcimig-hw.cmd`, `hcimig-vss.cmd`, `hcimig-disks.cmd`, `hcimig-report.ps1`, `hcimig-report.exe` กับ `report.conf` เมื่อ VM ใหม่รายงานกลับไปที่ manager) และ service `hcimig-vmtools` (โปรเซสของตัวเอง เริ่มอัตโนมัติ บัญชี LocalSystem) log ที่เหลือใน `%SystemRoot%\Temp`: `hcimig-net.log`, `hcimig-hw.log`, `hcimig-vss.log`, `hcimig-disks.log`, `hcimig-vmtools.log` |
| (ส่วนหนึ่งของ `finalize.registry`) | ตั้งนโยบายดิสก์ใหม่เป็น "online" สำหรับการเปิดครั้งแรก ให้ดิสก์ข้อมูลขึ้นมาเอง (คืนค่าเดิมตอนเปิดครั้งแรก หัวข้อ 5.2 ปิดด้วย `fix_disks_online`) | `HKLM\SYSTEM\<control set>\Services\partmgr\Parameters\SanPolicy` = 1 |
| (ส่วนหนึ่งของ `finalize.registry`, Windows ก่อน Vista) | ปิดอุปกรณ์ USB pointer ของแพลตฟอร์ม (หัวข้อ 4.3 ปิดด้วย `usb_pointer_off=0`) | `HKLM\SYSTEM\<control set>\Enum\USB\Vid_0627&Pid_0001\...\ConfigFlags` (เพิ่ม bit 1 หรือ `0x41` ถ้าเป็นรายการใหม่) |
| `finalize.agent-cleanup` | ลบสำเนาของ hcimig agent | เฉพาะบน volume ระบบ: path ที่ agent รายงาน, scheduled task `hcimig-agent` ของ agent (`System32\Tasks\hcimig-agent` และ key `TaskCache` ใน hive SOFTWARE), โฟลเดอร์ `log-spool-*` แล้วตามด้วยโฟลเดอร์แม่ถ้าว่าง ใน `AppData\Local\hcimig` และ `AppData\Local\Temp\hcimig` ของทุก profile และของบัญชี system และใน `Windows\Temp\hcimig` |
| `finalize.unmount` | unmount และรอจนโปรเซสของ `ntfs-3g` เขียนทุกอย่างเสร็จ | |
| `finalize.uefi` | UEFI: คัดลอก `EFI\Microsoft\Boot\bootmgfw.efi` เป็น `EFI\BOOT\BOOTX64.EFI` ถ้ายังไม่มี | EFI system partition |
| `finalize.registry` (Windows ก่อน 10 / Server 2016, ปิดด้วย `trust_platform_drivers`) | เพิ่ม certificate ของไดรเวอร์ใน image เครื่องมือ (หัวข้อ 4.2) | `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<sha1>` |

ก่อนแก้ registry จะคัดลอก hive SYSTEM ไว้ที่ `Windows\System32\config\SYSTEM.hcimig-bak` ถ้าการแก้ล้มเหลว
จะคืนไฟล์เดิมกลับ ถ้าแก้สำเร็จ ไฟล์สำรองนี้ **ไม่ถูกลบ** และยังอยู่ในระบบที่ย้ายมา ลบได้เมื่อ VM ทำงานได้ดีแล้ว
hive SOFTWARE (`DevicePath`, certificate, task ของ agent) ถูกคัดลอกเป็น `SOFTWARE.hcimig-bak` เฉพาะระหว่างการแก้แต่ละครั้ง
แล้วลบสำเนานั้นทิ้ง: ไม่มีไฟล์สำรองของ SOFTWARE เหลืออยู่ ไฟล์ที่คัดลอกไปก่อนการแก้ registry ที่ล้มเหลว (`viostor.sys`,
โฟลเดอร์ `Drivers\hcimig-virtio`, `Temp\hcimig-vmtools`, `Temp\hcimig-firstboot`) ยังอยู่ แต่เมื่อไม่มีรายการใน registry ก็ไม่มีอะไรเรียกใช้

ชื่อเครื่อง, การเป็นสมาชิก domain, SID, ผู้ใช้, service, การตั้งค่าเวลา และ page file ไม่ถูกเปลี่ยน ค่าเครือข่ายใน registry
ถูกอ่านอย่างเดียว แล้ว `netsh` ของ Windows เองจะตั้งค่ากลับให้การ์ดใหม่เมื่อเปิดเครื่องครั้งแรก (หัวข้อ 4.4)

### 4.2 ไดรเวอร์ดิสก์ VirtIO

Windows จะบูตจากดิสก์ VirtIO ได้ก็ต่อเมื่อมีไดรเวอร์อยู่ในระบบแล้วและลงทะเบียนเป็นไดรเวอร์สำหรับบูต มีสามกรณี:

1. **ติดตั้งไดรเวอร์ไว้แล้ว** (มี `viostor.sys` และ service ของมัน เช่น ต้นทางที่เป็น VM บน HCI ที่มี vmTools): แค่ตั้งให้เป็น
   ไดรเวอร์สำหรับบูต ไม่คัดลอกอะไรเพิ่ม
2. **มี image เครื่องมือของ HCI อยู่ในไดรฟ์ CD ของ VM ใหม่** (manager โหลดให้ตอนเริ่ม Cut over ในขั้นตอน `tools.load`
   สำหรับ Windows ทุกเครื่อง ไม่ว่าตัวเลือกเครื่องมือจะเปิดหรือปิด และ VM ใหม่เก็บสำเนาไว้ใน memory ทันทีที่ image ปรากฏ):
   คัดลอก `viostor.sys` ของ Windows รุ่นนี้ไปที่ `System32\drivers` และลงทะเบียนเป็นไดรเวอร์สำหรับบูตแบบ offline
   แพ็กเกจ `viostor`, `vioscsi`, `netkvm`, `balloon` และ `vioserial` ของรุ่นเดียวกันถูกคัดลอกไปที่
   `%SystemRoot%\Drivers\hcimig-virtio\<ชื่อ>` และโฟลเดอร์นี้ถูกเพิ่มใน `DevicePath` เพื่อให้ Windows ติดตั้งเองเมื่อพบ
   ฮาร์ดแวร์ ไฟล์เหล่านี้และค่าใน `DevicePath` ยังอยู่ในระบบต่อไป
   บน Windows ก่อน Vista (XP, Server 2003) ทำเพิ่มอีกสองอย่างเพื่อให้ติดตั้งเองได้จริง: คัดลอกไดรเวอร์ของ USB 3.0
   controller ของแพลตฟอร์ม (`nusb3` ของผู้ผลิต เซ็นโดย Microsoft) เข้าไปด้วย และเพิ่ม certificate สามใบที่ image
   เครื่องมือมีมาสำหรับไดรเวอร์ของตัวเองลงใน certificate store ของเครื่อง เพราะ Windows รุ่นนี้ที่ไม่ได้อัปเดต root
   ตรวจลายเซ็นไม่ได้และจะไม่ยอมติดตั้ง ("blocked (server install)" ใน `setupapi.log`) ตัวเลือก:
   `trust_platform_drivers` อุปกรณ์จะถูกตั้ง "ไม่ต้องถามอีก" เฉพาะตัวที่ image ไม่มีไดรเวอร์สำหรับ Windows รุ่นนั้น
   (บน Server 2003: อุปกรณ์ configuration ของ QEMU)
   Windows Vista ถึง 8.1 และ Server 2008 ถึง 2012 R2 ได้ certificate ชุดเดียวกันและ root เพิ่มอีกหนึ่งใบ ซึ่ง time stamp
   บนไดรเวอร์ของรุ่นเหล่านี้อ้างถึง ถ้าไม่มี Windows จะไม่รับไดรเวอร์เครือข่ายตอนเปิดเครื่องครั้งแรก และ VM ใหม่จะไม่มีเครือข่าย
   จนกว่าจะติดตั้งเครื่องมือของแพลตฟอร์มเสร็จ certificate ที่ Windows มีอยู่แล้วจะไม่ถูกแตะ
3. **ไม่มีทั้งสองอย่าง**: ระบบอยู่บน IDE และบันทึกบอกเหตุผล ("no VirtIO disk driver in this Windows and no tools image in a
   CD drive of this VM" หรือ "the tools image has no VirtIO disk driver for this Windows")

โฟลเดอร์ไดรเวอร์บน image เครื่องมือเลือกจากรุ่น Windows ใน registry และเลือก `amd64` หรือ `x86` ตามที่มีหรือไม่มี
`Windows\SysWOW64`:

| Windows | เวอร์ชัน | โฟลเดอร์บน image เครื่องมือ |
|---|---|---|
| Windows 10, 11, Server 2016, 2019, 2022, 2025 | 10.0 | `viostor\Win10\<arch>` |
| Windows 8, 8.1, Server 2012, 2012 R2 | 6.2, 6.3 | `viostor\Win8\<arch>` |
| Windows 7, Server 2008 R2 | 6.1 | `viostor\Win7\<arch>` |
| Windows Vista, Server 2008 | 6.0 | `viostor\Wlh\<arch>` |
| Server 2003, XP 64-bit | 5.2 | `viostor\Wnet\<arch>` |
| Windows XP | 5.1 | `viostor\WXp\<arch>` |
| ไม่ทราบรุ่น แต่มี driver database | | `viostor\Win10\<arch>` |

บันทึกจะแสดง `RESULT virtio=yes (Windows carries the VirtIO disk driver: injected)` หรือ `... present` หรือ
`RESULT virtio=no` พร้อมเหตุผล ใน lab Windows Server ขึ้นหน้า lock screen ประมาณ 2 นาทีหลังเปิดเครื่องเมื่อใช้ดิสก์ VirtIO
และประมาณ 7 นาทีเมื่อใช้ IDE

console ของ HCI ไม่ให้เลือก VirtIO กับ guest type ที่เป็น Windows ถ้ายังไม่มี vmTools แต่ API ของ HCI 6.12 ยอมรับ
ถ้า HCI ปฏิเสธ manager จะกลับไปใช้ IDE และบันทึกจะบอกไว้ (`boot.switch-to-disk` ระดับ WARN)

**ไดรเวอร์เครือข่าย VirtIO (`netkvm`)** VM ใหม่คัดลอกด้วยการ์ด VirtIO Windows ที่ย้ายมาจะใช้การ์ด VirtIO ต่อเมื่อขับมันได้
(ขั้นตอน `finalize.registry` บรรทัด `registry virtio_net`):

1. **ติดตั้งอยู่แล้ว**: มี `System32\drivers\netkvm.sys` และ service `netkvm` (เคยติดตั้งเครื่องมือของแพลตฟอร์มมาก่อน)
   `RESULT virtio_net=yes (... present)`
2. **ใส่ให้**: Windows Vista / Server 2008 ขึ้นไป และ image เครื่องมือของ HCI มี `netkvm` สำหรับรุ่นนี้ (โฟลเดอร์
   `netkvm\<โฟลเดอร์ของ Windows>\<arch>` แบบเดียวกับ `viostor` ในตารางข้างบน) แพ็กเกจถูกคัดลอกไปที่
   `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (แม้ไดรเวอร์ดิสก์จะติดตั้งอยู่แล้วก็ตาม) และระบุใน `DevicePath`
   สคริปต์ที่ทำงานครั้งเดียวตอนเปิดเครื่องครั้งแรกจะติดตั้งด้วย `pnputil` (รูปแบบคำสั่งตามรุ่น Windows แบบเดียวกับไดรเวอร์
   serial port ในหัวข้อ 5) **ก่อน** คืนค่าเครือข่ายแบบ static (หัวข้อ 4.4) ซึ่งรอการ์ดอยู่ บรรทัดของขั้นนี้อยู่ใน
   `%SystemRoot%\Temp\hcimig-net.log` `RESULT virtio_net=yes (... staged)`
3. **นอกนั้น** (Windows XP / Server 2003: Windows รุ่นนี้ติดตั้งไดรเวอร์เครือข่ายเองเฉพาะที่มีลายเซ็นของ Microsoft
   ซึ่งไดรเวอร์ของแพลตฟอร์มไม่มี เห็นจริงบน Server 2003 R2 SP2 ใน lab ที่เพิ่ม certificate แล้ว: ไดรเวอร์ balloon และ serial
   ติดตั้งได้ แต่ไดรเวอร์เครือข่ายถูกปฏิเสธ และ VM ไม่มีเครือข่าย; ไม่มี
   image เครื่องมือ; ไม่มีแพ็กเกจสำหรับรุ่นนี้): `RESULT virtio_net=no (<เหตุผล>; the network cards become e1000)` และตอน
   Cut over การ์ดจะเป็น e1000 ซึ่ง Windows มีไดรเวอร์ ส่วน Windows XP ไม่มี แต่มีไดรเวอร์ของ RTL8139 จึงได้การ์ดนั้น (`RESULT nic_model=rtl8139`)
   การ์ด VirtIO ใช้ใน XP ได้เช่นกัน แต่ต้องมีคนอนุญาตไดรเวอร์: ปิด VM เปลี่ยนรุ่นการ์ดเป็น VirtIO บน HCI เปิดเครื่อง แล้วในหน้าต่าง
   Found New Hardware เลือก "No, not this time", "Install automatically" และ "Continue Anyway" (ไดรเวอร์อยู่ในระบบแล้ว
   ทดสอบใน lab 2026-12-15) Windows ถามเพราะไดรเวอร์มีลายเซ็นของ Sangfor ไม่ใช่ของ Microsoft

กรณีที่ 2 **รันแล้ว** ใน lab กับ Windows 7 SP1: ไดรเวอร์เครือข่ายติดตั้งเองตอนเปิดเครื่องครั้งแรกโดยไม่มีคนดู และ VM ใช้เครือข่ายได้
Windows Server 2012 R2 (ไฟล์ disk image), 2022, 2025 และ Windows 10 ก็ขึ้นมาพร้อมการ์ด VirtIO เช่นกัน
Windows Server 2008 R2 SP1 และ Server 2008 SP2 ก็ขึ้นด้วยดิสก์และการ์ด VirtIO (2026-12-15) ส่วน Server 2012 ทดสอบกับ registry hive จำลองเท่านั้น

### 4.3 Windows ที่รองรับ

| | สถานะ |
|---|---|
| Windows Server 2016 / 2022 ที่อ่านจาก VMware (vCenter 6.7) โดยไม่ใช้ agent, BIOS | **รันแล้ว** ใน lab: บูตบน HCI ได้ทั้งจาก IDE และจาก VirtIO โดยใช้ไดรเวอร์จาก `Win10/amd64` และเครื่องมือของ HCI ติดตั้งขึ้นมาเอง |
| Windows Server 2016, 2019 (UEFI), 2022 และ 2025, Windows 7 SP1, Windows 10 22H2 (UEFI) และ Windows 11 24H2 (UEFI, TPM 2.0) ผ่าน agent | **รันแล้ว** ใน lab บูตบน HCI จากดิสก์ VirtIO |
| Windows Server 2022 generation 1 และ 2 (UEFI) ที่อ่านจาก Hyper-V และ Windows Server 2022 จาก Nutanix | **รันแล้ว** ใน lab (Nutanix: ที่ไซต์หนึ่ง) |
| Windows Server 2003 R2 SP2, 32-bit (ไฟล์ disk image) | **รันแล้ว** ใน lab: ดูด้านล่าง |
| Windows Server 2012 R2 (ไฟล์ disk image รุ่นทดลองของ Microsoft) | **รันแล้ว** ใน lab: บูตบน HCI จากดิสก์ VirtIO พร้อมการ์ดเครือข่าย VirtIO, ติดตั้งเครื่องมือของ HCI แล้ว หยุดที่หน้าตั้งค่าครั้งแรกของ Windows เองตามปกติของ image แบบนี้ ส่วน agent ในเครื่อง: ยังไม่ได้รัน |
| Windows Server 2008 R2 SP1, Windows Server 2008 SP2 (64-bit) | **รันแล้ว** ใน lab |
| Windows Server 2012, Windows 8 / 8.1, 2003 แบบ 64-bit, Windows XP | สร้างแล้ว ทดสอบกับ registry hive จำลองเท่านั้น |

**Windows Server 2003 บน HCI** (รันใน lab ด้วย image รุ่นทดลองของ Microsoft ส่งเป็นไฟล์ image):

- บูตจากดิสก์ VirtIO ด้วยไดรเวอร์จาก `viostor\Wnet\x86` ทำ set-up ตอนเปิดครั้งแรกของตัวเอง และได้ address จาก DHCP
  บนการ์ด e1000 เครื่องมือของแพลตฟอร์มต้องให้คนติดตั้ง (หัวข้อ 5.2)
- **restart หรือ shutdown ที่ไม่จบ** (จอเทาว่างจนกว่าจะปิด VM จากแพลตฟอร์ม): Sangfor HCI ต่ออุปกรณ์ USB pointer
  (USB tablet, `USB\VID_0627&PID_0001`) เข้ากับ VM ตลอดเวลาที่เปิด web console ของ VM อยู่ และ Windows Server 2003 restart
  หรือ shutdown ไม่จบขณะใช้อุปกรณ์นี้ การปรับระบบจึง **ปิดอุปกรณ์นี้** ใน Windows ที่เก่ากว่า Vista / Server 2008
  (`ConfigFlags` bit 1 ค่าเดียวกับที่ "Disable" ใน Device Manager ตั้ง ปิดด้วย `usb_pointer_off=0` ย้อนกลับ: Device Manager
  เลือก "Enable") pointer ของ web console จึงทำงานแบบเมาส์ PS/2 รันใน lab แล้ว: ขณะที่อุปกรณ์ต่ออยู่ restart ตอนจบ set-up
  ครั้งแรกของ Windows, restart ครั้งต่อ ๆ มา และ shutdown จบได้ทั้งหมด ถ้าปิดสวิตช์นี้ หรือบน board ที่แพลตฟอร์มตั้งชื่ออุปกรณ์ต่างไป
  (การเปิดครั้งแรกจะปิดอุปกรณ์ให้ตั้งแต่การเปิดครั้งถัดไป): **ให้ปิด web console ของ VM ก่อน restart หรือ shutdown ทุกครั้ง**
  ยังไม่ได้รัน: Windows XP, Server 2008 ขึ้นไป (Server 2022 restart ได้ปกติแม้เปิด console อยู่) และ board อีกแบบของ SCP
- อุปกรณ์ของ VM ใหม่ได้ไดรเวอร์ของมัน: USB 3.0 controller และอุปกรณ์สื่อสารของ HCI ถูกติดตั้งจาก image เครื่องมือตอนเปิด
  ครั้งแรก (หัวข้อ 4.2: ใส่แพ็กเกจของมันและ certificate สามใบของ image เครื่องมือ) มีเพียง configuration device ที่ image
  ไม่มีไดรเวอร์สำหรับ Windows รุ่นนี้ที่ถูกตั้ง "ไม่ต้องถามอีก" จึงไม่มี Found New Hardware wizard ตอน sign in
- ข้อความ "At least one service or driver failed during system startup" บน image ของ lab มาจากไดรเวอร์ของ *Virtual Machine
  Additions* ที่ image นี้มีอยู่ (ทำไว้สำหรับ Microsoft Virtual PC) ไม่ใช่จาก hcimig รายการ `pciide` ของ hcimig แสดงเป็น
  "never started" ซึ่งไม่ใช่ความล้มเหลว
- หลังปิด VM จากแพลตฟอร์ม Windows Server 2003 จะถามตอน sign in ครั้งถัดไปว่าทำไมถูกปิด (Shutdown Event Tracker ของมันเอง)

การย้าย Windows ครั้งหนึ่งใน lab ขอให้ตรวจดิสก์หลังย้าย ("Restart to repair drive errors") ยังไม่ทราบสาเหตุ

### 4.4 ค่า IP แบบ static

Windows มองการ์ดเครือข่ายของ VM ใหม่ (VirtIO หรือ e1000; หัวข้อ 4.2) เป็นฮาร์ดแวร์ใหม่ จึงสร้าง adapter ใหม่ที่ใช้ DHCP (มักชื่อ "Ethernet 2" หรือคล้ายกัน)
ส่วน adapter เดิมที่มีค่า fixed ยังอยู่ใน registry เป็นอุปกรณ์ที่ซ่อนอยู่ ถ้าไม่มีขั้นตอนนี้ วิศวกรต้องพิมพ์ address, mask,
gateway และ DNS ใหม่ทุกเครื่อง

**ตอน Cut over** (ขั้นตอน `finalize.network`) การปรับระบบอ่าน interface ทุกตัวใน
`HKLM\SYSTEM\<control set>\Services\Tcpip\Parameters\Interfaces\{id}` ที่ `EnableDHCP` = 0 และมี address จริง:
`IPAddress` กับ `SubnetMask` (มีได้หลายคู่), `DefaultGateway` (มีได้หลายตัว), `NameServer` และชื่อ connection จาก
`Control\Network\{4D36E972-...}\{id}\Connection` บันทึกจะแสดงทุกชุด ("network: fixed settings found: ...") จากนั้นตัดสินว่า
การ์ดใหม่ใบไหนได้ค่าชุดไหน **โดยไม่เดา**:

| กรณี | ผล |
|---|---|
| ต้นทางมี hcimig agent ทำงานอยู่ใน Windows และรายงาน address ของการ์ดแต่ละใบ | ค่าแต่ละชุดไปที่การ์ดที่เคยมี address นั้น และการ์ดใบที่ N ของต้นทางคือการ์ดใบที่ N ของ VM ใหม่ (เหมือน Linux หัวข้อ 3.5) ค่าที่ไม่ได้อยู่บนการ์ดใดของต้นทาง (adapter ของฮาร์ดแวร์เก่า) จะถูกระบุในบันทึกและไม่ถูกนำไปใช้ |
| VM ใหม่มีการ์ดใบเดียว และระบบมีค่า fixed ชุดเดียว (ค่าเดียวกันบน adapter เก่าและ adapter ที่มาแทนนับเป็นชุดเดียว) | ค่าชุดนั้นไปที่การ์ดใบนั้น |
| กรณีอื่นทั้งหมด: การ์ดหลายใบแต่ไม่รู้ address ของแต่ละใบ (VMware, Hyper-V, Nutanix, เครื่องที่บูตจาก boot image ซึ่ง address ที่รายงานเป็นของ image เอง), การ์ดใบเดียวแต่มีค่าหลายชุดที่ต่างกัน, ค่าอยู่บน team หรือ virtual switch เท่านั้น, ไม่มีการ์ด | **ไม่เปลี่ยนอะไร** บันทึกมีบรรทัด WARN หนึ่งบรรทัดต่อค่าหนึ่งชุด: "network: NOT given back, type it on the console after the first start: "Ethernet0": address ..., gateway ..., DNS ..." |

**ตอนเปิดเครื่องครั้งแรก** service ที่ทำงานครั้งเดียว (หัวข้อ 5.2) จะรัน `hcimig-net.cmd` ก่อนติดตั้งเครื่องมือ สำหรับการ์ดแต่ละใบ:

1. หา adapter จาก MAC address ใหม่ด้วย `getmac /v /fo csv /nh` รอได้ถึง 10 นาที (ทุก 10 วินาที) ให้ Windows ติดตั้งไดรเวอร์ของการ์ด
2. ถ้า adapter มี address แรกอยู่แล้ว (`netsh interface ipv4 show addresses`) จะไม่แตะ
3. ถ้ายังไม่มี จะตั้งค่าด้วย `netsh interface ipv4`: `set address ... source=static address= mask= gateway=` สำหรับ address และ
   gateway แรก, `add address` สำหรับ address ถัดไป, `add route prefix=0.0.0.0/0 ... nexthop=` สำหรับ gateway ถัดไป,
   `set dnsservers ... source=static` และ `add dnsservers ... index=N` สำหรับ DNS ตามลำดับ (ใส่ `validate=no` และถ้าใช้ไม่ได้
   จะสั่งใหม่โดยไม่ใส่ สำหรับ Windows รุ่นที่ไม่รู้จักคำนี้) metric ของ gateway ที่ตั้งด้วยมือจะตามไปกับ gateway นั้น
   (`gwmetric=` หรือ `metric=` ของ route) และ metric ของ interface ที่ตั้งด้วยมือจะถูกตั้งกลับ (`set interface ... metric=`)
   ส่วนค่า "automatic" ยังเป็น automatic
4. รอจนกว่า Windows จะแสดง address บน adapter (ตรวจทุก 3 วินาที นานสุดหนึ่งนาที เพราะ Windows แสดง address ที่เพิ่งตั้ง
   ช้าไปไม่กี่วินาที และนานกว่านั้นบนการ์ดที่เพิ่งได้ driver) ถ้ายังไม่มีจะตั้งอีกครั้ง แล้วรออีกไม่เกินสองนาทีก่อนจะเขียน `FAILED`

แตะเฉพาะ adapter ที่ระบุไว้ โดยดูจาก MAC address และไม่เปลี่ยน interface ที่เคยใช้ DHCP ไม่ใช้ `wmic` หรือ PowerShell

**ตั้งค่ากลับให้ด้วย ตั้งแต่ Windows Vista / Server 2008 ขึ้นไป** (บันทึกมีบรรทัด INFO
หนึ่งบรรทัดต่อการ์ด "network: also given back on "Ethernet0" at the first start, each checked there afterwards: ..."):
หลังการ์ดได้ address แล้ว script เดียวกัน (subroutine `:moreN`) ตั้งค่าต่อไปนี้

| ค่า (อ่านจากระบบที่คัดลอกมา) | ตั้งบนการ์ดใหม่อย่างไร | ตรวจอย่างไร |
|---|---|---|
| DNS server ของ IPv6 (`Tcpip6\Parameters\Interfaces\{id}\NameServer`; domain controller มี `::1`) | `netsh interface ipv6 set dnsservers ... source=static address= validate=no`, `add dnsservers ... index=N` (แต่ละบรรทัดลองอีกครั้งโดยไม่มี `validate=` สำหรับ Windows ที่ไม่รู้จักคำนี้) | `netsh interface ipv6 show dnsservers` แสดงค่านั้น |
| WINS server (`NetBT\Parameters\Interfaces\Tcpip_{id}\NameServerList`) | `netsh interface ipv4 set winsservers ... source=static address=`, `add winsservers ... index=N` | `netsh interface ipv4 show winsservers` แสดงค่านั้น |
| DNS suffix ของ connection (`Tcpip\...\{id}\Domain`; ไม่มีคำสั่ง netsh สำหรับค่านี้) | `reg add` ค่า `Domain` ใน key ของ adapter ใหม่เอง โดยอ่าน id จาก `getmac /v /fo csv` ช่อง "Transport Name" `\Device\Tcpip_{id}` และใช้เฉพาะเมื่อ key นั้นมีอยู่ | `reg query` |
| NetBIOS over TCP/IP ที่ตั้งเปิดหรือปิดเอง (`NetbiosOptions` 1 หรือ 2) | `reg add` ใน `NetBT\Parameters\Interfaces\Tcpip_{id ใหม่}` | `reg query` |
| "Register this connection's addresses in DNS" ปิด (`RegistrationEnabled` 0) หรือ "Use this connection's DNS suffix in DNS registration" เปิด (`RegisterAdapterName` 1) | `reg add` ใน key ของ adapter ใหม่ | `reg query` |

ตรวจทุก 3 วินาทีนานสุด 30 วินาที ถ้ายังขาดค่าใดจะตั้งอีกครั้ง แล้วเขียนผลทีละค่า `network: done: "<adapter>" has <ค่า>`
หรือ `network: FAILED: "<adapter>" has not got <ค่า>` ถ้ามีค่าที่ล้มเหลว บรรทัดสุดท้ายจะเป็น `RESULT not all set: 1 of 1
card(s) have their fixed addresses, N other setting(s) FAILED` ซึ่งการตรวจหลัง cutover แสดงเป็นสิ่งที่พบ ค่าเหล่านี้ไม่เป็นคำเตือน
ของการปรับระบบอีกต่อไป: domain controller ที่มีค่าเพิ่มเพียง DNS server ของ IPv6 `::1` จะจบโดยไม่มี "ต้องดู" DNS suffix
search list, primary DNS suffix และชื่อเครื่องเป็นค่าของทั้งระบบ อยู่ใน registry ที่คัดลอกมาและคงเดิม

บน Windows XP / Server 2003 ยังแจ้งค่าเหล่านี้ให้คนตั้งเอง (WARN "given back on ... except: type these by hand, Windows older
than Vista / Server 2008: ...") เพราะ `netsh` ของรุ่นนั้นไม่มีคำสั่ง `interface ipv4` / `ipv6 ... dnsservers` แบบนี้

**ไม่ตั้งค่าให้ แต่แจ้งไว้ในบันทึก** (บรรทัด WARN หนึ่งบรรทัดต่อการ์ด "given back on ... except: ..."):
- **VLAN ID ที่ตั้งในไดรเวอร์ของการ์ดเดิม**: การ์ดใหม่เป็นอุปกรณ์อื่น จึงไม่มีค่านี้ ให้ต่อการ์ดของ VM ใหม่เข้าเครือข่ายที่มี VLAN นั้น
  บนแพลตฟอร์ม (บน HCI คือ virtual network หรือ port ที่การ์ดต่ออยู่) หรือตั้ง ID ในไดรเวอร์ของการ์ดใหม่ เฉพาะเมื่อ port นั้นส่ง
  traffic แบบ tagged
- **address IPv6 แบบ fixed**: Windows เก็บ address ที่ตั้งเองไว้ใน persistent store
  (`Control\Nsi\{eb004a01-9b1a-11d4-9123-0050047759bc}\10` หนึ่งค่าต่อ address ตั้งชื่อตาม interface และ address)
  ส่วน prefix length และ gateway ของ IPv6 อยู่ในข้อมูลที่ไม่มีเอกสารบอกรูปแบบ จึง**พบและแจ้งชื่อ** address ("fixed IPv6
  address(es) 2001:db8::10: not given back ... type them on the new card") แต่ไม่ตั้งให้ address ของ interface ที่ไม่มีค่า
  IPv4 แบบ fixed แจ้งในบรรทัดของตัวเอง การอ่านแบบนี้ยังไม่ได้ทดสอบกับระบบจริง ถ้า Windows เก็บไว้ที่อื่น จะไม่พบและไม่แจ้ง
  address ที่ต้นทางได้จากเครือข่าย (router advertisement, DHCPv6) ไม่ต้องทำอะไร การ์ดใหม่จะได้แบบเดียวกัน

ค่าบน adapter ที่ไม่ใช่การ์ด (LBFO team, virtual switch ของ Hyper-V, adapter ของ VPN) จะแจ้งไว้และไม่ถูกนำไปใช้
ชื่อ connection เดิม ("Ethernet0") ไม่ถูกตั้งให้ adapter ใหม่ เพราะ adapter เก่าที่ซ่อนอยู่ยังใช้ชื่อนั้น ที่ไม่ได้ดู: MTU ที่ตั้งเอง
(ค่าต่อ interface ใน persistent store) และ route ของ IPv6

**สิ่งที่บันทึกและหน้าของเครื่องแสดง**: บรรทัด `RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1 dns
192.0.2.53)`, `RESULT network=dhcp (nothing to restore)`, `RESULT network=platform (...)` (network ของ VM ใหม่เป็นผู้ให้ address และ address ของต้นทางใช้ที่นั่นไม่ได้), `RESULT network=not-restored (<เหตุผล>)` หรือ
`RESULT network=off (switched off in Settings)` (หรือ `(switched off for this machine)` หรือใน test VM `(a test VM is not given the source's addresses)`) หน้าของเครื่องจะเพิ่ม "fixed IP settings: given back by themselves at the first
start (...)" หรือ "fixed IP settings NOT given back (...): type them on the console" และ Activity log จะมี "TYPE THE FIXED IP
SETTINGS BY HAND" ในกรณีหลัง

**ภายใน VM** log ของสคริปต์อยู่ที่ `%SystemRoot%\Temp\hcimig-net.log` บรรทัดท้ายเป็น
`network: RESULT set: N of N card(s) have their fixed settings` หรือ `RESULT not all set: ...`

**รันใน lab แล้ว:** Windows Server 2022 ที่มีการ์ดสองใบ (บนการ์ด e1000 และบนการ์ด VirtIO) ได้ค่า static ทั้งสองชุดคืนเอง
ตอนเปิดเครื่องครั้งแรก และ Windows 7 SP1 ที่มีการ์ดใบเดียว ส่วน IPv6 DNS server, WINS server และ DNS suffix ของ connection
ถูกตั้งและยังอยู่หลังผ่านไป 40 นาที **ยังไม่ได้รัน:** Windows Server 2008 R2, 2012 และ 2012 R2, Windows ที่อ่านโดยไม่ใช้ agent
ที่มีการ์ดใบเดียว และการอ่าน address IPv6 แบบ fixed

## 5. เครื่องมือของ HCI (vmTools): เปิดและปิดการติดตั้งอัตโนมัติ

ตัวเลือกอยู่ใน **Settings**: "ติดตั้งเครื่องมือของ HCI (vmTools) ในระบบที่ย้ายมา" ค่าเริ่มต้นคือเปิด และมีผลกับทุก Cut over
ที่เริ่มหลังจากเปลี่ยนค่า (ผ่าน API งานแต่ละงานปิดเฉพาะของตัวเองได้ด้วยพารามิเตอร์ `guest_tools=off`)

### 5.1 Linux

| | เปิด (ค่าเริ่มต้น) | ปิด |
|---|---|---|
| ตอนเริ่ม Cut over | manager โหลด image เครื่องมือของ HCI เข้า VM ใหม่ (`tools.load`) | ไม่โหลด image เครื่องมือ |
| สิ่งที่วางในระบบ | `/var/lib/hcimig-tools/` (`install.sh`, `VMOptimizationToolsLinux.tar.gz`, ไฟล์ busybox, `sangfor-uos-ca-certificates.deb` ถ้า image มี, `VMOptimizationTools.deb` ถ้าระบบมี dpkg และ `run-once.sh`) และ unit `/etc/systemd/system/hcimig-vmtools.service` (enable ไว้) หรือถ้าไม่มี systemd จะเป็นสองบรรทัดที่มีเครื่องหมายใน `/etc/rc.d/rc.local`, `/etc/rc.local` หรือ `/etc/init.d/after.local` | ไม่มี บันทึกเขียนว่า "guest tools: not asked for (switched off in Settings)" |
| มีเครื่องมืออยู่แล้ว (ต้นทางเคยรันบน HCI) | คงไว้ตามเดิม: ตัวติดตั้งข้ามไป แล้วขั้นตอนนี้แจ้ง HCI ว่า VM ใหม่มีเครื่องมือแล้ว ด้วยโปรแกรมของเครื่องมือเอง (`/usr/local/VMOptimizationTools/<x64, x86 หรือ aarch64>/vtp-sangfor-vmstools-install InstallSuccess`) ถ้าไม่แจ้ง HCI จะแสดงว่ายังไม่ได้ติดตั้งทั้งที่เครื่องมือทำงานอยู่ | |
| ไม่วางเมื่อ | ไม่มี image เครื่องมือที่มีตัวติดตั้ง Linux, ไม่มี systemd และ `rc.local` ไม่ได้ตั้งให้รันได้, ไม่มี systemd และไม่พบ `rc.local` ที่รู้จัก หรือไม่มี kernel ใดของระบบมีไดรเวอร์ VirtIO serial ที่เครื่องมือใช้สื่อสาร (`virtio_console`: ไม่มีใน RHEL/CentOS 3, 4 และ 5 รุ่นแรก) | |
| ตอนเปิดเครื่องครั้งแรก | หลัง `multi-user.target` สคริปต์ `run-once.sh` รัน `install.sh -scmtinstall` โดยไม่มี terminal ไปพร้อมกับการบูต (การบูตไม่รอ) และไม่มีการจำกัดเวลา เพราะเวลาที่ใช้ขึ้นกับแต่ละระบบ เมื่อตัวติดตั้งจบสำเร็จ unit (หรือบรรทัดใน `rc.local`) และไฟล์ที่วางไว้จะถูกลบ ถ้าไม่สำเร็จ (ล้มเหลว หรือเครื่องถูกปิดกลางคัน) จะลองใหม่ตอนเปิดเครื่องครั้งถัดไป รวมไม่เกินสามครั้ง หลังจากนั้นไฟล์จะคงอยู่ให้รันเอง | ไม่มี |
| เฉพาะ Windows Vista / Server 2008 | ติดตั้ง driver ของ disk, network และ memory ที่คัดลอกไว้ให้ Windows ก่อน (`pnputil -i -a`) แล้วจึงรันตัวติดตั้ง เพราะตัวติดตั้งเองจะล้มเหลวด้วยข้อความ "Failed to install FastIO disk driver" (โปรแกรม 32-bit วาง driver ไว้ในที่ที่ Windows 64-bit หาไม่เจอ) พบบน Server 2008 SP2 ในแล็บ 2026-12-15 เมื่อมี driver อยู่ก่อนแล้วติดตั้งได้ หลังจากนั้นต้อง **restart Windows หนึ่งครั้ง** อุปกรณ์ memory กับ serial port (และ service ของเครื่องมือ) จึงทำงาน และตัวติดตั้งของ Sangfor อาจจบตอน restart นั้น (พบหนึ่งครั้งจากสองรอบ hcimig จึงบันทึกว่า "installed") หน้าของเครื่องจะบอกไว้ | |
| ลบตัวเอง | unit (หรือบรรทัดใน `rc.local`) และ `/var/lib/hcimig-tools` ถูกลบเมื่อตัวติดตั้งจบด้วย status 0 หรือหลังการเปิดครั้งที่สามที่ลองแล้ว ถ้าล้มเหลวสำเนาจะยังอยู่ เพื่อให้รัน `./install.sh` ในโฟลเดอร์นั้นเองได้ | |
| log ของตัวเอง | `/var/log/hcimig-vmtools.log` | |
| สิ่งที่ manager รายงาน | ในหน้าของเครื่อง "guest tools: installing at the first start" แล้วเป็น "running" หรือ "NOT running, install them from the platform's console" (หลัง 20 นาที) หรือ "not known (the platform could not be asked)" ขั้นตอน `tools.running` | ไม่รายงาน HCI จะแสดงว่า vmTools ยังไม่ได้ติดตั้ง |
| ผลใน lab (Ubuntu 22.04) | "guest tools: running" 3 นาที 33 วินาทีหลัง VM ใหม่เปิด โดยไม่มีใครเข้าสู่ระบบ | |

### 5.2 Windows

| | เปิด (ค่าเริ่มต้น) | ปิด |
|---|---|---|
| ตอนเริ่ม Cut over | manager โหลด image เครื่องมือของ HCI (`tools.load`) | **เหมือนกัน**: ยังโหลด image เพื่อเอาไดรเวอร์ดิสก์ VirtIO |
| ไดรเวอร์ดิสก์ VirtIO และแพ็กเกจไดรเวอร์ | ใส่จาก image (หัวข้อ 4.2) | **เหมือนกัน** |
| สิ่งที่วางในระบบ | `%SystemRoot%\Temp\hcimig-vmtools\` (ทุกอย่างใน image เครื่องมือ ยกเว้นแพ็กเกจ Linux), สคริปต์ `%SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd` และ service `hcimig-vmtools` ("hcimig: first start after the migration (network settings, platform guest tools), once": เริ่มอัตโนมัติ ใช้บัญชี LocalSystem ไม่ต้องมีใครเข้าสู่ระบบ) | ไม่มีสำเนาเครื่องมือ บันทึกเขียนว่า "guest tools: not asked for (switched off in Settings)" แต่ถ้าต้องคืนค่า IP แบบ static (หัวข้อ 4.4) สคริปต์และ service ยังถูกวาง โดยมีเฉพาะส่วนเครือข่าย |
| ไม่วางเมื่อ | ไม่มี image เครื่องมือที่มี `VMOptimizationTools.exe` หรือ Windows เก่ากว่า Vista / Server 2008 (XP, Server 2003): ตัวติดตั้งขอ restart กลางทาง และไม่มีทางเฝ้าดูได้ (ไม่มี PowerShell ไว้รายงาน) บันทึกจึงเขียนว่า "not scheduled: Windows older than Vista / Server 2008; install the platform's tools by hand" บน Server 2003 ใน lab การติดตั้งแบบไม่มีคนเฝ้าล้มเหลวห้าครั้ง และเมื่อรันเอง ตัวติดตั้งทำให้คีย์บอร์ดและเมาส์ของ console ค้างจนต้อง restart Windows จากแพลตฟอร์ม: ให้ติดตั้งเครื่องมือในช่วง maintenance บน Windows ไม่มีการตรวจว่า "ติดตั้งไว้แล้ว" เพราะ service `sftoolservice` ของ Sangfor ก็ถูกทิ้งไว้โดยการติดตั้งที่ใช้งานไม่ได้ด้วย (พบใน lab) จึงแค่บันทึกไว้ | |
| ตอนเปิดเครื่องครั้งแรก | ตั้งค่าเครือข่ายแบบ static ก่อน ถ้ามี (หัวข้อ 4.4) จากนั้น ถ้า agent ไม่ได้อ่านไฟล์ store ของ shadow copy ของต้นทาง ไฟล์เหล่านั้นจะถูกลบเมื่อ Windows ไม่แสดง shadow copy ใดเลย (เนื้อหาเป็นศูนย์; log `%SystemRoot%\Temp\hcimig-vss.log`; ตัวเลือก `drop_dead_shadow_storage`; ดู docs/changes.th.md) จากนั้น บน VM ที่มีดิสก์มากกว่าหนึ่งลูกและ Windows มีนโยบายดิสก์ใหม่ (SAN policy) ที่ไม่ใช่ "online" นโยบายนั้น ซึ่งถูกตั้งเป็น "online" สำหรับการเปิดเครื่องครั้งแรกนี้เพื่อให้ data disk ขึ้นมาเอง จะถูกตั้งกลับเป็นค่าของต้นทาง (log `%SystemRoot%\Temp\hcimig-disks.log` พร้อมรายการดิสก์; ตัวเลือก `fix_disks_online`; ดู docs/changes.th.md) จากนั้นสคริปต์รอ 60 วินาทีให้ Windows เปิดเสร็จ ติดตั้งไดรเวอร์ของอุปกรณ์สื่อสารของ HCI (`pnputil` กับ `%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf` รูปแบบคำสั่งเลือกตามเวอร์ชันของ Windows และถ้า Windows ไม่รับไดรเวอร์ในขั้นนี้ อย่างที่พบบน Windows 7 ตัวติดตั้งจะนำไดรเวอร์ของตัวเองมาเอง) แล้วรัน `VMOptimizationTools.exe /quiet` ถ้าตัวติดตั้งทิ้งไฟล์ `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` (สัญญาณว่าล้มเหลว) จะรอ 60 วินาทีแล้วลองใหม่ ไม่เกิน 5 ครั้ง ถ้า Windows รีสตาร์ตก่อนตัวติดตั้งเริ่ม การเปิดครั้งถัดไปจะทำใหม่ (ไม่เกิน 5 ครั้ง) รวมถึงกรณีที่การรอถูกตัดเพราะ Windows กำลังปิดเพื่อรีสตาร์ตตัวเองสำหรับอุปกรณ์ดิสก์ใหม่ (การรอจบด้วย error วิธีรอสำรองก็ล้มเหลวด้วย และ log เขียนว่า "the wait before the installer was cut short") ถ้า Windows รีสตาร์ตระหว่างที่ตัวติดตั้งทำงาน จะไม่เริ่มตัวติดตั้งอีก | ไม่มี |
| Windows Vista | ตัวติดตั้งของ HCI (6.12) ทำงานไม่สำเร็จ: ลองห้าครั้งใน lab จบในไม่กี่วินาทีโดยไม่บอกเหตุผล และรายชื่อระบบของตัวติดตั้งเองไม่มี Vista VM ทำงานได้โดยไม่มีเครื่องมือ บนดิสก์และการ์ดเครือข่าย VirtIO หน้าของเครื่องบอกว่าติดตั้งไม่สำเร็จ | |
| Windows อาจรีสตาร์ตเองหนึ่งครั้ง | hcimig ไม่ได้สั่ง: ไม่กี่วินาทีหลังเปิดเครื่องครั้งแรกบน HCI Windows Server 2016 ขึ้นไปจะตั้งค่าอุปกรณ์ของฮาร์ดแวร์ใหม่เอง และเมื่อ controller ของดิสก์ที่ใช้บูตรับไดรเวอร์ไม่ได้ขณะดิสก์ถูกใช้อยู่ Windows จะรีสตาร์ต (System log: event 1074 จาก `winlogon.exe` เหตุผล "Operating System: Upgrade (Planned)"; `%SystemRoot%\INF\setupapi.dev.log`: หัวข้อ "Sysprep Respecialize", "Devices need reboot") พบในแล็บบน Windows Server 2022 ที่ 16 วินาทีหลังเปิดเครื่อง ขั้นตอนตอนเปิดเครื่องครั้งแรกรองรับเรื่องนี้: ค่าเครือข่ายที่ Windows ปฏิเสธเพราะกำลังปิดเครื่องจะถูกตั้งอีกครั้งเมื่อเปิดเครื่องครั้งถัดไป (ทำเครื่องหมาย `hcimig-net-setN.ok` เฉพาะเมื่อทุกคำสั่งผ่าน) และตัวติดตั้งเครื่องมือรอจน Windows เปิดเสร็จ | **เหมือนกัน** |
| ลบตัวเอง | service ถูกปิดและลบทุกครั้งที่จบ ไม่ว่าผลจะเป็นอย่างไร และสุดท้ายลบโฟลเดอร์สคริปต์ `%SystemRoot%\Temp\hcimig-firstboot` System log ของ Windows จะมี Error 7009 จาก Service Control Manager ของ `hcimig-vmtools` หนึ่งรายการต่อการเปิดเครื่องแต่ละครั้งที่ service ได้ทำงาน ("A timeout was reached ... while waiting for the ... service to connect"): service นี้เป็นสคริปต์ ทำงานของตัวเองแล้วไม่ตอบ Windows แบบโปรแกรม service ปกติจะมีสองรายการ เพราะ Windows restart ตัวเองหนึ่งครั้งสำหรับอุปกรณ์ดิสก์ใหม่ทันทีหลังเปิดครั้งแรก (System event 1074 "Operating System: Upgrade (Planned)") log ของการเปิดครั้งแรกจึงมีบรรทัดแรก ๆ ซ้ำสองครั้ง เป็นเรื่องปกติ (พบใน lab บน Windows Server 2022) หลัง `RESULT installed` สำเนา `%SystemRoot%\Temp\hcimig-vmtools` (ขนาดใกล้เคียง image เครื่องมือ) ก็ถูกลบด้วย เว้นแต่มีรายการ `Run`/`RunOnce` ของ Windows ชี้เข้าไป ถ้าติดตั้งล้มเหลว โฟลเดอร์นี้ **ยังอยู่** เพื่อให้รันเองได้ | |
| log ของตัวเอง | `%SystemRoot%\Temp\hcimig-vmtools.log` บรรทัดสุดท้ายเป็น `RESULT installed`, `RESULT failed after N attempts`, `RESULT unknown: Windows restarted while the installer ran` หรือ `RESULT not installed: Windows ended five times ...` | |
| สิ่งที่ manager รายงาน | เหมือน Linux | ไม่รายงาน HCI จะแสดงว่า vmTools ยังไม่ได้ติดตั้ง |
| ผลใน lab (Windows Server) | HCI รายงานเครื่องมือ 2 นาที 32 วินาทีหลัง VM ใหม่เปิด ไม่มีใครเข้าสู่ระบบ ไม่มีการรีสตาร์ต Windows 7 SP1: เห็นเครื่องมือประมาณ 4 นาทีหลังเปิด (สามครั้ง) และ Windows ขอให้ผู้ที่เข้าสู่ระบบรีสตาร์ต | |

### 5.3 สิ่งที่เหมือนกันทั้งสองกรณี

- Windows ได้ไดรเวอร์ดิสก์ VirtIO จาก image เครื่องมือของ HCI ไม่ว่าตัวเลือกจะเปิดหรือปิด
- manager จะถาม HCI ว่าเครื่องมือทำงานหรือไม่ เฉพาะเมื่อ manager เป็นผู้เปิด VM ใหม่ (เลือก "เปิด VM ใหม่หลัง Cutover")
  ปลายทางเป็น HCI และการปรับระบบวางตัวติดตั้งไว้แล้ว โดยถามทุก 30 วินาทีเป็นเวลา 20 นาที
- ปลายทางแบบสร้าง VM เอง: manager โหลด image เครื่องมือให้ไม่ได้ ต้องโหลดเองก่อน Cut over (บน HCI: "Install Now"
  ในหน้า console ของ VM) ถ้าไม่โหลด เครื่องมือจะไม่ติดตั้งเอง และ Windows จะบูตบน IDE
- ถ้าโหลด image เครื่องมือไม่สำเร็จ log จะเขียนว่า "the platform's tools image could not be loaded into the new VM ...:
  the tools are not installed by themselves, and a Windows system starts from an IDE disk"
- การติดตั้งใน VM ใหม่รายงานการเริ่ม แต่ละรอบที่ลอง ความล้มเหลว และตอนจบ กลับไปที่ manager (ขั้นตอนของ job
  `tools.install`, `tools.install-failed`, `tools.gave-up`) เมื่อ VM ใหม่ติดต่อ manager ได้ ถ้าติดต่อไม่ได้ การติดตั้งไม่เปลี่ยน
  และ log ยังอยู่ใน guest (docs/operations.th.md §12) บน Windows startup task `hcimig-agent` ของ agent ที่ติดมาจากต้นทาง
  จะถูกลบออกจาก VM ใหม่พร้อมไฟล์อื่นของ agent

### 5.4 เมื่อหน้าของเครื่องแจ้ง "NOT running"

1. อ่าน log ของตัวติดตั้งใน VM: Linux `/var/log/hcimig-vmtools.log`, Windows `%SystemRoot%\Temp\hcimig-vmtools.log`
   (และ `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` ถ้ามี)
2. ติดตั้งเครื่องมือจาก console ของ HCI: กด "Install Now" ในหน้า console ของ VM เพื่อโหลด image เครื่องมือ แล้วรันตัวติดตั้ง
   จาก CD ในระบบ บน Linux ถ้ายังมี `/var/lib/hcimig-tools` อยู่ ก็รัน `cd /var/lib/hcimig-tools; ./install.sh` ได้
3. เมื่อเครื่องมือทำงานแล้ว HCI จะให้เปิด "Support VirtIO" กับ VM Windows ที่ยังอยู่บน IDE ได้

### 5.5 เครื่องมือของแพลตฟอร์มเดิม (VMware Tools, open-vm-tools): ถอนออกจาก VM ใหม่

รันใน lab แล้ว: ถอน `open-vm-tools` บน Red Hat Enterprise Linux 9.4 และ Ubuntu 20.04, 22.04 และ 26.04, VMware Tools
(ติดตั้งแบบ tar) บน CentOS 7 และ VMware Tools 11.1.1 บน Windows Server 2016 และ Windows 7 สวิตช์อยู่ที่ **Settings**: "Remove the old platform's tools
after migration" ค่าเริ่มต้นคือเปิด งานหนึ่งปิดเฉพาะตัวเองได้ด้วย `remove_old_tools=off` ไม่มีการถอนอะไรบนต้นทางเลย:
ถอนเฉพาะในสำเนา ต้นทางที่เปิดใช้อีกครั้งจึงยังมีเครื่องมือครบ รายการสิ่งที่เปลี่ยนอยู่ใน
[changes.th.md](changes.th.md) (4.2 `finalize.oldtools` และ 4.3a)

| ระบบ | สิ่งที่เกิด | เมื่อใด |
|---|---|---|
| Linux ที่มี package ของ VMware (`open-vm-tools`, `vmware-tools-*`, `VMwareTools`) หรือ package Linux Integration Services ของ Microsoft | ถอนด้วย `rpm` / `dpkg` ของระบบเอง หลังทดลองแล้วว่าไม่มี package อื่นที่ติดตั้งอยู่ต้องใช้ ถ้ามี จะคงไว้และบันทึกบอกว่า package ใด | ตอน cutover ระหว่างการปรับระบบ |
| Linux ที่ติดตั้ง VMware Tools จากไฟล์ tar | ถอนด้วย `vmware-uninstall-tools.pl` ของมันเอง | ตอน cutover ระหว่างการปรับระบบ |
| Windows Vista / Server 2008 ขึ้นไปที่มี VMware Tools | ตั้ง service ของมันเป็น disabled ระหว่างการปรับระบบ ตอนเปิดเครื่องครั้งแรก หลังค่า IP แบบ fixed และเครื่องมือของ HCI ตัวถอนของ VMware เองจะถอนออก hcimig ตัดขั้นตอนที่ถาม host ของ VMware ออกจากตัวติดตั้งที่ Windows เก็บไว้ก่อน (ถ้าไม่ทำ การถอนจะล้มเหลวบน Windows บางรุ่นเมื่ออยู่นอก VMware) และเก็บสำเนาไฟล์ไว้ **ไม่ restart Windows** ถ้าตัวถอนต้องการ restart หน้าของเครื่องจะบอกว่า "complete at the next Windows restart" | VM ใหม่เปิดเครื่องครั้งแรก |
| Windows XP / Server 2003 ที่มี VMware Tools | ตั้ง service ของมันเป็น disabled ให้ถอนเอง | - |
| Nutanix Guest Tools, Xen tools, VirtualBox additions, Parallels Tools | บอกชื่อในหน้าของเครื่องและในรายงานให้ถอนเอง ให้เก็บ "Nutanix VirtIO" และ "Nutanix VM Mobility" ไว้: Windows อาจเปิดไม่ขึ้นหากไม่มี driver ของสองตัวนี้ | - |
| integration components ของ Hyper-V ใน Windows; package ของ distribution เช่น hyperv-daemons | เป็นส่วนของระบบ ไม่มีผลเมื่ออยู่นอกแพลตฟอร์มของมัน: ไม่แตะ | - |

การถอนจะไม่ถอนเครื่องมือที่ disk controller หรือ network card ของเครื่องใหม่กำลังใช้ และคงเครื่องมือของระบบที่ (ยัง)
รันบน VMware ไว้

ดูผลได้ที่: หน้าของเครื่อง แถว **Old platform tools** (Removed, Uninstalls at first start, Uninstall failed,
Uninstall by hand, Left installed, No report); รายงานการย้าย (มีบรรทัดใน "สิ่งที่ต้องทำ" เฉพาะเมื่อมีสิ่งที่เหลือให้คุณทำ);
ใน VM ใหม่ `%SystemRoot%\Temp\hcimig-oldtools.log` VM ใหม่ที่ติดต่อ manager ไม่ได้ก็ยังถอนตามปกติ หน้าของเครื่องจะบอก
"No report. Check in the VM" หลัง 30 นาที

เมื่อหน้าของเครื่องบอก "Uninstall failed": service ของเครื่องมือยังปิดอยู่ จึงไม่มีอะไรของมันทำงาน ให้ถอน VMware Tools
จาก Programs and Features ถ้าการถอนของ Windows เองก็ล้มเหลว log ข้างบนและ
`%SystemRoot%\hcimig-oldtools\msiexec-uninstall.log` บอกว่าหยุดที่ใด

## 6. สิ่งที่ hcimig ไม่ทำ

เพื่อไม่ให้ใครเข้าใจผิด:

- ไม่ถอนซอฟต์แวร์ใด ยกเว้นอย่างเดียว: เครื่องมือของแพลตฟอร์มเดิมใน VM ใหม่ (VMware Tools, open-vm-tools; หัวข้อ 5.5)
  Hyper-V integration services และโปรแกรมอื่นทั้งหมดยังอยู่
- ไม่เปลี่ยน IP, gateway, DNS หรือ hostname บน Linux แค่แทน MAC เดิมที่เขียนอยู่ในไฟล์เครือข่าย บน Windows แค่ตั้งค่า
  แบบ static เดิมของระบบกลับให้การ์ดใหม่ เมื่อรู้แน่ว่าเป็นการ์ดใบไหน (หัวข้อ 4.4): IPv4 และตั้งแต่ Vista / Server 2008 ขึ้นไป
  DNS server ของ IPv6, WINS, DNS suffix ของ connection, NetBIOS over TCP/IP และการลงทะเบียน DNS ที่ตั้งเอง ไม่คืนค่า
  address IPv6 แบบ fixed (แจ้งชื่อไว้), NIC teaming หรือ VLAN ID ที่ตั้งใน Windows และไม่เปลี่ยนชื่อ adapter ใหม่เป็นชื่อ connection เดิม
- ไม่แตะการตั้งค่าของแอปพลิเคชัน ฐานข้อมูล ผู้ใช้ service scheduled task หรือกฎ firewall
  ข้อยกเว้นเดียว บนเครื่องต้นทางและเฉพาะเมื่อมีคนสั่ง: บริการที่ระบุชื่อไว้ใน
  "บริการที่ให้หยุดก่อนคัดลอกรอบสุดท้าย" จะถูกหยุดบนต้นทาง Windows (หัวข้อ 7)
- ไม่เปลี่ยนและไม่ตรวจ activation ของ Windows หรือไลเซนส์ใด ๆ
- ไม่ขยาย partition หรือ file system บนดิสก์ที่ใหญ่ขึ้น
- ไม่ติดตั้ง boot loader ใหม่ และไม่สร้าง UEFI boot entry (มีแค่ fallback loader)
- ไม่คัดลอกข้อมูลที่เครื่องต้นทางเขียนหลังจากรอบสุดท้ายอ่านไปแล้ว
- ไม่ลบเครื่องต้นทาง และไม่ปิดเครื่องต้นทางถ้าไม่ได้สั่ง
- ไม่ย้ายการ์ดเครือข่ายไปเครือข่ายอื่น การ์ดทุกใบอยู่บนเครือข่ายของปลายทาง
- ไม่รักษา disk controller หรือรุ่นการ์ดเครือข่ายของต้นทาง
- ไม่เปิด volume ที่เข้ารหัส (BitLocker, LUKS) ดูหัวข้อ 11
- ไม่หยุดฐานข้อมูล mail server หรือ directory service บนต้นทาง และไม่ทำให้ข้อมูลของมันสอดคล้องกันเกินกว่าที่การหยุดการเขียน
  และ snapshot ของแพลตฟอร์มให้ได้ แต่จะบอกเมื่อพบ domain controller, SQL Server, Exchange หรือฐานข้อมูลบน Linux
  ที่ใช้กันทั่วไป และบอกว่าควรทำอะไร (หัวข้อ 13)

## 7. สิ่งที่ค้างอยู่ฝั่งต้นทาง และวิธีเอาออก

| ที่ไหน | อะไรค้างอยู่ | เอาออกอย่างไร |
|---|---|---|
| ต้นทางที่ใช้ hcimig agent (Linux, Windows) | โปรแกรม agent และ log spool | agent ลบตัวเองหลัง Cut over ก่อนที่ต้นทางจะถูกปิด ("ถอน agent ออกจากเครื่องต้นทางหลัง Cutover" ค่าเริ่มต้นคือเลือก) ถ้าต้นทางไม่รายงานสถานะ ส่วน "เก็บกวาด" ในหน้าของเครื่องจะแสดงคำสั่งให้รันบนเครื่องนั้น (`hcimig agent --uninstall ...`) |
| ต้นทาง Windows ที่มี agent เฉพาะเมื่อมีคนระบุชื่อบริการไว้ ("บริการที่ให้หยุดก่อนคัดลอกรอบสุดท้าย" ในกล่อง cutover ค่าเริ่มต้นคือไม่มี) | **บริการที่ระบุ และบริการที่พึ่งพามัน ถูกหยุด**บนเครื่องเดิม เพื่อไม่ให้มีการเขียนลงบริการเหล่านั้นหลังการคัดลอกรอบสุดท้าย | ยังหยุดอยู่บนเครื่องเดิมหลัง cutover ส่วน VM ใหม่เริ่มบริการเหล่านี้เอง (ไม่มีการเปลี่ยนวิธีเริ่มของบริการ) หน้าของเครื่องบอกไว้พร้อมชื่อ จะเริ่มบนเครื่องเดิมเฉพาะเมื่อย้อนกลับไปใช้: `net start "<name>"` ถ้า cutover ไม่เกิดขึ้น hcimig เริ่มให้ใหม่เอง ([changes.th.md](changes.th.md) หัวข้อ 2.5) |
| VM ใหม่ | สำเนาของ agent ที่ติดมากับดิสก์ | ลบระหว่างการปรับระบบ (`finalize.agent-cleanup`) ตามตัวเลือกเดียวกัน |
| VM บน VMware | snapshot ชั่วคราวในแต่ละรอบการคัดลอกของ VM ที่เปิดอยู่ | ลบหลังจบแต่ละรอบ snapshot ที่ค้างจากรอบที่ถูกขัดจังหวะจะถูกลบในรอบถัดไป (`source.snapshot-remove`) |
| VM บน VMware | changed-block tracking ที่ manager เปิดไว้ เว้นแต่ปิด "ให้ VMware บันทึกว่าพื้นที่ใดของดิสก์มีการเปลี่ยนแปลง" ใน Settings | **ยังเปิดอยู่** ถ้าไม่ต้องการ ให้ปิดเองใน vSphere |
| ไซต์ VMware | collector VM `hcimig-collector-...` และ ISO ใน `[datastore] hcimig/` | อยู่ต่อตราบที่เครื่องอื่นยังใช้ กด **Remove** ที่การเชื่อมต่อ vCenter/ESXi เพื่อลบ VM, ISO และโฟลเดอร์ `hcimig` ที่ว่างแล้ว |
| VM บน Hyper-V | checkpoint ชั่วคราวในแต่ละรอบ | ลบหลังจบแต่ละรอบ |
| Hyper-V host | host agent `hcimig.exe`, startup task `hcimig-hyperv-host`, ไฟล์ตัวตน `hyperv-host.json` และ log spool | กด **Remove** ที่ host ในหน้า เพิ่มเครื่อง › Hyper-V VM ถ้าไม่มี manager แล้ว รัน `hyperv-host --uninstall` บน host (`docs/changes.th.md`) |
| VM บน Nutanix | snapshot และ volume group ชั่วคราวในแต่ละรอบ (อ่านผ่าน iSCSI) หรือ image ดิสก์ชั่วคราวเมื่อเข้าถึง iSCSI ไม่ได้ | ลบหลังจบแต่ละรอบ |
| VM ที่เปิดอยู่บน Sangfor SCP (ทดสอบกับ SCP 6.12.0 เท่านั้น) | snapshot ชั่วคราวในแต่ละรอบ ระหว่างคัดลอก VM จะแสดงเป็น "Backing up" และเปิด changed-block tracking ของ VM | ลบ snapshot และปลดล็อกหลังจบแต่ละรอบ tracking ยังเปิดอยู่ (ปิดใน SCP ได้ถ้าไม่มีระบบอื่นใช้) |
| VM ต้นทางบน HCI (ทดสอบกับ HCI 6.12 เท่านั้น) | ISO ของ hcimig ในไดรฟ์ CD, ลำดับบูต CD ก่อน, เปิดเครื่องอยู่ | คืนค่าเมื่อการย้ายเสร็จหรือถูกลบ: ปิดเครื่อง (เฉพาะเมื่อ hcimig เป็นผู้เปิด) และคืนไดรฟ์ CD กับลำดับบูตตามเดิม ไฟล์ image ยังอยู่บน datastore |
| เครื่องจริงที่บูตจาก boot image | ไม่มีการติดตั้งอะไร เครื่องรัน image จาก memory | ปิดเครื่องเอง หรือเลือก "ปิดเครื่อง" ใน "เครื่องต้นทางตอน Cutover" |
| datastore ของ HCI ปลายทาง | ไฟล์ boot image ของ hcimig | อยู่ต่อ (VM ใหม่ใช้บูต) |

hcimig จะไม่ทำอะไรกับเครื่องต้นทางเว้นแต่คุณเลือกไว้ เพราะเครื่องต้นทางเป็นเครื่อง production "เครื่องต้นทางตอน Cutover" มีสามตัวเลือก
ทั้งในฟอร์มตั้งค่าและในหน้าต่างยืนยัน Cutover (และ `hcimig ctl create --source-after keep|disconnect|shutdown`, `hcimig ctl source-after`):

- **ปล่อยไว้ตามเดิม** (ค่าเริ่มต้น) ไม่ทำอะไรกับเครื่องต้นทาง เครื่องยังทำงานและอยู่บนเครือข่าย ต้องนำออกจากเครือข่ายหรือปิดเครื่องเอง
  ก่อนใช้งาน VM ใหม่ ถ้าเลือกเปิด VM ใหม่ด้วย หน้าต่างยืนยัน Cutover จะบอกไว้ และ VM ใหม่จะตรวจหาที่อยู่ IPv4
  ของต้นทางบนเครือข่ายของตัวเองก่อน: ถ้ามีเครื่องตอบ (ต้นทางยังอยู่ หรือมีเครื่องอื่นใช้ที่อยู่นั้น) VM ใหม่จะ**ยังไม่ถูกเปิด**
  และ cutover จะรอคุณ โดยไม่ทำอะไรกับต้นทาง ให้นำต้นทางออกจากเครือข่ายแล้วเลือก "ตรวจอีกครั้งแล้วเปิด" ถ้าไม่มีเครื่องใดตอบ
  (VM ใหม่อยู่คนละเครือข่าย หรือต้นทางปิดไปแล้ว) VM ใหม่จะเปิดเหมือนเดิม ไม่ตรวจที่อยู่ IPv6 และสิ่งที่การตรวจมองไม่เห็น
  จะบอกไว้ในบันทึกโดยไม่หยุด cutover ([operations.th.md](operations.th.md) หัวข้อ 8.4)
- **นำออกจากเครือข่าย** เครื่องต้นทางยังทำงานต่อ มีเพียงการ์ดเครือข่ายที่ถูกปิด และไม่เปลี่ยนว่าการ์ดต่ออยู่ที่ไหน จึงไม่ต้องจำเพื่อย้อนกลับ
  VM บน VMware: เอา "Connected" และ "Connect at power on" ออกจากการ์ดเครือข่ายทุกใบ การ์ดแต่ละใบยังอยู่ใน port group เดิม
  และใช้ MAC address เดิม ถ้าต้องการย้อนกลับให้ติ๊กทั้งสองช่องอีกครั้ง
  VM บน Hyper-V: Hyper-V ไม่มีการตั้งค่าแบบนี้ จึงถอด network adapter แต่ละตัวออกจาก virtual switch โดยบันทึกก่อนว่าแต่ละตัว
  เคยต่ออยู่กับ switch ใด (และ VLAN ใด) ไว้ใน Notes ของ VM บน Hyper-V และในบันทึกของงาน ถ้าต้องการย้อนกลับให้ต่อกลับเข้า switch เดิม
  **ถ้าหลังจากนั้นใน guest ยังเห็นการ์ดเป็น disconnected ให้ถอดแล้วต่ออีกครั้ง:** หลัง checkpoint ของรอบสุดท้าย ซึ่งสร้างขณะการ์ดไม่ได้ต่อ switch
  การ connect ครั้งแรกไม่ได้ไปถึง guest เสมอไป (พบบน host และ guest Windows Server 2022 โดย Hyper-V เองบอกว่า "connected")
  เมื่อ hcimig คืนการ์ดเองหลัง cutover ที่ไม่เกิดขึ้น จึง connect, disconnect แล้ว connect อีกครั้งเสมอด้วยเหตุนี้ แต่ก็ควรตรวจใน guest อยู่ดี
  VM ที่อ่านผ่าน Sangfor SCP: ปิด "Connect" ของการ์ดเครือข่ายทุกใบด้วยการแก้ไข VM ผ่าน SCP การ์ดแต่ละใบยังอยู่ใน network เดิม
  พร้อม MAC address และที่อยู่เดิม ถ้าต้องการย้อนกลับให้ติ๊ก "Connect" อีกครั้ง การแก้ไขนี้อาจทำให้ SCP เปลี่ยนมากกว่าการ์ด: ใน lab
  SCP เขียนโหมด async IO (`aio=native`) ลงในค่าตั้งของดิสก์ของ VM ที่สร้างจากฝั่ง HCI ด้วย บันทึกของ step ยกรายการของ SCP เองว่าการแก้ไขเปลี่ยนอะไรบ้าง
  **VM บน VMware, Hyper-V และ SCP ถูกนำออกจากเครือข่ายก่อนการคัดลอกรอบสุดท้าย** ไม่ใช่หลังจากนั้น จึงไม่มีอะไรเข้าถึงเครื่องทางเครือข่าย
  ที่รอบสุดท้ายจะเก็บไม่ได้ (เครื่องยังทำงานต่อ: สิ่งที่เครื่องเขียนเองหลังรอบสุดท้ายจะอยู่บนเครื่องเดิมเท่านั้น) ถ้า cutover ไม่เกิดขึ้น
  hcimig จะต่อการ์ดกลับตามเดิมและบันทึกของงานจะบอกไว้ ค่าของงาน `shutdown_order=after` (API) ใช้ลำดับเดิม
  เครื่อง Windows ที่มี agent: network adapter ถูกปิดใช้งานใน Windows หลังได้รับคำสั่ง 10 วินาที ไม่มีการเปลี่ยน IP หรือการตั้งค่าใด
  และยังปิดอยู่หลังรีสตาร์ต ถ้าต้องการย้อนกลับให้เปิดใช้งานอีกครั้งที่หน้าจอของเครื่องเอง (เข้าผ่านเครือข่ายไม่ได้แล้ว)
  เครื่อง Linux ที่มี agent: การ์ดเครือข่ายถูกสั่งปิดหลังได้รับคำสั่ง 10 วินาที ไม่มีการแก้ไฟล์ตั้งค่า ถ้าเครื่องใช้ NetworkManager
  จะปิด networking ของ NetworkManager ด้วย ซึ่งยังปิดอยู่หลังรีสตาร์ต (ย้อนกลับด้วย `nmcli networking on`) ถ้าไม่ใช้ NetworkManager
  **การ์ดจะกลับมาทำงานเมื่อรีสตาร์ตเครื่อง** และบันทึกของงานจะแจ้งไว้ด้วยตัวพิมพ์ใหญ่
  **เครื่อง Linux ที่มี agent พักการเขียนต่อจนกว่าจะออกจากเครือข่ายได้** (ตัวเลือก "พักการเขียนต่อจนกว่าต้นทางจะออกจากเครือข่าย"
  ในหน้าต่าง cutover แสดงเมื่อติ๊ก "พักการเขียนระหว่างรอบสุดท้ายด้วย" และเลือกตัดเครือข่ายหรือปิดเครื่องต้นทาง ปิดเป็นค่าเริ่มต้น
  ค่าของงาน `pause_hold`) ถ้าไม่เปิด การพักจะจบเมื่อการคัดลอกรอบสุดท้ายถูกเก็บครบ และเครื่องยังทำงานอยู่บนเครือข่ายระหว่างที่
  VM ใหม่ปรับระบบและสลับดิสก์ และจนกว่าการ์ดจะ down (57 วินาทีบน lab: จากการเขียนฐานข้อมูล 118 รายการที่ยืนยันกับ client ภายนอก มี 59 รายการไม่อยู่บน VM ใหม่): สิ่งที่เครื่องได้รับในช่วงนั้นอยู่ที่ต้นทางเท่านั้น
  ถ้าเปิด การ์ดจะ down ภายใน 3 วินาทีหลังได้รับคำสั่ง ขณะที่ยังพักการเขียนอยู่ แล้วจึงเลิกพัก: ไม่มีการเขียนใดที่ต้นทางยืนยัน
  กับใครผ่านเครือข่ายหลังการคัดลอกรอบสุดท้ายแล้วหายไปจาก VM ใหม่ ราคาที่ต้องจ่าย: ทุกโปรแกรมที่เขียนข้อมูลต้องรอตั้งแต่เริ่ม
  รอบสุดท้ายจนการ์ด down (44 ถึง 47 วินาทีบน lab และนานขึ้นถ้าการปรับระบบใช้เวลานานขึ้น; บน lab เว็บเซิร์ฟเวอร์ไม่ตอบเลยในช่วงนั้นเพราะต้องเขียน access log ฐานข้อมูลหนึ่งยังตอบการอ่านได้ อีกตัวหนึ่งไม่ตอบ และ service ที่มี systemd watchdog 10 วินาทีถูก kill แล้วเริ่มใหม่ เครื่องที่เป็นสมาชิกของ cluster ควรถอดออกจาก cluster ก่อน ดู [changes.th.md](changes.th.md) หัวข้อ 1.3) และคำขอที่เข้ามาระหว่างนั้นจะค้างรอ
  ถูกเขียนลงต้นทางตอนท้าย และไม่ได้รับคำตอบ hcimig ลบตัวเองหลังการ์ด down แล้ว ซึ่ง manager มองไม่เห็น: รายการที่ลบอยู่ใน
  log ของเครื่องเอง ถ้าเครื่องติดต่อ manager ไม่ได้ 2 นาที หรือไม่ได้รับคำสั่ง 15 นาที เครื่องจะเลิกพักเองและบันทึกจะเตือน
  ถ้า manager สั่งรอบสุดท้ายซ้ำหลังจากนั้น จะคัดลอกใหม่ภายใต้การพักรอบใหม่ ไม่ใช้ผลของครั้งก่อน เมื่อเลือก "ปิดเครื่อง"
  การ์ดจะถูกคงไว้ที่ down ถึงตอนเครื่องดับเท่านั้น: ถ้าเปิดเครื่องต้นทางอีกครั้ง เครื่องจะกลับเข้าเครือข่าย รันบน lab แล้วเมื่อ
  (Rocky Linux 9.6 ที่ใช้ NetworkManager: cutover สามครั้ง แต่ละครั้งตรวจด้วย client ภายนอก ซึ่งคำขอที่ได้รับการ
  ยืนยันทุกรายการอยู่บน VM ใหม่) ดู [changes.th.md](changes.th.md) หัวข้อ 1.5
  ไม่มีตัวเลือกนี้สำหรับ VM บน Nutanix (ให้ถอดการ์ดใน Prism) และเครื่องที่บูตจาก boot image (เครื่องไม่ได้รันระบบของตัวเอง)
  รันใน lab แล้วสำหรับ VM บน SCP (link ของการ์ดใน guest Linux ที่เปิดอยู่ down ภายใน 9 ถึง 11 วินาทีหลังได้รับคำสั่ง
  และกลับมาหลัง cutover ที่ตั้งใจหยุดกลางทาง) และ VM บน Hyper-V (วันเดียวกัน guest Windows Server 2022: ออกจาก switch ประมาณหนึ่งวินาที
  หลังได้รับคำสั่ง ก่อน checkpoint ของรอบสุดท้าย ดูหมายเหตุเรื่อง Hyper-V ด้านบน) สำหรับ VM บน VMware และเครื่องที่มี agent
  ทดสอบกับระบบจำลองเท่านั้น
- **ปิดเครื่อง** เครื่องที่มี agent จะสั่งปิดตัวเอง
หลังได้รับคำสั่ง 10 วินาที (Linux ที่ไม่มี systemd หรือ systemd เก่าเกินไปสำหรับ timer 10 วินาที จะปิดหลัง 1 นาที), VM บน VMware ถูกสั่ง shut down ผ่าน VMware Tools และถ้าไม่ปิดภายใน
10 นาทีจะถูก power off, VM บน Hyper-V ถูกสั่ง shut down ผ่าน Hyper-V (`Stop-VM`: guest ปิดตัวเองผ่าน integration services), VM ที่อ่านผ่าน SCP ถูกสั่ง shut down ผ่าน SCP
**VM บน VMware, Hyper-V และ SCP ถูกปิดก่อนการคัดลอกรอบสุดท้าย** ไม่ใช่หลังจากนั้น: รอบสุดท้ายจึงอ่านดิสก์ของ VM ที่ปิดอยู่
และไม่มีสิ่งที่เขียนไว้ตกหล่น (ในลำดับอีกแบบ VM ยังทำงานต่ออีกราวหนึ่งนาทีหลังรอบสุดท้ายอ่านไปแล้ว)
ถ้า cutover ไม่เกิดขึ้น hcimig จะเปิด VM กลับมาและบันทึกของงานจะบอกไว้ ค่าของงาน `shutdown_order=after` (API) ใช้ลำดับเดิม
สำหรับ Hyper-V ลำดับนี้รันใน lab แล้ว (guest Windows Server 2022: ในลำดับอีกแบบ สิ่งที่ตัวเขียนทดสอบเขียนไว้สามรอบ
รวม 63 วินาที อยู่บน VM เดิมเท่านั้น) สำหรับ SCP รันใน lab แล้วในวันเดียวกัน (guest Rocky Linux 9: ปิดประมาณ 20 วินาทีหลังได้รับคำสั่ง
change tracking ของ SCP ยังตอบได้สำหรับ VM ที่ปิดอยู่ และ cutover ที่ตั้งใจหยุดกลางทางเปิด VM กลับมา) สำหรับ VMware ทดสอบกับระบบจำลองเท่านั้น ส่วน VM บน Nutanix ถูกสั่ง shut down ผ่าน Prism
และถ้ายังไม่ปิดภายใน 10 นาทีจะถูก power off (สร้างแล้ว แต่ยังไม่เคยทดสอบกับ Prism จริง)
บนปลายทาง HCI ระบบจะสลับ VM ใหม่ไปบูตจากดิสก์ของตัวเองก่อน แล้วจึงสั่งปิดเครื่องต้นทางหรือนำออกจากเครือข่ายเมื่อการสลับสำเร็จเท่านั้น
และเปิด VM ใหม่เมื่อทำเสร็จแล้ว: สำหรับ VM บน VMware, Hyper-V หรือ Nutanix จะเปิดทันทีที่แพลตฟอร์มต้นทางแจ้งว่า VM ปิดแล้ว
(รอไม่เกิน 90 วินาที ถ้าเกินนั้นบันทึกของงานจะบอกให้ตรวจเครื่องต้นทาง) สำหรับเครื่องที่มี agent จะเปิดเมื่อครบเวลาหน่วงที่ agent แจ้งไว้สำหรับการปิดเครื่อง
(10 วินาที agent จะแจ้งเมื่อถอน hcimig ออกจากเครื่องแล้ว และ manager รอคำแจ้งนี้ระหว่างที่การถอนยังทำงานอยู่ ไม่เกิน 5 นาที ส่วน agent รุ่นเก่ากว่านี้ใช้ 30 วินาทีบน Windows และ 1 นาทีบน Linux ซึ่ง manager จะรอตามนั้น) ถ้าการสลับล้มเหลว เครื่องต้นทางยังทำงานต่อ และ console จะแจ้งไว้
ถ้าปิดเครื่องต้นทางไม่สำเร็จ บันทึกของงานจะแจ้ง "THE SOURCE COULD NOT BE SHUT DOWN" ให้ปิดเครื่องต้นทางเอง
ถ้านำเครื่องต้นทางออกจากเครือข่ายไม่สำเร็จ บันทึกของงานจะแจ้ง "THE SOURCE COULD NOT BE TAKEN OFF THE NETWORK" ให้ถอดออกจากเครือข่ายเอง
agent ที่ติดตั้งก่อนมีตัวเลือกนี้จะไม่รู้จักคำสั่งปิดการ์ดและไม่แจ้งกลับ บันทึกของงานจะบอกให้ตรวจว่าเครื่องต้นทางออกจากเครือข่ายแล้ว

## 8. ตัวเลือกที่มีผลกับผลลัพธ์

| ตัวเลือก (ตามที่ console แสดง) | ค่าเริ่มต้น | ผลหลังการย้าย |
|---|---|---|
| พักการเขียนบนเครื่องต้นทางระหว่างคัดลอกรอบสุดท้าย (แนะนำ) | เลือก | Linux ที่มี agent: freeze filesystem ระหว่างรอบสุดท้าย VMware: snapshot แบบ quiesce ไม่มีสำหรับ Windows, Hyper-V, Nutanix, SCP หรือเครื่องที่เริ่มจาก image ของ hcimig: ตัวเลือกนี้ไม่แสดงให้เลือก คำขอผ่าน API หรือ command line จะไม่ถูกเก็บ และบันทึกกับรายงานบอกว่าไม่มีการพักการเขียน |
| บริการที่ให้หยุดก่อนคัดลอกรอบสุดท้าย (กล่อง cutover สำหรับเครื่อง Windows ที่มี agent; การตั้งค่างาน `stop_services`) | ไม่มี | บริการที่ระบุถูกหยุดบนต้นทางก่อนการคัดลอกรอบสุดท้าย ข้อมูลของบริการเหล่านั้นบน VM ใหม่จึงครบและปิดเรียบร้อย เหมือนหลังหยุดบริการตามปกติ บน VM ใหม่บริการจะเริ่มตามที่ Windows ตั้งไว้ บนเครื่องเดิมบริการยังหยุดอยู่ (หัวข้อ 7) |
| API หรือ `--set shadow_set=off` (เครื่อง Windows ที่มี agent) | เปิด | เปิด: ทุก volume ของการคัดลอกมาจากขณะเดียวกัน พร้อม VSS writer ของแอปพลิเคชัน (ฐานข้อมูลมาถึงในสภาพเดียวกับที่การสำรองของมันเองเก็บไว้) ปิด: shadow copy แยกทีละ volume ห่างกันเป็นวินาที ไม่มี writer: ข้อมูลที่แอปพลิเคชันเก็บไว้หลาย volume อาจไม่เข้ากัน |
| เปิด VM ใหม่หลัง Cutover | เลือก | ถ้าไม่เลือก: VM ถูกสลับไปบูตจากดิสก์แล้วปิดค้างไว้ และ manager จะไม่ติดตามเครื่องมือของ HCI |
| เครื่องต้นทางตอน Cutover | ปล่อยไว้ตามเดิม | ปล่อยไว้ตามเดิม: ไม่ทำอะไรกับเครื่องต้นทาง และต้องนำออกจากเครือข่ายหรือปิดเครื่องเองก่อนใช้งาน VM ใหม่ นำออกจากเครือข่าย: ปิดการ์ดเครือข่าย เครื่องยังทำงานต่อ ปิดเครื่อง ดูหัวข้อ 7 |
| ถอน agent ออกจากเครื่องต้นทางหลัง Cutover | เลือก | ถ้าไม่เลือก: agent อยู่บนต้นทางต่อ และสำเนาของ agent อยู่ใน VM ใหม่ต่อ |
| ให้ VM ใหม่ใช้ MAC address เดียวกับต้นทาง (ตัวเลือกขั้นสูง) | ไม่เลือก | บน HCI นั้น VM ใหม่ได้ MAC ของต้นทางตอน Cutover หลังถูกตั้งให้บูตจากดิสก์ของตัวเอง (ก่อนหน้านั้นใช้ MAC ที่ HCI สร้าง) รันใน lab แล้ว (VM Linux) ใช้กับต้นทางที่เป็น VM บน HCI ไม่ได้ |
| เปิด VM ใหม่จากดิสก์ VirtIO (ตัวเลือกขั้นสูง) | เลือก | ถ้าไม่เลือก: VM ใหม่ของเครื่องนี้ใช้ดิสก์ IDE ต่อหลัง Cutover (ช้ากว่า) ระบบ Windows ยังได้รับไดรเวอร์ VirtIO เหมือนเดิม |
| Settings: ติดตั้งเครื่องมือของ HCI (vmTools) ในระบบที่ย้ายมา | เปิด | หัวข้อ 5 |
| Settings: คืนค่า IP แบบ static ให้ Windows ที่ย้ายมา | เปิด | หัวข้อ 4.4 ถ้าปิด: บันทึกเขียน `RESULT network=off` และต้องพิมพ์ค่าเอง |
| Settings: ตรวจหาที่อยู่ของต้นทางก่อนเปิด VM ใหม่ (สำหรับเครื่องเดียว: `--address-check hold\|warn\|off`) | เปิด | ไม่มีผลกับ VM ใหม่ ถ้าเปิด: เมื่อที่อยู่ IPv4 ของต้นทางมีเครื่องตอบบนเครือข่ายของ VM ใหม่ cutover จะรอโดยยังไม่เปิด VM ใหม่ `warn`: บันทึกไว้แล้วเปิดอยู่ดี ถ้าปิด: ไม่ตรวจ |
| Settings: ให้ VMware บันทึกว่าพื้นที่ใดของดิสก์มีการเปลี่ยนแปลง | เปิด | changed-block tracking ยังเปิดอยู่บน VM ของ VMware |
| Settings: ไม่อ่านพื้นที่ของดิสก์ VMware ที่ VMware ระบุว่าไม่ได้ใช้ | ปิด | ถ้าเปิด: การคัดลอกครั้งแรกสั้นลง แต่ถ้ารายการของ VMware ผิด พื้นที่เหล่านั้นจะว่างเปล่าใน VM ใหม่ (มีการสุ่มอ่านเพื่อจับกรณีนี้) |
| Settings: จำนวนการคัดลอกพร้อมกันจาก host เดียว | อัตโนมัติ | ไม่มีผลกับ VM ใหม่ มีผลเฉพาะจำนวนเครื่องของ host เดียวกันที่คัดลอกพร้อมกัน |
| API หรือ `hcimig ctl create --set KEY=VALUE` เท่านั้น: `firmware=uefi` หรือ `firmware=bios` (เฉพาะต้นทางที่เป็นไฟล์ disk image: กำหนด firmware ของ VM ใหม่ เมื่อ partition table ของไฟล์บูตได้ทั้งสองแบบ), `disk_bus`, `nic_model`, `fix_linux=0`, `fix_windows=0`, `fix_names=0`, `fix_uefi=0`, `fix_linkdelay=0`, `fix_rebuild_ramdisk=1`, `fix_disks_online=0`, `guest_tools=off`, `restore_ip=off`, `drop_dead_shadow_storage=off`, `shutdown_order=after` | | เลือก disk bus หรือรุ่นการ์ดอื่น, ข้ามบางส่วนของการปรับระบบ, สร้าง ramdisk ใหม่เสมอ, ไม่ติดตั้งเครื่องมือสำหรับงานนี้, ไม่คืนค่า IP แบบ static สำหรับงานนี้, ไม่ลบไฟล์ store ของ shadow copy ของต้นทาง Windows ที่ไม่ได้อ่านตอนเปิดเครื่องครั้งแรก, ปิดต้นทางบน VMware หลัง cutover แทนที่จะปิดก่อนรอบสุดท้าย |
| ฟอร์มตั้งค่า ใต้ "ตัวเลือกเพิ่มเติม": "คงระบบที่คัดลอกมาไว้ตามเดิม" (ปลายทางทุกแบบ); API หรือ `--set adapt=off` | ปิด; เปิดเองเมื่อปลายทางรายงานว่าเป็นเครื่องจริงและไม่มีชุด RAID ใดถูกเปลี่ยนเป็นดิสก์ธรรมดา (`adapt=on` สั่งให้ปรับระบบอยู่ดี) | ไม่ทำสิ่งใดในหัวข้อ 2 ถึง 4 ของเอกสารนี้กับสำเนา: ไม่ใส่ไดรเวอร์ ไม่สร้าง ramdisk ไม่เปลี่ยนชื่ออุปกรณ์ ไม่ตั้งค่าเครือข่าย ไม่ติดตั้งเครื่องมือ ไม่เขียน boot entry ลบเฉพาะ agent ของ hcimig ออกจากสำเนา Software RAID ถูกคัดลอกตามเดิม ดู [hardware.th.md](hardware.th.md) |

## 9. รายการตรวจหลังเปิด VM ใหม่ครั้งแรก

hcimig ตรวจส่วนหนึ่งของรายการนี้เองหลังเปิดเครื่อง และบอกว่า "ย้ายแล้ว ตรวจแล้ว" "ยังไม่ได้ตรวจ" หรือ "ต้องมีคนดู"
ในหน้าของเครื่อง (docs/operations.th.md หัวข้อ 8.7a): VM ถูกสั่งเปิดแล้ว ระบบเริ่มทำงานแล้ว เครื่องตอบที่ที่อยู่ของมัน
การ์ดเครือข่ายได้ค่าที่ตั้งไว้ และสิ่งที่ทราบเกี่ยวกับดิสก์ข้อมูล hcimig ไม่เปลี่ยนอะไรจากสิ่งที่พบ และไม่ได้ตรวจแอปพลิเคชัน:
รายการด้านล่างยังเป็นของคุณ

1. ในหน้าของเครื่อง: สถานะบอกว่า VM ใหม่บูตจากดิสก์ของตัวเอง เป็น "VirtIO disk" หรือ "IDE disk" อ่านทุกบรรทัด WARN
   ของการปรับระบบ ("finished with N warning(s)")
2. เครื่องต้นทางปิดหรือตัดการเชื่อมต่อแล้ว (ห้ามอยู่บนเครือข่ายพร้อมกัน โดยเฉพาะเมื่อใช้ MAC เดียวกัน)
3. console ของ VM ใหม่บน HCI: ระบบขึ้นถึง login prompt หรือ lock screen
4. เครือข่าย: การ์ดมีชื่อตามที่คาด (Linux `ip addr`) และได้ IP ถูกต้อง Windows ที่ใช้ IP fixed: ถ้าหน้าของเครื่องแจ้ง
   "fixed IP settings: given back" ให้ตรวจด้วย `ipconfig /all` ว่า adapter ใหม่ได้ค่าแล้ว (ถ้าไม่ได้ อ่าน
   `%SystemRoot%\Temp\hcimig-net.log`) ถ้าแจ้ง "NOT given back" ให้พิมพ์ค่าที่บันทึกแสดงไว้
   ย้ายการ์ดไปเครือข่ายที่ถูกต้องใน HCI ถ้าต้นทางมีหลายเครือข่าย
5. การจอง IP ใน DHCP, กฎ firewall และ port security ของ switch ที่ใช้ MAC เดิม: แก้ให้เป็น MAC ใหม่ (เว้นแต่ใช้ MAC เดิม)
6. เครื่องมือของ HCI: หน้าของเครื่องแจ้ง "guest tools: running" ถ้าแจ้ง "NOT running" ให้ทำตามหัวข้อ 5.4
7. Windows: อ่านแถว "Old platform tools" ในหน้าของเครื่อง (หัวข้อ 5.5): hcimig ถอน VMware Tools ตอนเปิดเครื่องครั้งแรก
   ถอนเองเฉพาะที่แถวนั้นบอกว่าเหลือให้คุณทำ ตรวจ activation และดูว่ามีการขอตรวจดิสก์หรือไม่
   ถ้ามี ให้ปล่อยให้ตรวจและจดไว้ Windows อาจแสดง "You must restart your computer to apply these changes"
   กับผู้ที่เข้าสู่ระบบคนแรก (พบบน Windows 7: มีการติดตั้ง driver ของฮาร์ดแวร์ใหม่) ให้รีสตาร์ตเมื่อสะดวก
   restore point และ "previous versions" ของต้นทางไม่ตามไปด้วย (พื้นที่เก็บของมันไม่ถูกคัดลอก และ Windows
   จะทิ้ง shadow copy ของ volume ที่ถูกคัดลอกตอนเปิดครั้งแรก) ต้นทางยังเก็บของตัวเองไว้ และ Windows จะสร้างใหม่เอง
   event ที่เห็นตอนเปิดครั้งแรกซึ่งไม่ต้องทำอะไรในส่วนของ hcimig: Service Control Manager 7009 ของ `hcimig-vmtools`
   (หัวข้อ 5.2) พบหนึ่งครั้งบน Windows Server 2022 ที่มาจาก Hyper-V (lab) และยังอธิบายไม่ได้: VSS 22 และ
   12292 "Error creating the Shadow Copy Provider COM class with CLSID {3e02620c-e180-44f3-b154-2473646e4c…}"
   (มี shadow copy provider อยู่ในรายการแต่โปรแกรมของมันไม่ได้ลงทะเบียน) hcimig ไม่เพิ่ม ลบ หรือแก้ shadow copy
   provider และยังไม่รู้ว่า provider นี้เป็นของซอฟต์แวร์ใด วิธีดู: `vssadmin list providers`,
   `reg query "HKLM\SYSTEM\CurrentControlSet\Services\VSS\Providers" /s` และทำแบบเดียวกันที่ต้นทาง ถ้าเป็นของ
   เครื่องมือของแพลตฟอร์มเดิม การถอนเครื่องมือนั้น (ตามข้างบน) จะลบมันไปด้วย ถ้าไม่ใช่ ให้ถามผู้ผลิตที่ชื่ออยู่ใน
   key ของ provider ก่อนลบ
8. Linux: hcimig ถอน open-vm-tools ให้แล้ว (หัวข้อ 5.5; แถว "Old platform tools" บอกผล) ถอน daemon ของ Hyper-V เองถ้าต้องการ
9. แอปพลิเคชัน: เปิดและทดสอบ ตรวจไลเซนส์ที่ผูกกับฮาร์ดแวร์หรือ MAC ตรวจเวลาและ NTP
10. พื้นที่ดิสก์: ขยาย partition ถ้าดิสก์ใหม่ใหญ่ขึ้นและต้องการใช้
11. เก็บกวาด: ส่วน "เก็บกวาด" ในหน้าของเครื่องต้องแสดงว่า agent ถูกถอนจากต้นทาง และสำเนาถูกลบจาก VM ใหม่แล้ว
    Windows: `%SystemRoot%\Temp\hcimig-vmtools` ถูกลบเองหลังติดตั้งเครื่องมือสำเร็จ ถ้ายังอยู่และเครื่องมือทำงานแล้ว ให้ลบเอง
    เมื่อ VM ทำงานได้ดีแล้ว ลบ `Windows\System32\config\SYSTEM.hcimig-bak`
12. เมื่อพอใจแล้วเท่านั้น: ลบเครื่องต้นทาง และถ้า VM บน VMware ยังเก็บไว้ ให้ปิด changed-block tracking
13. Domain controller, SQL Server หรือ Exchange: ตรวจตามหัวข้อ 13 (การ replicate และ recovery ของฐานข้อมูลเอง)
    ก่อนให้ผู้ใช้กลับเข้ามา

## 10. พิสูจน์บนระบบจริงแล้ว หรือสร้างแล้วแต่ยังไม่ได้พิสูจน์

บันทึกเต็มคือตารางสถานะใน [reference.md](reference.md#status--read-this-first) ส่วนนี้เฉพาะเรื่องของ VM ใหม่ "รันใน lab"
หมายถึง lab ทดสอบของโครงการ (VMware ESXi 6.5 / vCenter 6.7, Hyper-V host หนึ่งเครื่องบน Windows Server 2022, Sangfor HCI 6.12, SCP 6.12)

**รันบนระบบจริงแล้ว**

- Linux: Ubuntu 16.04 ถึง 26.04 (รุ่น LTS), Red Hat Enterprise Linux 9.4, Oracle Linux 9.4, Debian 12 (BIOS และ UEFI), Rocky Linux 9.6 (UEFI, LVM, SELinux แบบ enforcing), AlmaLinux 9.9,
  Fedora 45 และ openSUSE Leap 16.0 บน Btrfs, CentOS 6.6 (ไม่มี systemd, md RAID), CentOS 3.9, 4.8 และ 5.4: คัดลอก ปรับระบบ
  และบูตบน HCI ได้ ramdisk ถูกเก็บไว้เมื่อมีไดรเวอร์อยู่แล้ว ชื่อเครือข่ายคงเดิม เครื่องมือของ HCI ติดตั้งเอง (systemd และ `rc.local`)
- Windows: Server 2016/2022 จาก VMware, Server 2016, 2019 (UEFI), 2022 และ 2025, Windows 7 SP1, 10 และ 11 ผ่าน agent, Server 2022 จาก Hyper-V
  (generation 1 และ 2) และจาก Nutanix, Server 2003 R2 และ 2012 R2 ที่ส่งเป็นไฟล์ image: บูตจากดิสก์ VirtIO (ใส่ไดรเวอร์จาก image
  เครื่องมือของ HCI) เครื่องมือของ HCI ติดตั้งเอง ค่า IP แบบ static, IPv6 DNS, WINS และ DNS suffix ได้คืนตอนเปิดครั้งแรก
- VM แบบ UEFI บน HCI (ยังเป็น UEFI หลัง cutover), ใช้ MAC address ของต้นทาง (VM Linux), ดิสก์มากกว่าสามลูกบนดิสก์ VirtIO,
  virtual TPM 2.0 บน VM ใหม่เมื่อค่าของเครื่องสั่ง
- Domain controller และ SQL Server (Windows Server 2022, SQL Server Express) แบบ agent และแบบอ่านผ่าน Hyper-V, BitLocker
  (หัวข้อ 11), md RAID และ dynamic disk ของ Windows ที่ทำเป็นดิสก์ธรรมดา (หัวข้อ 12)
- การถอนเครื่องมือของแพลตฟอร์มเดิม (หัวข้อ 5.5): open-vm-tools บน Red Hat Enterprise Linux 9.4 และ Ubuntu 20.04, 22.04
  และ 26.04 (คงไว้บน Ubuntu 16.04 และ 18.04 เพราะ package server ของระบบต้องใช้), VMware Tools บน CentOS 7
  (ติดตั้งแบบ tar) และ VMware Tools 11.1.1 บน Windows Server 2016 ตอนเปิดเครื่องครั้งแรก
- HCI ยอมรับ VirtIO สำหรับ guest type แบบ Windows ผ่าน API โดยไม่มี vmTools ใน guest

**สร้างแล้ว ทดสอบในเครื่อง ยังไม่ได้พิสูจน์**

- ตระกูล Linux ที่ไม่ได้ระบุข้างบน (SUSE 11 ลงไป, Arch, Alpine), การ์ดหลายใบกับ `ifcfg`,
  NetworkManager, ifupdown หรือ networkd, ชื่อแบบ `by-id`/`by-path`
- Windows Server 2012, Windows 8 / 8.1, Windows XP และเครื่องมือบนระบบเหล่านี้
- `netkvm` ที่ใส่จาก image เครื่องมือและติดตั้งตอนเปิดครั้งแรก เมื่อดูแยกเรื่องเดียว (หัวข้อ 4.2)
- การแจ้ง "NOT running" หลัง 20 นาที (ยังไม่เคยเห็น)
- เส้นทาง HCI เป็นต้นทาง (VM ที่ปิดอยู่, HCI อย่างเดียว)
- CD เครื่องมือของ HCI ยังต่ออยู่กับ VM ใหม่หลัง cutover หรือไม่
- VM ใหม่ที่ได้ TPM เพราะต้นทางมี TPM (การอ่าน TPM ของต้นทางรันบน Hyper-V เท่านั้น)
- Exchange, node ของ cluster และฐานข้อมูลบน Linux (หัวข้อ 13): พบจาก registry hive และ file system จำลองเท่านั้น

## 11. ดิสก์ที่เข้ารหัส (BitLocker, LUKS)

แถวของ BitLocker บน system volume ของ Windows เห็นผลแล้วจากการลองบน lab (Windows Server, HCI 6.12 อย่างละหนึ่งครั้ง)
ทั้งผ่าน agent ใน Windows ผ่านแพลตฟอร์มแบบเปิดการป้องกัน และผ่านแพลตฟอร์มแบบ suspend การป้องกันไว้ แถวอื่นเป็นสิ่งที่โค้ดทำ

Volume ที่เข้ารหัสบนดิสก์จะถูกคัดลอกไปตามที่เป็นอยู่ คือยังเข้ารหัสอยู่ ยกเว้นเมื่อคัดลอกผ่าน agent ใน Windows (แถวที่สอง)
การปรับระบบตอน Cutover อ่านข้างใน volume ที่เข้ารหัสไม่ได้
ระบบรู้จัก volume แบบ BitLocker และ LUKS จาก byte แรก ๆ และบันทึกของงานจะระบุชื่อแต่ละ volume
(ขั้นตอน `detect` ข้อมูล `encrypted` และคำเตือน) volume BitLocker ที่ suspend การป้องกันไว้ (Windows 7 / Server 2008 R2 ขึ้นไป)
แยกออกได้ เพราะ metadata ของมันเก็บกุญแจไว้แบบไม่ป้องกัน (key protector ชนิด "clear key") และบันทึกจะเรียกว่า "BitLocker suspended"
volume นั้นยังอยู่ในรูปแบบ BitLocker จึงไม่ถูกปรับเช่นกัน

| กรณี | เกิดอะไรตอน Cutover | หลังเปิดครั้งแรกบน HCI | สิ่งที่ต้องทำ |
|---|---|---|---|
| **System volume ของ Windows (C:) เปิด BitLocker** การป้องกันเปิดอยู่ อ่านผ่านแพลตฟอร์ม (VMware, Hyper-V, Nutanix, HCI) หรือด้วย boot image | ไม่มีการปรับระบบเลย ไม่มีไดรเวอร์ดิสก์ VirtIO ไม่เปิดไดรเวอร์ storage ใน registry ไม่มีเครื่องมือของ HCI และไม่ลบสำเนาของ agent ดิสก์ยังเป็น IDE (เห็นจากการลองบน lab: ดิสก์ IDE การ์ด e1000) แต่ Cutover ยังทำจนจบและ VM ถูกเปิด | Windows จะถาม recovery key 48 หลัก ถ้ากุญแจเก็บไว้ใน TPM (VM ใหม่ไม่มี TPM ตัวนั้น) เห็นจากการลองบน lab: ขึ้นหน้าจอ recovery แม้ VM ใหม่จะมี TPM 2.0 ของ HCI (TPM ใหม่ที่ว่างเปล่า) Windows รุ่นเก่า (2008 R2, 7) อาจหยุดที่ "INACCESSIBLE_BOOT_DEVICE" ด้วย เพราะไม่มีอะไรเปิดไดรเวอร์ IDE ให้ | เป็นเรื่องที่คาดไว้แล้ว เตรียม recovery key ไว้สำหรับการเปิดเครื่องครั้งแรกบน HCI แล้วพิมพ์ใส่ตอนนั้น hcimig ไม่ได้ขอให้ปิด BitLocker ก่อน ทางเลือก (ไม่ใช่เงื่อนไข): ถ้าไม่ต้องการให้ถาม ให้ suspend BitLocker บนต้นทางก่อนรอบสุดท้าย (แถวถัดไป) ถ้าต้องการระบบที่ถูกปรับแล้ว ให้ย้ายผ่าน agent ใน Windows (แถวถัดจากนั้น) |
| **System volume ของ Windows (C:) เปิด BitLocker แต่ suspend การป้องกันไว้** บนต้นทางก่อนรอบสุดท้าย (`Suspend-BitLocker -MountPoint C: -RebootCount 0` ส่วน data volume แต่ละตัวใช้ `Suspend-BitLocker -MountPoint D:` เฉยๆ เพราะ Windows ไม่รับ `-RebootCount` กับ data volume) อ่านผ่านแพลตฟอร์มหรือด้วย boot image | เหมือนแถวบน: ไม่มีการปรับระบบ ดิสก์ยังเป็น IDE ผลตรวจก่อนเริ่ม (สำหรับการอ่านผ่านแพลตฟอร์ม ตั้งแต่การคัดลอกครั้งแรก) และบันทึกจะบอกว่า "BitLocker suspended" | เห็นจากการลองบน lab (VM ใหม่ไม่ได้ปรับ เปิด TPM 2.0): Windows เปิดได้โดยไม่ถามกุญแจ | สั่ง `Resume-BitLocker` สำหรับ C: และ data volume บน VM ใหม่ เห็นจากการลองบน lab: คำสั่งผ่าน (Windows ผูกกุญแจใหม่กับ TPM 2.0 ของ VM ใหม่) และรีสตาร์ตแล้วขึ้นมาเองโดยเปิดการป้องกันอยู่ ถ้า VM ใหม่ไม่มี TPM จะสร้าง TPM protector ไม่ได้ |
| **Windows ที่ใช้ agent** และ volume เปิด BitLocker (system หรือ data) | agent อ่าน volume NTFS ผ่าน shadow copy ซึ่ง Windows ส่งให้แบบถอดรหัสแล้ว สำเนาบน HCI จึงไม่เข้ารหัส และ Windows ถูกปรับตามปกติ เมื่อจบ Cutover บันทึกของงานจะบอกว่า volume ใดไม่ได้เข้ารหัส และรายงานการย้าย ("สิ่งที่ต้องทำ") กับส่วน Clean up ของเครื่องก็บอกด้วย | Windows เปิดได้โดยไม่ถาม recovery key ส่วน volume เป็นแบบธรรมดา ไม่เข้ารหัส | เปิด BitLocker อีกครั้งใน VM ใหม่ ถ้าจะใช้ TPM protector ต้องให้ VM ใหม่มี TPM ด้วยค่าตั้งของเครื่อง "TPM 2.0 บน VM ใหม่" (ด้านล่าง) เห็นจากการลองบน lab: เมื่อเปิด TPM 2.0 ของ VM ใหม่ `Enable-BitLocker -TpmProtector` ผ่าน และรีสตาร์ตแล้วขึ้นมาเองโดยเปิดการป้องกันอยู่ |
| **BitLocker เฉพาะ data volume** โดย C: ไม่เข้ารหัส อ่านผ่านแพลตฟอร์มหรือด้วย boot image | Windows ถูกปรับตามปกติ บันทึกของงานระบุชื่อ data volume | ปลดล็อก volume ด้วยวิธีเดิมเหมือนต้นทาง (รหัสผ่านหรือ recovery key) | เตรียมรหัสผ่านหรือ recovery key ไว้ |
| **Linux ที่ root อยู่ใน LUKS** | ข้างในไม่ถูกปรับเลย ไม่ตรวจ ramdisk ไม่แก้ชื่อการ์ดเครือข่าย ไม่มีเครื่องมือของ HCI ดิสก์ยังเป็น IDE | ระบบถาม passphrase เหมือนเดิม ถ้า ramdisk ไม่มีไดรเวอร์ของดิสก์ใหม่ ระบบจะหา root ไม่เจอ | ก่อนย้าย ทำ ramdisk ให้เป็นแบบทั่วไปบนต้นทาง (dracut: `hostonly="no"` ส่วน Debian/Ubuntu: `MODULES=most`) แล้วสร้างใหม่ หลังเปิดครั้งแรกแก้ชื่อการ์ดเครือข่ายและติดตั้งเครื่องมือของ HCI เอง |
| **LUKS เฉพาะ data volume** | ระบบถูกปรับตามปกติ บันทึกของงานระบุชื่อ volume | เปิดด้วยวิธีเดิมเหมือนต้นทาง | ไม่ต้องทำอะไร |

**TPM ของ VM ใหม่** Sangfor HCI และ SCP ให้ VM มี virtual TPM 2.0 ได้ (ใน HCI คือ "Enable TPM 2.0")
VM ใหม่จะได้ TPM เมื่อต้นทางมี TPM (ต้นทางที่เป็น TPM 1.2 จะได้ 2.0 เพราะ HCI และ SCP มีแบบเดียว)
ค่าตั้งของเครื่อง "TPM 2.0 บน VM ใหม่" (ตามต้นทาง เปิด ปิด) เลือกเป็นอย่างอื่นได้ ที่ตัวเลือกขั้นสูงตอนตั้งค่าเครื่อง
หรือในค่าตั้งของเครื่องจนกว่าจะสร้าง VM ใหม่ (job param `tpm`) ต้นทางที่บอกได้ว่ามี TPM หรือไม่: Hyper-V (generation 2)
VMware, Nutanix (AOS ที่รายงานค่านี้), VM บน HCI, agent ใน Windows (8 / Server 2012 ขึ้นไป) หรือ Linux และ boot image
บนเครื่อง physical ส่วน VM ที่อ่านจาก SCP ดูจาก `advance_param.tpm` ในข้อมูลของ VM (1 หรือ 0 และรับ `tpm_enabled` ในส่วนเดียวกันเป็นชื่อที่สอง)
ว่าเปิดหรือปิด ถ้าข้อมูลไม่มีช่องนี้จะถือว่าไม่รู้ และ VM ใหม่จะไม่มี TPM เว้นแต่ตั้งค่าเป็นเปิด การอ่านแบบนี้ในฐานะต้นทางยังไม่เคยลองกับ SCP จริง
พบบน SCP 6.12: VM ที่สร้างผ่าน SCP พร้อม TPM อ่านกลับมาได้ `advance_param.tpm` เป็น 1 และการสลับไปบูตจากดิสก์ของตัวเองยังคง TPM ไว้
(hcimig ไม่ส่งช่อง TPM ในการแก้ไขนั้น ถ้าข้อมูลที่อ่านกลับมาบอกว่า TPM หายไป บันทึกจะแจ้ง)
รันใน lab แล้วกับค่าของเครื่องที่ตั้งเป็นเปิด: บน HCI VM ใหม่ถูกสร้างพร้อม TPM 2.0 (config ของ HCI แสดงว่าเปิด) และผ่าน SCP 6.12
ข้อมูลของ VM ใน SCP แสดงว่าเปิด การอ่านว่าต้นทางมี TPM หรือไม่รันแล้วบน Hyper-V เท่านั้น ส่วน VM ใหม่ที่ได้ TPM เพราะต้นทางมี TPM
ยังไม่ได้รันตั้งแต่ต้นจนจบ

เป็น TPM ใหม่ที่ว่างเปล่า กุญแจที่อยู่ใน TPM ของต้นทางไม่ย้ายตามมา ถ้าคัดลอกผ่าน agent ใน Windows volume จะมาถึงแบบถอดรหัสแล้ว
ให้เปิด BitLocker อีกครั้งใน VM ใหม่โดยใช้ TPM นี้ ถ้าอ่านผ่านแพลตฟอร์ม system volume ที่เปิด BitLocker จะมาถึงแบบยังเข้ารหัส
และ Windows จะถาม recovery key ตอนเปิดเครื่องครั้งแรก ไม่ว่าจะมี TPM นี้หรือไม่ (เห็นจากการลองบน lab) ให้เตรียมไว้ การ suspend BitLocker บนต้นทางก่อนรอบสุดท้าย
(`Suspend-BitLocker -MountPoint C: -RebootCount 0` ส่วน data volume ใช้ `Suspend-BitLocker -MountPoint D:` เฉยๆ ซึ่งจะ suspend อยู่จนกว่าจะ resume) แล้วไป resume บน VM ใหม่ (`Resume-BitLocker -MountPoint C:`)
เห็นผลแล้วจากการลองบน lab (หนึ่งครั้ง Windows Server, HCI 6.12): VM ใหม่เปิดได้โดยไม่ถามกุญแจ และ `Resume-BitLocker` ผูกกุญแจใหม่กับ TPM นี้
การ suspend ไม่ได้ทำให้ hcimig ปรับ system volume ที่อ่านผ่านแพลตฟอร์มได้ (แถวแรกข้างบน) เพราะ volume ยังอยู่ในรูปแบบ BitLocker
Windows 11 และ Credential Guard ต้องมี TPM ส่วนสิ่งอื่นที่ต้นทางเก็บไว้ใน TPM (PIN ของ Windows Hello, virtual smart card)
ต้องตั้งใหม่บน VM ใหม่

คำเตือนนี้แจ้งสองครั้ง คือในผลตรวจก่อนเริ่มบนหน้าของเครื่อง และอีกครั้งในบันทึกของงานตอน Cutover ผลตรวจก่อนเริ่มบอกเมื่อใดขึ้นกับเส้นทาง:
เครื่องที่มี agent (Windows หรือ Linux) หรือเครื่องบน boot image บอกทันทีที่เพิ่มเครื่อง (อ่าน byte แรกของแต่ละ partition ตอนนั้น)
VM ที่อ่านผ่านแพลตฟอร์ม (VMware, Hyper-V, Nutanix, SCP) บอกเมื่อการคัดลอกครั้งแรกเริ่ม เพราะตัวอ่านเปิดดิสก์ตอนนั้นเท่านั้น:
รายงานความคืบหน้าครั้งแรกของการคัดลอกนำผลไปที่ manager และผลตรวจก่อนเริ่มได้บรรทัดนั้นในตอนนั้น
ถ้าภายหลังเปลี่ยน (suspend แล้ว resume) จะบอกอีกครั้งเมื่อการคัดลอกหรือการดูพบ ส่วนคำเดิมที่พบซ้ำจะไม่บอกซ้ำ รายงานการย้ายก็บอก volume ที่เข้ารหัสด้วย ("เข้ารหัสบนต้นทาง")

เมื่อปรับระบบไม่ได้เลย เครื่องจะไม่แสดงเป็น "ย้ายเสร็จแล้ว" เฉย ๆ: หน้าของเครื่องจะบอกว่า "คัดลอกไป HCI แล้ว แต่ยังไม่ได้ปรับระบบ" พร้อมสิ่งที่ต้องทำ รายการเครื่องจะแสดง "อยู่บน HCI ยังไม่ได้ปรับระบบ" และรายงานการย้ายจะใส่ไว้เป็นข้อแรกของ "สิ่งที่ยังต้องทำ" กรณีที่ไม่พบระบบ Linux หรือ Windows บนดิสก์ที่คัดลอกมาก็แสดงแบบเดียวกัน

## 12. Software RAID และตัวจัดการ volume (md, LVM, dynamic disk, Storage Spaces)

ในหัวข้อนี้มีเพียง LVM ที่รันบนระบบจริงแล้ว (หัวข้อ 10) ส่วนที่เหลือคือสิ่งที่โค้ดทำ กำลังทดสอบใน lab
และหัวข้อนี้จะบอกผลที่พบ

hcimig คัดลอกทั้งดิสก์ทีละไบต์ ใต้ตัวจัดการ volume ทุกชนิด md RAID ของ Linux, volume group ของ LVM,
dynamic disk ของ Windows หรือ pool ของ Storage Spaces จะไปถึง VM ใหม่เป็นไบต์เดิมบนจำนวนดิสก์เท่าเดิม
และตัวจัดการ volume ของระบบเองจะประกอบขึ้นมาเหมือนบนต้นทาง **ดิสก์ทุกลูกที่เป็นสมาชิกของชุดนั้นต้องอยู่ใน
การย้าย** Hardware RAID ไม่ใช่กรณีนี้: ระบบเห็นดิสก์ลูกเดียว และคัดลอกดิสก์ลูกนั้น

**ค่าเริ่มต้นสำหรับชุด md RAID ของ Linux ที่ agent อ่านต่างออกไป (รันใน lab กับ CentOS 6.6 และ Rocky 9.6: ชุดข้อมูลบน RAID 1 และ RAID 5 มี LVM และมี partition table):**
ชุดนั้นไปถึงเป็นดิสก์ธรรมดาหนึ่งลูกที่มีข้อมูลเดิม และไม่คัดลอกสมาชิกของชุด เพราะ storage ของ HCI เก็บสำเนาอยู่แล้ว
ฟอร์มตั้งค่าแสดงตัวเลือกนี้ ("เปลี่ยน software RAID เป็นดิสก์ธรรมดา") เฉพาะเครื่องที่มีชุดแบบนี้ โดยติ๊กไว้
พร้อมบอกว่าแต่ละชุดกลายเป็นอะไร เอาเครื่องหมายออกเพื่อคัดลอกชุดตามที่อธิบายในส่วนที่เหลือของหัวข้อนี้
ชุดที่ระบบใช้เริ่มทำงาน (`/`, `/boot`), dynamic volume ของ Windows และต้นทางทุกแบบที่ไม่ได้อ่านด้วย agent ใน Linux
ที่กำลังทำงาน ยังคัดลอกตามเดิม บน VM ใหม่ file system หรือ LVM volume ของชุดนั้นอยู่บนดิสก์โดยตรง:
รายการใน `fstab` ที่ใช้ `/dev/mdN` หรือชื่อของชุด (`/dev/md/NAME`) กลายเป็น `UUID=` บรรทัด `ARRAY` ของชุดใน `mdadm.conf` ถูกทำเป็น comment
และ `cat /proc/mdstat` ไม่แสดงชุดนั้นอีก การคัดลอกครั้งถัดไปอ่านเฉพาะส่วนที่ถูกเขียนลงชุดตั้งแต่ครั้งก่อน
(kernel 3.10 ขึ้นไป; บน kernel เก่ากว่า ทุกครั้งจะเทียบทั้งดิสก์ จึงควรวางแผนช่วง cutover ตามขนาดของมัน) รายละเอียดว่าอ่านและเปลี่ยนอะไร: `docs/changes.th.md` หัวข้อ 1.3a

| อ่านต้นทางด้วย | Linux md RAID / LVM | Windows dynamic disk (spanned, striped, mirrored, RAID-5), Storage Spaces |
|---|---|---|
| **Agentless** (VMware, Hyper-V, HCI/SCP, Nutanix): snapshot ของดิสก์ทั้งหมดของ VM | ทุกดิสก์อยู่ ณ เวลาเดียวกัน: สอดคล้องกันไม่ว่าข้างในเป็นอะไร | เหมือนกัน |
| **Source boot image** (ปิดเครื่อง) | ไม่มีอะไรเขียน: สอดคล้องกัน | เหมือนกัน |
| **Agent ใน Linux ที่กำลังทำงาน** | pre-check บอกชื่อ md RAID ทุกชุด พร้อมระดับ สมาชิก และดิสก์ที่สมาชิกอยู่ และบอกเมื่อชุดใด degraded หรือไม่ได้เริ่มทำงานบนต้นทางในตอนนี้ การคัดลอกที่ไม่รวมดิสก์ลูกใดลูกหนึ่งของชุดจะเตือนทุกครั้ง (รันใน lab กับ CentOS 6.6 แล้ว) file system ถูก freeze ระหว่างการคัดลอกตอน cutover รวมถึงที่อยู่บน md และ LVM บน kernel 3.10 ขึ้นไป การเขียนถูกบันทึกต่อดิสก์จริง จึงเห็นการเขียนของ md และ LVM เองด้วย **บน kernel ที่เก่ากว่า (Red Hat / CentOS 6 และก่อนหน้า) ไม่มีบันทึกการเขียน**: ทุกการคัดลอกจะเทียบทั้งดิสก์ และการคัดลอกตอน cutover ทำเช่นนั้นขณะ file system ถูก freeze การเขียนจึงหยุดนานเท่าเวลาที่ใช้เทียบ (แล็บ CentOS 6.6 มี md สามชุดบน 32 GiB: 76 วินาที) ให้วางช่วง cutover ตามเวลาที่การคัดลอกหนึ่งรอบใช้ หรือใช้ boot image ตอนปิดเครื่อง พิสูจน์บนแล็บแล้ว (CentOS 6.6: RAID 1 มี bitmap, RAID 5 ใต้ LVM, RAID 1 metadata 0.90 ขณะมีการเขียน): บน VM ใหม่ทุกชุดครบโดยไม่ resync การ check พบว่าทั้งสองฝั่งและ parity ตรงกัน และไม่มีไฟล์เสียหาย | ไม่เกี่ยว |
| **Agent ใน Windows ที่กำลังทำงาน** | ไม่เกี่ยว | NTFS volume ทุกตัวอ่านจาก shadow copy ของมัน และ shadow copy ของทุก volume ในการคัดลอกหนึ่งครั้งเป็นชุดเดียวที่สร้างในขณะเดียวกัน พร้อม writer ของแอปพลิเคชัน (รันใน lab แล้ว ถ้า Windows สร้างชุดไม่ได้ แต่ละ volume จะมี shadow copy ของขณะของตัวเอง ห่างกันเป็นวินาที และบันทึกจะเตือน) สำหรับ volume ที่ประกอบจากหลายชิ้น (extended, spanned, mirrored, striped) agent จะถาม Windows ว่าไบต์ของแต่ละชิ้นอยู่ตรงไหนใน volume ตรวจหลายร้อยตำแหน่งต่อชิ้นกับกฎที่พบ แล้วเทียบข้อมูลบนดิสก์กับ shadow copy ตามตำแหน่งนั้น ผ่านแล้วจึงอ่านทุกชิ้นจาก shadow copy (ทั้งสองฝั่งของ mirror ได้ข้อมูลเดียวกัน) พื้นที่ว่าง page file และ shadow copy storage ของ volume แบบนี้จัดการเหมือน volume อื่น: ไม่อ่าน และเป็นศูนย์บน VM ใหม่ **volume แบบ RAID-5 และ volume ใดที่การตรวจข้อใดข้อหนึ่งไม่ผ่าน จะถูกอ่านขณะ Windows ทำงาน**: pre-check และทุกการคัดลอกบอกเรื่องนี้ พร้อมชื่อ volume ดิสก์ และเหตุผล การเขียนยังถูกบันทึกเหมือนส่วนอื่น การคัดลอกจึงยังลู่เข้า แต่สำเนาตอน cutover ของ volume นั้นไม่ได้มาจากเวลาเดียวกัน: ให้หยุดสิ่งที่เขียนลง volume นั้นก่อน cutover หรือใช้ boot image หรือต้นทางแบบ agentless **รันใน lab แล้ว (Windows Server 2022 มีตัวเขียนสามตัวทำงานบนทุก volume):** volume แบบ mirrored, spanned, striped และ extended มาถึงจากเวลาเดียวกัน: `chkdsk` ไม่พบปัญหาในทุก volume ไฟล์คงที่มี SHA-256 ตรงกัน ไฟล์ตัวนับของแต่ละ volume จบที่เลขเดียวกันและไม่มีบรรทัดขาด สองฝั่งของ mirror ตรงกันทุกไบต์ และ Windows ประกอบทุก volume เองตอนเปิดครั้งแรก ส่วน volume แบบ RAID-5 ซึ่งถูกอ่านขณะ Windows ทำงานตามที่ pre-check บอกไว้ มาถึงแบบเสียหาย (index ผิด และไฟล์หนึ่งปนกันจากการเขียนสามรอบ): คำเตือนนั้นเป็นจริงตามตัวอักษร พื้นที่ว่างของ volume เหล่านี้ไม่ได้อ่านจาก shadow copy (ที่นั่นมันเปลี่ยนไประหว่าง shadow copy หนึ่งกับอันถัดไปทั้งที่ไม่มีการเขียน ทดสอบกับ layout จำลอง) **system volume แบบ mirror** (C: mirror ไปยัง dynamic disk ลูกที่สอง): คัดลอก ปรับระบบผ่าน mirror และ Windows เปิดเองบน VM ใหม่ โดย `chkdsk C:` ไม่พบปัญหา Windows resync mirror ตอนเปิดครั้งแรกนั้น การทดสอบตัวเองของบันทึกการเขียนจะถาม Windows ว่าไฟล์ของมันอยู่ตรงไหนบนดิสก์ จึงใช้ได้เมื่อไฟล์นั้นอยู่บน volume แบบ mirror (สร้างแล้ว ยังไม่ได้รันใน lab) |

**การปรับระบบตอน cutover** สำหรับ Linux จะประกอบ md และ LVM ก่อนหาระบบ (`mdadm --assemble --scan`,
`vgchange -ay`) แก้ระบบผ่าน device ของ md หรือ LVM ทั้งสองฝั่งของ mirror จึงได้การแก้เดียวกัน แล้วหยุดชุดเหล่านั้น
ก่อน VM ใหม่เริ่ม record มีหนึ่งบรรทัดต่อชุด md (ระดับ สมาชิกที่พบ สถานะ) ชุดที่ขึ้นมาโดยขาดสมาชิก หรือเริ่มไม่ได้
จะเป็นคำเตือน: แปลว่ามีดิสก์ของต้นทางที่ไม่อยู่ในการย้าย ramdisk ที่ต้องสร้างใหม่จะสร้างด้วยเครื่องมือของระบบเอง ซึ่งรวมขั้นตอน md และ LVM ไว้แล้ว
(แต่ดูแถว CentOS 4 ในหัวข้อ 3) **สำหรับ Windows** การปรับระบบจะประกอบ volume ของ dynamic disk
แบบเดียวกับที่ Windows ทำ (libldm อยู่ในหน่วยความจำของ boot image เท่านั้น) แล้วทำงานบน volume เหล่านั้น: system volume
ของ Windows ที่เป็น *software mirror* (C: mirror บน dynamic disk สองลูก) จะถูกแก้ผ่าน mirror ทั้งสองฝั่งจึงได้ไดรเวอร์และ
การแก้ registry เหมือนกัน ส่วนแต่ละฝั่งซึ่ง kernel แสดงเป็น partition จะถูกข้าม ถ้าประกอบ mirror ไม่ได้ record จะบอกพร้อมคำเตือน
และจะแก้ทีละฝั่งเหมือนเดิม: ให้ตรวจ volume ใน Disk Management หลังเปิดครั้งแรก volume ข้อมูลไม่ถูกแตะโดยการปรับระบบ
ไม่ว่าจะจัดวางแบบใด (รันใน lab กับ dynamic disk จริง: เมื่อมีเฉพาะ volume ข้อมูล การปรับระบบประกอบ
volume ทั้งห้าของดิสก์สามลูก บันทึกไว้ และไม่แก้อะไรบน volume เหล่านั้น เมื่อมี *system volume แบบ mirror* ด้วย
การปรับระบบพบ Windows ผ่าน mirror แก้ไขที่นั่น และ VM ใหม่เปิด Windows เองโดย `chkdsk C:` ไม่พบปัญหา
Windows จะ resync mirror ตอนเปิด VM ใหม่ครั้งแรก (C: ขนาด 40 GiB ใน lab ใช้เวลาเกือบหนึ่งชั่วโมง)
ระหว่างนั้นเครื่องใช้งานได้ โดยมีข้อมูลสำเนาเดียวจนกว่าจะ resync เสร็จ)

**หลังเปิดครั้งแรก** ความซ้ำซ้อนของ software RAID ไม่มีประโยชน์บน HCI ซึ่ง storage ซ้ำซ้อนอยู่แล้ว
สำหรับชุดที่ hcimig เปลี่ยนเป็นดิสก์ธรรมดา (ข้างบน) เรื่องนี้เสร็จแล้ว ส่วนชุดที่คัดลอกตามเดิมยังทำงานต่อได้
และการเอาออก (ดิสก์เดียวแทน mirror) เป็นการเปลี่ยนแปลงที่ผู้ดูแลระบบต้องวางแผนเอง

## 13. Domain controller และเครื่องฐานข้อมูล

รันใน lab แล้ว: domain controller บน Windows Server 2022 พร้อม SQL Server Express (named instance) ทั้งแบบ agent และแบบอ่านผ่าน
Hyper-V และ cutover โดยปิดต้นทางก่อน ส่วน Exchange, node ของ cluster และฐานข้อมูลบน Linux เป็นสิ่งที่โค้ดทำ ทดสอบกับ registry hive
และ file system ที่สร้างขึ้นเองเท่านั้น (หัวข้อ 10)

hcimig คัดลอกดิสก์ ไม่รู้จักแอปพลิเคชัน แต่มีเครื่องบางประเภทที่วิธีทำการคัดลอกครั้งสุดท้ายเป็นตัวตัดสินว่า
แอปพลิเคชันจะสมบูรณ์หรือไม่ hcimig จึงมองหาเครื่องประเภทนั้น บอกสิ่งที่พบก่อน Cutover
และสำหรับ domain controller จะปฏิเสธวิธีที่ไม่ปลอดภัยจนกว่าจะมีคนยืนยัน

### 13.1 มองหาอะไร และอย่างไร

| พบว่าเป็น | ดูจากอะไร |
|---|---|
| Domain controller | Windows เรียกตัวเองแบบนั้น (`ProductType` = `LanmanNT` ใต้ `HKLM\SYSTEM\CurrentControlSet\Control\ProductOptions`) หรือมี service `NTDS` ที่ไม่ได้ถูก disable |
| SQL Server หนึ่งบรรทัดต่อ instance | service `MSSQLSERVER` (default instance) หรือ `MSSQL$<ชื่อ>` ที่ไม่ได้ถูก disable ส่วน Windows Internal Database (`MSSQL$MICROSOFT##WID`) จะเรียกตามชื่อนั้น |
| Exchange server | service `MSExchangeIS` (mailbox store) หรือมีเพียง `MSExchangeTransport` |
| node ของ Windows failover cluster | service `ClusSvc` ที่ไม่ได้ถูก disable |
| PostgreSQL, MySQL / MariaDB, MongoDB, Oracle Database | unit หรือ init script ที่ระบบสั่งให้เริ่ม (`postgresql*`, `mysql`, `mysqld`, `mariadb`, `mongod`, `oracle*`, `dbora`) ถ้ามี agent จะดู process ที่กำลังทำงานในชื่อของฐานข้อมูลด้วย และ `/etc/oratab` ที่ระบุฐานข้อมูล |

นี่คือรายการชื่อ ฐานข้อมูลที่ใช้ชื่ออื่น อยู่ใน container หรือเป็นยี่ห้ออื่นจะไม่ถูกพบ รวมถึง Samba ที่ทำหน้าที่
domain controller และ AD LDS **ไม่มีบรรทัดแจ้ง ไม่ได้แปลว่าไม่มีฐานข้อมูล**

ใครเป็นผู้อ่าน (อ่านอย่างเดียวเสมอ รายการการอ่านอยู่ใน [changes.th.md](changes.th.md)):

- **Agent ในระบบที่กำลังทำงาน** อ่าน key ของ service ใน registry (Windows) หรือ link ใต้
  `/etc/systemd/system/*.wants`, link เริ่มต้นใน `rc?.d`, ชื่อ process ใน `/proc` และ `/etc/oratab` (Linux)
  แล้วส่งผลไปพร้อมกับข้อมูลเครื่องที่รายงานตามปกติ
- **Boot image บนต้นทางที่ปิดเครื่อง** อ่านสิ่งเดียวกันจากดิสก์
- **ต้นทางที่อ่านผ่านแพลตฟอร์ม** (VMware, Hyper-V, Nutanix, HCI, SCP): ไม่มีอะไรทำงานในเครื่อง จึงไม่มีการอ่านบนต้นทาง
  หลังการคัดลอก boot image ใน VM ใหม่จะดูดิสก์ที่เพิ่งได้รับ: ดิสก์ถูกสลับเป็น read-only ระหว่างดู mount โดยไม่ replay journal
  แล้วปล่อยและกลับมาเขียนได้ก่อนการคัดลอกครั้งถัดไป ทำหลังการคัดลอกครั้งแรก จากนั้นไม่เกินวันละครั้ง
  และไม่ทำระหว่างทางไปสู่ Cutover ใช้เวลาไม่กี่วินาทีและถูกหยุดเมื่อครบ 30 วินาที ถ้าดูไม่สำเร็จจะเป็นเพียงบรรทัดหนึ่ง
  ในบันทึกของ VM ใหม่ และไม่มีผลกับการคัดลอก system volume ที่เข้ารหัส (หัวข้อ 11) จะดูข้างในไม่ได้

แสดงที่ไหน: หนึ่งบรรทัดต่อบทบาทใน "ผลตรวจก่อนเริ่ม" ในหน้าของเครื่อง (ต้นทางที่อ่านผ่านแพลตฟอร์มจะเห็นหลังการคัดลอกครั้งแรก)
หนึ่งบรรทัดในหน้าต่าง Cutover และหน้าต่างวางแผน Cutover เฉพาะเครื่องที่มีบทบาทดังกล่าว และในรายงานการย้าย
("พบว่าเป็น" และคอลัมน์ `roles`, `role_accepted` ใน CSV)

### 13.2 Domain controller

Domain controller แต่ละเครื่องให้หมายเลขกับการเปลี่ยนแปลงของตัวเอง และเครื่องอื่นจำหมายเลขสูงสุดที่เคยได้รับจากเครื่องนั้น
สำเนาที่เริ่มทำงานด้วยสถานะเก่ากว่าที่เครื่องอื่นเคยเห็นจะแจกหมายเลขซ้ำ เครื่องอื่นจะไม่รับการเปลี่ยนแปลงเหล่านั้น
และ directory จะไม่ตรงกันตั้งแต่นั้นโดยไม่มี error ("USN rollback") Windows ตรวจพบได้บางกรณีและหยุด replicate
(Directory Service event 2095) แต่ไม่ใช่ทุกกรณี และความเสียหายมักปรากฏหลังผ่านไปหลายวัน
ผลเดียวกันเกิดขึ้นเมื่อสำเนาและเครื่องเดิมทำงานพร้อมกัน

สิ่งที่ทำให้ปลอดภัยคือ ต้นทางต้องไม่ replicate อีกหลังจากการคัดลอกครั้งสุดท้ายอ่านไปแล้ว ดังนั้น:

| ต้นทาง | สิ่งที่ hcimig ทำ |
|---|---|
| VM บน VMware, Hyper-V หรือ SCP ที่เลือก "ปิดเครื่อง" หรือ "นำออกจากเครือข่าย" ตอน Cutover | ต้นทางถูกปิดเครื่อง หรือถูกถอดการ์ด **ก่อน** การคัดลอกครั้งสุดท้าย (เป็นลำดับที่ hcimig ใช้กับแพลตฟอร์มเหล่านี้อยู่แล้ว) Cutover ทำได้ สำหรับ domain controller ควรเลือกปิดเครื่อง: เครื่องที่ถูกถอดการ์ดยังทำงานและยังเปลี่ยนฐานข้อมูลของตัวเองต่อ |
| ปิดเครื่องอยู่ อ่านจาก boot image | ไม่มีอะไรทำงาน Cutover ทำได้ |
| VM เดียวกันที่เลือก "ปล่อยไว้ตามเดิม" หรือตั้งค่างาน `shutdown_order=after` | ปฏิเสธ พร้อมเหตุผลและทางเลือก |
| Agent ใน Windows ที่กำลังทำงาน และ VM บน Nutanix | hcimig นำต้นทางออกก่อนการคัดลอกครั้งสุดท้ายไม่ได้ (agent เป็นผู้ส่งการคัดลอกนั้นเอง และ hcimig ไม่มีคำสั่งถอดการ์ดของ VM บน Nutanix) ปฏิเสธ พร้อมเหตุผล |

Cutover ที่ถูกปฏิเสธจะทำต่อได้เมื่อมีคนติ๊ก "ตรวจแล้ว: เครื่องนี้เป็น domain controller เครื่องเดียวของ domain
หรือไม่ replicate แล้ว" ในหน้าต่าง Cutover (API: `accept-role?arg=domain-controller`) คำยืนยันนี้ถูกเขียนลงบันทึกของเครื่อง
audit record และรายงาน และถอนได้ (`arg=off`) จนกว่า Cutover จะเริ่ม Cutover ที่วางแผนไว้จะถูกปฏิเสธตอนบันทึกแผน
รวมถึงเมื่อ wave เป็นผู้วางแผน ถ้าพบว่าเครื่องเป็น domain controller หลังจากวางแผนไปแล้ว แผนจะรอพร้อมเหตุผลนั้น
แล้วถูกบันทึกว่าไม่ได้เริ่ม กรณีที่ยืนยันได้: domain ที่มี domain controller เครื่องเดียว หรือเครื่องที่คุณแยกออกเองแล้ว
กรณีที่ไม่ควรยืนยัน: domain controller ที่ยัง replicate กับเครื่องอื่น

หลัง Cutover **อย่าเปิดต้นทางบนเครือข่ายอีก** และอย่าต่อการ์ดกลับหลังจาก "นำออกจากเครือข่าย"
การย้อนกลับไปใช้ต้นทางหลังจาก VM ใหม่ replicate ไปแล้วคือความเสียหายแบบเดียวกันในทิศกลับกัน

**ทดสอบเปิดเครื่อง (Test start)** VM ทดสอบเปิดโดยถอดการ์ดเครือข่ายทุกใบ (คู่มือ operations หัวข้อ 8.9)
สำหรับ domain controller จะทำการทดสอบก็ต่อเมื่อคุณติ๊กยืนยันว่า VM ทดสอบจะไม่ถูกต่อเข้าเครือข่ายใดที่ระบบจริงเข้าถึงได้
(API: `test-start?arg=isolated`) และบันทึกจะระบุไว้ ให้ต่อ VM ทดสอบของ domain controller เข้าเฉพาะเครือข่ายที่ไม่มีเครื่องอื่น
ของ domain นั้นอยู่ หรือปล่อยให้ถอดไว้

**VM-GenerationID** Windows Server 2012 ขึ้นไปป้องกันตัวเองเมื่อแพลตฟอร์มให้ generation ID กับ VM และ ID นั้นเปลี่ยน
(snapshot ที่ถูก restore หรือ clone): domain controller จะใช้ตัวตนใหม่สำหรับการเปลี่ยนแปลงของตัวเอง
Sangfor HCI ไม่ให้อุปกรณ์นี้กับ VM ใหม่ (พบใน lab: ไม่มี `msDS-GenerationId` และไม่รู้จักอุปกรณ์ generation counter)
domain controller ที่ถูกคัดลอกจึงไม่รู้ว่าตัวเองเป็นสำเนา กฎของ hcimig ไม่ได้พึ่งสิ่งนี้

**ทางเลือกที่ใช้กันทั่วไป** และเป็นวิธีที่ Microsoft อธิบายไว้สำหรับการย้าย domain controller: ไม่ต้องย้ายเครื่อง
สร้าง Windows VM ใหม่บนปลายทาง ทำให้เป็น domain controller ของ domain เดิม ปล่อยให้ replicate ย้าย operations master
(FSMO) role และสิ่งอื่นที่อยู่บนเครื่องเก่า (DNS, time source, certificate) ชี้เครื่องลูกข่ายมาที่เครื่องใหม่ แล้วจึง demote เครื่องเก่า
วิธีนี้ไม่ต้องใช้ hcimig และไม่มีอะไร roll back ได้

หลังเปิด domain controller ที่ย้ายมาครั้งแรก: รัน `repadmin /replsummary`, `repadmin /showrepl` และ `dcdiag`
ทั้งบนเครื่องนั้นและบนเครื่องคู่ ดู Directory Service event log (2095 คือ rollback ที่ Windows จับได้)
ดู time source (`w32tm /query /status`) และการลงทะเบียน DNS

### 13.3 SQL Server และ Exchange

VM ใหม่มีฐานข้อมูลตามสภาพ ณ ขณะที่การคัดลอกครั้งสุดท้ายอ่าน: ต้นทางที่อ่านผ่านแพลตฟอร์มคือขณะเดียวกันสำหรับทุกดิสก์
ส่วน agent ใน Windows อ่านจาก shadow copy ชุดเดียวของทุก volume ที่สร้างในขณะเดียวกันพร้อม writer ของแอปพลิเคชัน
(ถ้า Windows สร้างชุดไม่ได้ แต่ละ volume จะเป็นขณะของตัวเอง ห่างกันเป็นวินาที และบันทึกจะเตือน)
เซิร์ฟเวอร์จะซ่อมสภาพนี้เองตอนเริ่มครั้งแรกเหมือนหลังไฟดับ สิ่งที่ commit หลังขณะนั้นอยู่บนต้นทางเท่านั้น

ถ้าต้องการสำเนาของฐานข้อมูลที่ปิดเรียบร้อย:

- เครื่อง Windows ที่มี agent: ระบุชื่อ service ในกล่อง cutover ที่ "บริการที่ให้หยุดก่อนคัดลอกรอบสุดท้าย"
  (การตั้งค่างาน `stop_services`) hcimig จะหยุดให้ก่อนการคัดลอกครั้งสุดท้าย และเริ่มให้ใหม่ถ้า cutover ไม่เกิดขึ้น
  ค่าเริ่มต้นคือไม่มี service ใดถูกระบุ
- หรือหยุด service บนต้นทางเองก่อนยืนยัน Cutover การตรวจก่อนเริ่มและหน้าต่าง Cutover บอกชื่อ service ตามลำดับที่ควรหยุด:
  SQL Server Agent ก่อน engine (`SQLSERVERAGENT`, `MSSQLSERVER` สำหรับ named instance คือ `SQLAgent$<ชื่อ>`, `MSSQL$<ชื่อ>`)
  และ transport service ของ Exchange ก่อน store (`MSExchangeFrontEndTransport`, `MSExchangeTransport`, `MSExchangeIS`)
- หรือสำหรับ VM บน VMware, Hyper-V หรือ SCP เลือก "ปิดเครื่อง": Windows ถูก shut down ก่อนการคัดลอกครั้งสุดท้าย
  ซึ่งปิดฐานข้อมูลให้เรียบร้อย

SQL Server ที่ data file และ log file อยู่คนละ volume และอ่านด้วย agent: ถ้าบันทึกเตือนว่าแต่ละ volume อ่านจาก
shadow copy แยกกัน แปลว่าเป็นคนละขณะ ให้หยุด service ด้วยวิธีใดวิธีหนึ่งข้างต้น แล้วคัดลอกใหม่ก่อนใช้ฐานข้อมูล

หลังเปิดครั้งแรก: อ่าน error log ของ SQL Server (recovery ของแต่ละฐานข้อมูลเสร็จ) รัน `DBCC CHECKDB` เมื่อมีเวลา
บน Exchange ใช้ `Get-MailboxDatabase -Status` ส่วน availability group และ database availability group
เป็น failover cluster: ดู 13.4

### 13.4 Node ของ failover cluster

hcimig ไม่คัดลอกดิสก์ที่ใช้ร่วมกันระหว่าง node (สำหรับ Hyper-V: reference.md เรื่อง shared virtual disk)
และ node ที่ย้ายมาเครื่องเดียวไม่ใช่ cluster บรรทัดในการตรวจก่อนเริ่มบอกเรื่องนี้ และไม่มีอะไรถูกปฏิเสธ
ให้วางแผน cluster ทั้งชุด: โดยทั่วไปคือสร้าง cluster ใหม่หรือเซิร์ฟเวอร์เดี่ยวบนปลายทาง แล้วย้ายข้อมูลด้วยเครื่องมือของแอปพลิเคชันเอง

### 13.5 ฐานข้อมูลบน Linux

"พักการเขียนระหว่างรอบสุดท้าย" จะ freeze file system ขณะที่การคัดลอกครั้งสุดท้ายอ่าน:
VM ใหม่ได้สภาพที่ฐานข้อมูลกู้คืนได้เหมือนหลังไฟดับ ถ้าเลือก "พักการเขียนต่อจนกว่าต้นทางจะออกจากเครือข่าย"
(เครื่อง Linux ที่มี agent) จะไม่มีอะไรถูก commit บนต้นทางหลังขณะนั้นด้วย สิ่งที่แอปพลิเคชันทำในระหว่างนั้นวัดไว้แล้วใน lab
กับ PostgreSQL และ MariaDB ([changes.th.md](changes.th.md) หัวข้อเรื่องแอปพลิเคชันของต้นทางขณะที่การเขียนถูกหยุด)
ถ้าต้องการฐานข้อมูลที่ปิดเรียบร้อย ให้หยุดฐานข้อมูลก่อนยืนยัน Cutover การตรวจก่อนเริ่มบอกชื่อ unit เมื่อพบ
(`systemctl stop postgresql-15`) และสำหรับ VM บน VMware, Hyper-V หรือ SCP การเลือก "ปิดเครื่อง" ให้ผลเดียวกัน
