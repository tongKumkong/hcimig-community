# hcimig เปลี่ยนอะไร ที่ไหน และย้อนกลับอย่างไร

> hcimig เป็นเครื่องมือที่ชุมชนผู้ใช้ดูแลกันเอง ไม่ใช่ผลิตภัณฑ์ทางการของ Sangfor และไม่อยู่ในขอบเขตการสนับสนุนของ Sangfor
> (hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.)

เอกสารนี้เขียนให้ทีมดูแลระบบปฏิบัติการและทีมแอปพลิเคชันที่ต้องอนุมัติการย้าย และให้ผู้ตรวจสอบที่ตรวจงานภายหลัง
เอกสารนี้รวบรวมทุกอย่างที่ hcimig เปลี่ยน ทั้งบนเครื่องต้นทาง บนแพลตฟอร์มต้นทาง ใน VM ใหม่ บนแพลตฟอร์มปลายทาง
และบน manager แต่ละข้อบอกว่าเกิดขึ้นเมื่อไร ยังค้างอยู่หลังจบงานหรือไม่ ดูได้อย่างไร และย้อนกลับอย่างไร

ทุกข้อเขียนจากโค้ดตามที่เป็นอยู่ตอนนี้ รหัสขั้นตอนที่ยกมา (เช่น `finalize.fstab`) คือรหัสเดียวกับที่ปรากฏในบันทึกของงาน
(ส่วน "เกิดอะไรขึ้นบ้าง ทีละขั้นตอน", trail และ diagnostics bundle) ถ้าผลขึ้นกับระบบปฏิบัติการหรือขึ้นกับว่ามีเครื่องมือบางตัวหรือไม่
เอกสารจะบอกแยกทุกกรณี

เอกสารที่เกี่ยวข้อง: [after-migration.th.md](after-migration.th.md) (รายละเอียดของ VM ใหม่ และสิ่งที่ต้องตรวจหลังเปิดเครื่องครั้งแรก),
[operations.th.md](operations.th.md) (การทำงานย้ายเครื่อง), [security.md](security.md) (manager เก็บอะไร และใครทำอะไรได้)
ภาษาอังกฤษ: [changes.md](changes.md)

ตัวอย่างในเอกสารใช้ช่วงที่อยู่สำหรับเอกสาร `192.0.2.0/24` และ `198.51.100.0/24` และชื่อสมมติ

---

## สรุป

| ที่ไหน | อะไร | เมื่อไร | ค้างอยู่หลังจบงาน? | ดูได้อย่างไร | ย้อนกลับอย่างไร |
|---|---|---|---|---|---|
| เครื่องต้นทาง (agent บน Linux) | โปรแกรม `/usr/local/sbin/hcimig`, ไฟล์ node `/var/lib/hcimig/node.json`, unit `/etc/systemd/system/hcimig-agent.service` (หรือหนึ่งบรรทัดใน `/etc/rc.local`), log spool | ตอนรันคำสั่งติดตั้ง | ค่าเริ่มต้นคือไม่ค้าง: ถูกลบหลัง cutover (`cleanup.agent`) ค้างอยู่ถ้าปิด "Remove the agent" | `systemctl status hcimig-agent`, `hcimig logs` | `sudo /usr/local/sbin/hcimig agent --uninstall` |
| เครื่องต้นทาง (agent บน Linux) | trace instance ส่วนตัวในเคอร์เนล `instances/hcimig` (บันทึกการเขียน) | ตั้งแต่การคัดลอกครั้งแรกจนกว่า agent จะหยุด | ไม่ | `ls /sys/kernel/tracing/instances/` | หยุด agent แล้วจะถูกลบเอง |
| เครื่องต้นทาง (agent บน Linux) | แช่แข็ง file system (`FIFREEZE`) | เฉพาะการคัดลอกรอบสุดท้าย เมื่อเปิด "พักการเขียนระหว่างรอบสุดท้ายด้วย" (ปิดเป็นค่าเริ่มต้น ถ้าปิดจะรัน `sync` หนึ่งครั้งและไม่พักการเขียน) | ไม่: ปลดเมื่อ VM ใหม่เก็บครบทุกดิสก์แล้ว (ก่อนปรับระบบ) หรือ guard ปลดให้หลัง 60 นาที | ขั้นตอน `source.freeze` / `source.thaw` | อัตโนมัติ ถ้า agent ตาย guard process จะปลดให้ |
| เครื่องต้นทาง (agent บน Windows) | โปรแกรม `%ProgramFiles%\hcimig\hcimig.exe`, ไฟล์ node `%ProgramData%\hcimig\node.json`, scheduled task `hcimig-agent`, log spool | ตอนรันคำสั่งติดตั้ง | ค่าเริ่มต้นคือไม่ค้าง (`cleanup.agent`) | `schtasks /Query /TN hcimig-agent /V /FO LIST` | `hcimig.exe agent --uninstall` |
| เครื่องต้นทาง (agent บน Windows) | VSS shadow copy, ETW session `hcimig write tracking` (Windows 7 / 2008 R2: `NT Kernel Logger`), ไฟล์ทดสอบ `write-tracking-test.bin` | ทุกการคัดลอก ส่วน ETW ตั้งแต่การคัดลอกครั้งแรกจนกว่า agent จะหยุด | ไม่ | `vssadmin list shadows`, `logman query -ets` | อัตโนมัติ ของที่ค้างจะถูกลบในการคัดลอกครั้งถัดไป |
| เครื่องต้นทาง (มี agent) | ปิดการ์ดเครือข่าย หรือปิดเครื่อง | ตอน cutover เฉพาะเมื่อเลือกไว้ | ปิดการ์ด: ค้าง ปิดเครื่อง: ค้าง | ขั้นตอน `power.source-off` | เปิดการ์ด / เปิดเครื่อง |
| แพลตฟอร์มต้นทาง (VMware) | snapshot ชั่วคราว `hcimig-m<id>-<time>` | ทุกการคัดลอก VM ที่เปิดอยู่ | ไม่ | ขั้นตอน `source.snapshot`, รายการ snapshot ใน vSphere | อัตโนมัติ ลบเองถ้าบันทึกบอก "WAS NOT REMOVED" |
| แพลตฟอร์มต้นทาง (VMware) | เปิด changed-block tracking (CBT) | การคัดลอกครั้งแรก ถ้าไม่ได้ปิดไว้ใน Settings | **ค้าง** | ค่า `changeTrackingEnabled` ของ VM | ปิดเองใน vSphere |
| แพลตฟอร์มต้นทาง (VMware) | ปิด "Connected" ของการ์ด หรือ guest shutdown / power off | ตอน cutover เฉพาะเมื่อเลือกไว้ | ค้าง | ขั้นตอน `power.source-off` | ติ๊ก "Connected" กลับ / เปิดเครื่อง |
| แพลตฟอร์มต้นทาง (VMware) | collector VM และ ISO ของมัน | เฉพาะเมื่อผู้ดูแลสั่งติดตั้ง | ค้างจนกว่าจะสั่งลบ | annotation ของ VM "hcimig collector" | **Remove** ที่ connection (`collector.remove`, `cleanup.collector-iso`) |
| แพลตฟอร์มต้นทาง (Hyper-V) | checkpoint ต่อการคัดลอก, RCT reference point, service ของ host agent (task `hcimig-hyperv-host`) | ทุกการคัดลอก / ตลอดที่ host agent ติดตั้งอยู่ | checkpoint ไม่ค้าง reference point ค้างจนถึง cutover ของงาน หรือจนกว่าจะถอดงานหรือลบ host agent | ขั้นตอน `source.snapshot`, `source.refpoint` | อัตโนมัติ หรือ **Remove** ที่ host (`cleanup.host-agent`) |
| แพลตฟอร์มต้นทาง (Hyper-V) | ข้อความใน Notes ของ VM และการ์ดถูกถอดออกจาก switch | ตอน cutover เฉพาะเมื่อเลือก "disconnect" | ค้าง | Notes ของ VM | ต่อการ์ดแต่ละใบกลับเข้า switch ที่ Notes ระบุ |
| แพลตฟอร์มต้นทาง (Hyper-V) | สั่ง guest shut down (`Stop-VM`) ก่อนการคัดลอกรอบสุดท้าย | ตอน cutover เฉพาะเมื่อเลือก "shut down" | ค้าง เมื่อ cutover เกิดขึ้นแล้ว ถ้าไม่เกิดจะถูกเปิดกลับ | step `power.source-off`, `power.source-on` | เปิด VM |
| แพลตฟอร์มต้นทาง (Nutanix) | snapshot และ image ชั่วคราวหนึ่งตัวต่อดิสก์ | ทุกการคัดลอก | ไม่ แต่เมื่อเปิด change tracking จะเก็บ snapshot ไว้ไม่เกิน 2 ตัวต่อ VM และลบหลัง cutover | ขั้นตอน `source.snapshot`, `source.image` | อัตโนมัติ ชื่อขึ้นต้นด้วย `hcimig-` |
| แพลตฟอร์มต้นทาง (Nutanix **เปิดไว้เป็นค่าเริ่มต้น**: ค่า "ติดตามการเปลี่ยนแปลงด้วย protection domain" ของเครื่อง = อัตโนมัติ พิสูจน์แล้วด้วยการย้ายทั้งเครื่องบน cluster 1 แห่ง AOS 7.3) | protection domain `hcimig-<vm>-m<owner>-pd` ที่มีเฉพาะ VM นี้ สำหรับ VM ที่ไม่อยู่ใน protection domain ใด และ snapshot แบบ out-of-band ในเครื่อง (cluster เก็บไว้ไม่เกิน 7 วัน) แต่ละการคัดลอกอ่าน snapshot นี้ผ่าน volume group ชั่วคราวแทน snapshot ธรรมดา | การคัดลอกครั้งแรก | **ค้าง** ระหว่างการย้าย: domain และ snapshot ของการคัดลอกล่าสุด (ไม่เกินสองตัว) ลบเมื่องานเสร็จหรือถูกลบ หรือในการคัดลอกถัดไปหลังปิดค่านี้ | Prism > Data Protection, ขั้นตอน `source.snapshot` (`protection_domain`, `pd_snapshot`) | อัตโนมัติ ถ้าไม่ต้องการเลย ให้ตั้งค่าของเครื่องเป็นปิด (job param `nutanix_pd=off`) ก่อนการคัดลอกครั้งแรก ลบเอง: ลบ snapshot ของ domain เอา VM ออก แล้วลบ domain |
| แพลตฟอร์มต้นทาง (Nutanix เฉพาะเมื่อเลือก "ใช้ protection domain เดิมของ VM ด้วย" ยังไม่ได้ทดสอบ) | สำหรับ VM ที่อยู่ใน protection domain อยู่แล้ว: snapshot แบบ out-of-band ในเครื่องของ hcimig เองใน domain **นั้น** แต่ละตัวครอบคลุม VM ทุกตัวใน domain | ทุกการคัดลอก | snapshot ของการคัดลอกล่าสุด (ไม่เกินสองตัว) ระหว่างการย้าย ตัวสุดท้ายหมดอายุเองหลัง 7 วัน ส่วนอื่นของ domain ไม่เปลี่ยน | Prism > Data Protection > local snapshot ของ domain นั้น, ขั้นตอน `source.snapshot` | อัตโนมัติ ลบ snapshot ของ hcimig เองเฉพาะเมื่อจำเป็น (คือตัว out-of-band ที่ถ่ายระหว่างการย้าย) |
| แพลตฟอร์มต้นทาง (HCI เป็นต้นทาง ยังไม่ได้ทดสอบ) | ตั้งไดรฟ์ CD เป็น boot image, ลำดับบูต CD ก่อน, เปิด VM | ตอนเริ่มย้าย VM ที่ปิดอยู่ | ไม่: คืนค่าเมื่องานเสร็จหรือถูกลบ (`hci-source.restore`) แต่ไฟล์ image ค้างบน datastore | รายการการเปลี่ยนแปลงของงาน | อัตโนมัติ หรือทำเองจากค่าเดิมที่บันทึกไว้ |
| แพลตฟอร์มต้นทาง (Sangfor SCP เป็นต้นทาง ทดสอบกับ SCP 6.12.0 เท่านั้น) | snapshot ชั่วคราว `hcimig-m<id>-<time>` ล็อก VM "เพื่อสำรองข้อมูล" (แสดงเป็น "Backing up") และพอร์ตอ่านดิสก์แบบอ่านอย่างเดียวหนึ่งพอร์ตต่อดิสก์บนโหนดของคลัสเตอร์ | ทุกการคัดลอก รวมถึง VM ที่เปิดอยู่ | ไม่: ปิดพอร์ต ปลดล็อก และลบ snapshot เมื่อจบรอบ ถ้าตัวอ่านตาย ล็อกหมดเองภายใน 5 นาที | ขั้นตอน `source.snapshot`, `source.snapshot-remove` และ operation log ของ SCP | อัตโนมัติ snapshot ที่ค้างจะถูกลบในการคัดลอกครั้งถัดไป หรือลบเองใน SCP ตามชื่อ |
| แพลตฟอร์มต้นทาง (Sangfor SCP เป็นต้นทาง ทดสอบกับ SCP 6.12.0 เท่านั้น) | เปิด changed-block tracking (CBT) ของ VM | การคัดลอกครั้งแรก เว้นแต่ปิดไว้ใน Settings และไม่ทำเมื่อเปิดอยู่แล้ว | **ค้าง** | สถานะ CBT ของ VM ใน SCP | ปิดใน SCP เมื่อไม่มีระบบสำรองข้อมูลใดใช้ |
| VM ใหม่ | สร้างบนปลายทาง ดิสก์รับข้อมูลที่คัดลอก | ตอนตั้งค่า | ค้าง (คือผลงาน) | งาน | ลบบนปลายทาง |
| VM ใหม่ | การปรับระบบที่คัดลอกมา (`finalize.*`) | ตอน cutover หลังการคัดลอกรอบสุดท้าย | ค้าง | รหัสขั้นตอนในหัวข้อ 4 | หัวข้อ 4 แยกตามรายการ |
| แพลตฟอร์มปลายทาง (HCI) | ไฟล์ boot image บน datastore, สลับ VM ให้บูตจากดิสก์, ใส่ tools image | ตอนตั้งค่า / cutover | image: ค้าง | ขั้นตอน `boot.switch-to-disk`, `tools.load` | ลบ image เมื่อไม่มี VM ใช้แล้ว |
| Manager | บันทึกงาน, trail, audit log `logs/audit.jsonl` | ตลอดเวลา | ค้าง | console, `/api/audit`, bundle | ไม่ย้อนกลับ เพราะเป็นหลักฐานการตรวจสอบ |

---

## 1. เครื่องต้นทางที่ใช้ agent บน Linux

### 1.1 การติดตั้ง

คำสั่งติดตั้งในหน้า "Add a machine" ดาวน์โหลดโปรแกรมด้วย `curl` (ใช้ `wget` เมื่อ curl ตัวนั้นใช้ TLS 1.2 ไม่ได้
เช่น RHEL/CentOS 6 ก่อน 6.7 โดยการตรวจ SHA-256 ของไฟล์เป็นตัวตัดสินทั้งสองกรณี) แล้วรัน
`sudo env HCIMIG_ENROLL=<code> ./hcimig agent --manager '<url>'` (ไม่ใช้ `sudo` เมื่อเป็น root อยู่แล้ว) หลังติดตั้งแล้วคำสั่งจะลบไฟล์ `hcimig` ที่ดาวน์โหลดมาออกจากโฟลเดอร์ปัจจุบัน
(โปรแกรมที่ติดตั้งเป็นสำเนาของตัวเอง) ถ้าไม่ได้ติดตั้งอะไร ไฟล์จะยังอยู่ install code ใช้โดยคำสั่งติดตั้งเท่านั้น:
service ที่ติดตั้งแล้วยืนยันตัวเองด้วย node file ไม่ได้รับ code (รวมถึงใน environment) และไม่ใช้ code
บน kernel ที่เก่ากว่า 2.6.32 คำสั่งจะหยุดก่อนดาวน์โหลด และบอกให้ใช้ boot ISO เมื่อรันด้วย root พร้อม `--manager`
โปรแกรมจะติดตั้งตัวเองเป็น service (`cmd/hcimig/service.go`, `installService`) ถ้าไม่ใช่ root จะทำงานใน terminal
อย่างเดียวและไม่ติดตั้งอะไร

| รายการ | path หรือชื่อ | mode | หมายเหตุ |
|---|---|---|---|
| โปรแกรม | `/usr/local/sbin/hcimig` | 0755 | คัดลอกผ่าน `hcimig.new` แล้ว rename ใช้ `/usr/local/sbin` เพื่อให้ SELinux ติด label โปรแกรมธรรมดาตามโฟลเดอร์ |
| ไฟล์ node | `/var/lib/hcimig/node.json` | โฟลเดอร์ 0700 ไฟล์ 0600 | JSON: URL ของ manager พร้อม pin ของใบรับรอง (`#sha256=`), node id, node secret, ชื่อ ไม่เขียนรหัสติดตั้งลงดิสก์ |
| service แบบ systemd | `/etc/systemd/system/hcimig-agent.service` (0644) และ link ใน `multi-user.target.wants` | | `Restart=on-failure`, `RestartSec=10`, `RestartPreventExitStatus=3`, หลัง `network-online.target` คำอธิบายบอกวิธีลบ จากนั้นรัน `systemctl daemon-reload`, `enable`, `restart` |
| service แบบไม่มี systemd | หนึ่งบรรทัดใน `/etc/rc.local` ลงท้ายด้วย `# hcimig-agent` (บรรทัดจากการติดตั้งครั้งก่อนจะถูกแทนที่) และ `/var/lib/hcimig/loop.pid` กับ `agent.pid` (หมายเลข process ของ loop และของ agent ที่ loop รัน) | ตั้งไฟล์เป็น 0755 | loop (`/bin/sh -c ... hcimig-agent-loop`) ที่เริ่ม agent ใหม่ 10 วินาทีหลังล้มเหลว และจบเมื่อ agent จบด้วย exit code 0 (ถูกถอน หรือถูกสั่งหยุด) หรือ 3 (manager ไม่รู้จักแล้ว) หรือเมื่อไม่มีไฟล์โปรแกรมแล้ว loop ไม่สนใจสัญญาณ hang-up จึงทำงานต่อหลังปิด terminal ที่ใช้ติดตั้ง การติดตั้งครั้งที่สองเริ่ม loop ใหม่ ซึ่งหยุด agent ของ loop ก่อนหน้า (`kill` process ใน `agent.pid` เฉพาะเมื่อ command line ของมันมีคำว่า hcimig) แล้ว loop เก่าจบเอง ตั้ง `HOME` เป็น `/root` เมื่อ rc.local ไม่ได้ให้ไว้ วางก่อน `exit 0` บรรทัดสุดท้าย ถ้าเป็นไฟล์ใหม่จะขึ้นต้นด้วย `#!/bin/sh` และเริ่ม loop ทันที ไม่มีอะไรเฝ้าตัว loop เอง: ถ้า loop ถูก kill agent ของมันยังทำงานต่อ แต่จะไม่ถูกเริ่มใหม่อีกจนกว่าจะเปิดเครื่องครั้งถัดไปหรือติดตั้งใหม่ (พบใน lab บน CentOS 6) |

ใช้ systemd เมื่อมี `systemctl` และมี `/run/systemd/system`

ตัวติดตั้งรอให้ service รายงานตัวไม่เกิน 10 นาที แล้วรายงานผลให้ manager (`agent.install` หรือ `agent.install-failed`)
ถ้าไม่สำเร็จจะเก็บข้อมูลแบบอ่านอย่างเดียว: `systemctl status`, `journalctl -u hcimig-agent -n 40`, บรรทัดใน `rc.local`,
`ps`, ท้าย spool และบรรทัด SELinux AVC ล่าสุดจาก `/var/log/audit/audit.log`

### 1.2 ช่วงว่าง

- agent ทำงานด้วย root ติดต่อ manager ผ่าน HTTPS ที่ pin ใบรับรองไว้ (`/api/node/poll`, `/api/node/register`,
  `/api/node/logs`, `/api/node/report`) ไม่เปิด port รอรับการเชื่อมต่อ
- log spool: `/root/.cache/hcimig/log-spool-<hex>/` (โฟลเดอร์ 0700 ไฟล์ 0600): `events.jsonl` (หมุนไฟล์ 4 ไฟล์ รวมไม่เกิน
  64 MB ตามค่าเริ่มต้น), `state.json`, `agent.log` (หมุนเป็น `agent.log.1`, `.2`) ค่าลับถูกปิดบังก่อนเขียน
- ช่วงว่างไม่อ่านดิสก์ แต่เมื่อการคัดลอกครั้งแรกเริ่มแล้ว บันทึกการเขียน (1.3) จะทำงานต่อจนกว่า agent จะหยุด

### 1.3 การคัดลอก

| ส่วน | เกิดอะไรขึ้น | ขั้นตอน |
|---|---|---|
| การอ่าน | เปิดดิสก์แบบอ่านอย่างเดียว (`O_RDONLY`, `O_DIRECT` ถ้าไม่ได้จะใช้แบบ buffered) inventory อ่าน `/sys`, `/proc` และไฟล์ใน `/etc` ระหว่างที่ไม่มีการคัดลอก agent จะอ่านซ้ำทุก 5 นาที (ห่างขึ้นถ้าเครื่องนั้นใช้เวลาอ่านนาน) และส่งให้ manager เฉพาะเมื่อมีอะไรเปลี่ยน เช่น RAID set ที่ member หลุด หรือมีดิสก์เพิ่ม ไม่เขียนอะไรลงดิสก์ | `source.open`, `inventory` |
| บันทึกการเขียน | สร้าง trace instance ส่วนตัว `instances/hcimig` (mode 0700) ใต้ `/sys/kernel/tracing` หรือ `/sys/kernel/debug/tracing` ถ้ายังไม่ได้ mount ไว้ จะ mount tracefs (หรือ debugfs) ที่นั่นและ unmount ตอนปิด ใช้ event `block/block_bio_queue` และ `block/block_rq_complete` กรองการอ่านออก buffer 1–8 MiB ต่อ CPU ไม่โหลด kernel module และไม่รันโปรแกรมอื่น self-test เขียน marker ลง `trace_marker` instance ที่ค้างจากการ crash จะถูกลบเมื่อเริ่มครั้งถัดไป ต้องใช้ root และเคอร์เนลที่มี trace instance (3.10 ขึ้นไป) | `source.record-*` |
| Flush | ทุกรอบการคัดลอกที่ไม่แช่แข็ง รวมรอบสุดท้าย: รัน `sync` หนึ่งครั้ง เพื่อให้ข้อมูลที่ Linux ยังถือไว้ในหน่วยความจำลงดิสก์ก่อนอ่าน ไม่มีใครถูกหยุดเขียน ถ้า `sync` นานเกินหนึ่งนาทีจะไม่รอ นี่คือค่าเริ่มต้นของ agent บน Linux ตั้งแต่ 2026-12-09: เพียงพอสำหรับการทดลอง และสำหรับงานจริงเมื่อหยุดบริการก่อน cutover |
| แช่แข็ง | เฉพาะรอบสุดท้าย และเฉพาะเมื่อเปิด "พักการเขียนระหว่างรอบสุดท้ายด้วย" (ปิดเป็นค่าเริ่มต้นสำหรับ agent บน Linux ตั้งแต่ 2026-12-09 เพราะการแช่แข็งทำให้ทุกโปรแกรมที่เขียนข้อมูลต้องรอจนรอบสุดท้ายจบ) รัน `sync` แล้ว `FIFREEZE` บน mount แบบ ext2/3/4, xfs, btrfs, reiserfs, jfs และ f2fs ที่อยู่บน `/dev` จากลึกสุดก่อน `/` ท้ายสุด guard process `hcimig thaw-guard <minutes> <mounts>` จะปลดให้ถ้า agent ตาย หรือเมื่อครบ `--freeze-max` (ค่าเริ่มต้น 60 นาที) รอบสุดท้ายที่ guard ปลดกลางทางแบบนี้จะ**ไม่ถูกใช้**: รอบจบด้วย error ก่อนที่ VM ใหม่จะปรับระบบ ("released by the freeze time limit") ไม่มีการสลับ และต้องเริ่ม Cutover ใหม่ (ข้อมูลที่อ่านหลังปลดไม่ได้มาจากเวลาเดียวกัน สร้างเมื่อ 2026-12-05 ทดสอบกับ engine ด้วยตัวจำลอง ยังไม่ได้ทดสอบกับการแช่แข็งจริงที่หมดเวลา) ปลดเมื่อ VM ใหม่ยืนยันว่าเขียนและ sync ครบทุกดิสก์แล้ว | `source.freeze`, `source.thaw` |

การแช่แข็งค้างอยู่เฉพาะช่วงที่การคัดลอกรอบสุดท้ายอ่านดิสก์ เมื่อ VM ใหม่ยืนยันว่าเขียนและ sync ครบทุกดิสก์แล้ว agent จะปลด
file system ทันที การปรับระบบบน VM ใหม่ (หัวข้อ 5) ทำหลังจากนั้นและไม่อ่านอะไรจากเครื่องต้นทางอีก แอปพลิเคชันจึงไม่ต้องรอ
สิ่งที่แอปพลิเคชันเขียนหลังการปลดจะไม่อยู่บน VM ใหม่ ถ้าห้ามมีการเขียนหลังการคัดลอกรอบสุดท้าย ให้หยุดแอปพลิเคชัน หรือเลือกตัด
เครือข่ายหรือปิดเครื่องต้นทาง ค่าของ guard จำกัดเวลาแช่แข็งสูงสุดถ้า agent ตาย ตัวอ่านแบบอื่นก็เช่นกัน: snapshot ของ VMware
(quiesce หรือไม่ก็ตาม) shadow copy ของ Windows และ checkpoint ของ Hyper-V ของรอบสุดท้ายถูกปล่อยในจังหวะเดียวกัน ระหว่างที่
VM ใหม่ปรับระบบ

### 1.3a อ่าน software RAID เป็นดิสก์ธรรมดา (ค่าเริ่มต้น; รันใน lab เมื่อ 2026-12-06 กับ CentOS 6.6 และ Rocky 9.6)

เครื่อง Linux ต้นทางที่ทำ mirror หรือ stripe ข้อมูลเอง (ชุด md RAID) ไม่จำเป็นต้องทำแบบนั้นบนแพลตฟอร์มใหม่
ซึ่งเก็บสำเนาของทุกดิสก์เสมือนอยู่แล้ว: RAID ใน VM ทำให้เขียนซ้ำสองรอบ ใช้พื้นที่สองเท่า และ rebuild ตัวเองตอนเปิดครั้งแรก
ดังนั้นโดยค่าเริ่มต้น แต่ละชุดที่ agent เปลี่ยนได้จะไปถึงเป็น **ดิสก์ธรรมดาหนึ่งลูกที่มีข้อมูลเดิม** และไม่คัดลอกสมาชิกของชุด
เป็นตัวเลือกรายเครื่อง แสดงในฟอร์มตั้งค่าเฉพาะเครื่องที่มีชุดแบบนี้ ("เปลี่ยน software RAID เป็นดิสก์ธรรมดา" ติ๊กไว้
เอาเครื่องหมายออกเพื่อคัดลอกชุดพร้อมดิสก์ตามเดิม) และ `--raid as-is` ใน `hcimig ctl create`
บันทึกของเครื่องบอกว่าเลือกแบบใดและแต่ละชุดกลายเป็นอะไร

| ส่วน | สิ่งที่เกิดขึ้น |
|---|---|
| บนต้นทาง | ไม่เปลี่ยนอะไร agent อ่าน `/dev/mdN` ซึ่งเป็นอุปกรณ์ที่ระบบที่ทำงานอยู่ใช้แสดงข้อมูลของชุดเอง แบบอ่านอย่างเดียว แทนดิสก์สมาชิกของชุด ชุดที่ degraded ก็อ่านได้ครบผ่านอุปกรณ์นี้ UUID ของชุดอ่านจาก `/sys/block/mdN/md/uuid` หรือถ้า kernel ไม่มี อ่าน 4 KiB จาก superblock ของสมาชิกหนึ่งตัว การย้ายเก็บ UUID นี้ไว้และตามชุดด้วย UUID: Linux ให้หมายเลขใหม่แก่ชุดที่ไม่มีหมายเลขของตัวเองทุกครั้งที่เริ่มระบบ (`md127`, `md126`, ...) ดังนั้นหลังต้นทาง restart ชุดจะถูกอ่านจากหมายเลขที่มันได้ในตอนนั้น และบันทึกของการย้ายจะบอกเรื่องนี้หนึ่งครั้ง |
| ชุดใดบ้าง | ชุด md ทุกชุดที่ start อยู่ **ยกเว้น**: ชุดที่ระบบใช้เริ่มทำงาน (มี `/`, `/boot`, `/boot/efi` หรือ `/usr` หรือ command line ของ kernel ระบุถึงด้วยชื่ออุปกรณ์หรือ `rd.md.uuid`), firmware RAID (IMSM, DDF), ชุดที่สร้างบนชุดอื่นหรือเป็นส่วนของชุดอื่น, ชุดที่สมาชิกไม่ใช่ partition ของดิสก์ในการย้าย และทุกชุดบนระบบที่ไม่แสดงว่า root file system อยู่บนอะไร (kernel ก่อน 2.6.27: Red Hat / CentOS 5 และเก่ากว่า หรือ root ที่ mount จากชื่อที่ไม่มีอุปกรณ์จริง) ชุดเหล่านั้นคัดลอกตามเดิม และ pre-check บอกชื่อแต่ละชุดพร้อมเหตุผล |
| ดิสก์ของ VM ใหม่ | หนึ่งลูกต่อชุดที่เปลี่ยน ขนาดเท่าชุด (สิ่งที่ `/dev/mdN` มี: file system, LVM volume หรือ partition table โดยไม่เพิ่ม table) ดิสก์ต้นทางที่มีแต่สมาชิกของชุดที่เปลี่ยนจะไม่ถูกคัดลอก ดิสก์ต้นทางที่มีอย่างอื่นด้วยยังคัดลอก โดยอ่านส่วนของสมาชิกเป็นศูนย์: partition ยังอยู่แต่ว่าง รวมทั้ง superblock ของชุด VM ใหม่จึงประกอบสำเนาเก่าของชุดขึ้นมาอีกไม่ได้ |
| การคัดลอกครั้งถัดไป | การเขียนลงชุดที่อ่านเป็นดิสก์ธรรมดาถูกบันทึกที่อุปกรณ์ของชุดเอง (`/sys/block/mdN`, kernel 3.10 ขึ้นไป ตรวจกับตัวนับของ kernel เหมือนดิสก์อื่น; รันใน lab บน kernel 5.14 กับชุด RAID 1 และ RAID 5 ที่ถูกเขียนตลอดเวลา: การเทียบทุก block หลังจากนั้นไม่พบสิ่งใดที่บันทึกไม่ได้ระบุไว้): การคัดลอกครั้งถัดไปอ่านเฉพาะส่วนที่ถูกเขียนลงชุดตั้งแต่ครั้งก่อน สิ่งที่ md เขียนลงสมาชิกเอง (rebuild, superblock) ไม่เปลี่ยนข้อมูลของชุด ถ้าใช้หรือตรวจบันทึกไม่ได้ (kernel เก่ากว่า หรือชุดที่ kernel ไม่เก็บตัวนับ) ทุกครั้งจะเทียบดิสก์นั้นทั้งลูกและบอกไว้ ถ้าตัวนับของดิสก์ใต้ชุดไม่เปลี่ยนตั้งแต่ครั้งก่อน จะไม่อ่านซ้ำ บนดิสก์ต้นทางที่คัดลอกโดยส่วนของสมาชิกเป็นศูนย์ การเขียนในส่วนของสมาชิกจะไม่ถูกอ่าน |
| บน VM ใหม่ | ดู `finalize.scan`, `finalize.fstab` ใน 4.2: ชื่อของชุดใน `fstab`, `crypttab` และไฟล์ของ boot loader เปลี่ยนเป็น `UUID=` และบรรทัด `ARRAY` ของชุดใน `mdadm.conf` ถูกทำเป็น comment ชื่อที่ตามไปให้คือ `/dev/mdN`, ทุกชื่อที่เครื่องต้นทางรายงานสำหรับชุดนั้น, `/dev/md/NAME` ที่สร้างจากชื่อของชุดเอง (แม้ link นั้นจะไม่มีบนเครื่องต้นทางในขณะนั้น) และชื่อที่ `mdadm.conf` ของระบบเองตั้งให้ชุด (หาจาก UUID ของชุด อ่านก่อนทำบรรทัดเป็น comment) พร้อมพาร์ทิชันของแต่ละชื่อ (`mdNpM`, `NAMEpM`, `NAMEM`) |
| ถ้าต้นทางเปลี่ยน | ชุดที่ถูก stop หรือเอาออกหลังตั้งค่า ทำให้การคัดลอกครั้งถัดไปล้มเหลวพร้อมเหตุผลนั้น ก่อนอ่านอะไร ไม่มีการสลับไปเป็น "ตามเดิม" เอง ให้เอาเครื่องออกแล้วตั้งค่าใหม่ |

**Windows: volume บน dynamic disk (สร้างเมื่อ 2026-12-07; รันใน lab วันเดียวกันบนระบบเดียว คือ Windows Server 2022 ที่มี volume ห้าตัวครบห้าแบบบน dynamic disk สี่ลูก; ยังไม่ได้รันบน Windows รุ่นอื่น)**
ตัวเลือกเดียวกัน ค่าเริ่มต้นเดียวกัน สำหรับเครื่องต้นทาง Windows ที่อ่านด้วย agent

| ส่วน | สิ่งที่เกิดขึ้น |
|---|---|
| บนเครื่องต้นทาง | ไม่เปลี่ยนอะไร agent อ่าน volume แต่ละตัวผ่านอุปกรณ์ของ volume เอง (`\\?\Volume{...}`) และอ่านจาก shadow copy ของ volume นั้นเหมือน volume NTFS ทุกตัว แบบอ่านอย่างเดียว แทนการอ่าน dynamic disk ที่ volume วางอยู่ เพื่อการตัดสินใจ agent อ่าน partition table ของดิสก์แต่ละลูก (dynamic disk คือ MBR partition ชนิด 0x42 หรือ GPT partition สองชนิดของ disk management ของ Windows) อ่าน sector แรกและความยาวของ volume แต่ละตัว และรัน `diskpart` ด้วยคำสั่งเดียวคือ `list volume` |
| volume ใดบ้าง | volume ทั้งหมดของเครื่องที่อยู่บน dynamic disk หรือไม่เปลี่ยนเลย: dynamic disk ทุกลูกเก็บรายการ volume และดิสก์ทั้งหมดของกลุ่ม ถ้าคัดลอก dynamic disk ไปพร้อมดิสก์ธรรมดา Windows จะแสดง volume ที่เปลี่ยนแล้วซ้ำอีกครั้งในสถานะล้มเหลว **ไม่เปลี่ยนเลย** เมื่อมี volume ใด: เป็นที่อยู่ของ Windows เอง หรืออยู่บนดิสก์ที่เครื่องใช้เริ่มทำงานได้; ไม่ใช่ NTFS; มี file system ที่สร้างสำหรับ sector ที่ไม่ใช่ 512 ไบต์ หรือไม่พอดีกับความยาวของ volume; มีชิ้นส่วนอยู่บนดิสก์ที่ไม่อยู่ในการย้าย; หรือเมื่อ `diskpart` แสดงจำนวน volume ไม่เท่ากับที่เปิดได้ (volume ที่ล้มเหลวไม่มีอุปกรณ์และจะถูกทิ้งไว้) หรือถาม `diskpart` ไม่ได้ ในกรณีเหล่านี้ดิสก์ทุกลูกถูกคัดลอกตามเดิม และ pre-check ระบุ volume แต่ละตัวพร้อมเหตุผล |
| ดิสก์ของ VM ใหม่ | หนึ่งลูกต่อ volume ขนาดเป็นจำนวนเต็ม GiB: GPT partition table ที่ hcimig สร้าง แล้วตั้งแต่ 1 MiB เป็น partition ชนิด basic data หนึ่งตัว ยาวเท่า volume พอดี บรรจุสิ่งที่ volume มี ไม่ว่า volume จะประกอบแบบใด (simple, extended, spanned, striped, mirrored, RAID-5) id ของ partition ใน table คือ id ของ volume เอง Windows ผูก drive letter และโฟลเดอร์ mount ไว้กับ id นั้น VM ใหม่จึงแสดง volume ด้วยตัวอักษรและโฟลเดอร์เดิมโดยไม่แก้ registry (ลองด้วยมือบน Windows Server 2022 ด้วยไฟล์ virtual disk เมื่อ 2026-12-06; ในการรันใน lab เมื่อ 2026-12-07 volume ทั้งห้าตัว ซึ่งตัวหนึ่ง mount ในโฟลเดอร์ด้วย ขึ้นมาด้วยตัวอักษร label และโฟลเดอร์เดิม ตรวจไฟล์แล้วถูกต้อง) table เป็นไบต์ชุดเดิมทุกครั้งที่คัดลอก ตัว dynamic disk ไม่ถูกคัดลอก ดิสก์ที่ไม่ใช่ dynamic คัดลอกตามปกติ |
| การคัดลอกครั้งถัดไป | บันทึกการเขียนของ Windows เก็บต่อดิสก์จริง สำหรับ volume ที่ชิ้นส่วนเรียงใน volume แบบต่อเนื่องหรือแบบ stripe (simple, extended, spanned, striped, mirrored; ถาม Windows ว่าไบต์ของแต่ละชิ้นอยู่ตรงไหน และตรวจคำตอบหลายร้อยจุด) สิ่งที่ถูกเขียนภายในชิ้นส่วนจะถูกอ่านเป็นการเขียนลงดิสก์ธรรมดาของ volume นั้น การคัดลอกครั้งถัดไปจึงอ่านเฉพาะส่วนนั้นกับตัวอย่างสำหรับตรวจ (สร้างเมื่อ 2026-12-07; รันใน lab วันเดียวกันบน Windows Server 2022: ขณะที่มีการเขียนลงทุก volume การคัดลอกครั้งถัดไปอ่าน volume แบบนี้ทั้งสี่ตัวตามบันทึก และการเทียบทุก block ไม่พบส่วนที่บันทึกพลาด; ระบบเดียว ยังไม่ได้รันบน Windows รุ่นอื่น) เพื่อการนี้ dynamic disk ที่ volume วางอยู่ถูกเพิ่มเข้าในบันทึกการเขียนของ agent (อ่านอย่างเดียว เหมือนดิสก์ทุกลูก) volume แบบ RAID-5 ซึ่งตำแหน่งของไบต์ขึ้นกับตำแหน่ง parity ไม่มีบันทึก: ทุกครั้งที่คัดลอกจะเทียบดิสก์ของมันทั้งลูก โดยอ่านส่วนที่ file system ใช้ และการคัดลอกบอกเช่นนั้น volume ที่ชิ้นส่วนไม่อยู่ที่เดิมเทียบกับการคัดลอกครั้งก่อน (เพิ่มหรือถอด mirror, ย้ายชิ้นส่วน) จะถูกเทียบทั้งลูกหนึ่งครั้ง |
| บน VM ใหม่ | ไม่เปลี่ยนอะไรใน Windows เพื่อการนี้ นอกจากสิ่งที่ Windows ที่ย้ายมาและมีดิสก์มากกว่าหนึ่งลูกทุกเครื่องได้รับ: นโยบายดิสก์ใหม่เป็น "online" สำหรับการเปิดเครื่องครั้งแรก เพื่อให้ดิสก์ใหม่ขึ้นมาเอง แล้วตั้งกลับ (หัวข้อ 4, `fix_disks_online`) ก่อนสร้างส่วนนี้ การรันครั้งแรกใน lab ปล่อยดิสก์แบบนี้หนึ่งในห้าลูกให้ offline; เมื่อมีส่วนนี้ การรันครั้งที่สองมีดิสก์ทั้งห้าลูก online ตั้งแต่เปิดเครื่องครั้งแรก |
| ถ้าต้นทางเปลี่ยน | volume ที่ถูกขยายหรือย่อจนดิสก์ธรรมดาของมันต้องมีขนาดอื่น หรือ volume ที่หายไป ทำให้การคัดลอกครั้งถัดไปล้มเหลวพร้อมเหตุผลนั้นก่อนอ่านอะไร ให้เอาเครื่องออกแล้วตั้งค่าใหม่ |

ยังไม่ได้สร้าง: ระบบ Windows บน dynamic disk และ volume ที่ไม่ใช่ NTFS (คัดลอกตามเดิม), บันทึกการเขียนสำหรับ volume แบบ RAID-5 ของ Windows ที่อ่านเป็นดิสก์ธรรมดา, ชุดที่ระบบใช้เริ่มทำงาน, boot image และตัวอ่านผ่านแพลตฟอร์ม
(ไม่ส่งแผน จึงคัดลอกตามเดิม)

### 1.4 การอัปเดตตัวเอง

- manager สั่งเฉพาะเมื่อ agent ทำงานเป็น service รายงาน release ที่เก่ากว่า และไม่มีการคัดลอกที่กำลังทำหรือกำลังจะเริ่ม
  ลองไม่เกิน 3 ครั้งต่อเวอร์ชันของ manager ห่างกันครั้งละหนึ่งชั่วโมง ปิดได้ใน Settings โดยตั้ง `agent_auto_update`
  เป็น false (เก็บเป็น `no_agent_auto_update`)
- agent ดาวน์โหลด `/dl/auto?...` จาก manager ผ่านการเชื่อมต่อที่ pin ไว้ ลงที่ `/usr/local/sbin/hcimig.new` (0755
  ไม่เกิน 512 MB) รันหนึ่งครั้งเพื่อตรวจเวอร์ชัน แล้ว rename ทับโปรแกรมเดิม จากนั้นจบด้วย exit code 4 และ service เริ่มโปรแกรมใหม่
- trail: `agent.update`, `agent.updated`, `agent.update-failed`

### 1.5 Cutover

จะไม่ทำอะไรกับเครื่องต้นทางถ้าไม่มีคนเลือกไว้ ("The source machine at cutover"):

| ตัวเลือก | agent ทำอะไร | ค้าง? | ย้อนกลับ |
|---|---|---|---|
| `keep` (ค่าเริ่มต้น และใช้เมื่อไม่ได้เลือก) | ไม่ทำอะไร | | |
| `disconnect` | หลัง 10 วินาที: `nmcli networking off` ถ้า NetworkManager ทำงานอยู่ แล้ว `ip link set dev <card> down` ทุกการ์ดยกเว้น `lo` ไม่แก้ไฟล์ตั้งค่าใด | มี NetworkManager: ค้างข้ามการรีสตาร์ต ไม่มี: **การ์ดกลับมาเมื่อรีสตาร์ต** (บันทึกเขียนเป็นตัวพิมพ์ใหญ่) | `nmcli networking on` หรือ `ip link set dev <card> up` |
| `shutdown` | มี systemd: `systemd-run --on-active=10 ... systemctl poweroff` ไม่มี: `shutdown -h +1` | ค้าง | เปิดเครื่อง |

เมื่อมี agent และเปิด "Remove the agent" (ค่าเริ่มต้น) ลำดับคือลบ agent ก่อน แล้วจึง disconnect หรือ shutdown (หัวข้อ 5)

### 1.6 หลังจบงาน

เมื่อเปิด "Remove the agent from the source after cutover" (ค่าเริ่มต้น) manager ส่งคำสั่ง `uninstall` (ขั้นตอน
`cleanup.agent`) agent รอการคัดลอกที่กำลังทำไม่เกินหนึ่งนาที ถ้ายังไม่จบจะปฏิเสธ แล้วลบ:

- ในโฟลเดอร์ spool ลบเฉพาะ `events.jsonl[.N]`, `state.json[.tmp]` และ `agent.log[.N]` ไฟล์อื่นเก็บไว้และรายงาน
- service: `systemctl disable`, unit, `daemon-reload` และบรรทัดที่ลงท้ายด้วย `# hcimig-agent` ใน `/etc/rc.local`
  ถ้าไม่มี systemd ลบ `loop.pid` และ `agent.pid` ใน `/var/lib/hcimig` ด้วย การถอนด้วยมือ (`hcimig agent --uninstall`
  หัวข้อ 9) จะหยุด agent ที่ทำงานอยู่ด้วย: `systemctl stop hcimig-agent` หรือถ้าไม่มี systemd ส่งสัญญาณหยุดปกติ
  ไปยัง process ใน `agent.pid` (เฉพาะเมื่อ command line ของมันมีคำว่า hcimig) ส่วน agent ที่ถอนตัวเองตามคำสั่งของ
  manager จะจบเอง ซึ่งทำให้ loop จบด้วย (loop ที่ build ก่อน 2026-12-05 เริ่มไว้จะไม่จบแบบนั้น: agent จะส่งสัญญาณหยุด
  ให้ เมื่อ process แม่ของมันเป็น shell ที่รัน loop นั้นหรือ `rc.local`)
- ไฟล์ node
- โปรแกรม เฉพาะเมื่อชื่อขึ้นต้นด้วย `hcimig` และเป็นไฟล์ธรรมดา
- โฟลเดอร์ว่างที่ชื่อ `hcimig*`

ไม่ตาม symbolic link เลย ผลลัพธ์ (`removed`, `partial` หรือ `refused`) และรายการที่เหลือจะรายงานให้ manager

ถ้าปิด "Remove the agent" ทุกอย่างในข้อ 1.1 ค้างอยู่และ agent ยังทำงานต่อ

### 1.7 ลบด้วยมือ

```
sudo /usr/local/sbin/hcimig agent --uninstall
sudo /usr/local/sbin/hcimig agent --uninstall --log-spool /root/.cache/hcimig/log-spool-<hex>
```

แสดงหนึ่งบรรทัดต่อรายการ (`removed`, `not found`, `LEFT`) และ `result: <state>` จบด้วย exit 1 ถ้าลบไม่ครบ
ส่วน "Clean up" ในหน้าของเครื่องแสดงคำสั่งที่ตรงกับเครื่องนั้นเมื่อ agent ออฟไลน์

---

## 2. เครื่องต้นทางที่ใช้ agent บน Windows

### 2.1 การติดตั้ง

คำสั่งติดตั้งรันด้วย PowerShell (2.0 ขึ้นไป) ดาวน์โหลด `hcimig.exe` ลงโฟลเดอร์ปัจจุบันแล้วรัน
`hcimig.exe agent --manager '<url>'` เมื่อรันในฐานะ Administrator จะติดตั้งตัวเอง แล้วคำสั่งจะลบ
`hcimig.exe` ที่ดาวน์โหลดมาออกจากโฟลเดอร์ปัจจุบัน (โปรแกรมที่ติดตั้งเป็นสำเนาของตัวเอง)
ถ้าไม่ได้ติดตั้งอะไร ไฟล์ที่ดาวน์โหลดจะยังอยู่

| รายการ | path หรือชื่อ | หมายเหตุ |
|---|---|---|
| โปรแกรม | `%ProgramFiles%\hcimig\hcimig.exe` | คัดลอกผ่าน `hcimig.exe.new` แล้ว rename |
| ไฟล์ node | `%ProgramData%\hcimig\node.json` | เนื้อหาเหมือน Linux ตั้ง ACL ด้วย `icacls`: โฟลเดอร์ `/inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F` ไฟล์ `*S-1-5-18:F *S-1-5-32-544:F` (เฉพาะ SYSTEM และ Administrators) |
| scheduled task | `hcimig-agent` (`%SystemRoot%\System32\Tasks\hcimig-agent`) | สร้างจาก `%ProgramData%\hcimig\task.xml` (ลบทิ้งหลังใช้) ด้วย `schtasks /Create /XML /F` แล้ว `/Run` มี trigger สองตัว: ตอน Windows เริ่มทำงาน และทุกหนึ่งนาที รันเป็น SYSTEM (`S-1-5-18`) สิทธิ์สูงสุด ไม่จำกัดเรื่องแบตเตอรี่ ไม่จำกัดเวลา รีสตาร์ตทุกนาทีเมื่อล้มเหลว (999 ครั้ง) ทีละ instance: ขณะที่ agent ทำงานอยู่ trigger ทุกนาทีไม่ทำอะไร และ agent ที่ถูกสั่งจบหรือล่มจะถูกเริ่มใหม่ภายในหนึ่งนาที agent ที่ติดตั้งด้วย build ก่อนหน้า (มีแต่ trigger ตอนเริ่ม Windows) เมื่ออัปเดตตัวเองแล้วจะสร้าง task ใหม่หนึ่งครั้งด้วย command line เดิมพร้อม trigger ตัวที่สอง และบันทึกไว้ใน log ของตัวเอง ถ้ามี service agent ตัวที่สองบนเครื่องเดียวกัน ตัวนั้นจะจบทันที (named lock ของ Windows: `Global\hcimig-agent-service`) คำอธิบายบอกวิธีลบ |

ตัวติดตั้งรอ process เริ่มไม่เกิน 30 วินาที และรอ service รายงานตัวไม่เกิน 10 นาที ถ้าไม่สำเร็จจะรายงาน `schtasks /Query /V`
และท้าย spool

### 2.2 ช่วงว่าง

เหมือน Linux: ติดต่อออกด้วย HTTPS อย่างเดียว ไม่เปิด port รอรับ task รันเป็น SYSTEM จึงเก็บ spool ไว้ที่
`%SystemRoot%\System32\config\systemprofile\AppData\Local\hcimig\log-spool-<hex>\`

### 2.3 การคัดลอก

| ส่วน | เกิดอะไรขึ้น | ขั้นตอน |
|---|---|---|
| การอ่าน | อ่านตรงจาก `\\.\PhysicalDriveN` inventory (ดิสก์ volume ค่าใน registry) จะอ่านซ้ำทุก 5 นาทีระหว่างที่ไม่มีการคัดลอก (ห่างขึ้นถ้าใช้เวลาอ่านนาน) และส่งให้ manager เฉพาะเมื่อมีอะไรเปลี่ยน ไม่เขียนอะไรลงดิสก์ | `source.open`, `inventory` |
| VSS | shadow copy หนึ่งชุดต่อ volume แบบ fixed ที่เป็น NTFS หรือ ReFS ผ่าน WMI `Win32_ShadowCopy.Create(<volume>, 'ClientAccessible')` เขียน id ไว้ที่ `%ProgramData%\hcimig\shadows.txt` (0600) ลบเมื่อจบรอบ ของที่ค้างจากการ crash ลบตอนเริ่มรอบถัดไป | `source.vss` |
| NTFS bitmap | อ่าน bitmap ของ cluster ว่างของแต่ละ volume NTFS จาก shadow copy (`FSCTL`) พื้นที่ว่างจึงไม่ถูกอ่านหรือส่ง | |
| page file และ hibernation file | ไม่อ่าน เหมือนพื้นที่ว่าง: `pagefile.sys` และ `swapfile.sys` ที่ root ของแต่ละ volume NTFS, page file อื่นที่ registry ระบุ (`Session Manager\Memory Management`: `ExistingPageFiles`, `PagingFiles`) และ `hiberfil.sys` ตำแหน่งบนดิสก์ถามจาก shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, อ่านอย่างเดียว) บน VM ใหม่ไฟล์เหล่านี้ยังอยู่ตามขนาดเดิมแต่เนื้อหาเป็นศูนย์ Windows จะจัดเตรียมใหม่เมื่อเริ่มครั้งแรก **crash dump ที่ค้างอยู่ใน page file หลัง blue screen จะไม่ถูกนำไปด้วย** ใช้กับไฟล์ธรรมดาที่มีเครื่องหมาย system เท่านั้น: link, โฟลเดอร์, ไฟล์ที่ถูกบีบอัด หรือไฟล์ทั่วไปที่ใช้ชื่อนี้จะถูกคัดลอกทั้งหมด และบันทึกจะบอกเหตุผล registry ถูกอ่านเท่านั้น ไม่ถูกแก้ไข | `source.vss` (field `files`, `fs_files_not_read`) |
| ชื่อไฟล์ในบันทึก | เมื่อพบ block ที่ต่างกันแต่บันทึกการเขียนไม่ได้ระบุไว้ agent จะถาม shadow copy ว่าไฟล์ใดถือ block เหล่านั้น ไม่เกิน 32 block (`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, อ่านอย่างเดียว) และใส่ชื่อ path ไม่เกิน 8 ชื่อในคำเตือน (Windows 7 / 2008 R2 ไม่ตอบคำถามนี้สำหรับ shadow copy คำเตือนจะบอกไว้ พร้อมหมายเลข cluster สำหรับ `fsutil volume querycluster`) ชื่อ path เหล่านี้ไปถึง manager, trail และ diagnostics bundle ส่วนเนื้อหาไฟล์ไม่ถูกส่ง | `disk.send`, `source.record-wrong` (field `owners`) |
| บันทึกการเขียน | ETW kernel session ชื่อ `hcimig write tracking` (Windows 8 ขึ้นไป แบบ private system logger เลือกตามเวอร์ชันของ Windows คือ 6.2 ขึ้นไป) event ของ disk I/O session ที่ค้างจากครั้งก่อนจะถูกหยุดแล้วเริ่มใหม่ Windows 7 / 2008 R2: ใช้ `NT Kernel Logger` เฉพาะเมื่อไม่มีโปรแกรมอื่นใช้อยู่ พร้อม marker `%ProgramData%\hcimig\kernel-logger-started` ถ้ามีโปรแกรมอื่นใช้ บันทึกการเขียนจะปิดสำหรับการคัดลอกครั้งนั้น บันทึกของงานบอกไว้ และการคัดลอกครั้งถัดไปจะลองใหม่ (task ของ Windows เองใช้ session นี้ครั้งละไม่กี่นาที) ถ้ามีสิ่งอื่นมาหยุด session ของ hcimig hcimig จะไม่สั่งหยุด session ชื่อนั้นอีก (ตอนนั้นอาจเป็นของโปรแกรมอื่นแล้ว) ลบ marker ของตัวเอง และเริ่ม session ใหม่ในการคัดลอกครั้งถัดไป ซึ่งจะเปรียบเทียบทั้งดิสก์ buffer 64 KB รวมไม่เกิน 32 MiB self-test เขียนไฟล์ 1 MiB `%ProgramData%\hcimig\write-tracking-test.bin` (ต้องอยู่บน NTFS) และ trace ต้องเห็นการเขียนนั้น session, marker และไฟล์ทดสอบถูกลบเมื่อ agent หยุด และเมื่อถอน hcimig: ตัวลบจะหยุดบันทึกการเขียนก่อน และหยุด session ที่ agent ซึ่งถูกปิดแบบบังคับทิ้งไว้ด้วย (`NT Kernel Logger` เฉพาะเมื่อ marker บอกว่า hcimig เป็นผู้เริ่ม) | `source.record-*` |
| พื้นที่ว่างที่ถูกนำไปใช้ | การคัดลอกที่อาศัยบันทึกการเขียนจะอ่านพื้นที่ที่เคยเป็นพื้นที่ว่าง (หรือ page file) ตอนการคัดลอกครั้งก่อนและตอนนี้เป็นของไฟล์ด้วย ไม่ว่าจะมีการเขียนหรือไม่: บน VM ใหม่ตรงนั้นเป็นศูนย์ และ Windows แจก cluster ให้ไฟล์ได้โดยไม่เขียน (ไฟล์ที่ถูกขยายก่อนมีข้อมูล, พื้นที่เก็บของ shadow copy) agent เก็บรายการของการคัดลอก 8 ครั้งล่าสุดไว้ในหน่วยความจำ ไม่มีการเขียนอะไรลงบนต้นทางเพื่อการนี้ | `source.changed-areas` |
| พื้นที่เก็บ shadow copy | (บน volume ที่ประกอบจากหลายดิสก์ เช่น mirror, spanned, striped ของ Windows เอง ไฟล์ boot status `\Boot\bootstat.dat` และ `<system root>\bootstat.dat` ถูกอ่านทุกครั้งที่ copy และไม่ถูกใช้ตรวจ write record เช่นเดียวกับ catalogue ด้านล่าง: โปรแกรมบูตของ Windows เขียนไฟล์นี้ลงดิสก์เดียว สองฝั่งของ mirror จึงต่างกันตรงนั้นโดย Windows ไม่เห็นการเขียน พบใน lab บน Windows Server 2022) ไฟล์ที่ Windows ใช้เก็บ shadow copy (`System Volume Information\*{3808876b-c176-4e48-b7ae-04046e6cc752}`) ถูกค้นหาบน shadow copy แต่ละตัว (อ่านรายชื่อไฟล์ในโฟลเดอร์ และ `FSCTL_GET_RETRIEVAL_POINTERS`, อ่านอย่างเดียว) Windows ไม่ยอมให้ใครเปิดไฟล์เหล่านี้ รวมถึง SYSTEM เว้นแต่โปรแกรมจะมี backup privilege: agent จึงเปิดใช้ `SeBackupPrivilege` ใน process ของตัวเองเพื่อการนี้ (ไม่มีการเปลี่ยนแปลงใดบนเครื่อง และสิ้นสุดพร้อม process) **ไฟล์ store ของ shadow copy แต่ละตัว (`{id ของมัน}{3808876b-…}`) ไม่ถูกอ่าน เหมือน page file: บน VM ใหม่ไฟล์เหล่านี้มีอยู่ตามขนาดเดิม แต่เนื้อหาเป็นศูนย์** Windows เองระบุไฟล์เหล่านี้ว่าไม่ต้องสำรอง (`FilesNotToBackup`) และ Windows จะทิ้ง shadow copy ของ volume ที่ถูกคัดลอกตอนเปิด VM ใหม่ครั้งแรก ไม่ว่าจะคัดลอกอะไรไปก็ตาม (พบในการย้าย Windows Server 2022 สามครั้ง: Volsnap event 29 "the shadow copies of volume C: were aborted during detection") **restore point และ previous versions ของต้นทางจึงไม่ตามไปด้วย ต้นทางยังเก็บของตัวเองไว้ และ Windows จะสร้างใหม่บน VM ใหม่** ไฟล์ store ที่ว่างเปล่าจะค้างอยู่ใน `System Volume Information` บน VM ใหม่ และกินพื้นที่ว่างของ volume ตามขนาดของมัน (lab, Windows Server 2022: 35 ไฟล์ 4.2 GiB จาก volume 40 GiB) ตั้งแต่ release ถัดจาก 76 VM ใหม่จะลบไฟล์เหล่านี้เองตอนเปิดครั้งแรก (ดูแถว `drop_dead_shadow_storage` ในหัวข้อ 4 "VM ใหม่") ส่วน catalogue (ไฟล์ที่ชื่อ `{3808876b-…}` อย่างเดียว ขนาดเล็ก) ถูกอ่านทุกรอบเหมือนไฟล์ทั่วไป และไม่ใช้เป็นจุดตรวจสอบบันทึกการเขียน ถ้าหา store ตัวใดบน shadow copy ไม่พบ บันทึกของการคัดลอกจะบอกไว้ ไฟล์นั้นถูกอ่านเหมือนไฟล์ทั่วไป และความแตกต่างที่พบในไฟล์นั้นจะทำให้เปรียบเทียบทุก block จนถึง release 74 store ถูกอ่านซ้ำทุกรอบ (2.6 ถึง 4 GiB ต่อรอบบน Windows Server 2022 ของ lab) | `source.vss` (ฟิลด์ `files`, `fs_files_not_read`) |

flag ของ agent `--no-snapshot` อ่านดิสก์ขณะทำงานโดยไม่ใช้ VSS ("crash-consistent at best") manager ไม่เคยส่ง flag นี้
ต้องมีคนเริ่ม agent ด้วย flag นี้เอง

### 2.4 การอัปเดตตัวเอง

เหมือน Linux ต่างกันหนึ่งข้อ: Windows แทนที่โปรแกรมที่กำลังรันไม่ได้ จึง rename โปรแกรมเก่าเป็น
`%ProgramFiles%\hcimig\hcimig.exe.old` แล้ววางตัวใหม่แทน agent จบด้วย exit code 4 และ
`cmd /c ping -n 6 127.0.0.1 >nul & schtasks /Run /TN hcimig-agent` ที่แยกออกไปจะเริ่ม task ใหม่

`hcimig.exe.old` จะอยู่จนกว่าการอัปเดตครั้งถัดไปจะแทนที่ หรือจนกว่าจะถอน hcimig: ตัวลบจะลบไฟล์นี้พร้อมกับโปรแกรม
(และ task สำหรับลบในหัวข้อ 2.6 จะลบให้ถ้าตอนนั้นยังลบไม่ได้)

### 2.5 Cutover

| ตัวเลือก | agent ทำอะไร | ค้าง? | ย้อนกลับ |
|---|---|---|---|
| `keep` (ค่าเริ่มต้น) | ไม่ทำอะไร | | |
| `disconnect` | agent แจ้ง manager ว่า "ออกจากเครือข่ายใน 10 วินาที" แล้วรัน PowerShell เองก่อนจบการทำงาน: `Get-NetAdapter -Physical \| Disable-NetAdapter` บน Windows ที่ไม่มีคำสั่งนี้ (7 / 2008 R2) ใช้ `Win32_NetworkAdapter.Disable()` จากนั้นตรวจ (ไม่เกิน 5 วินาที) ว่ายังมีการ์ดจริงที่เปิดอยู่หรือไม่ ถ้ามี จะแจ้ง manager ซึ่งจะไม่เปิด VM ใหม่ (หรือแจ้งด้วยตัวพิมพ์ใหญ่ว่าทั้งสองเครื่องอยู่บนเครือข่าย ถ้า VM ใหม่ถูกเปิดไปแล้ว) ไม่เปลี่ยนที่อยู่หรือค่าตั้งใด | ค้าง ข้ามการรีสตาร์ต | `Enable-NetAdapter` หรือ `ncpa.cpl` ที่หน้าจอของเครื่องเอง |
| `shutdown` | `shutdown /s /t 10 /c "hcimig: migrated to Sangfor HCI"` | ค้าง | เปิดเครื่อง |

### 2.6 หลังจบงาน

เหมือน Linux (`cleanup.agent`): ลบ task (`schtasks /Delete /TN hcimig-agent /F`), ไฟล์ node, ไฟล์ใน spool, โปรแกรม
และโฟลเดอร์ `hcimig` ที่ว่าง โปรแกรมที่กำลังรันลบตัวเองไม่ได้ จึงมี scheduled task แบบครั้งเดียวชื่อ `hcimig-remove`
(บัญชี system, สคริปต์ `%SystemRoot%\Temp\hcimig-remove.ps1`) เป็นตัวลบ จากนั้นลบโฟลเดอร์ของโปรแกรมเอง
(`C:\Program Files\hcimig`) ถ้าไม่มีอย่างอื่นอยู่ในนั้น task นี้รันทันที (พยายามสองนาที) และรันอีกทุกครั้งที่ Windows
เปิดเครื่องจนกว่าไฟล์จะหายไป ต้นทางที่ถูกปิดเครื่องตอน cutover จึงถูกเก็บให้เสร็จตอนเปิดเครื่องครั้งถัดไป
แล้ว task จะลบตัวเองและสคริปต์ของมัน ถ้าในระหว่างนั้นมีการติดตั้ง hcimig ใหม่ task จะไม่แตะโปรแกรม
และลบเฉพาะตัวเอง ตัวติดตั้งเองก็ลบ task ที่ค้างจากการถอนครั้งก่อนด้วย ถ้าสร้าง task ไม่ได้ (โปรแกรมที่รันด้วยมือโดยไม่มีสิทธิ์
Administrator) จะมี PowerShell ช่วยรอให้ process จบ (ไม่เกิน 300 วินาที) แล้วลบไฟล์ (ลอง 10 ครั้ง ห่างกัน 2 วินาที)
ถ้าตัวช่วยเริ่มไม่ได้เช่นกัน จะตั้งให้ลบไฟล์และโฟลเดอร์เมื่อรีสตาร์ตครั้งถัดไป (`MoveFileEx` แบบ delay-until-reboot)
ผลลัพธ์จะบอก `after-exit` หรือ `at-restart` ในกรณีเหล่านี้ ตรวจได้ด้วย `schtasks /Query /TN hcimig-remove`
(ไม่มีแล้วเมื่อทำเสร็จ)

### 2.7 ลบด้วยมือ

ใน PowerShell แบบ Administrator:

```
& 'C:\Program Files\hcimig\hcimig.exe' agent --uninstall
```

### 2.8 ดูก่อนคัดลอก (`--try-open`)

`hcimig.exe agent --try-open` ที่คนรันเองด้วยสิทธิ์ Administrator ทำเท่าที่การคัดลอกทำตอนเปิดเครื่องนี้ และไม่ทำอย่างอื่น:
สร้าง shadow copy หนึ่งชุดต่อ volume (คำสั่งเดียวกับหัวข้อ 2.3) ถาม Windows ว่าแต่ละ volume อยู่ตรงไหนบนดิสก์
และเทียบแต่ละชิ้นของ volume ที่มีหลายชิ้นกับ shadow copy ของมัน คำสั่งจะพิมพ์ทุกบรรทัดที่การคัดลอกจะบันทึก
และสำหรับแต่ละตำแหน่งที่เทียบ จะบอกว่าอ่านจากตรงไหนบนดิสก์และใน shadow copy และข้อมูลขึ้นต้นอย่างไร
(16 ไบต์ แสดงบนหน้าจอเท่านั้น: บรรทัดเหล่านี้ไม่ถูกส่งไป manager และไม่ถูกเขียนลงไฟล์ log) จากนั้นลบ shadow copy ออก
ไม่ติดตั้งอะไร ไม่เริ่มการติดตามการเขียน ไม่ส่งข้อมูล และไม่ติดต่อ manager บน Linux สวิตช์เดียวกันจะเปิดและปิดดิสก์
ถ้าใส่ `--freeze` ด้วยจะ freeze และ thaw file system จึงไม่ควรใส่

---

## 3. เครื่องต้นทางแบบไม่มี agent

### 3.1 VMware (vCenter หรือ ESXi)

ตัวอ่านล็อกอิน vSphere ด้วยบัญชีของ connection (จาก environment หรือจาก standard input ด้วย `--vsphere-cred-stdin`)
และออกจากระบบเมื่อจบแต่ละ session (`Logout`)

| การเปลี่ยนแปลง | เมื่อไร | ค้าง? | ดู / ย้อนกลับ |
|---|---|---|---|
| snapshot `hcimig-m<8 hex manager id>-<UTC time>` (ไม่มี memory) คำอธิบายบอกว่าเป็นของชั่วคราวและลบได้เมื่อ hcimig ไม่ได้ทำงาน | ทุกการคัดลอก VM ที่เปิดอยู่ | ไม่: ลบเมื่อจบรอบ ลองซ้ำ ถ้าลบไม่ได้บันทึกจะบอก "SNAPSHOT ... WAS NOT REMOVED, delete it in vSphere by hand" | ขั้นตอน `source.snapshot`, `source.snapshot-remove` |
| snapshot แบบ quiesce | รอบสุดท้ายเมื่อเปิด "Hold writes" | ไม่ | ถ้า VMware Tools ไม่ทำงานหรือ quiesce ไม่สำเร็จ จะใช้แบบ crash-consistent |
| snapshot ที่ค้าง | การคัดลอกครั้งถัดไป | | ของ hcimig เองถูกลบ ของ manager อื่นทำให้หยุดการคัดลอก snapshot ที่ hcimig ไม่ได้สร้างทำให้หยุดการคัดลอก (ต้อง consolidate ก่อน) |
| CBT: `ReconfigVM_Task changeTrackingEnabled=true` | การคัดลอกครั้งแรก ถ้าไม่ได้ปิด "Let VMware record which disk areas change" ใน Settings | **ค้าง ไม่มีโค้ดใดปิดกลับ** | advanced settings ของ VM ปิดเองใน vSphere |
| snapshot เพื่อสร้างไฟล์ CBT บน VM ที่ปิดอยู่ | การคัดลอกครั้งแรกเมื่อเปิด CBT และ "skip unused areas" | ไม่ | สร้างแล้วลบทันที |
| `disconnect` | cutover ถ้าเลือก | ค้าง | ปิด "Connected" และ "Connect at power on" ทุกการ์ด port group และ MAC ไม่เปลี่ยน ย้อนกลับ: ติ๊กทั้งสองกลับ |
| `shutdown` | cutover ถ้าเลือก: **ก่อนการคัดลอกรอบสุดท้าย** เพื่อไม่ให้สิ่งที่ VM เขียนตกหล่น รอบสุดท้ายจึงอ่านดิสก์ของ VM ที่ปิดอยู่โดยไม่ใช้ snapshot ถ้าต้องการลำดับเดิม (ปิดหลัง cutover) ให้ตั้งค่าของงาน `shutdown_order=after` และจะเป็นลำดับเดิมเองเมื่อปิดก่อนคัดลอกไม่สำเร็จ | ค้าง เมื่อ cutover เกิดขึ้นแล้ว ถ้า cutover ไม่เกิด (รอบสุดท้ายล้มเหลวถาวรหรือถูกหยุด ปรับ guest ไม่ได้ หรือสลับ VM ใหม่ไปดิสก์ของตัวเองไม่ได้) hcimig จะเปิด VM กลับมา (`PowerOnVM_Task`, step `power.source-on`) ระหว่างรอการลองรอบสุดท้ายซ้ำอัตโนมัติ VM จะปิดอยู่ | `ShutdownGuest` แล้ว `PowerOff` ถ้า guest ยังทำงานหลัง 10 นาที ย้อนกลับ: เปิดเครื่อง **ลำดับ "ก่อนรอบสุดท้าย" และการเปิดกลับเมื่อ cutover ไม่เกิด ทดสอบกับระบบจำลองเท่านั้น ยังไม่เคยรันกับ vSphere จริง** |
| collector VM | เฉพาะเมื่อผู้ดูแลสั่งติดตั้ง | ค้างจนกว่าจะ **Remove** | ไม่มีดิสก์ การ์ด e1000 หนึ่งใบ ISO `hcimig/hcimig-collector.iso` บน datastore annotation "hcimig collector: created by hcimig, safe to delete when no migration is running" **Remove** ลบเฉพาะเมื่อมี annotation นี้ (`collector.detach`, `collector.remove`, `cleanup.collector-iso`) ถ้าติดต่อ vSphere ไม่ได้ ISO จะค้าง |

VM ที่ปิดอยู่อ่านได้โดยไม่ต้องใช้ snapshot ดิสก์อ่านเป็นไฟล์ผ่าน HTTP ของ datastore

### 3.2 Hyper-V

ทดสอบแล้วบน host จริง 1 เครื่องใน lab (Windows Server 2022): guest Linux generation 1 และ 2 (2026-12-06 และ 07) และ guest Windows Server 2022 ที่เปิดอยู่ generation 1 และ 2 ย้ายจนจบ (2026-12-10) ยังไม่เคยรันกับ failover cluster หรือ shared storage และ host รุ่นอื่น (การตรวจบน host จะบอกว่า "not tested with this Windows version")

| การเปลี่ยนแปลง | เมื่อไร | ค้าง? | หมายเหตุ |
|---|---|---|---|
| host agent `hcimig hyperv-host` (เป็น service ตั้งแต่ 2026-12-07 รันใน lab แล้วบน host เดียว (Windows Server 2022, 2026-12-07): ติดตั้ง, restart host, service ที่ถูก kill, การลบออก) | คำสั่งจาก console ที่คนรันบน host ใน PowerShell แบบ Administrator | จนกว่าจะถอน | โปรแกรม `%ProgramFiles%\hcimig\hcimig.exe` (ที่เดียวกับของ agent) ไฟล์ตัวตน `%ProgramData%\hcimig\hyperv-host.json`: id และ secret ของ host อ่านได้เฉพาะ SYSTEM และ Administrators ไม่มีการเขียน join code ลงดิสก์ startup task `hcimig-hyperv-host`: รัน `hcimig.exe hyperv-host --manager URL --foreground --node-file ...` เป็น SYSTEM ตอน Windows เริ่มและทุกหนึ่งนาที ครั้งละตัวเดียว (trigger และค่าเหมือน task ของ agent) ไฟล์คำขอ `hyperv-host.request` อยู่ในโฟลเดอร์เดียวกันไม่กี่วินาที เมื่อการติดตั้งใหม่หรือ `--uninstall` ขอให้ service หยุด เริ่ม process ตัวอ่าน log: log spool ของตัวเองและของตัวอ่านอยู่ในโฟลเดอร์ cache ของบัญชี system (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`) ถ้าใช้ `--foreground` หรือ PowerShell ที่ไม่ได้รันแบบ Administrator จะทำงานเฉพาะตอนหน้าต่างเปิด ไม่ติดตั้งสิ่งเหล่านี้ และ log spool ของตัวอ่านอยู่ในโฟลเดอร์ cache ของผู้ใช้ |
| checkpoint `hcimig-<job>-<UTC time>` (`Checkpoint-VM`) หรือ recovery checkpoint เมื่อใช้ RCT ได้ (configuration version 8 ขึ้นไป) | ทุกการคัดลอก | ไม่: `Remove-VMSnapshot` เมื่อจบ ของงานเดียวกันที่ค้างลบในครั้งถัดไป ของงานอื่นแค่บันทึกไว้ | ถ้า VM ปิด checkpoint ไว้ จะปฏิเสธการคัดลอก recovery checkpoint จะขอแบบให้ guest ช่วยก่อน (application-consistent) ถ้า Hyper-V ปฏิเสธ (guest ที่ไม่มี backup service ของ Hyper-V: Linux ที่ไม่มี `hyperv-daemons` หรือ guest ที่ยัง boot ไม่เสร็จ; error 32770) จะสร้างโดยไม่ผ่าน guest (crash-consistent: ดิสก์เหมือนหลังไฟดับ) และบันทึกจะบอกพร้อมเหตุผลของ Hyper-V (ตั้งแต่ 2026-12-06 ก่อนหน้านั้น guest แบบนี้คัดลอกไม่ได้) หลังแต่ละรอบ Hyper-V จะ merge ไฟล์ differencing (`.avhdx`) ของ checkpoint กลับเข้าดิสก์เอง ถ้า merge ไม่สำเร็จ (event 19100 ใน log VMMS Admin ของ Hyper-V ซึ่ง host agent อ่านอย่างเดียว) VM ยังทำงานต่อบนไฟล์ differencing โดยไม่มีข้อมูลหาย บันทึกจะบอกด้วยข้อความของ Hyper-V (ขั้นตอน `source.snapshot-remove`) แล้วคัดลอกต่อ Hyper-V จะ merge อีกครั้งเมื่อมี checkpoint ครั้งถัดไปหรือเมื่อปิด VM checkpoint ของการคัดลอกรอบถัดไปคือครั้งนั้น และเมื่อ Hyper-V เปลี่ยนลำดับไฟล์ดิสก์ระหว่างสร้าง checkpoint นั้น host agent จะอ่านรายการใหม่อีกครั้ง (การคัดลอกไม่ล้มเหลว) และถาม log ของ Hyper-V เฉพาะเรื่องของคำสั่งของตัวเอง ถ้าไฟล์ยังอยู่หลังย้ายเสร็จ ให้ merge ใน Hyper-V Manager (Edit Disk, Merge) ขณะปิด VM |
| RCT reference point | ทุกการคัดลอก | ไม่เกิน 2 ต่องาน บันทึกไว้ใน `<cache folder>\hcimig\hyperv-refpoints` ของบัญชีที่ host agent รันอยู่ (บัญชี system สำหรับ service) | ลบหลัง cutover ของงาน (ตั้งแต่ 2026-12-07: manager สั่ง host agent, ขั้นตอน `source.refpoint-remove`; ก่อนหน้านั้นจะค้างจนเข้ากรณีถัดไป) และเมื่อถอดงานหรือลบ host agent ลบเฉพาะจุดที่ hcimig สร้างให้งานนั้น reference point ของผลิตภัณฑ์อื่นไม่ถูกแตะ ตัวที่ลบไม่ได้จะแสดงไว้ที่นั่น |
| `disconnect` | cutover ถ้าเลือก | ค้าง | เขียน switch และ VLAN เดิมของแต่ละการ์ดลงใน Notes ของ VM (`Set-VM -Notes`) และบันทึกของงาน แล้ว `Disconnect-VMNetworkAdapter` ย้อนกลับ: ต่อการ์ดแต่ละใบกลับเข้า switch ที่ระบุ |
| `shutdown` | cutover ถ้าเลือก: **ก่อนการคัดลอกรอบสุดท้าย** (ตั้งแต่ release 128, 2026-12-10) เพื่อไม่ให้สิ่งที่ VM เขียนตกหล่น รอบสุดท้ายจึงสร้าง checkpoint ของ VM ที่ปิดอยู่ และอ่านเฉพาะส่วนที่ Hyper-V รายงานว่าถูกเขียน ถ้าต้องการลำดับเดิม (ปิดหลัง cutover) ให้ตั้งค่าของงาน `shutdown_order=after` และจะเป็นลำดับเดิมเองเมื่อปิดก่อนคัดลอกไม่สำเร็จ | ค้าง เมื่อ cutover เกิดขึ้นแล้ว ถ้า cutover ไม่เกิด (รอบสุดท้ายล้มเหลวถาวรหรือถูกหยุด ปรับ guest ไม่ได้ หรือสลับ VM ใหม่ไปดิสก์ของตัวเองไม่ได้) hcimig จะเปิด VM กลับมา (`Start-VM`, step `power.source-on`) ระหว่างรอการลองรอบสุดท้ายซ้ำอัตโนมัติ VM จะปิดอยู่ | `Stop-VM -Force` (guest ปิดตัวเองผ่าน integration services) ย้อนกลับ: เปิด VM ใน lab วันที่ 2026-12-10 กับ guest Windows Server 2022: ในลำดับเดิม ต้นทางทำงานต่อ 63 วินาทีหลัง checkpoint ของรอบสุดท้าย และสิ่งที่ตัวเขียนทดสอบเขียนไว้สามรอบอยู่บน VM เดิมเท่านั้น |
| การลบ | **Remove** ที่ host หรือ `hyperv-host --uninstall` บน host | | `cleanup.host-agent`: หยุดตัวอ่าน (แต่ละตัวลบ checkpoint ของการคัดลอกที่กำลังทำ รอไม่เกิน 45 นาที ถ้ายังมีตัวที่ทำงานจะปฏิเสธ) แล้วลบ task `hcimig-hyperv-host` และ `hyperv-host.json` ลบโปรแกรมและ spool ลบโฟลเดอร์ `hcimig` ที่ว่างแล้ว และลบ reference point ถ้าไม่มี manager แล้ว: `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` ใน PowerShell แบบ Administrator ถ้า service รันอยู่ จะถูกขอให้ถอนแบบเดียวกันและคำสั่งจะรอ สิ่งที่ยังเหลือหลังจากนั้น หรือทั้งหมดถ้าไม่มี service รันอยู่ คำสั่งจะลบเอง และลบ reference point ทั้งในบันทึกของบัญชี system และของบัญชีตัวเอง ตัวอ่านแต่ละตัววางไฟล์ `reader-of-host` (ชื่อ host) ไว้ใน log spool ของตัวเอง และการลบ ไม่ว่าโดย service หรือด้วยมือ จะลบทุก spool ในโฟลเดอร์นั้นที่มีไฟล์นี้ รวมถึงของตัวอ่านที่ service ที่รันอยู่ไม่เคยเห็น (งานย้ายที่เสร็จก่อน service เริ่มครั้งล่าสุด หรือการติดตั้งครั้งก่อนสำหรับ manager อื่น) ตั้งแต่ 2026-12-07 ก่อนหน้านั้น spool แบบนี้จะค้างอยู่และการลบครั้งต่อ ๆ ไปจะจบแบบ "partial" เพราะมัน spool ที่ไม่มีไฟล์นี้ (ตัวอ่านของเวอร์ชันเก่า หรือ agent ของ hcimig ที่ติดตั้งบนเครื่องเดียวกัน) จะถูกเก็บไว้ และโฟลเดอร์ก็จะค้างด้วย เมื่อ hcimig ถูกลบออกจาก host ในขณะที่ยังมีงานย้ายที่ยังไม่เสร็จอ่าน VM ผ่าน host นั้น manager จะเขียนบอกไว้ในแต่ละงาน และคืนตัวอ่านให้เมื่อ service ถูกติดตั้งบน host นั้นอีกครั้ง (ชื่อ host เดิม) ตัวอ่านที่ถูกหยุดแบบบังคับจะทิ้ง checkpoint ของการคัดลอกที่กำลังทำ การคัดลอกครั้งถัดไปของงานเดียวกันจะลบให้ ถ้าไม่มีให้ลบใน Hyper-V Manager |

### 3.3 Nutanix AHV

| การเปลี่ยนแปลง | เมื่อไร | ค้าง? | หมายเหตุ |
|---|---|---|---|
| snapshot และ image ชั่วคราวหนึ่งตัวต่อดิสก์ ชื่อ `hcimig-<vm>-m<owner>-<time>` | ทุกการคัดลอก รวมถึง VM ที่ปิดอยู่ | ไม่: ลบเมื่อจบรอบ | ขั้นตอน `source.snapshot`, `source.image` |
| snapshot ที่เก็บไว้ | ไม่มีนอกทาง protection domain ด้านล่าง: Prism Element บอก changed regions ได้เฉพาะระหว่าง snapshot ของ protection domain | – | snapshot ที่เวอร์ชันเก่าเก็บไว้จะถูกลบในการคัดลอกถัดไป หรือลบเองใน Prism ตามชื่อ `hcimig-` |
| protection domain `hcimig-<vm>-m<owner>-pd` (**ค่าเริ่มต้น**: ค่า "ติดตามการเปลี่ยนแปลงด้วย protection domain" ของเครื่องเป็นอัตโนมัติถ้าไม่ได้เปลี่ยน รวมถึงงานที่ตั้งไว้ก่อนมีค่านี้ด้วย job param `nutanix_pd` = `auto`, `existing` หรือ `off`) | การคัดลอกครั้งแรกสร้าง (`POST v2.0/protection_domains`) และเพิ่ม VM เข้าไป (`protect_vms`) เฉพาะ VM ที่ไม่อยู่ใน protection domain ใด | **ค้าง** ระหว่างการย้าย ลบเมื่องานเสร็จหรือถูกลบ (manager ลบหลังตัวอ่านหยุดสองนาที) หรือในการคัดลอกถัดไปหลังตั้งค่าเป็นปิด: ลบ snapshot เอา VM ออก (`unprotect_vms`) ลบ domain และตรวจว่าหายไปแล้ว | Prism > Data Protection > Protection Domains แก้หรือลบเฉพาะ domain ชื่อนี้ที่ไม่มี VM อื่น domain ชื่อของ manager อื่นที่มี VM นี้จะหยุดการคัดลอก (ให้รับเครื่องมาดูแล) **การปิด**: ค่าของเครื่อง "ติดตามการเปลี่ยนแปลงด้วย protection domain" = ปิด (ทุกการคัดลอกจะเทียบทั้งดิสก์) ลบเอง: ลบ snapshot ของ domain เอา VM ออก แล้วลบ domain |
| snapshot แบบ out-of-band ของ domain นั้น (crash-consistent เก็บในเครื่องเท่านั้น ไม่ส่งไป remote site `snapshot_retention_time_secs` 7 วัน) | ทุกการคัดลอกทางนี้ แทน snapshot ธรรมดา ไฟล์ดิสก์ของมันถูก clone เป็น volume group ชั่วคราว (ทางนี้ไม่มีทางเลือก image) | ของการคัดลอกล่าสุดค้างจนการคัดลอกถัดไปถาม Prism ว่า region ไหนเปลี่ยน เก็บของรอบก่อนไม่เกินสองตัว การคัดลอกสุดท้ายเก็บเฉพาะตัวที่ใช้เทียบ ทั้งหมดถูกลบพร้อม domain และแต่ละตัวหมดอายุเองหลัง 7 วัน | ขั้นตอน `source.snapshot` (`pd_snapshot`) ถ้ามีอะไรล้มเหลวตอนเริ่มการคัดลอก (call ถูกปฏิเสธ snapshot ไม่ปรากฏทันเวลา volume group ถูกปฏิเสธ) การคัดลอกนั้นลบ snapshot ของตัวเอง แล้วอ่าน snapshot ธรรมดาแทน (เทียบทั้งดิสก์) note ของเครื่องและ log บอกเหตุผล |
| VM ที่อยู่ใน protection domain ที่ hcimig ไม่ได้สร้างอยู่แล้ว | อัตโนมัติ: ไม่เพิ่มอะไรใน domain นั้น ทุกการคัดลอกอ่าน snapshot ธรรมดาและเทียบทั้งดิสก์ note ของเครื่องบอกชื่อ domain และค่า "ใช้ protection domain เดิมของ VM ด้วย" | – | domain นั้นไม่ถูกเปลี่ยนเลย |
| snapshot ของ hcimig ใน protection domain เดิมของ VM (เฉพาะเมื่อเลือก "ใช้ protection domain เดิมของ VM ด้วย" job param `nutanix_pd=existing` **ยังไม่ได้ทดสอบกับ cluster จริง**) | ทุกการคัดลอก: snapshot แบบ out-of-band ของ domain **นั้น** (crash-consistent เก็บในเครื่องเท่านั้น 7 วัน) อ่านแบบเดียวกับข้างบน ครอบคลุม VM ทุกตัวใน domain note ของเครื่องบอกว่า "the VM's existing protection domain <name>: hcimig adds snapshots there (they cover all N VMs of it, stay local, are deleted by hcimig or expire after 7 days)" | ตัวที่การคัดลอกถัดไปใช้เทียบ (ไม่เกินสองตัว) hcimig ลบเฉพาะ snapshot id ที่ตัวเองถ่าย (ตัวอ่านรู้จัก หรือ change token ระบุ) ตัวที่ไม่รู้จักแล้ว (ตัวอ่านเริ่มใหม่ งานจบ) หมดอายุเองหลัง 7 วัน | ไม่ protect หรือ unprotect VM ใด ไม่เปลี่ยน schedule ไม่ลบ domain และไม่แตะ snapshot เดิมของ domain ไม่ใช้ (อ่าน snapshot ธรรมดา เทียบทั้งดิสก์ note บอกเหตุผล) เมื่อ domain เป็น Metro Availability ทำ replication แบบ synchronous หรือไม่ active |
| changed regions และ allocated regions | ทุกการคัดลอกทาง protection domain | – | อ่านอย่างเดียว: `POST v3/data/changed_regions` ระหว่างไฟล์ snapshot ของรอบนี้กับของตัวที่เก็บไว้ ถ้ายังไม่มีอะไรให้เทียบ (รวมถึงการคัดลอกแรกของงานที่ตั้งไว้ก่อนมีทางนี้) จะถามแบบไม่มี reference เพื่อไม่อ่านส่วนที่ไม่เคยเขียน (สุ่มอ่านบางส่วนเพื่อตรวจ) |
| `shutdown` | cutover ถ้าเลือก | ค้าง | ACPI shutdown แล้ว power off |
| `disconnect` | | | **ปฏิเสธ**: "disconnect its cards in Prism, or choose to shut it down" |

ตัวอ่านล็อกอิน Prism ด้วยบัญชีของ connection

### 3.4 HCI เป็นต้นทาง (ยังไม่ได้ทดสอบ)

ใช้ได้กับ VM ที่ปิดอยู่เท่านั้น manager จะ:

1. อัปโหลด boot image ไปยัง datastore ของ VM ถ้ายังไม่มี (**ไม่**ลบทีหลัง)
2. บันทึกการเปลี่ยนแปลงแต่ละข้อพร้อมค่าเดิมก่อนเปลี่ยน
3. ตั้งไดรฟ์ CD ของ VM เป็น image ลำดับบูตเป็น CD ก่อน (`dc`) แล้วเปิด VM (ขั้นตอน `hci-source.start`)

image ทำงานเป็น SOURCE: ตั้งทุกดิสก์เป็นอ่านอย่างเดียวในเคอร์เนล (`blockdev --setro`) และ mount file system แบบอ่านอย่างเดียว
โดยไม่ replay journal เพื่ออ่านชื่อเครื่อง

เมื่องานเสร็จหรือถูกลบ หรือลบต้นทางออก (`hci-source.restore`): ปิด VM (เฉพาะเมื่อ hcimig เป็นผู้เปิด) และคืนไดรฟ์ CD กับลำดับบูต
ความต่างอื่นจะรายงาน (`hci-source.settings`) การเปลี่ยนแปลงแต่ละข้อแสดง `restored` หรือ `failed` บนงาน

### 3.4a Sangfor SCP เป็นต้นทาง: VM ที่เปิดอยู่ (ทดสอบกับ SCP 6.12.0 เท่านั้น)

สำหรับ VM บน SCP หรือบนคลัสเตอร์ HCI ที่ SCP ดูแล โดย SCP และ HCI ต้องเป็น **6.11.3 ขึ้นไป** ไม่ติดตั้งอะไรใน guest
และไม่ปิด VM hcimig ใช้ช่องทางที่แพลตฟอร์มเปิดให้ซอฟต์แวร์สำรองข้อมูล เมื่อเพิ่มหรือตรวจ connection ของ SCP
hcimig ถาม SCP หนึ่งคำถามแบบอ่านอย่างเดียวเกี่ยวกับ VM หนึ่งตัว ("อ่านจากภายนอกได้หรือไม่" การตรวจ `live-read`)
SCP รุ่นเก่ากว่าจะตอบว่าไม่ได้ และ VM ของ SCP นั้นจะไม่ถูกเสนอเป็นต้นทาง

| การเปลี่ยนแปลง | เมื่อไร | ค้าง? | ดูได้ที่ไหน / ย้อนกลับอย่างไร |
|---|---|---|---|
| เปิด changed-block tracking (CBT) ของ VM (`PUT .../cbt/status` action `enable` ไม่ต้องรีสตาร์ต) | การคัดลอกครั้งแรก เมื่อปิดอยู่ และ Settings "ให้แพลตฟอร์มบันทึกว่าพื้นที่ดิสก์ส่วนใดเปลี่ยน" เปิดอยู่ | **ค้าง ไม่มีโค้ดใดปิดหรือรีเซ็ต** ถ้าเปิดอยู่แล้วจะใช้ตามที่เป็น | สถานะ CBT ของ VM ใน SCP ย้อนกลับ: ปิดใน SCP เมื่อไม่มีระบบอื่นใช้ |
| snapshot `hcimig-m<รหัส manager 8 หลักฐานสิบหก>-<เวลา UTC>` | ทุกการคัดลอก | ไม่: ลบเมื่อจบรอบ (ลองซ้ำหนึ่งนาที) ถ้าลบไม่ได้ บันทึกจะบอก และการคัดลอกครั้งถัดไปจะลบ | ขั้นตอน `source.snapshot`, `source.snapshot-remove` และรายการ snapshot ของ SCP |
| ล็อกสำรองข้อมูล: VM แสดงเป็น "Backing up" ระหว่างนั้น SCP ปฏิเสธบางคำสั่งกับ VM (เช่น ลบ snapshot) | ทุกการคัดลอก ตั้งแต่ถ่าย snapshot จนจบรอบ | ไม่: ปลดเมื่อจบรอบ ตั้งไว้ 5 นาทีและต่ออายุระหว่างอ่าน ถ้าตัวอ่านตายจึงหมดเองภายใน 5 นาที | รายการ VM และ operation log ของ SCP |
| พอร์ตอ่านดิสก์แบบอ่านอย่างเดียวหนึ่งพอร์ตต่อดิสก์บนโหนดของคลัสเตอร์ (NBD ใช้ TLS กับ CA ของคลัสเตอร์เองเมื่อแพลตฟอร์มมีให้) ตัวอ่านเชื่อมไปยังที่อยู่ของโหนดตามพอร์ตที่ SCP แจ้ง | ทุกการคัดลอก | ไม่: ปิดเมื่อจบรอบ | operation log ของ SCP ("Create disk resources") |
| snapshot ที่ค้าง | การคัดลอกครั้งถัดไป | | ของ hcimig เอง (รหัส manager นี้ และชื่อแบบของรอบ) จะถูกลบ ของ manager อื่นจะหยุดการคัดลอก snapshot ที่ hcimig ไม่ได้สร้างจะไม่ถูกแตะ |
| `shutdown` | cutover ถ้าเลือก | ค้าง | สั่งปิด guest ผ่าน SCP ย้อนกลับ: เปิดเครื่อง |
| `disconnect` | | | ยังไม่มีในช่องทางนี้: ถอดการ์ดใน SCP เอง หรือเลือกปิดเครื่อง |

สิ่งที่ hcimig **ไม่แตะ**: นโยบายสำรองข้อมูล นโยบาย snapshot ตามเวลา และแผน DR ของแพลตฟอร์มเอง รวมถึงไฟล์สำรองและ
snapshot ของนโยบายเหล่านั้น ถ้า VM อยู่ในนโยบายใด บันทึกของการคัดลอกจะบอกไว้ ถ้าแพลตฟอร์มกำลังสำรอง VM อยู่ในขณะที่การคัดลอก
จะเริ่ม การคัดลอกจะรอคิว (ไม่เกิน 30 นาที) แล้วจึงเริ่ม ไม่หยุด ไม่แก้ และไม่ยกเลิกงานของแพลตฟอร์ม ระหว่างที่รอบของ hcimig
ทำงาน VM จะเป็น "Backing up" งานสำรองของแพลตฟอร์มที่ตรงกับช่วงนั้นจะรอหรือถูกข้ามตามกติกาของแพลตฟอร์มเอง
จึงควรวางการคัดลอกครั้งแรกซึ่งใช้เวลานานไว้นอกช่วงสำรองข้อมูลของ VM ที่สำคัญ

snapshot ของ VM ที่เปิดอยู่เป็นแบบ crash-consistent (ข้อมูลที่อยู่บนดิสก์ ณ ขณะนั้น) ถ้าต้องการให้การคัดลอกครั้งสุดท้าย
สอดคล้องระดับแอปพลิเคชัน ให้ปิด VM ก่อน cutover

### 3.5 เครื่องจริงและ VM ที่บูตจาก boot image

ไม่ติดตั้งอะไร เครื่องรัน image จากหน่วยความจำและอ่านดิสก์ของตัวเอง `disconnect` ใช้ไม่ได้ (เครื่องไม่ได้รันระบบของตัวเอง)

image เป็น Linux 64-bit ที่รันจากหน่วยความจำ เครื่องจึงต้องมี processor 64-bit และหน่วยความจำประมาณ 1.1 GB ขึ้นไป
ไม่ว่าระบบบนดิสก์จะเป็นอะไร (พบบนแล็บ 2026-12-05 กับ VM Linux 32-bit รุ่นเก่าที่มี 256 ถึง 512 MB)
VM ที่มีน้อยกว่านั้น ผู้ดูแลต้องเพิ่มหน่วยความจำและตั้งชนิด processor เป็น 64-bit เองในช่วงที่ copy
hcimig ไม่เปลี่ยนการตั้งค่าของ VM ต้นทาง

บนเซิร์ฟเวอร์จริง image จะโหลดไดรเวอร์ของตัวควบคุมดิสก์และการ์ดเครือข่ายของเครื่อง และสำหรับการ์ดที่ต้องใช้ไฟล์ firmware
ก็โหลดไฟล์นั้นจากชุดฮาร์ดแวร์ของ image (`boot/hardware.img` ซึ่งโหลดเฉพาะบนเครื่องจริงหรือเมื่อเลือกรายการในเมนูบูต; เข้าหน่วยความจำของการ์ด เฉพาะช่วงที่ image ทำงาน ไม่มีการเขียนลง flash ของการ์ด ไม่อัปเดต firmware
ไม่อ่านและไม่เปลี่ยนการตั้งค่าของ RAID controller) image ครอบคลุมอะไรและตรวจอย่างไร ดู [hardware.th.md](hardware.th.md)
เครื่องจะแจ้ง manager ว่าเป็นเครื่องจริงหรือ VM พร้อมผู้ผลิตและรุ่นจากข้อมูล DMI (แสดงคู่กับเครื่อง และใช้ในหัวข้อ 4.2a)
USB stick หรือดิสก์เสมือนที่ใช้เปิดเครื่อง (volume แบบ ISO 9660 ที่มี label ขึ้นต้นด้วย `HCIMIG`) ไม่อยู่ในรายการดิสก์ของเครื่อง
จึงไม่ถูกคัดลอกและไม่ถูกเขียนทับ

### 3.6 Session และบัญชี

- รหัสผ่านของแพลตฟอร์ม (vCenter/ESXi, Nutanix, HCI) เก็บบนดิสก์ข้อมูลของ manager แบบเข้ารหัส ใน `signins.json`
  และ key ใน `signins.key` (0600) ยกเว้นปิด "Keep platform sign-ins" ดู [security.md](security.md)
- hcimig ไม่สร้างบัญชีใดบนเครื่องต้นทางหรือแพลตฟอร์ม
- เมื่อแพลตฟอร์มปฏิเสธการเข้าสู่ระบบที่ manager เก็บไว้ (เปลี่ยนรหัสผ่าน หรือบัญชีถูกล็อก) manager จะหยุดใช้เอง
  และลองเพียงครั้งเดียวทุก 15 นาที เพื่อไม่ให้การลองของมันเพิ่มจำนวนครั้งที่นับสำหรับการล็อกบัญชี
  การเข้าสู่ระบบที่คนใส่ใหม่จะถูกลองเสมอ

---

## 4. VM ใหม่

### 4.1 สร้างอย่างไร

บน HCI manager สร้าง VM ผ่าน API (`internal/dest/dest.go`, `SpecFor`; `internal/dest/hci/hci.go`):

| ค่าตั้ง | ค่า |
|---|---|
| Display adapter (HCI ที่ sign in ตรง) | firmware แบบ BIOS: Cirrus (`graphic_type=cirrus`) firmware แบบ UEFI: Standard VGA (`graphic_type=std`) ตั้งแต่ 2026-12-06 เหตุผล: เมื่อใช้ Cirrus firmware UEFI ของ HCI 6.12 ไม่เหลือหน่วยความจำต่ำกว่า 1 MB ให้ระบบใช้ ใน lab boot image เปิดไม่ขึ้นเมื่อมี core เดียว และ Debian 12 ที่ย้ายมาเปิดไม่ขึ้นเลย (GRUB แจ้ง "cannot allocate real mode pages") ส่วน VM เดียวกันที่เปลี่ยนเป็น Standard VGA อย่างเดียวเปิดขึ้นทั้งสองกรณี VM แบบ UEFI ที่ hcimig สร้างไว้ก่อนด้วย Cirrus จะถูกตั้งเป็น Standard VGA ในการแก้ไขครั้งเดียวกับที่สลับไปใช้ดิสก์ของตัวเอง และเมื่อเริ่มจาก boot image อีกครั้ง ถ้ามีคนเลือก display แบบอื่นไว้บนแพลตฟอร์ม (ไม่ใช่สองแบบนี้) จะไม่ถูกแตะ ผ่าน SCP VM ยังถูกสร้างด้วย Cirrus (ยังไม่รู้ค่าที่คำสั่งสร้างของ SCP รับสำหรับ adapter แบบอื่น) และ VM แบบ UEFI จะถูกตั้งเป็น Standard VGA ในการแก้ไขที่สลับ VM ไปใช้ disk ของตัวเอง (`advance_param.graphic_type` `std` ตั้งแต่ 2026-12-07 หลังจาก Debian 12 ที่ย้ายไปยัง VM ที่สร้างด้วยมือใน tenant ของ SCP ค้างที่ boot loader เมื่อใช้ Cirrus และผ่านไปได้เมื่อเปลี่ยนค่านี้ค่าเดียวด้วยมือ) รันบน SCP 6.12 จริงแล้วในวันเดียวกัน (release 110): หลังการแก้ไข record ของ VM ใน SCP เป็น `std` และ Debian 12 ที่ย้ายมาเปิดขึ้นได้ตั้งแต่ครั้งแรก ระหว่างที่ boot image รัน VM แบบนี้มี 2 core (แถวถัดไป) |
| CPU | จำนวนเท่าต้นทาง (2 ถ้าไม่รู้) ถ้าเป็น firmware แบบ UEFI VM จะมีอย่างน้อย 2 core **ระหว่างที่ boot image ทำงานอยู่ใน VM**: ต้นทางที่มี CPU เดียวจะได้ 1 core คืนในการแก้ไขครั้งเดียวกับที่สลับ VM ไปบูตจากดิสก์ของตัวเองตอน cutover เหตุผล: บน HCI 6.12 VM แบบ UEFI ที่มี core เดียวเปิด boot image ไม่ขึ้น (kernel ของ image หาหน่วยความจำว่างต่ำกว่า 1 MB ไม่ได้และ panic ก่อนที่จอจะแสดงผล; แล็บ 2026-12-06) ถ้ามีคนตั้งจำนวน core บนแพลตฟอร์มเองระหว่างนั้น hcimig จะไม่แตะ ผ่าน SCP ก็เช่นเดียวกัน ถ้า SCP ปฏิเสธการแก้ไข VM จะคง 2 core และ job จะบอกว่าต้องตั้งค่าอะไรเอง (การแก้ไขนี้ยังไม่เคยรันบน SCP จริง) |
| CPU model (HCI ที่ sign in โดยตรง) | ค่าที่คลัสเตอร์ตั้งไว้สำหรับ VM ใหม่ ("vCPU type" ของ HCI อ่านจาก HCI ตอนสร้าง VM: ค่าเดียวกับที่ console ของ HCI ใส่ให้ VM ใหม่); พารามิเตอร์ `cpu` ของปลายทางถ้ากำหนด; `Haswell-noTSX` เฉพาะเมื่อ HCI ไม่ตอบคำถามนี้ การตรวจปลายทางมีบรรทัดสำหรับเรื่องนี้ และปฏิเสธ model ที่ไม่ใช่ทุก node รันได้ อ่านจาก HCI 6.12.0 เมื่อ 2026-12-05; ยังไม่เคยเห็นคลัสเตอร์ที่ใช้ CPU ยี่ห้ออื่น |
| หน่วยความจำ | ขนาดเท่าต้นทาง อย่างน้อย 2048 MB ปัดขึ้นทีละ 512 MB |
| Firmware | ตามต้นทาง (BIOS ถ้าไม่รู้) |
| ดิสก์ | หนึ่งลูกต่อดิสก์ต้นทาง (เมื่อเปลี่ยน software RAID เป็นดิสก์ธรรมดา 1.3a: หนึ่งลูกต่อดิสก์ของแผนนั้น) ขนาดเท่ากัน (ปัดขึ้น) บน datastore ของปลายทาง ถ้าไม่ได้ระบุ ใช้ virtual datastore (aSAN) ที่ว่างมากสุด ไม่ใช้ iSCSI, FC, NFS หรือ local |
| การ์ดเครือข่าย | VirtIO ระหว่าง boot image คัดลอก (image มีไดรเวอร์; e1000 แบบจำลองเป็น link 1 Gbit ที่กิน CPU ของ host ทุก packet) บนเครือข่ายของปลายทาง MAC จาก HCI หรือ MAC ของต้นทางตอน cutover เมื่อเลือก "same MAC addresses" หลัง cutover: VirtIO ถ้าการปรับระบบรายงาน `RESULT virtio_net=yes` นอกนั้น e1000 ค่า `nic_model` ของงาน (virtio, e1000 หรือ rtl8139) กำหนดทั้งสองช่วง รุ่นถูกเปลี่ยนในการแก้ไขแยกต่างหากขณะ VM ปิดอยู่ หลังการแก้ไขที่สลับไปบูตจากดิสก์ของตัวเอง และก่อน MAC address: การ์ดแต่ละใบคง address, เครือข่าย และสถานะการเชื่อมต่อไว้ (HCI: ค่าของการ์ด `<model>=<MAC>,...` เปลี่ยนเฉพาะรุ่น; SCP: ส่งการ์ดของ VM กลับไปตามที่ SCP ให้มา เปลี่ยนเฉพาะ `model`) อ่านกลับเพื่อตรวจ แพลตฟอร์มที่ไม่รับจะไม่หยุด cutover: บันทึก (`boot.switch-to-disk`, `boot.nic-model` ระดับ warning) และ `nic_after` / `nic_why` ของงานบอกว่าการ์ดเป็นรุ่นไหนและต้องตั้งอะไรเอง ยังไม่ได้รันบนแพลตฟอร์มจริง |
| ชนิดดิสก์ | VirtIO ระหว่าง boot image คัดลอก หลัง cutover: VirtIO ถ้าการปรับระบบรายงาน `RESULT virtio=yes` และ `virtio` ของงานไม่ใช่ `off` นอกนั้น IDE ระบบที่คงไว้ตามเดิม (`adapt=off`) ได้ VirtIO เมื่อดิสก์ทุกลูกของเครื่องต้นทางเป็นดิสก์ VirtIO นอกนั้น IDE บน IDE ระบบเห็นดิสก์สามลูก: การย้ายที่จะจบบน IDE แน่นอนโดยมีดิสก์มากกว่านั้นถูกปฏิเสธตั้งแต่ตอนตั้งค่า และถ้าจบแบบนั้นตอน cutover จะมีคำเตือน (ขั้นตอน `boot.ide-disks`, ฟิลด์ `ide_hidden` ของงาน) **สิ่งที่ HCI แสดง กับสิ่งที่ HCI ทำจริง (พบบน HCI 6.12):** สำหรับ guest type แบบ Windows ที่ยังไม่ได้ติดตั้ง tools ของ HCI นั้น HCI แสดง "Support VirtIO" เป็นปิดเสมอ ไม่ว่าดิสก์จะอยู่บนอะไร และเปิดให้เองเมื่อ tools รายงานเข้ามาแล้ว VM ที่ถูกสลับตอน cutover จากค่าของช่วงคัดลอกพร้อม VirtIO ทำงานบนดิสก์ VirtIO จริง (เห็นจากในระบบของ VM และจากบันทึกการเปลี่ยนแปลงของ HCI เอง) hcimig บอกไว้เป็นบรรทัดธรรมดาในบันทึก (`boot.switch-to-disk`, ฟิลด์ `disk_hint` ของ VM) และระบุชนิดดิสก์ในทุกการแก้ไขที่ตามมาในขั้นตอนสลับ (MAC address ของต้นทาง, ไดรฟ์ CD) VM ที่ถูกนำกลับไปเริ่มจาก boot image หลังการสลับ จะได้ค่าของช่วงคัดลอกกลับมาโดยระบุชัด (guest type Linux, VirtIO) การบันทึกการแก้ไขค่าของ VM แบบนี้บน HCI ก่อนติดตั้ง tools จะส่งค่า "ปิด" ที่แสดงอยู่กลับไป: HCI จะย้ายดิสก์ไป IDE และไม่ยอมกลับเป็น VirtIO จนกว่าจะติดตั้ง tools แล้ว ในกรณีที่ HCI ปฏิเสธ VirtIO ตรง ๆ (VM ที่ดิสก์อยู่บน IDE อยู่แล้ว) บันทึกจะบอกเช่นนั้น (คำเตือนที่ `boot.switch-to-disk`, ฟิลด์ `ide_kept` และ `disk_note` ของ VM) และ VM เริ่มบน IDE ด้วย guest type ของตัวเอง เฉพาะเมื่อ VM นั้นมีดิสก์มากกว่าที่ IDE แสดงได้ VM จะคง guest type "Linux" ไว้แทน ซึ่ง HCI ยอมให้ใช้ VirtIO เพื่อไม่ให้ดิสก์หาย หมายเหตุจะบอกให้ตั้ง guest type หลังติดตั้ง tools แล้ว |

hcimig ลบ VM ใหม่เฉพาะเมื่อมีคนเลือกเอง ในสามที่ และก่อน cutover เสมอ: "recreate" ให้ VM ที่มีสองเครื่องอ้างสิทธิ์
(`claim-recreate`), "ลบ VM ใหม่ด้วย" ตอนนำเครื่องออก (`delete` กับ `with-vm`) และ "สร้าง VM ใหม่อีกครั้งด้วย
การตั้งค่านี้" เมื่อต้องเปลี่ยนปลายทาง datastore หรือเครือข่าย (`PUT /api/jobs/{id}/target?remake=1`) จะลบเฉพาะ VM
ที่ hcimig สร้างให้เครื่องนั้น พร้อมดิสก์ ไม่ลบ VM ของการย้ายที่เสร็จแล้ว ไม่ลบ VM ที่คนสร้างเอง และไม่แตะต้นทาง
VM แบบนี้อาจมีข้อมูลที่คัดลอกมาแล้ว จึงลบแบบเดียวกับปุ่ม Delete ของแพลตฟอร์มเอง: บน HCI ไปที่ **Recycle Bin ของ HCI**
(`diskremain=1`) ใน SCP ไปที่ recycle bin ของ SCP กู้คืนได้จากที่นั่นจนกว่าแพลตฟอร์มจะล้างถัง (หน้าต่างของปุ่มนั้นบน HCI
บอกว่า 30 วัน) และดิสก์ยังใช้พื้นที่บน datastore จนถึงตอนนั้น hcimig ไม่รับ VM ที่กู้คืนกลับมาใช้ต่อ: ต้องตั้งค่าเครื่องใหม่
และคัดลอกตั้งแต่ต้น
ค่าตั้งทั้งหมดของ VM ดูที่ [after-migration.th.md](after-migration.th.md) หัวข้อ 2

**VM ที่สร้างค้าง** (การสร้างที่ platform เริ่มแล้วแจ้งว่าล้มเหลว) ถูกลบเฉพาะเมื่อมีคนสั่ง ("ลบ VM ที่สร้างค้าง…",
action `remove-half-made` หรือการนำเครื่องออกพร้อม VM ใหม่): ลบตาม id ที่ platform ให้ และเฉพาะเมื่อยังใช้ชื่อที่ hcimig
ตั้งให้ พร้อมดิสก์เปล่า (บน HCI: ลบถาวร ไม่เข้า Recycle Bin; ใน SCP: ไปที่ recycle bin) ยังไม่เคยมีข้อมูลถูกคัดลอกเข้าไป

**Deep check ของปลายทาง** (เฉพาะเมื่อมีคนกด *Deep check…* และยืนยันตามที่หน้าต่างแจ้ง หรือ
`POST /api/destinations/{name}/check` ด้วย `{"deep": true}` ไม่ทำเอง) สร้าง VM ทดสอบหนึ่งตัวบนแพลตฟอร์มแล้วลบออก:
`hcimig-check-<8 hex>` 1 CPU, 512 MB ดิสก์ 1 GiB หนึ่งลูก การ์ดเครือข่ายไม่เชื่อมต่อ
บน HCI: สร้าง อ่าน แก้แบบที่ cutover แก้ VM (CD ว่าง boot จากดิสก์; สามครั้ง: แบบระบบ Windows ที่ใช้ดิสก์ VirtIO, แบบระบบ Windows บน IDE, แบบระบบ Linux ที่ใช้ดิสก์ VirtIO; ถ้า HCI ไม่ยอมให้ guest type แบบ Windows ใช้ดิสก์ VirtIO ผลการตรวจจะบอกไว้ โดยไม่ถือว่าล้มเหลว) เปิดเครื่องชั่วครู่แล้วปิดอีกครั้ง
(ดิสก์และ CD ไดรฟ์ว่าง จึงไม่มีอะไร boot; การเปิดเครื่องคือสิ่งที่บอกได้ว่า host ของคลัสเตอร์รัน VM ที่สร้างแบบนี้ได้หรือไม่
โดยเฉพาะ CPU model: HCI รับ model ใดก็ได้ตอนสร้าง แต่ปฏิเสธตอนเปิดเครื่อง) แล้วลบพร้อมดิสก์แบบถาวร (ไม่เข้า Recycle Bin)
ลำดับทั้งหมดนี้ รวมการแก้สามครั้งและการเปิดเครื่อง รันกับ HCI 6.12 จริงแล้วเมื่อ 2026-12-07 (HCI รับการแก้ทั้งสามครั้ง)
ผ่าน SCP ไม่มีการเปิดเครื่อง: สร้างแบบที่การย้ายสร้าง VM
(datastore, storage policy, เครือข่ายของปลายทาง, boot image ใน CD ไดรฟ์; ถ้า SCP ยังไม่มี boot image จะอัปโหลดก่อน)
อ่านกลับ แล้วลบไปที่ recycle bin ของ SCP การลบทำเสมอแม้ขั้นตอนใดล้มเหลว VM ทดสอบที่ลบไม่ได้จะถูกระบุชื่อในรายงาน
("LEFTOVER") พร้อม id ให้ลบด้วยมือ

### 4.1a ผ่าน SCP อย่างเดียว (SCP route: pool ที่ไม่ได้เข้าสู่ระบบ HCI)

เมื่อใช้ resource pool ผ่านปลายทางแบบ SCP (`internal/dest/scpdest`) ทุกขั้นข้างบนทำผ่าน API ของ SCP แทน HCI
สิ่งที่เปลี่ยนบน SCP:

| อะไร | การเปลี่ยนแปลง | ย้อนกลับ |
|---|---|---|
| Boot ISO | อัปโหลดครั้งเดียวต่อ pool และต่อ boot image ตอนสร้าง VM ใหม่ตัวแรก หรือเมื่อ admin ต่ออายุ key ของ VM ใหม่แบบ "upload now" (การตรวจปลายทางไม่อัปโหลด อ่านอย่างเดียว) เป็น **private ISO image ของ admin project** (`hcimig-site-…`) มี enrolment key ของ VM ใหม่อยู่ข้างใน เหมือนไฟล์ที่ hcimig วางบน datastore ของ HCI | คำอธิบายของ image ระบุ manager ที่สร้าง (`hcimig boot image of manager <id>`) เมื่ออัปโหลดรุ่นใหม่ manager จะลบ image รุ่นเก่า **ของตัวเอง** ที่ไม่มี VM ที่ hcimig สร้างใน pool ใส่ไว้ใน CD ไดรฟ์ (ไม่ลบของ manager อื่น) image ล่าสุดคงอยู่จนลบใน SCP |
| VM ใหม่ | สร้างด้วย *create from configuration* ใน **admin project** ของ pool บน classic network (classic switch หรือ VLAN port group ของ edge: `device_id` คือ edge, `port_id` คือ group) และ datastore ของปลายทาง SCP ใน VM group ถ้าตั้งไว้ guest type เป็น Linux ดิสก์ VirtIO board Q35 เปิด HA หน่วยความจำปัดขึ้นเป็น GB เต็ม boot ISO อยู่ใน CD ไดรฟ์แรก และ tools ISO ของ HCI (`local:iso/vmtools/VMOptimizationTools.iso`) อยู่ในอีกไดรฟ์ MAC จาก SCP ถ้า SCP ไม่มีไฟล์ boot ISO ตาม path บน datastore ใดของ pool (พบบน SCP 6.11.3) จะสร้าง VM ด้วย tools ISO อย่างเดียว แล้วใส่ boot ISO ใน CD ไดรฟ์ด้วย image id: SCP เหลือไว้แค่ไดรฟ์นั้น tools ISO จึงไม่อยู่ใน VM | |
| Cutover | ปิดเครื่อง ล้าง CD ไดรฟ์ boot จากดิสก์ก่อน เปิด VirtIO block (หรือ IDE ถ้าการปรับระบบไม่พบ driver VirtIO) แล้วตั้ง guest type จริง (Windows เปิด kvmclock) ใส่ MAC ของต้นทางถ้าเลือกไว้ แล้วส่งต่อให้ tenant, group และเครือข่ายเหมือน HCI route (หัวข้อ 5) | |
| Storage policy ของดิสก์ | เฉพาะเมื่อปลายทาง SCP ระบุ: VM ถูกสร้างด้วย policy นั้นของ datastore (`storage_policy_id`; ตามเอกสาร SCP ยังไม่เคยรันจริง) ถ้าไม่ระบุจะไม่ส่งอะไรและ SCP ใช้ค่าเริ่มต้น | เปลี่ยน policy ของ VM ใน SCP |
| Boot ISO ที่ระบุเอง | เมื่อปลายทาง SCP ระบุ ISO image ที่มีใน SCP แล้ว image นั้นจะถูกใส่ใน CD ไดรฟ์ของ VM ใหม่ hcimig ไม่อัปโหลดและไม่ลบ image ใด | |
| อัปเดต boot ISO | ใส่ image ใหม่ใน CD ไดรฟ์ SCP จะเหลือไว้แค่ไดรฟ์นั้น tools ISO จึงไม่อยู่ใน VM แล้ว | |
| ลบ (recreate) | ปิดเครื่องแล้วลบไปที่ **recycle bin ของ SCP** | SCP ล้างเองเมื่อครบเวลาเก็บ |

ถ้า SCP ไม่รับ guest type จริง VM จะคง type Linux และดิสก์คงตามที่การปรับระบบเลือก บันทึกของงานจะบอกให้ตั้ง type
ใน SCP หลังติดตั้ง tools แล้ว

### 4.2 ขั้นตอนการปรับระบบ

การปรับระบบ (`bootimg/rootfs/usr/lib/hcimig/finalize.sh`) รันใน VM ใหม่หลังการคัดลอกรอบสุดท้าย ทำงานกับดิสก์ที่คัดลอกมา
ไม่ใช่กับต้นทาง ขั้นตอนที่ล้มเหลวจะเขียนบรรทัด WARN และขั้นตอนอื่นยังทำต่อ receiver เพิ่ม `finalize.output` (log ทั้งหมด)
และ manager เพิ่ม `finalize.not-adapted` เมื่อไม่พบระบบที่รู้จักหรือระบบถูกเข้ารหัส

| รหัสขั้นตอน | การเปลี่ยนแปลง | เก็บค่าเดิมไว้? |
|---|---|---|
| `finalize.partitions` | `sgdisk -e` ย้าย backup GPT header ไปท้ายดิสก์ที่ใหญ่กว่า ประกอบ LVM และ RAID เพื่อใช้ในการปรับระบบ volume ของ dynamic disk ของ Windows ถูกประกอบด้วย libldm (device-mapper `ldm_vol_*` ในหน่วยความจำของ boot image เท่านั้น ขั้นตอนนี้ไม่เขียนอะไรลงดิสก์) เพื่อให้ volume แบบ mirror ของ Windows ถูกแก้ผ่าน mirror แล้วแยกออกอีกครั้งใน `finalize.cleanup` | ไม่ (ไม่เก็บตำแหน่ง backup header เดิม) |
| `finalize.scan` | หา file system, LVM, RAID สำหรับชุด md RAID ที่มาเป็นดิสก์ธรรมดา (1.3a): หนึ่งบรรทัดบอกชุด ดิสก์ที่อยู่ตอนนี้ และสิ่งที่ดิสก์นั้นมี หนึ่งบรรทัดเมื่อ `/etc/lvm/devices/system.devices` ของ guest ยังระบุชื่อชุด (LVM แก้รายการนั้นเองตอนเปิดครั้งแรกเมื่อมีบรรทัด `PRODUCT_UUID`; พบกับ lvm2 2.03.28) เตือนเมื่อไม่พบอะไรที่รู้จักบนดิสก์ เมื่อรายการนั้นไม่มีบรรทัดดังกล่าวหรือ `device_ids_refresh = 0` เมื่อ `filter` ของ LVM อาจกัน LVM จากดิสก์ใหม่ หรือเมื่อ `fstab` ยังระบุชื่อชุดอยู่ | ไม่เปลี่ยนอะไร |
| `finalize.detect` | หา root ของ Linux หรือ system volume ของ Windows | ไม่เปลี่ยนอะไร |
| `finalize.mount` | Linux: root แบบอ่านเขียน และ `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var` Windows: `ntfs3` ถ้าไม่ได้หรือได้แบบอ่านอย่างเดียว ใช้ `ntfs-3g` กับ `remove_hiberfile` | `remove_hiberfile` **ลบไฟล์ hibernation** |
| `finalize.initramfs` | ถ้า ramdisk มี `virtio_blk virtio_scsi virtio_pci ata_piix sd_mod` อยู่แล้วจะเก็บไว้ ไม่เช่นนั้นสร้างใหม่ใน chroot ด้วยเครื่องมือของระบบเอง dracut: `/etc/dracut.conf.d/99-hcimig.conf` กับ `hostonly="no"` (เขียนแม้เก็บ ramdisk ไว้) update-initramfs: เพิ่ม module ใน `/etc/initramfs-tools/modules` และเปลี่ยน `MODULES=dep` เป็น `MODULES=most` mkinitcpio: บรรทัด `MODULES+=` mkinitfs: `features=` SUSE: `INITRD_MODULES` ใน `/etc/sysconfig/kernel` Red Hat 4/5: `mkinitrd --with` เฉพาะ kernel 2.6.18 ขึ้นไป หรือ kernel ที่ไม่มีไดรเวอร์ IDE ในตัว ถ้า ramdisk ที่สร้างใหม่ขาดขั้นที่ตัวเดิมมี (LVM, RAID, การเข้ารหัส, root device) จะทิ้งตัวใหม่และนำตัวเดิมกลับมา | `mkinitrd` ของ Red Hat 4/5: **มี** ramdisk ที่ถูกแทนยังอยู่เป็น `<ชื่อ>.before-hcimig` ใน `/boot` เครื่องมืออื่น: **ไม่** ramdisk ที่สร้างใหม่ทับของเดิมโดยไม่มีสำรอง การแก้ค่าตั้งค้างอยู่และมีผลกับเคอร์เนลรุ่นหลังด้วย |
| `finalize.fstab` | แทนชื่อแบบ `/dev/sdXN`, `by-id` และ `by-path` ใน `/etc/fstab` และ `/etc/crypttab` ด้วย `UUID=` (บรรทัด comment ของสองไฟล์นี้คงไว้ตามเดิมและไม่ถูกบันทึกว่าเปลี่ยน) สำหรับชุดที่มาเป็นดิสก์ธรรมดา (1.3a) ทำแบบเดียวกันกับ `/dev/mdN`, `/dev/md/<ชื่อ>`, partition ของมัน และชื่อ `by-id/md-*` และใน `/etc/mdadm.conf` กับ `/etc/mdadm/mdadm.conf` บรรทัด `ARRAY` ของชุด (หาด้วยชื่อหรือ UUID รวมบรรทัดต่อเนื่อง) ถูกทำเป็น comment ด้วยคำนำหน้า `# hcimig: this RAID set is a plain disk on this VM:` ก่อน rebuild ramdisk เมื่อไม่เหลือชุด RAID ใดบน VM ใหม่เลย (ไม่มีบรรทัด `ARRAY` และไม่มีชุดที่คัดลอกตามเดิม) จะลบ link `/etc/systemd/system/*.wants/mdmonitor.service`: เมื่อไม่มีอะไรให้เฝ้า service นั้นจะจบเป็น failed ทุกครั้งที่เปิดเครื่อง ตัว unit และแพ็กเกจยังอยู่ | ไม่มีสำรอง แก้ในที่ ยกเลิก: ลบคำนำหน้าออก; `systemctl enable mdmonitor` |
| `finalize.grub` | แทนแบบเดียวกันใน `/etc/default/grub`, `/etc/kernel/cmdline`, `grub.cfg`, `grub.conf`, `menu.lst`, `grub.cfg` บน EFI, BLS entry, `/etc/sysconfig/grub` (ไม่แก้ `grubenv` เลย) ระบบที่โปรแกรมบูต (`/sbin/nash` ของ Red Hat / CentOS 3 และ 4) ไม่รู้จัก `UUID=` จะได้ `LABEL=<label>` หรือชื่อ IDE `/dev/hdaN` แทน ทั้งในไฟล์นี้และใน `/etc/fstab` ถ้าไม่แน่ใจทั้งสองอย่าง ไฟล์บูตจะคงชื่อเดิมไว้พร้อมบรรทัด WARN | ไม่มีสำรอง |
| `finalize.nics` | `/etc/udev/rules.d/70-hcimig-net.rules` ผูกชื่อ interface กับ MAC ใหม่ ล้างเนื้อหา `70-persistent-net.rules` และ `30-net_persistent_names.rules` แทน MAC เดิมด้วย MAC ใหม่ในไฟล์ ifcfg, netplan, NetworkManager, `interfaces` และ systemd-networkd รวมถึงไฟล์ใต้ `/etc/sysconfig/networking/` ระบบเก่า: ถ้าไม่มี `/etc/udev/rules.d` หรือ udev เก่ากว่า 098 จะไม่เขียนกฎตั้งชื่อ และแทน MAC เดิมใน `70-persistent-net.rules` / `30-net_persistent_names.rules` แทนการล้างเนื้อหา ใน `/etc/sysconfig/hwconf` (รายการฮาร์ดแวร์ของ kudzu) รายการของการ์ดเครือข่ายแต่ละใบถูกเขียนใหม่ให้ตรงกับการ์ดของ VM นี้ (`network.hwaddr`, `driver`, `desc`, `vendorId`, `deviceId`, `subVendorId`, `subDeviceId` บรรทัดอื่นของรายการคงเดิม) และรายการของการ์ดที่ VM นี้ไม่มีจะถูกเอาออก เพื่อไม่ให้ kudzu ย้าย `ifcfg-ethN` ออกหรือแสดงหน้าจอฮาร์ดแวร์ตอนเปิดเครื่อง และตั้งไดรเวอร์ในบรรทัด `alias ethN` ของ `/etc/modprobe.conf` หรือ `/etc/modules.conf` เป็นตัวที่ระบบนี้มีสำหรับการ์ดใหม่ เมื่อเลือก "same MAC addresses" (`keep_mac`) MAC ไม่เปลี่ยน **ตระกูล Red Hat ที่ใช้ service `network` (มี `network-functions` ที่รู้จัก `LINKDELAY`):** เพิ่มสองบรรทัดท้ายไฟล์ `ifcfg-*` ใน `/etc/sysconfig/network-scripts` ของการ์ดที่ขอ address ด้วย DHCP ตอนเปิดเครื่องและยังไม่มี `LINKDELAY` (เฉพาะการ์ดธรรมดา: ไม่เขียนให้ bonding master, bridge, การ์ดสมาชิก, alias หรือการ์ดที่ตั้ง address แบบ fixed ซึ่งค่าเดียวกันนี้กลายเป็นการ sleep ทุกครั้งที่เปิดเครื่อง): comment "added by hcimig" และ `LINKDELAY=30` service จะรอ link ของการ์ดได้นานสุด 30 วินาทีแทน 5 วินาทีก่อนขอ address และไปต่อทันทีที่ link มา (CentOS 6.6 ใน lab: link ของการ์ดที่ HCI เปลี่ยนเป็น VirtIO หลังติดตั้งเครื่องมือ มาช้า 8.1 ถึง 8.5 วินาทีในการเปิดครั้งแรกที่ใช้การ์ดนั้น VM จึงไม่มี address จนกว่าจะสั่ง `ifup` เมื่อมีบรรทัดนี้ VM ได้ address เอง) ไม่เขียนเมื่อตั้ง `fix_linkdelay=0` ย้อนกลับ: ลบสองบรรทัดนั้น | ไม่มีสำรอง |
| `finalize.registry` | คัดลอก SYSTEM hive ไว้ที่ `Windows\System32\config\SYSTEM.hcimig-bak` ก่อน ตั้ง `Start=0` ให้ `atapi`, `intelide`, `pciide`, `msahci`, `storahci`, `viostor`, `vioscsi` ที่มีอยู่ และลบ key `StartOverride` ของมัน เพิ่ม IDE ใน critical device database ถ้ามี key นั้น ใส่ไดรเวอร์ VirtIO ถ้ายังไม่มี (`System32\drivers\viostor.sys`, `%SystemRoot%\Drivers\hcimig-virtio\{viostor,vioscsi,netkvm,balloon,vioserial}` และบน Windows ก่อน Vista เพิ่ม `…\nusb3` (ไดรเวอร์ของผู้ผลิตสำหรับ USB 3.0 controller ของแพลตฟอร์ม เซ็นโดย Microsoft จาก image เครื่องมือ), service `viostor`, package ใน driver database หรือ critical device entry, ขยาย `DevicePath`) ไดรเวอร์เครือข่าย VirtIO (`netkvm`) สำหรับ Windows Vista / Server 2008 ขึ้นไป: เมื่อระบบยังไม่มี `netkvm.sys` และ service ของมัน แพ็กเกจของรุ่นนั้นถูกคัดลอกไปที่ `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (แม้ไดรเวอร์ดิสก์จะติดตั้งอยู่แล้วก็ตาม) และระบุใน `DevicePath` service ที่ทำงานครั้งเดียวตอนเปิดเครื่องครั้งแรกติดตั้งด้วย `pnputil` ก่อนคืนค่าเครือข่ายแบบ static | `SYSTEM.hcimig-bak` **ค้างอยู่** (คือ hive เดิม) ไฟล์ไดรเวอร์และ `DevicePath` ค้าง |
| `finalize.network` | Windows เมื่อเปิด `restore_ip`: อ่านค่า IPv4 แบบ fixed แล้วเขียน `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd` ที่ตั้งค่ากลับด้วย `netsh` ตอนเปิดเครื่องครั้งแรก เฉพาะเมื่อรู้แน่ว่าเป็นการ์ดใด log `%SystemRoot%\Temp\hcimig-net.log` | อ่านค่าเท่านั้น ไม่เปลี่ยน log ค้าง |
| `finalize.registry` | Windows ก่อน Vista / Server 2008 (XP, Server 2003) เมื่อเปิด `quiet_new_hardware`: เขียน `%SystemRoot%\Temp\hcimig-firstboot\hcimig-hw.cmd` ตอนเปิดเครื่องครั้งแรก สคริปต์นี้ (รันด้วยบัญชี system) ตั้ง `ConfigFlags` = 0x40 ("ไม่ต้องถามอีก" ค่าเดียวกับที่หน้าสุดท้ายของ Found New Hardware wizard ตั้ง) ใต้ `HKLM\SYSTEM\CurrentControlSet\Enum\PCI\…` และ `…\Enum\ACPI\…` เฉพาะอุปกรณ์ของ platform ใหม่ที่ **ไม่มีไดรเวอร์** และมี ID ต่อไปนี้: `VEN_1AF4&DEV_1002/1003/1005/1043/1044/1045` (ช่องทางของ tools, memory balloon, random numbers), `VEN_1033&DEV_0194` และ `VEN_1B36&DEV_000D` (USB 3.0 controller), `QEMU0002` (อุปกรณ์ configuration) **ID ใดที่แพ็กเกจไดรเวอร์ที่คัดลอกเข้าไประบุถึง จะถูกตัดออกจากรายการนี้ตอนเขียนสคริปต์**: อุปกรณ์ที่มีไดรเวอร์ต้องได้ไดรเวอร์ ไม่ใช่ถูกปิดเสียง กับ image เครื่องมือของ HCI 6.x บน Server 2003 จะเหลือ `QEMU0002`, `VEN_1AF4&DEV_1005` และ `VEN_1B36&DEV_000D` (image ไม่มีไดรเวอร์สำหรับ Windows รุ่นนี้) บันทึกระบุทั้งสองกลุ่ม การ์ดเครือข่าย, disk controller, อุปกรณ์ที่มีไดรเวอร์ และอุปกรณ์อื่นทั้งหมดไม่ถูกแตะ log `%SystemRoot%\Temp\hcimig-hw.log` ระบุอุปกรณ์ที่ถูกเปลี่ยนทุกตัว | ไม่ (ค่านี้ไม่มีอยู่ก่อน) ย้อนกลับ: Device Manager เลือก "Reinstall driver" ที่อุปกรณ์ หรือลบค่านี้ log ค้าง |
| `finalize.registry` | Windows Vista / Server 2008 ขึ้นไป เมื่อเปิด `drop_dead_shadow_storage` (ค่าเริ่มต้น; งานหนึ่งปิดได้ด้วยการตั้งค่า `drop_dead_shadow_storage=off` ผ่าน API หรือ `hcimig ctl create --set drop_dead_shadow_storage=off`) และเฉพาะเมื่อ agent บนต้นทางแจ้งว่าไม่ได้อ่านไฟล์ store ของ shadow copy (บน VM ใหม่จึงเป็นศูนย์): เขียน `%SystemRoot%\Temp\hcimig-firstboot\hcimig-vss.cmd` ตอนเปิดเครื่องครั้งแรก สคริปต์ (รันด้วยบัญชี system) รอ 30 วินาที ถาม Windows ว่ามี shadow copy หรือไม่ (`vssadmin list shadows`) และ **เฉพาะเมื่อ Windows ไม่แสดง shadow copy เลย** จึงลบไฟล์ `System Volume Information\{id}{3808876b-c176-4e48-b7ae-04046e6cc752}` บนทุก volume ไม่แตะ catalogue (ไฟล์ที่ชื่อ `{3808876b-…}` อย่างเดียว) และไฟล์อื่นใด ถ้า Windows ยังแสดง shadow copy หรือถามไม่ได้ จะไม่ลบอะไร ส่วน store ที่ Windows ยังใช้อยู่ถูกเปิดค้างไว้และลบไม่ได้อยู่แล้ว log `%SystemRoot%\Temp\hcimig-vss.log` ระบุไฟล์ที่ลบพร้อมขนาด และไฟล์ที่ Windows ไม่ยอมให้ลบ | ไม่ (ไฟล์เหล่านี้เป็นศูนย์) ถ้าปิดตัวเลือกนี้ ไฟล์จะค้างอยู่จนกว่าจะมีคนลบ log ค้าง |
| `finalize.registry` | Windows Vista / Server 2008 ขึ้นไป, VM ที่มีดิสก์มากกว่าหนึ่งลูก เมื่อเปิด `fix_disks_online` (ค่าเริ่มต้น; งานหนึ่งปิดได้ด้วยการตั้งค่า `fix_disks_online=0`) และนโยบายดิสก์ใหม่ของระบบ (SAN policy, `HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters` ค่า `SanPolicy`) ยังไม่ใช่ "online": ใน SYSTEM hive ของสำเนา ตั้ง `SanPolicy` เป็น 1 (online) **สำหรับการเปิดเครื่องครั้งแรก** และเขียน `%SystemRoot%\Temp\hcimig-firstboot\hcimig-disks.cmd` ตอนเปิดเครื่องครั้งแรก สคริปต์นี้ (ทำงานด้วยบัญชี system) รอ 20 วินาที ตั้ง `SanPolicy` กลับเป็นค่าที่ต้นทางมี (หรือลบค่านั้นถ้าต้นทางไม่มี) บอก Windows ที่กำลังทำงานด้วย `diskpart` (`san policy=…` เมื่อค่านั้นมีชื่อ) และเขียนผล `list disk` ของ `diskpart` ลง log `%SystemRoot%\Temp\hcimig-disks.log` เหตุผล: เมื่อนโยบายเป็น "offline สำหรับ shared bus" ซึ่งเป็นค่าที่มากับ Windows Server, Windows จะปล่อยดิสก์ที่พบในตำแหน่งที่ไม่เคยมีดิสก์มาก่อนให้ offline และ read-only ถ้าดิสก์นั้นนับเป็น shared และดิสก์ VirtIO นับเช่นนั้น ระบบที่ย้ายมาพบ data disk ในตำแหน่งใหม่ volume จึงหายไปจนกว่าจะมีคนสั่ง online ทีละลูก (พบใน lab บน Windows Server 2022 เมื่อ 2026-12-07: data disk หนึ่งในห้าลูก) Windows จำดิสก์ที่ online แล้วไว้ รันใน lab วันเดียวกันบนระบบนั้น: data disk ทั้งห้าลูก online ตั้งแต่เปิดเครื่องครั้งแรก นโยบายกลับเป็นค่าเดิมประมาณ 70 วินาทีหลังเปิดเครื่อง และดิสก์ยัง online หลัง restart ยังไม่ได้รัน: Windows รุ่นอื่น และระบบที่ registry ไม่มีค่านี้ **สิ่งที่แยกไม่ได้:** ดิสก์ที่ต้นทางตั้งใจให้ offline จะ online พร้อมลูกอื่นเมื่ออยู่ในตำแหน่งใหม่ | หลังเปิดเครื่องครั้งแรก นโยบายกลับเป็นเหมือนต้นทาง ดิสก์ยัง online อยู่ log ยังอยู่ ยกเลิกสำหรับดิสก์หนึ่งลูก: Disk Management เลือก "Offline" |
| `finalize.registry` | Windows ก่อน Vista / Server 2008 (XP, Server 2003) เมื่อเปิด `trust_platform_drivers` (ค่าเริ่มต้น) และมีการคัดลอกไดรเวอร์จาก image เครื่องมือ: คัดลอก SOFTWARE hive ไว้ก่อนและใส่คืนถ้าการแก้ไขล้มเหลว เพิ่ม certificate สามใบจากโฟลเดอร์ `cert` ของ image เครื่องมือลงใน certificate store ของเครื่อง เหมือนที่ตัวติดตั้งของแพลตฟอร์มทำ: `SfVirtioSha1Root.cer` (DigiCert Assured ID Root CA) ลง Trusted Root Certification Authorities, `SfVirtioSha1Mediate.cer` (DigiCert Assured ID Code Signing CA-1) ลง Intermediate Certification Authorities, `SfVirtioSha1.cer` (certificate สำหรับเซ็นโค้ดของผู้ผลิตแพลตฟอร์ม) ลง Trusted Publishers: อย่างละหนึ่ง key ใต้ `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<SHA-1 fingerprint>` เหตุผล: Windows รุ่นนี้ที่ไม่ได้อัปเดต root ตรวจลายเซ็นของไดรเวอร์แพลตฟอร์มไม่ได้ จึงไม่ยอมติดตั้งเอง (ใน `setupapi.log`: "blocked (server install) … a certificate chain could not be built to a trusted root authority") แล้วถามหาไดรเวอร์ทุกครั้งที่ administrator sign in root จะถูกเพิ่มเฉพาะเมื่อ fingerprint เป็น `0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43` ถ้าเป็นไฟล์อื่นจะไม่เพิ่มอะไรเลย บันทึกระบุ store และ fingerprint ของแต่ละใบ | ไม่ (key เหล่านี้ไม่มีอยู่ก่อน) ย้อนกลับ: `certmgr.msc` ของ computer account ลบ certificate สามใบนั้น ถ้าปิดตัวเลือกนี้ Windows จะถามหาไดรเวอร์จนกว่าจะมีคนให้ติดตั้ง |
| `finalize.registry` | Windows ก่อน Vista / Server 2008 (XP, Server 2003) เมื่อเปิด `usb_pointer_off` (ค่าเริ่มต้น): ใน SYSTEM hive ที่คัดลอกมา ตั้ง `ConfigFlags` บิต 1 ("disabled" ค่าเดียวกับ "Disable" ใน Device Manager) ที่ `Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7` ซึ่งเป็นอุปกรณ์ชี้ตำแหน่ง USB ที่ Sangfor HCI ต่อเข้ามาขณะ web console ของ VM เปิดอยู่ ถ้าระบบยังไม่มีรายการนี้จะสร้างให้ (ค่า 0x41: disabled และไม่ถาม) รายการที่มีอยู่แล้วคง flag อื่นไว้ ตอนเปิดครั้งแรก `hcimig-hw.cmd` ตั้งบิตเดียวกันให้รายการอื่นของอุปกรณ์นี้ที่ Windows มี ณ ตอนนั้น (บอร์ดอื่น) และบันทึกชื่อไว้ใน `%SystemRoot%\Temp\hcimig-hw.log` เหตุผล: ขณะที่ Windows รุ่นนี้ขับอุปกรณ์ดังกล่าว restart หรือ shutdown จะไม่จบ (after-migration.th.md 4.3) ตัวชี้ของ web console จะทำงานแบบเมาส์ PS/2 แทน | ไม่; ย้อนกลับ: Device Manager, "Enable" ที่อุปกรณ์ หรือลบค่านั้น |
| `finalize.tools` | วาง guest tools ของแพลตฟอร์มไว้สำหรับการเปิดเครื่องครั้งแรก (4.3) | |
| `finalize.agent-cleanup` | ลบสำเนาของ agent ที่ติดมากับดิสก์ เฉพาะ path ที่ agent รายงาน บรรทัดเริ่ม agent ใน `rc.local` ถูกเอาออกด้วยแม้ `/etc/rc.local` เป็น link ไปยัง `rc.d/rc.local` (Red Hat / CentOS 5 และ 6): ตาม link หนึ่งขั้น เฉพาะภายในระบบที่คัดลอกมา และเฉพาะไปยังไฟล์ชื่อ `rc.local` Windows: ลบไฟล์ task `System32\Tasks\hcimig-agent` และ key `TaskCache` ใน SOFTWARE hive ด้วย (ใช้สำรองชั่วคราวระหว่างแก้) | ไม่ |
| `finalize.unmount` | unmount และเขียนข้อมูลลงดิสก์ | |
| `finalize.uefi` | ถ้าไม่มี `EFI/BOOT/BOOTX64.EFI`: คัดลอก `bootmgfw.efi` หรือ shim พร้อมไฟล์ในโฟลเดอร์เดียวกัน หรือ `grubx64.efi` พร้อม `grub.cfg` ไปไว้ที่นั่น | loader ที่เพิ่มค้างอยู่ |
| `finalize.cleanup` | `vgchange -an`, `mdadm --stop` | |

ไฟล์ใหม่บน Linux ได้ SELinux label ตามไฟล์ข้างเคียง volume ที่เข้ารหัส (BitLocker, LUKS) คัดลอกตามเดิมและไม่ปรับ
(`finalize.not-adapted`)

### 4.2a คงระบบที่คัดลอกมาไว้ตามเดิม (`adapt=off`)

สำหรับปลายทางที่เป็นเซิร์ฟเวอร์จริง และสำหรับระบบที่อาจต้องย้ายกลับไปที่เดิม สิ่งที่การปรับระบบเพิ่มเข้าไปนั้นมีไว้สำหรับฮาร์ดแวร์เสมือน
ของแพลตฟอร์ม บนเครื่องจริงจึงผิดหรือไม่ต้องการ การย้ายจะคงระบบไว้ตามเดิม

- เมื่อตั้งค่าไว้อย่างนั้น ใช้ได้กับปลายทางทุกแบบ: "คงระบบที่คัดลอกมาไว้ตามเดิม" ในฟอร์มตั้งค่า (ใต้ "ตัวเลือกเพิ่มเติม"
  ปิดไว้เป็นค่าเริ่มต้น VM ใหม่จะถูกปรับระบบ) หรือ `adapt=off` ผ่าน API หรือ `hcimig ctl create --set adapt=off`
  VM ที่ hcimig สร้างบนแพลตฟอร์มจะยังใช้ดิสก์ IDE (การเปลี่ยนเป็นดิสก์ VirtIO ขึ้นกับผลของการปรับระบบ)
- โดยอัตโนมัติ เมื่อเครื่องปลายทางรายงานว่าเป็นเครื่องจริง ใช้ `adapt=on` ถ้าต้องการให้ปรับระบบอยู่ดี การย้ายที่เปลี่ยน software RAID
  เป็นดิสก์ธรรมดา (1.3a) จะถูกปรับระบบแม้ปลายทางเป็นเครื่องจริง เพราะต้องบอกระบบเรื่องดิสก์ของมัน
  ส่วนเครื่องมือของแพลตฟอร์มจะไม่ถูกวางบนเครื่องจริงไม่ว่ากรณีใด

เมื่อคงไว้ตามเดิม จากตารางในหัวข้อ 4.2 จะทำเฉพาะรายการต่อไปนี้

| รหัสขั้นตอน | การเปลี่ยนแปลง | เก็บค่าเดิมไว้? |
|---|---|---|
| `finalize.partitions` | อ่าน partition table ใหม่ และ `sgdisk -e` ย้าย backup GPT header ไปท้ายดิสก์ที่ใหญ่กว่า | ไม่ เป็นเรื่องของดิสก์ ไม่ใช่ของระบบ |
| `finalize.agent-cleanup` | เฉพาะเมื่อต้นทางรัน agent ของ hcimig และการย้ายไม่ได้เลือกเก็บ agent ไว้: mount ระบบที่ agent เคยรันแล้วลบสำเนาของ agent เหมือนในหัวข้อ 4.2 (ถ้าปล่อยไว้ agent จะเริ่มทำงานบนปลายทางและรายงานตัวเป็นต้นทาง) ถ้าไม่มี agent ให้ลบ จะไม่เปิด file system ใดเลย | เหมือนหัวข้อ 4.2 |
| `finalize.as-is` | บรรทัดในบันทึกที่บอกว่าระบบถูกคงไว้ตามเดิม และเพราะอะไร (เลือกไว้ หรือผู้ผลิตและรุ่นของเครื่องปลายทาง) | |

นอกจากนี้ไม่ทำอะไร: ไม่ใส่ไดรเวอร์ ไม่สร้าง ramdisk ไม่แก้ `fstab` ไฟล์ของ boot loader หรือชื่ออุปกรณ์ ไม่ตั้งค่าเครือข่าย
ไม่แก้ registry ไม่วางสคริปต์ตอนเปิดเครื่องครั้งแรก ไม่ติดตั้งเครื่องมือ ไม่เขียน boot entry เมื่อใช้ `adapt=off`
software RAID ของเครื่องจะถูกคัดลอกตามเดิม (ระบบที่ไม่ถูกแก้ไม่มีทางรู้ว่าชุด RAID กลายเป็นดิสก์ธรรมดา)
การย้ายที่เสร็จแล้วจะแสดงว่า "คงระบบไว้ตามเดิม" ไม่ใช่ "ยังไม่ได้ปรับระบบ" ระบบที่คัดลอกมาต้องมีไดรเวอร์ของตัวควบคุมดิสก์
และการ์ดเครือข่ายของปลายทางอยู่ในตัวเอง ซึ่งมีอยู่แล้วเมื่อย้ายกลับไปยังเครื่องหรือแพลตฟอร์มเดิม

### 4.3 Guest tools และสคริปต์ตอนเปิดเครื่องครั้งแรก

| | Linux | Windows |
|---|---|---|
| วางเมื่อ | มี tools image, ยังไม่ได้ติดตั้ง `SangforVMSTool`, เปิด `guest_tools` และ kernel ของระบบมีไดรเวอร์ VirtIO serial (`virtio_console`) | มี tools image ที่มี `VMOptimizationTools.exe`, เปิด `guest_tools` และเป็น Windows Vista / Server 2008 ขึ้นไป (บน XP และ Server 2003 ไม่วางอะไรสำหรับเครื่องมือ: ต้องติดตั้งเอง) |
| ไฟล์ | `/var/lib/hcimig-tools/` (ตัวติดตั้ง, package, `run-once.sh`, `attempts`, `report.conf` 0600, `report.sh` 0700) | `%SystemRoot%\Temp\hcimig-vmtools\`, `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd`, `hcimig-net.cmd`, `report.conf` เฉพาะ SYSTEM และ Administrators, `hcimig-report.ps1`) `hcimig-run.cmd` ติดตั้งไดรเวอร์เครือข่าย VirtIO ก่อนเมื่อการปรับระบบใส่ไว้ (`pnputil` กับ `%SystemRoot%\Drivers\hcimig-virtio\netkvm\netkvm.inf`; log `%SystemRoot%\Temp\hcimig-net.log`) ไดรเวอร์ค้างอยู่ในระบบ เหมือนไดรเวอร์ที่ติดตั้งเอง |
| เริ่มโดย | unit `/etc/systemd/system/hcimig-vmtools.service` และ link หรือสองบรรทัดใน `rc.local` ที่มีเครื่องหมาย `# hcimig-vmtools` | service `hcimig-vmtools` (process ของตัวเอง, อัตโนมัติ, LocalSystem) ที่รัน `hcimig-run.cmd` |
| จำนวนครั้ง | 3 ครั้งของการเปิดเครื่อง | 5 ครั้งต่อการเปิดเครื่อง, 5 ครั้งของการเปิดเครื่อง |
| ลบตัวเอง | unit หรือบรรทัด: ทุกกรณี `/var/lib/hcimig-tools`: เฉพาะเมื่อสำเร็จ | service และ `hcimig-firstboot`: ทุกกรณี สำเนา `hcimig-vmtools`: เฉพาะเมื่อสำเร็จ |
| log (ค้าง) | `/var/log/hcimig-vmtools.log` | `%SystemRoot%\Temp\hcimig-vmtools.log`, `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` |
| สิ่งที่ตัวติดตั้งของ platform เปลี่ยนเอง (ไม่ใช่ไฟล์ของ hcimig) | service `SangforVMSTool` และ package ของมัน **และปิด service `qemu-guest-agent` ถ้าระบบมีอยู่** (log ของมัน: "Detect qemu-guest-agent service may conflict with vmtools, try to disable it" ตัว package ยังติดตั้งอยู่ พบบน Fedora 45 เมื่อ 2026-12-06) นอกจากนี้เรายังไม่ได้ไล่รายการ ให้ดูจาก log ข้างบน | service และ driver ของมันเอง เรายังไม่ได้ไล่รายการ |
| รายงาน | ไปที่ `/api/tools-report` ของ manager ด้วยรหัสเฉพาะงาน (7 วัน ไม่เกิน 40 รายงาน) ส่งด้วย `curl` และใช้ `wget` เมื่อระบบไม่มี curl หรือเมื่อ curl เก่าเกินกว่าจะตรวจ key ของ manager และตกลงการเชื่อมต่อแบบเข้ารหัสไม่ได้ (RHEL/CentOS 6 ก่อน 6.7) | เหมือนกัน (PowerShell) |

---

## 5. Cutover ทีละขั้นตอน

ตามลำดับในโค้ด (`internal/manager/manager.go`: `startCutover`, `startCutoverPass`, `startPass`, `passDone`,
`switchDestination`, `sourceOff`, `startDestination`; `scpjob.go`):

| # | รหัสขั้นตอน | เกิดอะไรขึ้น | ย้อนกลับได้? | เครื่องต้นทาง |
|---|---|---|---|---|
| 1 | `cutover.plan` | cutover ที่วางแผนไว้เริ่มตามเวลา (ถ้าเริ่มไม่ได้ภายใน 1 ชั่วโมงจะไม่เริ่ม) การกด Cut over เองจะยกเลิกแผน | ได้ | ไม่ถูกแตะ |
| 2 | `cutover.wait-collector` | รอ collector ของ VMware | ได้ | ไม่ถูกแตะ |
| 3 | `cutover.compare-first` | บันทึกการเปลี่ยนแปลงของต้นทางยังไม่ได้รับการยืนยัน: คัดลอกแบบเทียบทุก block ก่อน ขณะต้นทางยังทำงาน | ได้ | ไม่ถูกแตะ |
| 4 | `cutover.catch-up` | การคัดลอกล่าสุดเก่าแล้ว: คัดลอกแบบปกติก่อน ขณะต้นทางยังทำงาน | ได้ | ไม่ถูกแตะ |
| 5 | `tools.load` | ใส่ tools image ของแพลตฟอร์มในไดรฟ์ CD ของ VM ใหม่ | ได้ | ไม่ถูกแตะ |
| 6 | `pass.start` | "CUTOVER started: final pass (quiesce source: true/false)" แช่แข็งหรือ snapshot แบบ quiesce ถ้าเลือก พื้นที่ต้นทางที่อ่านไม่ได้ทำให้ปฏิเสธ cutover (`source.unreadable`) ยกเว้นยอมรับไว้ | ได้ | แค่แช่แข็ง / snapshot |
| 7 | `cutover.retry` | รอบสุดท้ายที่ตัวอ่านหายไป เริ่มใหม่เอง | ได้ | เหมือนข้อ 6 |
| 8 | `finalize.*` | การปรับระบบ (หัวข้อ 4) เมื่อเริ่มแล้วหยุดไม่ได้ | ดิสก์ของ VM ใหม่เปลี่ยน ต้นทางไม่ถูกแตะ | ปลดเมื่อจบ |
| 9 | `finalize.not-adapted` | คำเตือน: ไม่พบระบบที่รู้จัก หรือถูกเข้ารหัส | | |
| 10 | `boot.switch-to-disk` | ปิด VM ใหม่ เอา CD ออก บูตจากดิสก์ VirtIO หรือ IDE ตั้ง MAC ถ้าเลือกเก็บ | ถ้าล้มเหลว: งาน failed และ **ต้นทางไม่ถูกแตะ** | ไม่ถูกแตะ |
| 11 | `cutover.handover`, `scp.place` | เฉพาะ SCP: วาง VM ใหม่ใน tenant ถ้าล้มเหลว VM ใหม่ไม่ถูกเปิดและต้นทางไม่ถูกแตะ ("Start outside the tenant" หรือ "Hand over again") | ได้ | ไม่ถูกแตะ |
| 12 | `cleanup.agent` | ต้นทางที่มี agent และเปิด "Remove the agent": agent ลบตัวเอง แล้ว shutdown หรือ disconnect ถ้าเลือก | ติดตั้ง agent ใหม่ได้ | เปลี่ยนเฉพาะที่เลือก |
| 13 | `power.source-off` | `shutdown` หรือ `disconnect` ตามที่เลือก `keep` บันทึกเป็น skip พร้อมข้อความ "nothing is done to the source" และเป็นคำเตือนเมื่อ VM ใหม่ถูกเปิดคู่กับเครื่องต้นทางที่ยังทำงานอยู่ (ทั้งสองเครื่องอยู่ในเครือข่ายด้วยชื่อเดียวกัน และ IP เดียวกันถ้าตั้งแบบ fixed) คำสั่ง command line แสดงข้อความเดียวกันก่อนเริ่ม cutover แบบนี้ | ได้ (เปิดเครื่อง / เปิดการ์ด) | เฉพาะที่เลือก |
| 14 | `power.dest-on` | เปิด VM ใหม่หลังต้นทางบอกว่าปิดแล้ว (agent: ตามเวลาที่รายงาน แพลตฟอร์ม: รอคำตอบไม่เกิน 90 วินาที) ยกเว้นปิด "Start the new VM" **ถ้าแพลตฟอร์มของต้นทางบอกว่าคำสั่งล้มเหลว หรือไม่ตอบในเวลานั้น หรือ agent ที่ถูกสั่งให้ตัดเครือข่ายไม่ตอบเลย จะไม่เปิด VM ใหม่** (job หยุดที่ `power.source-off` พร้อมข้อความ "the new VM is ready on its own disk but was not started"): hcimig จะไม่ทำให้สองเครื่องอยู่บนเครือข่ายพร้อมกัน VM ใหม่จะเปิดเองเมื่อคำตอบมาถึง หรือสั่งต้นทางอีกครั้ง (`source-off`) หรือเปิด VM ใหม่ตามคำยืนยันของคน (`boot` บันทึกว่าเป็นการตัดสินใจของคน) | ได้ | |
| 15 | `cutover.final-age` | คำเตือนเมื่อเปิด VM ใหม่นานหลังรอบสุดท้าย และต้นทางยังรายงานตัวอยู่ | | |
| 16 | `cutover.time` | cutover ใช้เวลาเท่าไร | | |

ทุกรอบ รวมรอบสุดท้าย จบด้วย `pass.done` (ตัวเลขของรอบ หรือสาเหตุที่ล้มเหลว) และเมื่อเกี่ยวข้อง: `copy.verify`
(รอบที่เทียบทุก block), `source.written-during` (block ที่ต้นทางเขียนระหว่างถูกอ่าน ถูกส่งไปแล้ว) และ
`source.unused-list-wrong` (รายการพื้นที่ไม่ได้ใช้ของแพลตฟอร์มต้นทางผิด ต่อจากนี้อ่านทั้งหมด)

การปรับระบบที่ล้มเหลวทำให้งานเป็น `failed` พร้อมข้อความ "data is complete but adapting the guest failed; see the log,
then run cutover again or boot manually" ไม่มีอะไรถูกสลับ และต้นทางไม่ถูกแตะ

ปลายทางที่สร้างเอง ("manual"): ข้าม `boot.switch-to-disk` และสั่ง boot image ของ VM ใหม่ให้ปิดเครื่อง คนต้องสลับ VM
ไปบูตจากดิสก์เอง ในกรณีนี้ต้นทางได้รับคำสั่งก่อนที่ VM ใหม่จะถูกสลับ

**"ไม่ถูกแตะ" หมายถึง**: hcimig ไม่ได้ส่งคำสั่งใดที่เปลี่ยนต้นทาง ดิสก์ถูกอ่านเท่านั้น การแช่แข็ง snapshot หรือ shadow copy
ของรอบสุดท้ายถูกปลดแล้ว ต้นทางยังทำงานบนเครือข่ายและยังมี agent อยู่

**ย้อนกลับอย่างไร** หลัง cutover เสร็จ: ปิด VM ใหม่ แล้วเปิดต้นทาง (`shutdown`) หรือเปิดการ์ด (`disconnect`)
สิ่งที่ VM ใหม่เขียนหลังเปิดเครื่องจะไม่อยู่บนต้นทาง

---

## 6. การข้ามข้อป้องกัน (override)

### 6.1 รายการ override

ทุก action ของงานถูกบันทึกใน audit log เป็น `job.<action>` (target คือ id ของงาน มี field `arg`) หรือ `machines.<action>`
เมื่อสั่งหลายเครื่องพร้อมกัน คำสั่งที่ถูกปฏิเสธก็ถูกบันทึกด้วย

| Override | action / ตัวเลือก | ข้ามข้อป้องกันอะไร | ผู้ใช้ได้รับแจ้งว่าอะไร | บันทึกที่ |
|---|---|---|---|---|
| cutover แม้อ่านบางพื้นที่ของต้นทางไม่ได้ | `accept-unreadable` (`yes` / `no`) | การปฏิเสธ cutover เมื่อมีข้อมูลที่อ่านไม่ได้: พื้นที่นั้นเป็นศูนย์ใน VM ใหม่ | "the operator chose to cut over although ... could not be read: the new VM has zeros there" | ขั้นตอน `source.unreadable` (คำเตือน), งาน, `cutover-check`, migration report, audit |
| เชื่อบันทึกการเปลี่ยนแปลงของต้นทางแค่ไหน | `change-record` `off`, `checked`, `trusted` (หรือ `default`) และใน Settings แยกตามชนิด | `off`: ไม่ข้ามอะไร (ทุกรอบเทียบทั้งหมด) `checked`: เทียบตัวอย่าง `trusted`: อ่านเฉพาะที่บันทึกระบุ ไม่ตรวจอะไร เฉพาะ admin ตั้ง `trusted` ได้ | โหมดบนงานและในทุกรอบ | `source.record-*`, audit บันทึกที่จับได้ว่าผิดจะไม่ถูกเชื่ออีกเลย (`source.record-missed`, `source.report-wrong`) |
| เปิด VM ที่ hand-over ไป SCP ไม่สำเร็จ | `start-anyway` | การวางใน tenant | เปิดที่ไหน และ `cutover.final-age` ถ้ารอบสุดท้ายเก่าแล้ว | `power.dest-on` (คำเตือน), audit |
| เปิด VM ที่ปรับระบบไม่สำเร็จ | action `boot` ของ API (console แสดงเฉพาะหลังปรับระบบสำเร็จ) | **ผลของการปรับระบบ**: manager ไม่ตรวจผลนี้สำหรับ action นี้ สลับ VM ใหม่ไปบูตจากดิสก์ เปิดถ้าเปิด "Start the new VM" และตั้งงานเป็นเสร็จ ต้นทางไม่ถูกแตะ | รายละเอียดของงาน | `boot.switch-to-disk`, audit |
| หยุดแบบบังคับ | `stop` | ไม่มีผลต่อข้อมูล: block ที่เขียนแล้วยังอยู่ ปฏิเสธเมื่อการปรับระบบเริ่มแล้ว ต้นทางปลด snapshot การแช่แข็ง หรือ shadow copy ถ้าการอ่านค้าง จะปลดหลัง 20 วินาทีอยู่ดี ถ้าต้นทางไม่ยืนยันภายใน 30 วินาที manager ปิดรอบเองและบอกไว้ | "stopped by the operator" | `pass.stop`, audit |
| เริ่ม VM ใหม่จาก boot image ปัจจุบัน | `reimage` | บันทึกในหน่วยความจำของ VM ใหม่ว่าดิสก์มีอะไร: รอบถัดไปเทียบทั้งหมดหนึ่งครั้ง | build เดิมและ build ใหม่ | `provision.reimage`, audit |
| ทำงานต่อ | `resume` | ไม่ข้ามอะไร ยกเลิก `pause` | | `job.option`, audit |
| ไม่ใช้ snapshot | flag ของ agent `--no-snapshot` (Windows) | ความสอดคล้องของข้อมูล: อ่านดิสก์ขณะทำงาน | "crash-consistent at best" | flag ของ agent ในบันทึกของมัน |
| ปิดการแช่แข็ง | ปิดตัวเลือก "Hold writes on the source" ของงาน | ความสอดคล้องของข้อมูลบน agent Linux และ VMware: ไม่แช่แข็ง ไม่ใช้ snapshot แบบ quiesce | `pass.start`: "quiesce source: false" | บันทึกงาน, migration report |
| ปิด guest tools | ปิด "Install the HCI tools" ใน Settings หรือ `guest_tools=off` | การติดตั้ง tools ตอนเปิดเครื่องครั้งแรก (Windows ยังได้ไดรเวอร์ VirtIO) | "guest tools: not asked for" | log การปรับระบบ, event `api` |
| ปิดการคืนค่า IP แบบ fixed | Settings หรือ `restore_ip=off` | ไม่ตั้งค่า IPv4 แบบ fixed ของ Windows กลับ | `RESULT network=off` | log การปรับระบบ |
| ปิด VirtIO | `virtio` `off` | VM ใหม่ใช้ IDE ต่อ | `job.option` | audit |
| รับช่วง snapshot ของ manager อื่น | `takeover` (arg: manager อื่น) | การปฏิเสธไม่แตะ snapshot ที่ manager hcimig ตัวอื่นสร้างบนต้นทางนี้: ตัวอ่านของ manager นี้ลบได้ | งาน | audit |

### 6.2 action ทั้งหมดของงาน และสิ่งที่เปลี่ยน

action ของงานคือ `POST /api/jobs/<id>/<action>?arg=...` สั่งหลายเครื่องพร้อมกันใช้ `POST /api/machines/act` กับชื่อในคอลัมน์ที่สอง

| Action | หลายเครื่อง | เปลี่ยนอะไร |
|---|---|---|
| `start` | `start` | สร้าง VM ใหม่เมื่อ hcimig เป็นผู้สร้าง ไม่เช่นนั้นเริ่มคัดลอก |
| `provision` | | สร้าง VM ใหม่บนปลายทาง |
| `bind` | | ให้ VM ที่รายงานตัวเป็น VM ใหม่ของงานนี้ |
| `claim-keep`, `claim-recreate` | | มีสอง VM อ้างงานเดียวกัน: เก็บตัวแรก หรือลบ VM ใหม่แล้วสร้างใหม่ |
| `sync` | | คัดลอกหนึ่งรอบ อ่านต้นทางเท่านั้น |
| `verify` | `verify` | คัดลอกหนึ่งรอบที่อ่านดิสก์ของ VM ใหม่และเทียบทุก block |
| `cutover` | | cutover (หัวข้อ 5) |
| `cutover-at` | `plan-cutover` | วางแผน cutover ตามเวลา หรือ `off` |
| `interval` | | ระยะห่างระหว่างการคัดลอกอัตโนมัติ |
| `source-after` | `source-after` | `keep`, `disconnect`, `shutdown` หรือว่าง (ไม่ได้เลือก: ไม่ทำอะไร) ปฏิเสธเมื่อ cutover เริ่มแล้ว |
| `virtio` | | `on` หรือ `off` |
| `settings` | `settings` | สิ่งที่ hcimig จะทำกับเครื่องนี้ตั้งแต่รอบคัดลอกถัดไป: `limit_mbps`, `path`, `freeze`, `start_destination`, `keep_agent`, `keep_mac` และจนกว่าจะสร้าง VM ใหม่ `cpus` กับ `memory_mb` คือขนาดที่จะใช้สร้าง (JSON object เฉพาะค่าที่เปลี่ยน) ปฏิเสธเมื่อ cutover เริ่มแล้ว และ `keep_mac` สำหรับ VM ที่คนสร้างเอง ตอนบันทึกไม่มีอะไรบนต้นทางหรือบนแพลตฟอร์มเปลี่ยน: `keep_mac` เปลี่ยนว่า VM ใหม่จะได้ MAC ใดตอน cutover |
| `rename` | | ชื่อที่จะใช้สร้าง VM ใหม่ ทำได้จนกว่า VM ใหม่จะถูกสร้าง (รวมถึงหลังสร้างไม่สำเร็จและยังไม่มี VM) หลังจากนั้นให้เปลี่ยนชื่อ VM บนแพลตฟอร์มเอง ไม่มีอะไรบนต้นทางหรือบนแพลตฟอร์มเปลี่ยน |
| `accept-unreadable` | | ดู 6.1 |
| `change-record` | | ดู 6.1 |
| `stop` | | หยุดการคัดลอกที่ทำอยู่ (6.1) |
| `stop-retry` | | ยกเลิกการลองซ้ำอัตโนมัติที่รออยู่ |
| `pause`, `resume` | `pause`, `resume` | ระหว่างพักไม่มีอะไรเริ่มเอง การคัดลอกที่ทำอยู่ถูกหยุด |
| `reimage` | | เริ่ม VM ใหม่จาก boot image ปัจจุบัน เครื่องที่ล้มเหลวเพราะ VM ใหม่ไม่เคยรายงานตัวจะกลับไปรอ VM อีกครั้ง (`provisioned`) |
| `test-start` | | **ต้นทาง: ไม่มีอะไรเปลี่ยน** VM ใหม่: ไม่มีอะไรเปลี่ยน (แพลตฟอร์มอ่านเพื่อทำสำเนา และไม่มีการคัดลอกระหว่างนั้น) แพลตฟอร์ม: มี VM เพิ่มหนึ่งเครื่องชื่อ `<VM ใหม่>-test` เป็น clone เต็มที่มี MAC address ของตัวเอง ถูกเริ่มจาก boot image ใส่ tools image ของแพลตฟอร์มในไดรฟ์ CD เหมือนตอน cutover (Windows ใช้ driver ดิสก์ VirtIO จากในนั้น) ปรับระบบตามหัวข้อ 4.2 (ไม่ใช้ MAC ของต้นทาง, ปิด `restore_ip`, ไม่มีรหัสรายงาน tools) ถอดการเชื่อมต่อการ์ดทุกใบ (อ่านกลับยืนยัน) แล้วเปิดเครื่อง ใช้กับ Sangfor HCI ที่ sign in อยู่ ดูคู่มือปฏิบัติการหัวข้อ 8.9 |
| `test-end` | | ปิด VM ทดสอบและลบ (HCI: ไปที่ Recycle Bin) ไม่เปลี่ยนอย่างอื่น |
| `takeover` | | ดู 6.1 |
| `handover` | `handover` | SCP: hand-over VM ใหม่อีกครั้ง |
| `start-anyway` | `start-anyway` | ดู 6.1 |
| `set-wave` | `set-wave` | ย้ายเครื่องเข้า wave สิ่งที่จะทำกับต้นทางตอน cutover จะเป็นตัวเลือกของ wave ถ้ายังไม่มีใครเลือกให้เครื่องนั้น และจะเปลี่ยนตามเมื่อ admin แก้ไข wave (จนกว่าจะเริ่ม cutover บันทึกของเครื่องจะบอกไว้) เมื่อออกจาก wave ตัวเลือกนั้นสิ้นสุด: จะไม่ทำอะไรกับต้นทางจนกว่าจะมีคนเลือกใหม่ |
| | `set-target` | target ของเครื่อง (ปลายทาง datastore เครือข่าย หรือ pool และ tenant ของ SCP) ถ้าเรียกผ่าน `PUT /api/jobs/{id}/target?remake=1` (ใน console: "สร้าง VM ใหม่อีกครั้งด้วยการตั้งค่านี้" ยืนยันด้วยการพิมพ์ชื่อ) VM ใหม่ที่ hcimig สร้างจะถูกลบพร้อมดิสก์ก่อน: ข้อมูลที่คัดลอกมาแล้วหาย cutover ที่ตั้งเวลาไว้ถูกยกเลิก แล้วสร้าง VM ใหม่ตาม target ใหม่ ถ้าแพลตฟอร์มปฏิเสธการลบ จะไม่มีอะไรเปลี่ยน |
| | `apply-rules` | วางเครื่องใหม่ตาม mapping rules ปัจจุบัน เมื่อมีคนสั่ง: เฉพาะเครื่องที่กฎเป็นคนวาง และเฉพาะก่อนที่ VM ใหม่จะถูกสร้าง ไม่มีอะไรบนแพลตฟอร์มเปลี่ยน VM ใหม่จะถูกสร้างในที่ใหม่ |
| `boot` | | ดู 6.1 |
| `source-off` | ใช่ ตามที่เลือกไว้สำหรับ cutover | สำหรับ cutover ที่ยังไม่เปิด VM ใหม่เพราะยืนยันไม่ได้ว่าต้นทางปิดแล้ว: สั่งแพลตฟอร์มของต้นทางอีกครั้งให้ปิดเครื่องหรือปิดการ์ดเครือข่าย รอคำตอบ แล้วเปิด VM ใหม่ (หรือพักไว้อีกครั้ง) ใช้ไม่ได้กับต้นทางที่มี agent ซึ่งลบตัวเองไปแล้ว ย้อนกลับ: เปิดเครื่องต้นทาง / เปิดการ์ด |
| `start-vm` | | เปิด VM ใหม่ของการย้ายที่เสร็จแล้ว |
| `delete` | `remove` | ลบเฉพาะบันทึกงาน VM ใหม่และต้นทางคงเดิม (log ของ manager จะบอกชื่อ VM ที่เหลืออยู่) ปฏิเสธระหว่างคัดลอก ถ้าใส่ argument `with-vm` (ใน console: "ลบ VM ใหม่ด้วย" ไม่ถูกเลือกไว้ล่วงหน้า) VM ใหม่ที่ hcimig สร้างให้เครื่องนี้จะถูกลบบนปลายทางพร้อมดิสก์ก่อน และสิ่งที่รายงานตัวเป็น VM นั้นจะถูกลืม ถ้าลบ VM ไม่ได้ เครื่องจะไม่ถูกนำออก ไม่ใช้กับการย้ายที่เสร็จแล้ว ไม่ใช้กับปลายทางที่ hcimig ไม่ได้ควบคุม และไม่แตะต้นทาง hcimig ย้อนกลับให้ไม่ได้: ต้องคัดลอกใหม่ตั้งแต่ต้น (บน HCI และ SCP VM ที่ลบจะอยู่ในถังรีไซเคิลของแพลตฟอร์มระยะหนึ่ง ดูหัวข้อ 4.1) |

**วางแผนไว้ ยังไม่มีในโค้ด**: "Start from the last copy" (เปิด VM ใหม่จากสิ่งที่การคัดลอกครั้งก่อนทิ้งไว้ โดยไม่ทำรอบสุดท้าย)
ตอนนี้ไม่มี action ใดทำสิ่งนี้ ส่วน `test-start` เปิด clone ของ VM ใหม่แทน และ VM ใหม่ยังเป็นปลายทางของการคัดลอกต่อไป

---

## 7. สิ่งที่ hcimig ไม่ทำเลย

ตรวจจากโค้ดแล้ว:

- ไม่ลบ VM ต้นทางหรือดิสก์ของมัน VM เดียวที่ถูกลบบนแพลตฟอร์มต้นทางคือ collector และลบเฉพาะเมื่อ annotation บอกว่า
  hcimig สร้าง
- ไม่เขียนลงดิสก์ต้นทาง agent เปิดดิสก์แบบอ่านอย่างเดียว boot image ในฐานะต้นทางตั้งดิสก์เป็นอ่านอย่างเดียวในเคอร์เนล
- ไม่ปิดหรือตัดเครือข่ายต้นทาง เว้นแต่มีคนเลือก `shutdown` หรือ `disconnect` ค่าเริ่มต้นคือ `keep` และการไม่เลือกถือเป็น `keep`
- ไม่แก้ไฟล์ตั้งค่าเครือข่ายของต้นทาง `disconnect` ปิดการ์ด ไม่แก้ไฟล์
- ไม่โหลด kernel module หรือไดรเวอร์บนต้นทาง
- agent บนต้นทางไม่เปิด port รอรับการเชื่อมต่อ
- ไม่ลบไฟล์ที่ไม่ได้เขียนเอง ตัวลบลบเฉพาะไฟล์ที่ระบุชื่อและชื่อ `hcimig*` และไม่ตาม symbolic link
- ไม่เปลี่ยนชื่อเครื่อง `/etc/hosts`, `machine-id`, SSH host key, ผู้ใช้, Windows SID, การเป็นสมาชิกโดเมน หรือค่าตั้งของแอปพลิเคชันใน VM ใหม่
- ไม่ลบ VM ใหม่ ยกเว้น "recreate" ของ VM ที่ถูกอ้างสิทธิ์ก่อน cutover

---

## 8. วิธีตรวจสอบ

### 8.1 บันทึกอยู่ที่ไหน

| แหล่ง | มีอะไร | ดึงอย่างไร |
|---|---|---|
| trail | ทุกขั้นตอนของทุกงาน แยกตามรอบ พร้อมรหัสขั้นตอน | หน้าเครื่อง "เกิดอะไรขึ้นบ้าง ทีละขั้นตอน"; `GET /api/jobs/<id>/trail` |
| audit log | ใครทำอะไร: ผู้ทำ action target ผล ที่อยู่ | `<data>/logs/audit.jsonl` (หมุนที่ 20 MB เก็บ 10 ไฟล์); `GET /api/audit` (admin) |
| bundle ของงาน | `steps.txt`, `trail.txt`, `trail.jsonl`, `job.json`, `nodes.json`, `versions.txt`, `os-results.jsonl` | `GET /api/jobs/<id>/bundle` |
| `os-results.jsonl` | หนึ่งบรรทัดต่อเครื่อง: แพลตฟอร์ม เส้นทาง ระบบ สิ่งที่การปรับระบบทำ การติดตั้ง tools การติดตั้ง agent | อยู่ใน bundle |
| log ของ agent บนเครื่อง | agent ทำอะไร และ event ที่ยังไม่ได้ส่ง | `hcimig logs` บนเครื่องต้นทาง |
| migration report | ต่อเครื่อง: การคัดลอก เวลา cutover การเปลี่ยนแปลงในระบบที่คัดลอก สิ่งที่ต้องทำต่อ | `GET /api/migration-report` (HTML, CSV, `lang=th`) |

### 8.2 รายการตรวจ: ต้นทาง Linux

```
systemctl status hcimig-agent
ls -l /usr/local/sbin/hcimig* /var/lib/hcimig /etc/systemd/system/hcimig-agent.service
grep -n '# hcimig-agent' /etc/rc.local
ls /sys/kernel/tracing/instances/ /sys/kernel/debug/tracing/instances/ 2>/dev/null
findmnt -t tracefs,debugfs
pgrep -a -f 'hcimig thaw-guard'
sudo /usr/local/sbin/hcimig logs
nmcli networking; ip -br link
```

### 8.3 รายการตรวจ: ต้นทาง Windows

```
schtasks /Query /TN hcimig-agent /V /FO LIST
dir "%ProgramFiles%\hcimig" "%ProgramData%\hcimig"
icacls "%ProgramData%\hcimig"
vssadmin list shadows
logman query -ets
"%ProgramFiles%\hcimig\hcimig.exe" logs
powershell -c "Get-NetAdapter | Format-Table Name,Status"
```

### 8.4 รายการตรวจ: VM ใหม่

Linux:

```
cat /etc/udev/rules.d/70-hcimig-net.rules
ls -l /etc/dracut.conf.d/99-hcimig.conf; grep -n '^MODULES' /etc/initramfs-tools/initramfs.conf
ls /var/lib/hcimig-tools /etc/systemd/system/hcimig-vmtools.service 2>/dev/null
grep -n hcimig /etc/rc.local /etc/rc.d/rc.local 2>/dev/null
cat /var/log/hcimig-vmtools.log
```

Windows:

```
dir %SystemRoot%\System32\config\SYSTEM.hcimig-bak
dir %SystemRoot%\Drivers\hcimig-virtio
dir %SystemRoot%\Temp\hcimig-*
sc query hcimig-vmtools
reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion" /v DevicePath
```

### 8.5 รายการตรวจ: แพลตฟอร์ม

- VMware: ไม่มี snapshot ที่ชื่อขึ้นต้นด้วย `hcimig-` CBT เปิดหรือปิดตามที่ตกลง การ์ด "Connected"
- Hyper-V: ไม่มี checkpoint `hcimig-*` ดู Notes ของ VM การ์ดต่ออยู่
- Nutanix: ไม่มี snapshot หรือ image ที่ชื่อขึ้นต้นด้วย `hcimig-` ไม่มี protection domain ที่ชื่อขึ้นต้นด้วย `hcimig-`
  เมื่องานเสร็จหรือถูกลบ (Data Protection > Protection Domains) และ VM กลับไปไม่อยู่ใน domain ใด หรือยังอยู่ใน domain เดิม
  (ถ้าใช้ "existing": VM และ schedule ของ domain นั้นเหมือนเดิม snapshot out-of-band ตัวสุดท้ายของ hcimig หมดอายุภายใน 7 วัน)
- HCI เป็นต้นทาง: ไดรฟ์ CD และลำดับบูตเหมือนเดิม ไฟล์ boot image บน datastore
- Sangfor SCP เป็นต้นทาง: ไม่มี snapshot ที่ชื่อขึ้นต้นด้วย `hcimig-` VM ไม่เป็น "Backing up" แล้ว
  CBT เปิดหรือปิดตามที่ตกลง นโยบายสำรองข้อมูลและ DR ของแพลตฟอร์มไม่เปลี่ยน
