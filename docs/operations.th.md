# คู่มือใช้งาน hcimig สำหรับงานย้ายขนาดใหญ่

> hcimig เป็นเครื่องมือที่ชุมชนผู้ใช้ดูแลกันเอง ไม่ใช่ผลิตภัณฑ์ทางการของ Sangfor และไม่อยู่ในขอบเขตการสนับสนุนของ Sangfor
> (hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.)

เอกสารนี้เขียนให้วิศวกรที่ต้องย้าย VM หลายพันเครื่องจาก cluster หลายร้อยชุด ด้วย manager ของ hcimig
ตัวเดียว ทุกข้อเขียนจากโค้ดตามที่เป็นอยู่ตอนนี้ ประโยคที่อยู่ในเครื่องหมายคำพูดเป็นภาษาอังกฤษตามที่โปรแกรม
แสดงจริงทุกตัวอักษร เพื่อให้ค้นหาบนหน้าจอหรือใน log ได้ทันที คำอธิบายภาษาไทยอยู่ข้างๆ

เอกสารอื่นที่เกี่ยวข้อง:

- [README.md](../README.md): hcimig คืออะไร ความสามารถ และการเริ่มใช้งาน
- [reference.md](reference.md): สถานะของแต่ละส่วน การคัดลอกทำงานอย่างไร boot image และ log
- [docs/api.md](api.md): API ทุกตัว คู่มือนี้อ้างถึงหัวข้อในนั้น
- [docs/after-migration.th.md](after-migration.th.md): อะไรต่างไปใน VM ใหม่
- [docs/changes.th.md](changes.th.md): ทุกอย่างที่ hcimig เปลี่ยนบนต้นทาง แพลตฟอร์ม และ VM ใหม่ การข้ามข้อป้องกัน และวิธีตรวจสอบ
- [docs/reference.md](reference.md#status--read-this-first): อะไรพิสูจน์บนระบบจริงแล้ว อะไรแค่สร้างไว้
  ถ้าคู่มือนี้กับตารางสถานะในนั้นไม่ตรงกัน ให้ถือตารางเป็นหลัก

ชื่อในคู่มือนี้เป็นชื่อสมมติทั้งหมด: `vc-north` และ `vc-south` (connection ของ vCenter), `col-north`
(collector), `hci-a` และ `hci-b` (ปลายทาง), `scp-one` (connection ของ SCP), `Pool-A` (resource pool
ของ SCP), `tenant-one` (tenant ของ SCP), `w-finance` (wave) ส่วน IP ใช้ช่วงสำหรับเอกสาร
(192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24)

สารบัญ:

1. [หลักสองข้อของโปรเจกต์](#1-หลักสองข้อของโปรเจกต์)
2. [การวางแผน](#2-การวางแผน)
3. [ขนาดของ VM ที่รัน manager](#3-ขนาดของ-vm-ที่รัน-manager)
4. [บัญชีผู้ใช้และขอบเขต (scope)](#4-บัญชีผู้ใช้และขอบเขต-scope)
5. [กฎการจับคู่ (mapping rules): เครื่องไหนไปที่ไหน](#5-กฎการจับคู่-mapping-rules-เครื่องไหนไปที่ไหน)
6. [Wave และช่วงเวลา cutover](#6-wave-และช่วงเวลา-cutover)
7. [SCP เป็นปลายทาง](#7-scp-เป็นปลายทาง)
8. [คืนที่ทำ cutover](#8-คืนที่ทำ-cutover)
9. [อัปเกรด manager และ collector](#9-อัปเกรด-manager-และ-collector)
10. [Backup, restore และ manager ตัวที่สอง](#10-backup-restore-และ-manager-ตัวที่สอง)
11. [บันทึกการตรวจสอบ (audit)](#11-บันทึกการตรวจสอบ-audit)
12. [แก้ปัญหาตามอาการ](#12-แก้ปัญหาตามอาการ)
13. [สรุปคำสั่ง](#13-สรุปคำสั่ง)

---

## 1. หลักสองข้อของโปรเจกต์

จำสองข้อนี้ไว้ พฤติกรรมส่วนใหญ่ในคู่มือนี้มาจากสองข้อนี้

**วัดและปรับตัวขณะทำงานจริง** ไม่มีตัวเลขไหนตั้งตายตัวจาก lab manager เริ่มจากน้อยๆ วัดว่า host,
datastore, site และปลายทางแต่ละตัวตอบเร็วแค่ไหน แล้วค่อยเพิ่มงานเฉพาะเมื่อตัวเลขบอกว่าเพิ่มแล้วเร็วขึ้นจริง
และระบบไม่ช้าลง ถ้าระบบเริ่มช้า manager จะถอยออก *ก่อน* ที่เครื่อง production ของลูกค้าจะรู้สึก ตั้งเพดาน
ได้ในหน้า Settings แต่ปกติแทบไม่ต้องตั้ง

**ไม่แตะเครื่องต้นทาง production โดยค่าเริ่มต้น** สิ่งที่ทำกับเครื่องต้นทางตอน cutover คือ `keep`
ถ้าไม่มีใครเลือกอย่างอื่น: ไม่ทำอะไรเลย เครื่องต้นทางยังทำงานและอยู่บนเครือข่ายเหมือนเดิม ตัวเลือกอื่นคือ
`disconnect` (ปิดการ์ดเครือข่ายในที่เดิม เครื่องยังทำงานต่อ) และ `shutdown` (ปิดเครื่อง) ไม่มีใครเลือกแทน
คุณ ดิสก์ของต้นทางถูกอ่านอย่างเดียวเสมอ

ผลที่ตามมา: ถ้าเลือก `keep` เครื่องต้นทางกับ VM ใหม่ต้องไม่อยู่บนเครือข่ายเดียวกันด้วย IP เดียวกันพร้อมกัน
นี่คือเหตุผลที่ job ที่สร้างจาก API ที่เขียนเองจะปล่อย VM ใหม่ปิดไว้หลัง cutover (`start_destination`
ค่าเริ่มต้นเป็น `false` ใน `POST /api/jobs`) ส่วน console และ CLI จะถามทุกครั้ง

---

## 2. การวางแผน

### 2.1 หนึ่ง collector ต่อหนึ่ง site ของ VMware

ถ้าไม่มี collector manager จะอ่านดิสก์ของ VMware เอง ทุก block ต้องวิ่งข้าม link มาที่ manager แค่เพื่อเอามา
เทียบ **collector** คือ VM เล็กๆ ที่ manager ไปวางไว้ที่ site ของ VMware (2 CPU, 4 GB, ไม่มีดิสก์, การ์ด
e1000 หนึ่งใบ บูตจาก boot image โหมด COLLECTOR) ตัวอ่าน (reader) จะไปรันบน collector ติดกับดิสก์ แล้ว
ส่งข้าม link เฉพาะ block ที่เปลี่ยนและบีบอัดแล้ว ดูรายละเอียดใน reference.md หัวข้อ "VMware site on a slow
link: the collector"

วางแผน **หนึ่ง collector ต่อหนึ่ง connection ของ vCenter** (โค้ดผูก collector ไว้กับ connection ของ
vSphere) site ที่อยู่ไกลจาก HCI หรือต่อผ่าน tunnel ที่ช้า ควรมี collector เสมอ

```sh
hcimig ctl collector deploy vc-north                 # เลือก host, datastore, network ให้เอง รอจนรายงานตัว
hcimig ctl collector deploy vc-north --datastore ds-01 --network 'VM Network' --ip 192.0.2.20/24 --gw 192.0.2.1
hcimig ctl collector status vc-north
hcimig ctl collector deploy vc-south --remote        # site ของ VMware ที่อยู่ที่อื่น เข้าทาง public address
```

collector เก็บรหัสผ่าน vSphere ไว้ใน memory เท่านั้น ถ้า collector reboot manager จะส่งรายการ VM ให้ใหม่
(ถ้า manager ยังมีรหัสผ่านอยู่) ถ้าไม่มี connection จะขอให้ log in ใหม่

### 2.2 manager จำกัดอะไรบ้าง และปรับตัวอย่างไร

การคัดลอกแต่ละครั้งต้องผ่าน **ประตู (gate)** หลายบาน ถ้าบานไหนเต็ม การคัดลอกจะรอคิวแล้วเริ่มเอง แถวของ
เครื่องจะบอกว่ารออะไร (`queue_for`) อยู่ลำดับที่เท่าไร (`queue_pos` จาก `queue_len`) และรอเครื่องไหนอยู่
(`queued_behind`) **cutover ไม่เคยต้องรอคิว** ทั้งรอบสุดท้ายและรอบก่อนหน้านั้น

| ประตู | เริ่มที่ | เพดาน (ค่าเริ่มต้น) | การตั้งค่า (`POST /api/options`) | ปรับตัวอย่างไร |
|---|---|---|---|---|
| host ต้นทางหนึ่งตัว (ESXi host) | 1 | 4 | `copies_per_host_max` (1 ถึง 16); `copies_per_host` ตั้งตัวเลขตายตัวแทน | วัดเอง ดูด้านล่าง |
| datastore ที่ VM ใหม่เขียนลง | 4 | 16 | `copies_per_datastore_max` | วัดเอง |
| site อื่นหนึ่ง site (collector, Hyper-V host หรือ address จาก site อื่น) | 4 | 16 | `copies_per_site_max` | วัดเอง |
| ทุกการคัดลอกของ manager รวมกัน | – | 100 | `copies_total_max` | เพดานอย่างเดียว |
| สร้าง VM ใหม่พร้อมกันบนปลายทางหนึ่งตัว | 2 | 8 | `creates_per_destination_max` | วัดเอง |
| reader ที่ batch เริ่มพร้อมกัน | 4 | 32 | `batch_parallel_max` | วัดเอง |
| การส่งมอบ SCP พร้อมกัน ตอนสั่ง "Hand over again" หลายเครื่อง | 2 | 8 (สูงสุด 100) | `handover_parallel_max` | วัดเอง |

ใส่ 0 ในการตั้งค่าเหล่านี้ หมายถึงใช้ค่าเริ่มต้น

ใน console ค่าเหล่านี้อยู่ที่ *Settings > Copying and cutover > Ceilings for large sites* (สำหรับ admin): ค่าละหนึ่งช่อง
พร้อมค่าเริ่มต้น ช่องว่างหมายถึงค่าเริ่มต้น และส่งเฉพาะค่าที่เปลี่ยน การเปลี่ยนแปลงอยู่ใน audit record เป็น
`settings.change` พร้อมค่า

**ต่อ host** (reference.md หัวข้อ "Several machines of one host" และ `internal/manager/pace.go`):

- host เริ่มที่หนึ่งการคัดลอกต่อครั้ง ทุกการคัดลอกรายงานว่าอ่านไปเท่าไรและ host ใช้เวลาเท่าไร manager รวม
  เป็นตัวเลขต่อ host: MB/s รวม และมิลลิวินาทีต่อ MiB
- เมื่อมีเครื่องอื่นของ host นั้นรออยู่ และวัดการคัดลอกที่รันอยู่เสร็จแล้ว เครื่องที่รอนานสุดจะเริ่มเป็น
  **การลอง (try)** โดยเพิ่มอีกหนึ่ง
- การลองจะได้อยู่ต่อเมื่อ host ส่งข้อมูลรวมได้มากขึ้นชัดเจน (อย่างน้อยครึ่งหนึ่งของความเร็วการคัดลอกหนึ่งตัว)
  **และ** ใช้เวลาต่อ MiB ไม่เกิน 1.5 เท่า host ที่ตอบช้าลงก็ช้าลงสำหรับเครื่องของลูกค้าด้วย ถ้าเป็นแบบนี้
  การลองจบทันทีไม่ว่าตัวเลขรวมจะเป็นอย่างไร
- การลองที่ไม่ผ่านจะถูกถอยกลับ: การคัดลอกตัวนั้นถูก pause (ที่เขียนไปแล้วยังอยู่) แล้วกลับไปรอคิว การลอง
  ครั้งถัดไปบน host นั้นคืออีก 30 นาที และนานขึ้นเป็นสองเท่าทุกครั้งที่ไม่ผ่าน สูงสุด 6 ชั่วโมง
- เมื่อได้ตัวเลขที่อยู่ต่อแล้ว manager ยังเฝ้าดูต่อ ถ้า host ใช้เวลาต่อ MiB มากกว่าสองเท่าของตอนที่ได้ตัวเลขนั้น
  สามครั้งติดกัน การคัดลอกใหม่จะรอที่น้อยลงหนึ่ง การคัดลอกที่รันอยู่ไม่ถูก pause เพราะการคัดลอกยาวๆ ที่ถูก
  หยุดต้องอ่านต้นทางใหม่ทั้งหมด
- ต้นทางที่ไม่ระบุ host (agent ในเครื่อง, Hyper-V, Nutanix) ไม่ถูกกั้นที่ประตู host

ใน console: *Settings → Copies at the same time from one host* แสดงตัวเลขที่ manager หาได้ของแต่ละ host
และตั้งตัวเลขตายตัวได้ ("Always one at a time", "Always 2 at the same time", ...) ถ้าตั้งตายตัวจะไม่มีการลอง

**การสร้าง VM ใหม่** (`internal/manager/create.go`): เครื่องที่กด "Save and start" จะต่อคิวแยกตาม HCI
manager เริ่มที่สร้างพร้อมกัน 2 ตัว เพิ่มทีละหนึ่งเมื่อการสร้างกลับมาเร็วพอๆ กับครั้งที่เร็วที่สุดที่เคยเห็น
และลดลงครึ่งหนึ่งเมื่อมีตัวที่ล้มเหลวหรือช้ากว่ามาก (2.5 เท่าของครั้งที่เร็วสุด) ก่อนสร้าง VM datastore ต้องมีที่
พอสำหรับ VM นั้น **รวมกับ** VM ใหม่ที่สร้างไปแล้วแต่การคัดลอกครั้งแรกยังไม่เสร็จ (ดิสก์เป็น thin จะโตขึ้นตามที่
คัดลอก) ถ้าไม่พอ เครื่องจะรอในคิวพร้อมเหตุผล ไม่ได้ล้มเหลว

**การอ่านดิสก์ VMware** (`internal/vmware/disk.go`, `raTune`): request HTTPS หนึ่งตัวไปที่ vSphere ได้
ความเร็วประมาณคงที่ reader จึงเปิด request ขนาด 8 MiB ไว้หลายตัวพร้อมกัน เริ่มที่ 4 ตัว เพิ่มทีละ 2 สูงสุด
16 ตัว (128 MiB ค้างอยู่ระหว่างทาง) ทุก 10 วินาทีจะดูผลหนึ่งครั้ง การเพิ่มจะอยู่ต่อเมื่ออ่านเร็วขึ้นอย่างน้อย 5 %
ถ้าไม่ก็ถอยกลับ แล้วไม่ลองอีกหกรอบ ถ้าการอ่านช้าลงมาก (ต่ำกว่า 60 % ของตอนที่เลือกระดับนั้น) จะลดลง ถ้าตัว
คัดลอกขอข้อมูลน้อยกว่าที่ request ส่งได้ ก็ไม่เปลี่ยนอะไร รอบถัดไปของดิสก์เดียวกันเริ่มที่ระดับที่ใช้ได้ผล

**เพิ่ม VM เป็น batch** (`internal/manager/batch.go`): batch เริ่ม reader ให้ทุก VM เริ่มที่ 4 ตัว เพิ่มทีละหนึ่ง
ทุกครั้งที่ reader รายงานตัวภายในหนึ่งนาที ลดลงครึ่งหนึ่งเมื่อมีตัวล้มเหลวหรือใช้เกิน 3 นาที ไม่เกิน
`batch_parallel_max` (ค่าเริ่มต้น 32) VM ที่ reader ไม่รายงานตัวภายใน 10 นาที จะเป็น `refused` พร้อมเหตุผล
"its reader did not report in within 10m0s"

### 2.3 แปลว่าแผนของคุณควรเป็นอย่างไร

- ไม่ต้องคำนวณ throughput เอง ให้วางแผน **ลำดับ**: cluster ไหน folder ไหนอยู่ wave ไหน และช่วง cutover
  เป็นเมื่อไร
- host ที่ production ใช้งานหนักจะอยู่ที่หนึ่งการคัดลอกต่อครั้ง ซึ่งถูกต้องแล้ว ถ้าต้องการให้ wave เสร็จเร็วขึ้น
  ให้กระจายไปหลาย host ไม่ใช่เพิ่ม VM ต่อ host
- cutover ไม่รอคิว คืน cutover จึงไม่ช้าลงเพราะการคัดลอกของ wave ถัดไป แต่การคัดลอกเหล่านั้นยังใช้ host และ
  link ร่วมกันอยู่ ถ้าอยากให้เครือข่ายเงียบในคืนนั้น ให้ pause ไว้ (หัวข้อ 8.6)
- เพดานใน Settings มีไว้เมื่อลูกค้าขอให้จำกัดแน่นอน (เช่น "ข้าม WAN ไม่เกิน 8 การคัดลอก") ตอนนั้นค่อยตั้ง
  `copies_per_site_max`

```sh
# เครื่องที่กำลังรอคิว และรออะไรอยู่ (ใช้ API เพราะ CLI ไม่มี --queued)
curl -sk -H "Authorization: Bearer $TOKEN" 'https://192.0.2.10:8443/api/machines?queued=yes&page_size=50'
```

---

## 3. ขนาดของ VM ที่รัน manager

ตัวเลขที่วัดได้ (จาก scale test ใน `internal/manager`):

| จำนวนเครื่อง (job) | Heap ของ manager | ไฟล์ backup | Log in เข้า console |
|---|---|---|---|
| 5,000 | ประมาณ 51 MiB | – | – |
| 20,000 | ประมาณ 190 MiB ตอนเติมในหน่วยความจำ, ประมาณ 325 MiB หลัง restart | ประมาณ 235 MiB ใช้เวลาสร้าง 2 ถึง 3 วินาที | โหลดประมาณ 3.5 MB (ส่วนโครงหน้า, สรุป, หน้ารายการเครื่องหนึ่งหน้า) |

ที่ 20,000 เครื่อง manager เปิดขึ้นมาใน 3 ถึง 6 วินาที (อ่านไฟล์ job 20,000 ไฟล์ กับไฟล์ node 40,000 ไฟล์)
ตอน save จะเขียนเฉพาะส่วนที่เปลี่ยน job เปลี่ยนหนึ่งตัวก็เขียนไฟล์เดียวไม่กี่ KB และ lock ที่ทุกหน้ารออยู่จะถูกถือไว้
ไม่เกิน 10 ms ต่อรอบ

state เก็บอยู่บนดิสก์ข้อมูล (data disk) ของ manager: `state/index.json` (ทุกอย่างยกเว้น job กับเครื่อง และรายชื่อ job),
`state/jobs/<id>.json` (job ละไฟล์), `state/nodes/<id>.json` (เครื่องละไฟล์), `archive.json`, log ของแต่ละ job
ใน `joblogs/` และรหัสผ่านที่เก็บไว้ถ้าเปิดให้เก็บ ส่วน `state.json` เหลือแค่ประโยคเตือนสำหรับ release เก่า (ดูด้านล่าง) ที่ 20,000 เครื่อง ให้เหลือที่ว่าง **อย่างน้อย 2 GB**
สำหรับ state, log ของ job และ backup log มีเพดาน (ค่าเริ่มต้น 500 MB, `--log-cap-mb`) ไฟล์ log ปัจจุบันของ job
ที่ยังทำงานอยู่จะไม่ถูกลบ ถ้าถึงเพดานโดยเหลือแต่ job ที่ยังทำงาน ส่วนที่เก่าที่สุดของ job ที่มี log มากที่สุดจะถูกลบก่อน
และ manager จะเตือน (ขั้นตอน `logs.cap`) ถ้ามี job ทำงานพร้อมกันเป็นพันให้เพิ่มเพดาน

คำแนะนำ (เผื่อไว้มากกว่า heap ที่วัดได้):

| จำนวนเครื่อง | vCPU | RAM | Data disk |
|---|---|---|---|
| ไม่เกิน 1,000 | 2 | 2 GB | 1 GB |
| ไม่เกิน 5,000 | 4 | 4 GB | 5 GB |
| ไม่เกิน 20,000 | 8 | 8 GB | 20 GB |

ตารางนี้เป็นคำแนะนำ ไม่ใช่ขีดจำกัดที่วัดมา manager ที่บูตจาก boot image รันจาก RAM และต้องใช้ 2 GB สำหรับ
ส่วนนั้นอย่างเดียว จึงไม่ควรต่ำกว่าแถวแรก

ข้อสังเกต:

- ใน script ให้ใช้ API แบบเบา `GET /api/state` แบบเต็มมีขนาด 242 MB ที่ 20,000 เครื่อง และใช้ได้เฉพาะ admin
  ให้ใช้ `/api/machines`, `/api/summary`, `/api/state?jobs=0` และ `/api/state?slim=1&ids=...` แทน
  (docs/api.md หัวข้อ "`/api/state?slim=1`")
- เครื่องที่เสร็จแล้วจะออกจากรายการหลัง cutover ไป `archive_after_days` วัน (ค่าเริ่มต้น 30) ย้ายไปอยู่ใน
  `archive.json` รายงานการย้ายยังแสดงอยู่ วิธีนี้ทำให้ state ที่ใช้งานอยู่เล็ก
- ดาวน์โหลด backup ไปเก็บที่อื่น ไม่ใช่บน data disk ของ manager เอง

---

## 4. บัญชีผู้ใช้และขอบเขต (scope)

**admin token** และ **รหัสผ่านของ console** คือบัญชีฉุกเฉิน (break-glass) ใน audit จะแสดงเป็น `admin`
และไม่ถูกจำกัดสิทธิ์ ใช้บัญชีนี้ตั้งค่าเริ่มต้น แล้วสร้างบัญชีมีชื่อให้แต่ละคน

สร้างบัญชีมีชื่อได้ใน console (*Settings → Accounts*) หรือ `POST /api/accounts` รหัสผ่านอย่างน้อย 12 ตัวอักษร

### 4.1 บทบาท (role)

| ค่าใน API | ชื่อใน console | ทำอะไรได้ |
|---|---|---|
| `admin` | Admin (ผู้ดูแล) | ทุกอย่าง รวมถึงจัดการบัญชี ไม่สนใจ scope |
| `operator` | Operator (ผู้ปฏิบัติงาน) | เห็นและสั่งงานได้ภายใน scope |
| `read-only` | Read only (ดูอย่างเดียว) | เห็นภายใน scope เปลี่ยนอะไรไม่ได้ |

ไม่มีบทบาทอื่น

### 4.2 ขอบเขต (scope)

แต่ละส่วนของ scope เป็นรายการ `"*"` คือทั้งหมดของประเภทนั้น รายการว่างคือไม่มีเลย

| ส่วน | ความหมาย |
|---|---|
| `connections` | connection ต้นทางที่บัญชีนี้เห็นและเพิ่ม VM ได้ |
| `destinations` | ปลายทางที่เครื่องของบัญชีนี้ไปได้ |
| `tenants` | tenant ของ SCP เขียนเป็น `"<scp connection>/<tenant id หรือชื่อ>"`; `"scp-one/admin"` คือกรณีไม่มี tenant; `"scp-one/*"` คือทุก tenant ของ SCP นั้น job ที่ไป SCP ได้รับอนุญาตตาม tenant (ไม่ต้องใส่ปลายทาง HCI ด้วย) |
| `waves` | wave ที่เห็น เพิ่มเครื่อง และสั่งงานได้ |
| `add_sources` | เพิ่ม connection ต้นทางของตัวเองได้ และ connection นั้นจะอยู่ใน scope ต่อไป |

บัญชีจะ **เห็นและสั่งงาน** เครื่องได้ก็ต่อเมื่อ **ทั้งสองฝั่ง** อยู่ใน scope คือฝั่งต้นทาง (connection อยู่ในรายการ
หรือบัญชีนั้นเพิ่มเอง ส่วนต้นทางแบบ agent ต้องเป็น job ที่บัญชีนั้นสร้าง) **และ** ฝั่งปลายทาง (ปลายทาง หรือ SCP tenant)
เครื่องที่ยังไม่ได้เลือกปลายทางตัดสินจากฝั่งต้นทางอย่างเดียว wave ใน scope ใช้เพื่อจำกัดให้แคบลงเท่านั้น
ไม่ได้ให้สิทธิ์เพิ่ม เครื่องนอก scope จะตอบ `404` เหมือนไม่มีอยู่
ดังนั้นบัญชีที่ได้แค่ปลายทางจะยังไม่เห็นเครื่องใดจนกว่าจะได้ต้นทางของเครื่องนั้นด้วย

**operator** สร้าง job และ batch จากต้นทางใน scope ไปปลายทางหรือ tenant ใน scope ได้ สั่งงานกับเครื่องที่เห็นได้
สั่งงาน wave ใน scope ได้ และใช้ dry run ของ mapping ได้ ส่วน Settings, ปลายทาง, mapping rules, การสร้าง
wave, connection อื่น, บัญชี, backup และ restore เป็นของ admin เท่านั้น

ตัวอย่าง: ทีมที่ย้าย cluster การเงินของ site เหนือเข้า tenant เดียว

```json
{"name": "op-finance", "role": "operator", "password": "a-long-password-here",
 "scope": {"connections": ["vc-north"], "destinations": [], "tenants": ["scp-one/tenant-one"],
           "waves": ["w-finance"], "add_sources": false}}
```

### 4.3 Session

- session ของบัญชีมีชื่ออยู่ได้ 12 ชั่วโมง และหมดถ้าไม่ได้ใช้ 2 ชั่วโมง restart manager แล้วทุกคนต้อง log in ใหม่
- ใส่รหัสผิด 5 ครั้งต่อชื่อเดียว จะถูกปฏิเสธหนึ่งนาที และยังช้าลงตาม IP ด้วย (`429` พร้อม `Retry-After`
  เริ่มที่ 2 วินาที เพิ่มเป็นสองเท่าจนถึง 15 นาที)
- ผู้ใช้เปลี่ยนรหัสของตัวเองได้ใน console admin สั่งจบทุก session ของบัญชีหนึ่งได้
  (`POST /api/accounts/{name}/signout`) หน้า *Accounts* บอกว่าบัญชีมี session เปิดอยู่กี่ session และมีปุ่ม
  **Sign out ทุกที่** บัญชีและรหัสผ่านยังคงเดิม

ถ้า operator ทำสิ่งที่ไม่มีสิทธิ์ จะได้ `403` พร้อมประโยคแบบ "your account op-finance (operator) may not ..."
ตามด้วยสิ่งที่พยายามทำ ประโยคอื่นที่อาจเจอ:

| ประโยค | ความหมาย |
|---|---|
| "your account op-finance (read-only) may not add machines" | บทบาทนี้เพิ่มเครื่องไม่ได้ |
| "your account op-finance may not add machines of vc-south" | connection นั้นไม่อยู่ใน scope |
| "your account op-finance may not migrate to destination hci-b" | ปลายทางนั้นไม่อยู่ใน scope |
| "your account op-finance may not migrate into SCP tenant tenant-two" | tenant นั้นไม่อยู่ใน scope |
| "your account op-finance may not use wave w-payroll" | wave นั้นไม่อยู่ใน scope |

---

## 5. กฎการจับคู่ (mapping rules): เครื่องไหนไปที่ไหน

เมื่อมี cluster หลายร้อยชุด ไม่มีใครอยากเลือกปลายทางให้ทีละ VM **mapping rules** เลือกให้ กฎเก็บไว้บน
manager (admin เท่านั้น) และใช้ตอนสร้าง job ที่ไม่ได้ระบุปลายทางและไม่ได้ระบุ target รายละเอียด: docs/api.md
หัวข้อ E

**กฎจะวางเครื่องตอนที่เพิ่มเครื่อง** หลังแก้ไขกฎ เครื่องที่กฎวางไว้แล้วจะอยู่ที่เดิมจนกว่าจะมีคนสั่งใช้กฎอีกครั้ง: ในหน้า
*All machines* กรองด้วย **Placed by** (ชื่อกฎ) เลือกเครื่อง แล้วเลือก **Apply the rules again**
(`POST /api/machines/act` ด้วย `"action": "apply-rules"`) จะวางใหม่เฉพาะเครื่องที่กฎเป็นคนวาง และเฉพาะก่อนที่
VM ใหม่จะถูกสร้าง ที่ที่มีคนเลือกให้เครื่องจะคงเดิม และ VM ใหม่ที่มีอยู่แล้วจะไม่ถูกย้าย เครื่องเหล่านั้นจะแสดงพร้อมเหตุผล
และเปลี่ยนได้ที่หน้าของเครื่อง (*Change where it goes*) บันทึกของแต่ละเครื่องบอกว่าตอนนี้กฎใดเป็นคนวาง

### 5.1 หน้าตาของกฎ

```json
{"version": 4,
 "rules": [
   {"name": "finance",
    "match": {"connection": "vc-north", "cluster": "Cluster-A", "folder": "Finance", "name": "fin-*"},
    "target": {"destination": "hci-a", "datastore": "ssd-01", "networks": {"VM Network": "Edge-1/vlan20", "*": "Edge-1"}}},
   {"name": "web-south",
    "match": {"connection": "vc-south", "network": "DPG-Web"},
    "target": {"destination": "hci-b"}}
 ],
 "defaults": {"site-east": {"destination": "hci-b"}, "*": {"destination": "hci-a"}}}
```

- `match`: ทุกช่องที่ใส่ต้องตรง ช่องที่ว่างตรงกับทุกอย่าง
  `site`, `connection`, `cluster`, `host` ต้องเท่ากันพอดี ไม่สนตัวพิมพ์เล็กใหญ่
  `folder` ตรงกับ folder นั้นและ folder ที่อยู่ข้างใต้ (`Finance` ตรงกับ `Finance/Payroll`)
  `network` ตรงเมื่อเป็นหนึ่งในเครือข่ายของต้นทาง
  `name` เป็น pattern ของชื่อ VM ต้นทาง ใช้ `*` และ `?` ไม่สนตัวพิมพ์เล็กใหญ่
- `target`: ไปที่ไหน มี `destination`, `datastore`, `networks` (ตามเครือข่ายต้นทาง `"*"` สำหรับการ์ดที่เหลือ)
  หรือเส้นทาง SCP (`pool`, `tenant`, `group`, ... ดูหัวข้อ 7)
- ทุกกฎต้องมี `name` ไม่ซ้ำกัน และ target ต้องบอกอะไรสักอย่าง

### 5.2 ลำดับการตัดสิน

1. สิ่งที่ request ระบุมา (ปลายทางหรือ target) ชนะเสมอ
2. กฎแรกที่ตรง
3. target ของ wave ถ้าเครื่องอยู่ใน wave ที่มี target
4. ค่าเริ่มต้นของ site ของเครื่อง
5. `defaults["*"]`
6. ปลายทางเดียวที่ตั้งไว้ ถ้ามีอยู่ตัวเดียวพอดี

target ของ job บอกไว้ในช่อง `rule` ว่าอะไรเป็นตัวเลือก: `"rule finance (1 of 5)"`, `"the wave's target"`,
`"default for site site-east"`, `"default for every site"`, `"the only destination"`, `"given"`

### 5.3 การบันทึกกฎ

`PUT /api/mappings` แทนที่กฎทั้งหมดในครั้งเดียว ต้องส่ง `version` ที่อ่านมา ถ้ามีคนอื่นบันทึกไปก่อน จะได้ `409`
และไม่มีอะไรเปลี่ยน ให้อ่านใหม่แล้วลองอีกครั้ง ข้อความปฏิเสธจะบอกชื่อกฎ:

| ประโยค | สิ่งที่ต้องทำ |
|---|---|
| "rule 3 has no name" | ตั้งชื่อให้ทุกกฎ |
| "there are two rules called "finance"" | เปลี่ยนชื่อหนึ่งในนั้น |
| "rule finance says nowhere to go: give a destination, datastore, pool or networks" | ใส่ target ให้ครบ |
| "rule finance: the name pattern "fin-[" is not valid" | ใช้แค่ `*` และ `?` |
| "rule finance: destination "hci-c" is not configured" | เพิ่มปลายทางก่อน หรือแก้ชื่อ |
| "rule finance: there are 2 SCP connections (scp-one, scp-two): say which one this rule uses (scp)" | ใส่ `"scp"` ใน target |

### 5.4 ลองก่อนทำจริง (dry run)

`POST /api/mappings/resolve` แสดงว่า VM แต่ละตัวจะไปที่ไหน โดยไม่เปลี่ยนอะไรเลย รับการเลือกแบบเดียวกับ
batch (`connection` กับ `refs`, `select` หรือ `selects`) และใส่ `"mappings"` (กฎที่ยังไม่บันทึก) และ `"wave"`
ได้ด้วย

```json
{"connection": "vc-north", "selects": [{"cluster": "Cluster-A"}, {"folder": "Finance"}]}
```

สิ่งที่ต้องอ่านในคำตอบ:

- แต่ละรายการ: `rule` (อะไรเลือก), `target`, `need` (CPU, memory, disk), `problems` และ `networks`
  (ทีละการ์ด ถ้า `mapped: false` พร้อม `"text": "not mapped"` แปลว่าไม่มีอะไรบอกว่าเครือข่ายต้นทางนั้นไปที่ไหน
  การ์ดของปลายทาง HCI ธรรมดาที่ไม่ได้ map จะอยู่บนเครือข่ายเริ่มต้นของปลายทาง)
- `totals`: ต่อปลายทาง (และต่อ pool และ tenant ของ SCP) ว่ามีกี่เครื่องและต้องการเท่าไร พร้อม `capacity`
  (memory และพื้นที่ว่างล่าสุดที่รู้ของปลายทาง ถ้ายังไม่เคยอ่านเป็น `known: false`) และ `quota` (ของ tenant SCP)
- `unmatched`: จำนวน VM ที่ไม่มีกฎไหนรับ

### 5.5 VM ที่ไม่มีกฎไหนรับ

- ถ้ามีปลายทางตั้งไว้ตัวเดียว จะไปที่นั่น (`rule` เป็น `"the only destination"`)
- ถ้าไม่มีปลายทางเลย จะไปที่ `manual`
- ถ้ามีหลายปลายทาง จะถูกปฏิเสธ:
  "no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine goes to"
  ใน batch VM นั้นจะเป็น `refused` ด้วยเหตุผลนี้ ส่วนตัวอื่นทำต่อ ให้เพิ่มกฎหรือค่าเริ่มต้น หรือระบุปลายทางใน batch

### 5.6 หน้าของเครื่องแสดงอะไร และอะไรยังเปลี่ยนได้

ใต้หัวข้อ *VM ใหม่* หน้าของเครื่องแสดงเครือข่ายและ datastore ของเครื่องนี้ ไม่ใช่แค่ค่าของปลายทาง:

- ก่อนสร้าง VM ใหม่: ค่าที่เลือกให้เครื่องนี้ "(เลือกสำหรับเครื่องนี้)" หรือค่าของปลายทาง
  "(ค่าของปลายทาง ใช้ตอนสร้าง VM ใหม่)"
- หลังสร้าง VM ใหม่แล้ว: ค่าที่ใช้ตอนสร้าง "(ตามที่สร้าง VM ใหม่)" การแก้ปลายทางภายหลังไม่เปลี่ยนบรรทัดนี้
  เพราะ VM ไม่ได้ย้าย

*เปลี่ยนการตั้งค่า* (หน้าของเครื่อง ใต้ *การตั้งค่า*) เปลี่ยนสิ่งที่เลือกไว้ตอนตั้งค่าได้จนกว่า Cutover จะเริ่ม:
จำกัดความเร็ว เส้นทางข้อมูล การพักการเขียนระหว่างรอบสุดท้าย การเปิด VM ใหม่หลัง Cutover การลบ agent การใช้ MAC
เดิม และสิ่งที่จะทำกับต้นทางตอน Cutover จนกว่าจะสร้าง VM ใหม่ ฟอร์มเดียวกันมีขนาดของ VM ด้วย: CPU และ
หน่วยความจำ (แสดงค่าของต้นทาง หน่วยความจำจะปัดขึ้นเป็นจำนวนเท่าของ 512 MB) เมื่อสร้าง VM แล้ว ให้เปลี่ยนขนาด
บนแพลตฟอร์มหลัง Cutover หรือสร้าง VM ใหม่อีกครั้ง การเปลี่ยนมีผลตั้งแต่รอบคัดลอกถัดไป ตอนบันทึกไม่มีอะไรถูกทำกับต้นทางหรือ
VM ใหม่ ดิสก์ที่จะคัดลอกกำหนดตอนตั้งค่าและเปลี่ยนไม่ได้: ถ้าต้องการเปลี่ยน ให้นำเครื่องออกแล้วตั้งค่าใหม่ ถ้าต้องการ
เปลี่ยนหลายเครื่องพร้อมกัน: *All machines* ติ๊กเลือก แล้วกด **Change settings…** ทุกการตั้งค่าเริ่มที่ "Leave as it is"
จึงส่งเฉพาะที่คุณเลือก และแต่ละเครื่องคงค่าที่เหลือไว้ เครื่องที่เริ่ม cutover แล้วจะถูกปฏิเสธพร้อมเหตุผล ฟอร์มของเครื่องเดียว
มีชนิดดิสก์ที่ VM ใหม่ใช้เริ่มด้วย (VirtIO เมื่อระบบมี driver หรือ IDE) จากสคริปต์: `POST /api/machines/act` action `settings`
(docs/api.md)

สำหรับปลายทาง HCI ฟอร์ม *เปลี่ยนที่ที่จะไป* มีส่วน **เครือข่ายของ VM ใหม่**: เลือกหนึ่งค่าต่อเครือข่ายที่การ์ดของ
ต้นทางอยู่ ("การ์ดที่อยู่บน VM Network") แต่ละค่าเป็น "ตามปลายทาง" จนกว่าจะเลือกเครือข่ายของ HCI ส่วนเดียวกันนี้
อยู่ในฟอร์มตั้งค่า ฟอร์ม batch กฎ mapping และ wave ด้วย ซึ่งจะแสดงเป็น "ทุกการ์ด" เมื่อยังไม่รู้เครือข่ายของต้นทาง

*เปลี่ยนที่ที่จะไป* ยังเปลี่ยนปลายทาง datastore และเครือข่ายได้จนกว่าจะสร้าง VM ใหม่ หลังจากนั้น datastore
จะแสดงเป็นข้อเท็จจริง: "VM ใหม่อยู่บน datastore นี้แล้ว และ hcimig ไม่ย้ายให้" API และ CLI ปฏิเสธด้วยเหตุผล
เดียวกัน ถ้าต้องการให้อยู่ที่อื่น ให้ย้ายบนแพลตฟอร์ม (storage migration) หรือเลือก **สร้าง VM ใหม่อีกครั้งด้วย
การตั้งค่านี้** ในฟอร์มเดียวกัน hcimig จะลบ VM ใหม่ที่มันสร้างพร้อมดิสก์ แล้วสร้างใหม่ตามปลายทาง datastore
และเครือข่ายที่เลือก ต้องพิมพ์ชื่อเครื่องเพื่อยืนยัน สิ่งที่ต้องแลก: ข้อมูลที่คัดลอกมาแล้วหายทั้งหมดและรอบแรกต้อง
คัดลอกใหม่ทั้งหมด cutover ที่ตั้งเวลาไว้จะถูกยกเลิก Sangfor HCI และ SCP จะเก็บ VM ที่ลบไว้ในถังรีไซเคิลระยะหนึ่ง
และดิสก์ยังใช้พื้นที่บน datastore จนกว่าจะออกจากถัง: ถ้า datastore ไม่พอสำหรับทั้งสองตัว ให้ล้างถังบนแพลตฟอร์มก่อน
ต้นทางไม่ถูกแตะ ไม่มีตัวเลือกนี้ระหว่างที่กำลังคัดลอก
และสำหรับ VM ที่คุณสร้างเอง

---

## 6. Wave และช่วงเวลา cutover

**wave** คือกลุ่มเครื่องที่ย้ายไปด้วยกัน พร้อมช่วงเวลา cutover (window) admin เป็นคนสร้าง (console เมนู
*Waves* หรือ `POST /api/waves`) operator สั่งงาน wave ที่อยู่ใน scope ได้ รายละเอียด: docs/api.md หัวข้อ F

```json
{"name": "w-finance", "note": "finance, weekend 1", "interval_min": 30,
 "window_start": "2026-12-12T15:00:00Z", "window_end": "2026-12-12T21:00:00Z",
 "max_copies": 10, "limit_mbps": 500, "source_after": "keep"}
```

- `interval_min`: ใช้กับเครื่องที่ไม่มีรอบเวลาของตัวเอง
- `limit_mbps`: จำกัดความเร็วของแต่ละ job ขณะที่เครื่องอยู่ใน wave
- `max_copies`: จำนวนการคัดลอกของ wave นี้พร้อมกัน ภายใต้ขีดจำกัดรวมในหัวข้อ 2.2
- `source_after`: ใช้เมื่อไม่มีใครเลือกให้ job นั้น ค่าเริ่มต้น `keep`
- `target`: เครื่องไปที่ไหนเมื่อ job ไม่ได้ระบุ ใช้หลัง mapping rules และก่อนค่าเริ่มต้นของ site
- เครื่องหนึ่งอยู่ได้แค่ wave เดียว

**สิ่งที่เครื่องได้จาก wave จะเปลี่ยนตาม wave** รอบการคัดลอกและตัวเลือกสำหรับต้นทางที่เครื่องได้มาจาก wave
จะเปลี่ยนตามเมื่อ admin แก้ไข wave จนกว่าเครื่องจะเริ่ม cutover บันทึกของแต่ละเครื่องบอกว่าเปลี่ยนอะไร
เมื่อเปลี่ยนตัวเลือกสำหรับต้นทาง console จะถามก่อนพร้อมจำนวนเครื่อง ตัวเลือกที่ตั้งให้เครื่องใดเครื่องหนึ่ง (หน้าของเครื่อง
แถบ bulk หรือฟอร์ม set-up) เป็นของเครื่องนั้นและไม่ถูกแตะ หน้า wave บอกจำนวนเครื่องที่ใช้ตัวเลือกของตัวเอง
เครื่องที่ถูกนำออกจาก wave จะกลับเป็น "ไม่ทำอะไรกับต้นทาง" ถ้าตัวเลือกนั้นมาจาก wave และขีดจำกัดความเร็วของ
wave จะไม่มีผลกับเครื่องนั้นอีก ในฟอร์ม set-up เครื่องที่ใส่ใน wave จะแสดงตัวเลือกของ wave สำหรับต้นทาง
ถ้าเลือกตรงนั้นจะมีผลเฉพาะเครื่องนั้น

**เปลี่ยนชื่อ wave**: แก้ชื่อใน *Change the wave* (หรือ `POST /api/waves/<name>/rename`) เครื่อง การตั้งค่า
และบัญชีที่จำกัดไว้กับ wave นั้นจะย้ายตามไปด้วย

**การวางแผน cutover ของ wave** บอกจำนวนต้นทางที่ปล่อยไว้ ถอดจากเครือข่าย และปิดเครื่อง และเตือนสำหรับต้นทางที่
ยังอยู่: ต้นทางแบบนั้นกับ VM ใหม่จะอยู่บนเครือข่ายพร้อมกันหลัง cutover

`state` ของ wave คำนวณเอง: `planned`, `copying`, `ready` (ทุกเครื่องคัดลอกแล้วหรือเสร็จแล้ว),
`cutting-over`, `done` ส่วน `counts` มี `machines`, `new`, `copying`, `ready`, `cutting_over`, `done`,
`problems`, `paused`

ใส่เครื่องเข้า wave: ระบุ `wave` ใน batch (`hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance`)
หรือย้ายด้วย action `set-wave`:

```sh
hcimig ctl act set-wave --cluster Cluster-A --group to-start --arg w-finance --yes
hcimig ctl act set-wave --ids a1b2c3d4e5 --arg "" --yes      # เอาออกจาก wave
```

action ของ wave (`POST /api/waves/w-finance/<action>`): `add`, `remove`, `start-copies`, `plan-cutover`
(ที่ `window_start` หรือ `{"at": "..."}` ภายใน window), `pause`, `resume`

**cutover ที่ตั้งเวลาไว้** ถึงเวลาแล้ว cutover จะเริ่มเองถ้าเครื่องคัดลอกเสร็จและต้นทางออนไลน์ ถ้ายังคัดลอกอยู่
หรือต้นทางออฟไลน์ จะรอ log ของ job จะเขียนว่า "the planned cutover waits: a copy is still running. It starts
by itself as soon as that has passed, until 23:00 UTC" (เหตุผลและเวลาเปลี่ยนตามจริง) ถ้าผ่านไปหนึ่งชั่วโมงหลัง
เวลาที่ตั้งแล้วยังเริ่มไม่ได้ หรือ window ของ wave หมดแล้ว จะไม่เริ่มและไม่เปลี่ยนอะไรเลย:
"the cutover planned for 2026-12-12 22:00 UTC was NOT started: 1h0m0s later a copy is still running;
the cutover window of wave w-finance is over. Nothing was changed. Plan it again, or cut over by hand"
หน้าของเครื่องบอกทั้งสองอย่างด้วย ใต้เวลาที่ตั้งไว้: "กำลังรอ: the source is offline" ระหว่างที่รอ และ
"Cutover ที่ตั้งไว้ ... ไม่ได้เริ่ม: ... ไม่มีอะไรถูกเปลี่ยน ตั้งเวลาใหม่ หรือ Cutover ตอนนี้" หลังจากนั้น
จนกว่าจะตั้งเวลาใหม่หรือ Cutover

**เช้าวันถัดมา** ไม่ต้องเปิดทีละเครื่องเพื่อหาเครื่องเหล่านี้ หน้า *Today* และหน้าของ wave นับให้: "Cutover
ที่ตั้งเวลาไว้ 3 เครื่องไม่ได้เริ่ม" พร้อมปุ่ม **แสดงทั้ง 3 เครื่อง** และบรรทัดเล็กสำหรับเครื่องที่เลยเวลาแล้วและยังรออยู่
(จะเริ่มเอง) ในหน้า *All machines* ตัวกรอง **Cutover ที่ตั้งเวลาไว้** มี *ตั้งเวลาไว้*, *เลยเวลาแล้ว กำลังรอ* และ
*ไม่ได้เริ่ม* เครื่องจะออกจากจำนวนนี้เมื่อตั้งเวลา Cutover ใหม่หรือ Cutover เสร็จ หรือเมื่อกด **ลบข้อความนี้**
ในหน้าของเครื่อง (หลายเครื่อง: `hcimig ctl act plan-cutover --plan missed --arg off --yes`): เท่ากับบอกว่าเห็นแล้ว
และบันทึกของเครื่องยังเก็บบรรทัดนั้นไว้

**ย้าย wave หรือเอาเครื่องออกจาก wave** cutover ที่ตั้งเวลาไว้จะไม่ค้างอยู่เกินแผนที่ตั้งมันขึ้นมา:

- แก้ window ของ wave (หน้า wave ปุ่ม **Edit**) cutover ที่ตั้งเวลาไว้ซึ่งเคยอยู่ใน window เดิมและอยู่นอก
  window ใหม่จะถูกยกเลิกทั้งหมด หน้าจอบอกจำนวน log ของแต่ละเครื่องเขียนว่า "the cutover planned for …
  was cancelled: the cutover window of wave w-finance was changed and that time is outside it now"
  แล้วให้ตั้งเวลา cutover ของ wave ใหม่ เวลาที่ยังอยู่ใน window ใหม่จะคงไว้
- เอาเครื่องออกจาก wave cutover ที่ตั้งเวลาไว้ของเครื่องนั้นถูกยกเลิก ("… the machine was taken out of
  wave w-finance. Plan it again if it is still wanted")

ทั้งสองกรณีไม่มีการทำอะไรกับต้นทาง

ข้อความปฏิเสธที่อาจเจอ:

| ประโยค | สิ่งที่ต้องทำ |
|---|---|
| "the cutover window ends before it starts" | แก้เวลา |
| "the wave has no cutover window: give one, or a time (at)" | ใส่ window หรือ `at` |
| "that time is after the wave's cutover window" | เลือกเวลาภายใน window |
| "already in wave w-payroll: a machine is in one wave at most (take it out there first)" | สั่ง `set-wave` ด้วย `""` ก่อน |
| "the wave still has machines that are not cut over: take them out first" | ลบ wave ได้เมื่อว่างหรือทุกเครื่องเสร็จแล้วเท่านั้น |

เครื่องเดียว: `hcimig ctl plan <job> "2026-12-12 22:00"` (เวลาท้องถิ่น) ใส่ `off` เพื่อยกเลิก หลายเครื่อง:
`hcimig ctl act plan-cutover --wave w-finance --group ready --arg "2026-12-12 22:00" --yes`

---

## 7. SCP เป็นปลายทาง

รายละเอียด: docs/api.md หัวข้อ H เส้นทางที่เปิดให้ใช้คือ **admin route**: VM ใหม่ถูกสร้างและคัดลอกบน HCI
cluster ของ resource pool ใน SCP เหมือนปลายทาง HCI ทั่วไป พอถึง cutover หลังจากสลับ VM ให้บูตจากดิสก์ของ
ตัวเองแล้วและก่อนเปิดเครื่อง manager จะขอให้ SCP หา VM นั้น ส่งมอบให้ tenant (ถ้ามี) แล้วใส่เข้า group และ
เครือข่าย (เส้นทางที่ผ่าน SCP โดยตรงโดยไม่ log in HCI ยังไม่เปิดให้ใช้)

### 7.1 ตั้งค่าครั้งเดียว

1. เพิ่ม connection ของ HCI สำหรับ cluster ของแต่ละ pool และสร้าง **ปลายทาง** บน connection นั้น (ปลายทาง
   กำหนด datastore และเครือข่ายที่ใช้ระหว่างคัดลอก)
2. เพิ่ม connection ของ SCP: `POST /api/connections` ด้วย `"kind": "scp"`, URL และ access key กับ
   secret key (หรือ user กับ password) certificate ที่เห็นตอน log in ครั้งแรกจะถูก pin ไว้
3. ดู pool: `GET /api/connections/scp-one/scp` จะเสนอให้เลือกเฉพาะ pool ที่ state เป็น `ready`

| `state` ของ pool | ข้อความ | สิ่งที่ต้องทำ |
|---|---|---|
| `ready` | "VMs are made on HCI 192.0.2.11 (connection hci-a-conn, destination hci-a) and handed over at the cutover" | ไม่ต้องทำอะไร |
| `needs-sign-in` | "sign in to HCI 192.0.2.25 to migrate into this pool" | เพิ่ม connection HCI ของ address นั้น |
| (ไม่มี address) | "SCP does not say the address of this pool's HCI cluster: link it to an HCI connection by hand" | `PUT /api/connections/scp-one/scp/pools/<az>` ด้วย `{"hci_connection": "hci-a-conn"}` |
| `locked` | "sign in to HCI 192.0.2.11 again (connection hci-a-conn): this manager does not have its password any more" | log in HCI นั้นใหม่ |
| `needs-destination` | "add a destination on HCI connection hci-a-conn: it gives the datastore and the network the copy uses" | สร้างปลายทาง |
| `not-a-target` | "a vmware pool: not a target" | ใช้ไม่ได้ |

ถ้า SCP รู้จัก cluster ด้วย address อื่นที่ไม่ตรงกับ connection HCI ของคุณ ให้ผูก pool เอง: บน card ของ SCP ในหน้า
*Destinations* บรรทัดของแต่ละ pool บอกว่าใช้ connection HCI ใดและหามาอย่างไร ("found by the cluster's address"
หรือ "linked by hand") พร้อมปุ่ม **Link to an HCI connection** / **Change the link** (สำหรับ admin)
คำสั่ง PUT ข้างบนทำแบบเดียวกันจาก script ให้ผูกกับ cluster ที่เป็นของ pool นั้นจริง ถ้าผูกผิด VM ใหม่จะถูกสร้างบน
cluster อื่น และ SCP จะปฏิเสธตอนส่งมอบ

### 7.2 มี tenant หรือไม่มี tenant

- **มี tenant**: VM ถูกส่งมอบให้ tenant ใส่เข้า group และการ์ดถูกย้ายไปเครือข่ายของ tenant (VPC subnet หรือ
  classic switch หรือ VLAN port group ของ edge ที่ tenant เป็นเจ้าของ) **quota** ของ tenant มีผล การ์ดทุกใบต้องมีเครือข่ายของ tenant ใน pool นั้น เพราะ SCP จะถอด
  การ์ดออกตอนส่ง VM ให้ tenant
- **ไม่มี tenant** (`tenant` ว่าง): ไม่มีการส่งมอบ VM อยู่ใต้ admin project ของ SCP บน classic network
  เว้นแต่ระบุการ์ดไว้ การ์ดย้ายไป classic switch ของ admin หรือ **VLAN port group ของ edge** ("Edge1 / VLAN40")
  ได้ตามที่ SCP แสดงใน pool นั้น (`classic-bvswitches`) quota ไม่มีผล

ตัวอย่าง target ระบุด้วยชื่อ (ชื่อจะถูกแปลงเป็น id ของ SCP):

```sh
hcimig ctl create --source fin-db01 --pool Pool-A --tenant tenant-one --vm-group finance \
  --network vpc:sub-1=198.51.100.50 --interval 60
hcimig ctl batch vc-north --folder Finance --pool Pool-A --tenant tenant-one --vm-group finance \
  --network vpc:sub-1 --wave w-finance --auto-start
```

ชื่อ network ใส่ได้ตามที่รายการในข้อความ error แสดง จะมีหรือไม่มีวงเล็บท้ายก็ได้
(`"demo-vpc / app-subnet"`) หรือแบบ `vpc:subnet` หรือ `vpc/subnet` (ในตัวอย่างคือ VPC ชื่อ `vpc`
กับ subnet ชื่อ `sub-1`) หรือใส่ชื่อ subnet อย่างเดียวเมื่อ tenant มี network ชื่อนั้นเพียงอันเดียว
หรือใส่ id ของ SCP ตัวพิมพ์เล็กใหญ่และช่องว่างไม่มีผล classic switch ใส่ด้วยชื่อ ส่วน port group
ของ edge ใส่เป็น `edge / port group` การใส่ `=address` ต่อท้ายชื่อคือกำหนด address คงที่ให้ card บน
VPC subnet ฟอร์มตั้งค่าในคอนโซลยังไม่มีช่องนี้ (ทำได้ผ่าน command line และ API เท่านั้น)

ต้องใส่ `--storage-class` เฉพาะเมื่อ tenant มี quota มากกว่าหนึ่ง storage class ใน pool นั้น

### 7.3 Quota

การตรวจ quota นับ **เครื่องนี้รวมกับทุก job ของ tenant และ pool นั้นที่ยังไม่ได้ส่งมอบ** จึงครอบคลุมทั้ง batch
และทั้ง wave ไม่ได้ดูทีละ VM ตัวเลขเก่าไม่เกิน 10 นาที

ก่อนเริ่ม wave ใหญ่เข้า tenant ให้รัน dry run (หัวข้อ 5.4) แล้วดู `totals[].quota` ตัวเลือก tenant ใน console
ก็แสดง quota ที่เหลือต่อ pool ถ้า manager เพิ่งอ่านมาในช่วง 10 นาที

### 7.4 การตรวจก่อนเริ่มคัดลอก

ตรวจตอนสร้าง job ทุก VM ใน batch ตอน dry run และอีกครั้งตอนเริ่ม cutover ถ้าไม่ผ่านจะได้ `400` (ใน batch
อยู่ใน `reason` ของ VM นั้น) แต่ละประโยค ความหมาย และสิ่งที่ต้องทำ:

| ประโยค (ตามที่แสดง) | ความหมาย | สิ่งที่ต้องทำ |
|---|---|---|
| "tenant tenant-one has 1 cores left in pool Pool-A: needs 6 (this machine and 2 others waiting for this tenant and pool)" | quota CPU ไม่พอสำหรับเครื่องนี้รวมกับที่รออยู่ | ขอเพิ่ม quota ใน SCP หรือย้ายบางเครื่องไป tenant หรือ wave อื่น |
| "tenant tenant-one has 2048 MB of memory left in pool Pool-A: needs 16384 MB (this machine and 2 others waiting for this tenant and pool)" | เหมือนกันแต่เป็น memory | เหมือนกัน |
| "tenant tenant-one is not linked to resource pool Pool-A: link it in SCP (Tenants, resource pools) or choose another tenant" | tenant ใช้ pool นั้นไม่ได้ | ผูก tenant กับ pool ใน SCP |
| "tenant tenant-one has no group "finance" in resource pool Pool-A: choose one of its groups, or let hcimig create it (create_group)" | ไม่มี group นั้น | เลือก group ที่มีอยู่ หรือเปิด `create_group` |
| "tenant tenant-one has no network in pool Pool-A: create one in SCP first (a VPC with a subnet, or a classic switch once the tenant's classic network is turned on in SCP's console)" | tenant ไม่มีเครือข่ายให้การ์ดอยู่ | สร้างเครือข่ายใน SCP ก่อน hcimig ไม่สร้างเครือข่ายให้ |
| "card 1 needs one of tenant tenant-one's networks in pool Pool-A: SCP detaches the cards when it hands a VM to a tenant (...)" | การ์ดใบนั้นไม่ได้ระบุเครือข่าย | ระบุเครือข่ายให้ทุกการ์ด (รายการเครือข่ายของ tenant อยู่ในวงเล็บ) |
| "card 2: "vpc:sub-9" is not one of tenant tenant-one's networks in pool Pool-A (...)" | เครือข่ายไม่ใช่ของ tenant นี้ | เลือกจากรายการในวงเล็บ |
| "card 1: a fixed address is given for a VPC subnet only, ... is a classic switch" | ใส่ IP คงที่บน classic switch | เอา IP ออก หรือใช้ VPC subnet |
| "tenant tenant-one has quota for 2 storage classes in pool Pool-A: say which one the disks go on (storage_class): ..." | มีหลาย storage class | ใส่ `--storage-class` รายการบอกว่าแต่ละ class เหลือเท่าไร |
| "tenant tenant-one has no quota for storage class "Gold" in pool Pool-A: choose one of ..." | class นั้นไม่อยู่ใน quota ของ tenant | เลือกจากรายการ |
| "SCP scp-one has no resource pool "az-9"" / "SCP scp-one has no tenant "tenant-x"" | id หรือชื่อผิด | ตรวจจากตัวเลือกใน console |
| "resource pool Pool-A is HCI 192.0.2.11, which has 2 destinations (hci-a, hci-a2): say which one (destination)" | HCI ของ pool มีหลายปลายทาง | ระบุ `destination` |
| "destination hci-b does not make VMs on HCI 192.0.2.11, the cluster of resource pool Pool-A (that HCI's: hci-a)" | ปลายทางกับ pool ไม่ตรงกัน | ใช้ปลายทางของ HCI ของ pool นั้น |
| "there are 2 SCP connections (scp-one, scp-two): say which one (scp)" | ไม่รู้ว่า SCP ตัวไหน | ใส่ `--scp` |
| "there is no SCP connection: add one first (Connections, kind scp)" | ยังไม่ได้ตั้ง SCP | เพิ่ม connection |
| "sign in to SCP scp-one again: this manager does not have its secret key any more" | หลัง restart โดยไม่ได้เก็บรหัสไว้ | log in SCP ใหม่ |

**การตรวจปลายทาง SCP** pool ที่ใช้ผ่าน SCP อย่างเดียว (ปลายทาง SCP ของมัน) จะถูกตรวจผ่าน SCP เมื่อบันทึกปลายทาง
เมื่อกด **ตรวจอีกครั้ง** ที่แถวของ pool (`hcimig ctl check <destination>`, `POST /api/destinations/<name>/check`)
และทุกครั้งที่ตรวจการเชื่อมต่อ SCP ของมัน เป็นการอ่านอย่างเดียว ไม่สร้างหรือแก้อะไร มีห้าบรรทัด (รวม "หน่วยความจำและ CPU ของ cluster ของ pool":
ค่าที่ SCP รายงาน เป็นคำเตือนเท่านั้น ไม่ block เมื่อหน่วยความจำว่างไม่ถึงหนึ่งในสิบ หรือ CPU ใช้เกิน 90%)
และอีกหนึ่งบรรทัดเมื่อปลายทางระบุ storage policy บรรทัดสุดท้ายคือ VM ทดสอบ ซึ่งเป็น "ไม่จำเป็น" จนกว่าจะรัน deep check

**Deep check ของปลายทาง SCP** (*Deep check…* ที่แถวของ pool, `{"deep": true}`; รันกับ SCP 6.12.0 เมื่อ 2026-12-05:
1 นาที 28 วินาทีเมื่อรวมการอัปโหลด boot image หลังจากนั้นราวครึ่งนาที) การอ่านอย่างเดียวเห็นไม่ครบ: เมื่อ 2026-12-04 มีสองไซต์ที่เจอคำปฏิเสธครั้งแรก (host name ของ VM
และ path ของ boot image) ตอนเพิ่มเครื่องแรกเท่านั้น deep check สร้าง VM ตัวแรกนั้นโดยไม่ต้องมีเครื่อง: `hcimig-check-…`
1 CPU, 512 MB ดิสก์ 1 GiB บน datastore, storage policy และเครือข่ายของปลายทาง มี boot image ใน CD ไดรฟ์
(อัปโหลดก่อนถ้า SCP ยังไม่มี ประมาณหนึ่งนาที) ไม่มีการเปิดเครื่องและการ์ดไม่เชื่อมต่อ จากนั้นอ่านกลับแล้วลบ
SCP เก็บ VM ที่ลบไว้ใน recycle bin จนกว่าจะล้าง หน้าต่างยืนยันแจ้งทั้งหมดนี้ก่อนสร้างอะไร ถ้าลบไม่สำเร็จ รายงานจะระบุชื่อ VM
และ id ให้ลบใน SCP เอง จะไม่ลองถ้าบรรทัดก่อนหน้าล้มเหลว เมื่อกด **ตรวจอีกครั้ง** แบบอ่านอย่างเดียวหลังจากนั้น
บรรทัด VM ทดสอบจะกลับเป็น "ไม่จำเป็น"

ตารางบรรทัดของการตรวจ:

| บรรทัด | ดูอะไร | เมื่อไม่ผ่าน |
|---|---|---|
| Sign in to SCP | การเชื่อมต่อ SCP และ key | "sign in to scp-one again ...": ใช้ เปลี่ยนการเข้าสู่ระบบ บน card ของ SCP |
| Datastore in the resource pool | datastore ที่ปลายทางระบุ หรือ virtual datastore ที่ว่างมากที่สุด | "the resource pool has no datastore "gold-1" (it has: ...)": เปลี่ยนการตั้งค่าปลายทาง |
| Network of the new VMs while they copy | เครือข่ายแต่ละตัวที่ปลายทางระบุ ในบรรดา classic network และ edge port group ของ admin project ใน pool | "the admin project has no classic network or edge port group "copy-net" in this resource pool (it has: ...)": เปลี่ยนการตั้งค่า |
| Boot image in SCP | boot image ของ hcimig อยู่ใน SCP สำหรับ pool นี้หรือยัง ถ้ายัง จะอัปโหลดพร้อม VM ใหม่เครื่องแรก | เป็นคำเตือน ไม่ block: "SCP did not list its images ..." (บัญชีต้องมีสิทธิ์ดูและอัปโหลด image) |
| Boot image in SCP (image ที่คุณระบุ) | ISO image ที่ปลายทางระบุมีอยู่ใน SCP พร้อมใช้ และอยู่ใน pool นี้ | block เพราะจะไม่มีการอัปโหลดแทน: "SCP has no image "..."": อัปโหลด boot ISO ใน SCP หรือให้ manager อัปโหลดเอง |
| Storage policy of the new VMs' disks | เฉพาะเมื่อปลายทางระบุ: datastore มี policy นั้น | "datastore ... has no storage policy "..." (it has: ...)": เปลี่ยนการตั้งค่า |

**Storage policy และ boot image ของปลายทาง SCP** (แถวของ pool, *Change*; สร้างเมื่อ 2026-12-05 บน SCP 6.12.0
อ่านรายการ policy แล้ว และสร้าง VM ทดสอบด้วย policy ที่ไม่ใช่ค่าเริ่มต้นแล้ว) เลือก datastore แล้วฟอร์มจะแสดง storage policy ของมัน (จำนวน replica
ระดับประสิทธิภาพ) ถ้า datastore เป็น *Automatic* หรือ SCP เก่ากว่า 6.9.0 จะไม่มีให้เลือกและใช้ค่าเริ่มต้นของ SCP
มีผลกับ VM ที่สร้างจากนั้นไป boot image นั้น manager อัปโหลดเอง หนึ่งครั้งต่อ pool ส่วน **Use an ISO image already in SCP**
ใช้กับไซต์ที่คุณนำ boot ISO ของ manager นี้ใส่ SCP เอง (ดาวน์โหลดจากส่วนหัวของ console) ต้องเป็นตัวปัจจุบัน:
หลังอัปเดต manager ให้อัปโหลด ISO ใหม่แล้วเลือกอีกครั้ง SCP ไม่บอกว่าไฟล์ของ image อยู่ที่ไหน image ที่ไม่ได้อยู่ในที่ที่ SCP
วาง image ซึ่งอัปโหลดผ่าน API ของมัน จะถูกปฏิเสธเมื่ออ้างด้วย path (SCP 6.12.0: "The ISO file does not exist. Please
check the CD/DVD configuration of the VM and try again."; 6.11.3: "The image file (...) does not exist") VM จึงถูกสร้าง
โดยไม่มี image นั้น แล้วใส่ image เข้า CD ไดรฟ์ด้วย id VM นั้นจึงไม่มี tools ISO (ย่อหน้าถัดไป) ก่อน 2026-12-05 ประโยคของ
6.12.0 ยังไม่ถูกตีความแบบนี้และ VM ไม่ถูกสร้าง การแก้ไขทดสอบบน SCP จำลองแล้ว ยังไม่ได้ทดสอบบน SCP จริง

**VM ใหม่ที่ไม่มี tools image ของ HCI** เมื่อ SCP ไม่รับ boot image ตาม path ของมัน VM จะถูกสร้างโดยใส่ image ด้วย id
และไม่มี tools ISO เช่นเดียวกันหลัง "Restart from the current boot image" หน้าของเครื่องและกล่อง Cut over
จะบอกก่อน cutover: tools จะไม่ถูกติดตั้งเอง (ระบบ Windows จะเริ่มจากดิสก์ IDE) ให้ติดตั้งจากหน้าของ VM ใน SCP ภายหลัง

ขณะที่ยังมีบรรทัดไม่ผ่าน แถวของ pool จะขึ้นว่า "ใช้ไม่ได้" และจะไม่ลองสร้าง VM ใหม่ที่นั่น: job จะถูกปฏิเสธด้วยประโยคของบรรทัดนั้น
เหมือนปลายทาง HCI การตรวจที่ SCP ไม่ตอบจะทำซ้ำเองหลัง 1, 5 และ 15 นาที สิ่งที่การตรวจนี้บอกไม่ได้: SCP จะรับตัว VM หรือไม่
(host name, การแนบ image) ซึ่งยังเห็นได้ที่เครื่องแรกเท่านั้น

### 7.5 การส่งมอบตอน cutover

แต่ละขั้นตอนอยู่ใน log ของ job ตามชื่อ:

1. `scp.find`: หา VM ใหม่ใน pool ด้วยชื่อที่ตรงพอดี และยืนยันด้วย MAC address ถามซ้ำจนกว่า SCP จะเห็น
   (ครั้งแรกรอ 3 นาที ต่อไปปรับตามเวลาที่ SCP เคยใช้)
2. `scp.allocate` (เฉพาะเมื่อมี tenant): ประมาณ 45 วินาที SCP จะถอดการ์ดออก ซึ่งเป็นเรื่องปกติ
3. `scp.place`: แก้ครั้งเดียวสำหรับ group และการ์ด MAC และค่าอื่นของการ์ดคงเดิม เปลี่ยนแค่เครือข่าย
4. เปิดเครื่อง เหมือน job ปกติที่ตั้งให้เปิด VM ใหม่
5. `scp.verify`: SCP ยืนยันว่า VM ทำงานอยู่

job จะอยู่ใน `cutting-over` (ขั้นตอน `cutover.handover`, "handing the new VM to SCP") จนกว่าการส่งมอบจะจบ
และเป็น `done` หลังส่งมอบสำเร็จ หรือหลังส่งมอบล้มเหลว

**ถาม SCP ก่อนที่คุณจะยืนยัน** สำหรับเครื่องที่ไปยัง pool หน้าต่าง Cutover จะแสดง "ถาม SCP แล้ว: tenant
มีที่พอสำหรับเครื่องนี้ group และเครือข่ายมีครบ" ถ้า SCP จะปฏิเสธ (quota ไม่เหลือ tenant ไม่ได้ผูกกับ pool
เครือข่ายหรือ group หายไป) หน้าต่างจะแสดงคำปฏิเสธเป็นข้อความของ SCP พร้อมสิ่งที่ต้องทำ และยืนยัน Cutover
ไม่ได้จนกว่าจะแก้ บรรทัด "ต้องทำอะไร" เดียวกันนี้แสดงกับการส่งมอบที่ล้มเหลวด้วย คำปฏิเสธที่ hcimig ไม่รู้จัก
ก็ไม่ถูกปล่อยไว้เปล่า ๆ: บรรทัดนั้นบอกว่าอ่านต่อได้ที่ไหน (operation log ของ SCP ในเวลาเดียวกัน)
เมื่อเพิ่มหลายเครื่องพร้อมกัน card ผลลัพธ์บอกสิ่งที่ต้องทำหนึ่งครั้งต่อชนิดของคำปฏิเสธที่รู้จัก พร้อมจำนวนเครื่อง
("ต้องทำอะไร: 12 เครื่อง: ผูก tenant กับ resource pool ใน SCP ...") ข้างปุ่ม **ลองเครื่องที่ถูกปฏิเสธอีกครั้ง**

เครื่องที่ไปยัง pool เรียกขั้นที่หกว่า "ทำงานใน SCP" เมื่อส่งมอบแล้วสถานะอ่านว่า "อยู่ใน SCP" ในทั้งสองรายการ
(`in_scp` ในแถวของเครื่อง) คอลัมน์สุดท้ายของ board เป็น "ทำงานบน HCI หรือใน SCP" เมื่อ manager มีปลายทางทั้งสองชนิด

**การส่งมอบที่ล้มเหลวไม่ย้อน cutover กลับ** VM ใหม่พร้อมแต่ยังไม่เปิด และเครื่องต้นทางไม่ถูกแตะ รายละเอียดเขียนว่า:
"cut over; not yet in tenant tenant-one: <SCP's message>. The new VM is ready but not started, and the
source was not touched: hand over again, or start it under the admin project (Start outside the tenant)"

สาเหตุที่ส่งมอบไม่สำเร็จ และสิ่งที่ต้องทำ:

| ประโยค | ความหมาย | สิ่งที่ต้องทำ |
|---|---|---|
| "SCP has no VM named "fin-db01-hci" in pool Pool-A: check that the VM exists on the HCI cluster of this pool and that SCP has picked it up (it can take a few minutes after the VM is made)" | SCP ยังไม่เห็น VM | รอสักครู่ แล้ว Hand over again |
| "SCP has 2 VMs named "fin-db01-hci" in pool Pool-A that match (ids ...): rename the extra ones in HCI or SCP so the VM to hand over is unique, then try again" | ชื่อซ้ำ | เปลี่ยนชื่อ VM อีกตัว แล้ว Hand over again |
| "SCP has a VM named "fin-db01-hci" in pool Pool-A, but none of its network cards (...) has the MAC address of the migrated VM (...): it may be another VM with the same name" | เป็น VM อื่นที่ชื่อเหมือนกัน | หาแล้วเปลี่ยนชื่อ |
| "SCP task ... still running after ...: it may still finish; look it up in SCP's operation log" | SCP ช้า | ดู operation log ของ SCP สั่ง Hand over again ได้อย่างปลอดภัย |
| "SCP task ... failed without saying why: look it up in SCP's operation log" | SCP ล้มเหลว | อ่าน log ของ SCP แก้ แล้ว Hand over again |
| "the manager restarted during the hand-over" | manager restart ระหว่างส่งมอบ | Hand over again |
| "the SCP connection "scp-one" no longer exists" | connection ถูกลบ | เพิ่มกลับมา |
| "card 1: "vpc:sub-1" is not one of tenant tenant-one's networks in pool Pool-A any more" | เครือข่ายใน SCP เปลี่ยนไปหลังสร้าง job | เปลี่ยน target ของ job (`hcimig ctl target`) แล้ว Hand over again |
| ประโยคเรื่อง quota (7.4) | quota ถูกใช้ไปก่อน cutover นี้ | ขอเพิ่ม quota หรือ Start outside the tenant |

### 7.6 Hand over again และ Start outside the tenant

- **Hand over again** (`hcimig ctl handover <job>`, console ปุ่ม "Hand over again", act `handover`): สั่งซ้ำได้
  อย่างปลอดภัย VM ที่อยู่ใน tenant แล้วจะไม่ถูก allocate ซ้ำ ที่อยู่ใน group และเครือข่ายถูกแล้วจะไม่ถูกแก้ซ้ำ
  และ log จะเขียนว่า "already in tenant tenant-one, group finance, on its networks: nothing to do" ถ้าสำเร็จ
  ขั้นตอนที่เหลือของ cutover จะทำต่อ (สิ่งที่เลือกไว้กับต้นทาง แล้วเปิดเครื่อง)
- **Start outside the tenant** (console ปุ่ม "Start outside the tenant", act `start-anyway`): ทำขั้นตอนที่เหลือของ cutover ทันที โดย VM
  อยู่ที่เดิม (ใต้ admin project หรือถ้า allocate สำเร็จแล้วจะอยู่ใน tenant แต่ไม่มีเครือข่าย) คืน cutover จึงไม่ต้อง
  รอใครมาเพิ่ม quota Hand over again ภายหลังได้กับ VM ที่เปิดอยู่ แถวของเครื่องจะเขียนว่า
  "started without the hand-over to SCP: not yet in tenant tenant-one"

สั่งหลายเครื่องพร้อมกัน:

```sh
hcimig ctl machines --cause handover:tenant-one              # ดูรายการ
hcimig ctl act handover --cause handover:tenant-one --yes    # ทำทีละไม่กี่เครื่อง แสดงความคืบหน้า
hcimig ctl act start-anyway --cause handover:tenant-one --yes
```

`handover` หลายเครื่องรันเป็น operation: เริ่มพร้อมกัน 2 เครื่อง เพิ่มทีละหนึ่งหลังการส่งมอบที่ใช้ไม่ถึง 10 วินาที
ลดครึ่งหนึ่งเมื่อมีตัวล้มเหลวหรือใช้เกิน 60 วินาที ไม่เกิน `handover_parallel_max` (ค่าเริ่มต้น 8)

ข้อความปฏิเสธของ action เหล่านี้: "this job is not handed to SCP" (job นี้ไม่ได้ไป SCP); "the hand-over to
SCP happens at the cutover: this job is not cut over yet" (ยังไม่ cutover); "only a cutover whose hand-over to
SCP failed waits to be started" (Start outside the tenant ใช้ได้เฉพาะที่ส่งมอบล้มเหลว); "the destination cannot start the
new VM: start it on the platform" (ปลายทางเปิดเครื่องให้ไม่ได้ ให้เปิดเองบนแพลตฟอร์ม)

### 7.7 เปลี่ยนการเข้าสู่ระบบ ลบปลายทาง ลบ SCP

ใช้ได้ทั้งกับปลายทาง HCI และ SCP

- **เปลี่ยนการเข้าสู่ระบบ** (บน card ของ HCI, vCenter หรือ SCP): รหัสผ่านหรือ key ใหม่ บัญชีอื่น หรือที่อยู่ใหม่
  บันทึกภายใต้ชื่อเดิม (`POST /api/connections` ด้วย `name` เดิม) ปลายทาง การผูก pool เครื่อง และ collector
  ที่ใช้การเชื่อมต่อนี้จึงยังอยู่ครบ ถ้าที่อยู่เดิม certificate ที่ pin ไว้ยังใช้อยู่ (ถ้าต่างจากเดิมจะถูกปฏิเสธจนกว่าจะยอมรับ)
  ถ้าที่อยู่ใหม่ certificate ที่เห็นที่นั่นจะถูก pin เหมือนการเข้าสู่ระบบครั้งแรก และเขียนลง log
- **เปลี่ยนชื่อปลายทาง** (ในฟอร์มของมัน: *Change* ช่อง **Name**; `POST /api/destinations/<name>/rename`
  ด้วย `{"to": "bkk-prod"}`): ปลายทางถูกเรียกตามที่อยู่ก่อน (ปลายทาง SCP เป็น `scp-<pool>`) และตั้งชื่อที่สื่อความหมายกว่าได้
  ทั้งตอนเพิ่มและภายหลัง ทุกอย่างที่อ้างถึงจะย้ายตาม: เครื่องของมัน (บันทึกของเครื่องเขียนว่า "its destination ... is
  called ... now") mapping rules ค่าเริ่มต้นของไซต์ และ wave ที่ส่งเครื่องไปที่นั่น รวมถึงบัญชีที่จำกัดสิทธิ์ไว้กับมัน
  ไม่มีอะไรเปลี่ยนบนแพลตฟอร์ม ถูกปฏิเสธเมื่อชื่อซ้ำกับปลายทางอื่น ขณะกำลังตรวจปลายทาง และขณะกำลังเพิ่มเครื่องเข้าไป
  เครื่องที่ archive แล้วคงชื่อเดิมไว้ในบันทึก
  **การเชื่อมต่อ** (การเข้าสู่ระบบ HCI, vCenter, SCP) คงชื่อที่ใช้ตอนเพิ่ม: การเข้าสู่ระบบที่เก็บไว้ collector reader
  และที่มาของทุกเครื่องถูกเก็บภายใต้ชื่อนั้น สิ่งที่คนเลือกและอ่านใน rules และรายงานคือปลายทาง
- **ลบปลายทาง** (`DELETE /api/destinations/<name>`): จะสร้าง VM ใหม่ที่นั่นไม่ได้อีก ไม่มีอะไรบน platform ถูกลบ
  (VM ที่สร้างไว้และ boot image ยังอยู่) เครื่องที่เสร็จแล้วยังมีบันทึกครบ และการเข้าสู่ระบบยังอยู่เป็นการเชื่อมต่อ
  จะถูกปฏิเสธถ้ายังมีสิ่งที่ส่งเครื่องไปที่นั่น และคำตอบจะบอกชื่อ: "destination hci-a is still in use: 3 machine(s)
  not cut over go there (erp-01, erp-02, erp-03): change where they go, or remove them; the mapping rules send
  machines there (rule erp): change the rules; wave w-erp sends its machines there: change the wave. Then
  remove it" ใน console ปุ่มนี้จะพาไปที่เครื่องเหล่านั้นก่อน
- **SCP ที่ manager ไม่มีการเข้าสู่ระบบแล้ว** (key หาย เช่นหลัง restore): card ยังคงที่อยู่ ปลายทางที่รออยู่
  และแต่ละ pool ที่มีปลายทาง พร้อมสิ่งที่บันทึกไว้ (เครือข่าย datastore group storage policy boot image จำนวนเครื่อง)
  นั่นคือบันทึกของ manager เอง pool อื่นอ่านจาก SCP และจะแสดงอีกครั้งหลังเข้าสู่ระบบ
- **ลบ SCP** (`DELETE /api/connections/<scp>`): จะถูกปฏิเสธถ้ายังมีปลายทาง SCP ที่สร้าง VM ผ่านมัน หรือยังมีเครื่องที่ยังไม่
  Cutover, rule หรือ wave ที่ไปยัง pool ของมัน ให้ลบสิ่งเหล่านั้นก่อน (ปลายทาง SCP ของ pool มีปุ่ม "ลบปลายทาง"
  ของตัวเองที่แถวของ pool)
- ปลายทางที่การเชื่อมต่อถูกลบไปแล้วจะบอกบน card และมี "เข้าสู่ระบบอีกครั้ง" (เข้าสู่ระบบที่อยู่เดิม:
  ปลายทางใช้ได้เหมือนเดิม) กับ "ลบปลายทาง"

### 7.8 นำเครื่องออก พร้อมหรือไม่พร้อม VM ใหม่

*นำออก…* บนหน้าของเครื่อง จะเอาเครื่องออกจาก hcimig จะถูกปฏิเสธระหว่างที่กำลังคัดลอก ต้นทางไม่ถูกแตะเลย

- หน้าต่างจะบอกชื่อ VM ใหม่ที่ hcimig สร้างและที่อยู่ของมัน: "VM ใหม่ erp-01 ยังอยู่บน hci-a และยังรัน boot image
  ของ hcimig ถ้าตั้งค่าเครื่องนี้ใหม่จะสร้าง VM อีกตัวและคัดลอกทั้งหมดใหม่"
- มีตัวเลือก **ลบ VM ใหม่ด้วย** อยู่ด้านล่าง และไม่ถูกเลือกไว้ล่วงหน้า ถ้าเลือก hcimig จะลบ VM นั้นบนปลายทาง
  พร้อมดิสก์ก่อน แล้วจึงนำเครื่องออก ข้อมูลที่คัดลอกมาแล้วจะไม่อยู่ใน hcimig อีก บน Sangfor HCI และ SCP VM ที่ลบ
  จะไปอยู่ในถังรีไซเคิลของแพลตฟอร์ม: กู้คืนได้จากที่นั่นจนกว่าถังจะถูกล้าง และดิสก์ยังใช้พื้นที่จนถึงตอนนั้น ถ้าแพลตฟอร์มปฏิเสธการลบ
  เครื่องจะยังอยู่ในรายการและแสดงเหตุผล
- ไม่มีตัวเลือกนี้สำหรับการย้ายที่เสร็จแล้ว (VM นั้นคือเครื่องที่ใช้งานอยู่) และสำหรับ VM ที่คนสร้างเอง
  (ปลายทาง `manual`): ให้ลบบนแพลตฟอร์มเอง
- API: `POST /api/jobs/<id>/delete?arg=with-vm` log ของ manager บอกชื่อ VM ทั้งสองกรณี
  CLI: `hcimig ctl delete <job> --yes --with-vm`
- **หลายเครื่อง** (*All machines* ติ๊กเลือก แล้วกด **Remove**): มีช่องเดียวกัน "Also delete the new VMs hcimig
  made for them" ไม่ถูกติ๊กไว้ เมื่อติ๊ก การนำออกจะทำเป็น operation และแสดงความคืบหน้าบนหน้า เครื่องที่ย้ายเสร็จแล้ว
  จะถูกปฏิเสธพร้อมเหตุผลและอยู่ในรายการต่อ เครื่องอื่นถูกนำออก CLI: `hcimig ctl act remove --ids ... --with-vm --yes`
- **Forget** (เครื่องที่ยังไม่ได้ตั้งค่า): สำหรับ VM ที่อ่านผ่านแพลตฟอร์ม hcimig จะหยุดอ่านด้วย จึงไม่กลับเข้ารายการเอง
  ไม่มีอะไรเปลี่ยนบน VM หากจะย้ายภายหลังให้เลือกอีกครั้งที่ *Add a machine* ส่วนเครื่องที่มี agent อยู่ข้างใน
  จะถูกนำออกจากรายการเท่านั้น (หรือใช้ *Remove agent and forget*)

---

## 8. คืนที่ทำ cutover

### 8.1 หน้าจอแสดงอะไร

*เครื่องทั้งหมด* กรองและจัดกลุ่มตามไซต์ คลัสเตอร์ host ปลายทาง wave และสาเหตุ ถ้ามี SCP เชื่อมต่ออยู่ จะกรองและ
จัดกลุ่มตาม **Pool ของ SCP** และ **Tenant** ได้ด้วย จึงดู นับ และสั่งงานเครื่องของ tenant เดียวพร้อมกันได้ รายงาน
การย้ายและไฟล์ CSV บอก pool, tenant, VM group และสถานะการส่งมอบให้ SCP ของแต่ละเครื่อง

ทุกเครื่องอยู่ใน **กลุ่ม** เดียว:

| กลุ่ม (API) | ชื่อใน console (EN / TH) | ความหมาย |
|---|---|---|
| `problem` | Problems / มีปัญหา | ล้มเหลว (และไม่ได้ลองใหม่เอง), ต้นทางหรือ VM ใหม่ขาดการติดต่อ, หรือส่งมอบ SCP ไม่สำเร็จ |
| `ready` | Ready for cutover / พร้อม Cutover | คัดลอกแล้ว ข้อมูลตรงกัน |
| `to-start` | To start / รอเริ่ม | รอคนสั่ง: ยังไม่สร้าง, ยังไม่คัดลอก, ถูก pause |
| `moving` | Moving on their own / กำลังดำเนินการเอง | ตาของ manager: กำลังคัดลอก, รอคิว, ตั้งเวลา cutover แล้ว, กำลังลองใหม่เอง |
| `done` | Finished / เสร็จแล้ว | อยู่บน HCI แล้ว |

**turn** บอกว่าตาใคร: `you` (console เขียนว่า "needs you" คือรอคุณ), `auto` (ตาของ manager) หรือ `done`
กลุ่ม Problems, Ready และ To start ล้วนเป็น "needs you" ส่วนหัวของหน้า Today นับเครื่องที่แค่ยังไม่ได้เริ่มแยกไว้:
"N machines need you. M more are not started yet." หรือ "Nothing needs you."

**สถานะ** (ค่าใน API → ชื่อใน console):

| สถานะ | ชื่อ (EN / TH) | กลุ่ม |
|---|---|---|
| `create-vm` | VM not created / ยังไม่ได้สร้าง VM | to-start |
| `vm-starting` | VM starting / VM กำลังบูต | moving |
| `waiting-vm` | Waiting for VM / รอ VM | to-start |
| `ready` | Ready to copy / พร้อมคัดลอก | to-start |
| `queued` | Waiting for its turn / รอคิว | moving |
| `scheduled-first` | Scheduled / ตั้งเวลาแล้ว | moving |
| `copying-first` | First copy / คัดลอกครั้งแรก | moving |
| `copying` | Copying / กำลังคัดลอก | moving |
| `synced` | In sync / ข้อมูลตรงกัน | ready (เป็น moving ถ้าตั้งเวลา cutover ไว้) |
| `paused` | Paused / หยุดพักไว้ | to-start |
| `cutting-over` | Cutting over / กำลัง Cutover | moving |
| `failed` | Migration stopped / การย้ายหยุดค้าง | problem (เป็น moving ระหว่างลองใหม่เอง) |
| `src-offline` | Source not reporting / ต้นทางขาดการติดต่อ | problem |
| `rcv-offline` | New VM not reporting / VM ใหม่ขาดการติดต่อ | problem |
| `handover-failed` | Hand-over failed / โอนเข้า tenant ไม่สำเร็จ | problem |
| `done` | On HCI / อยู่บน HCI | done |

### 8.2 สาเหตุ (cause)

เครื่องที่ติดอยู่จะมี **cause** เป็น key ที่คงที่ ใช้กรองได้ (`--cause`) ข้อความคือสิ่งที่หน้า Today และตัวกรอง
แสดง (`causeText` ใน `internal/manager/machines.go`):

| Cause key | ข้อความบนหน้าจอ | สิ่งที่ต้องทำ |
|---|---|---|
| `other-manager:<id>` | "Another manager (<id>) is copying these VMs" | ดูหัวข้อ 10.3 |
| `collector-offline:<name>` | "The collector or Hyper-V host <name> is offline" | เปิด console ของ VM collector ตรวจเครือข่าย เมื่อกลับมาจะทำงานต่อเอง |
| `source-offline:local` | "The source is offline" | ตรวจเครื่องต้นทางหรือ agent |
| `source-offline:<site>` | "The source at <site> is offline" | ตรวจ link ไป site นั้น |
| `receiver-offline:<destination>` | "The new VM on <destination> does not report in" | เปิด console ของ VM ใหม่บน HCI เมนูของ boot image แสดงสถานะเครือข่าย |
| `connection-locked:<connection>` | "The connection <connection> needs its sign-in" | log in connection นั้นใหม่ |
| `vm-claimed:<address>` | "Another machine (<address>) claimed to be its new VM; refused" | ตรวจเครื่องที่ <address>: เครื่องนี้มี enrollment secret และใช้ MAC ของ VM ใหม่ (ดู docs/security.md) งานยังทำต่อกับ VM ที่ผูกไว้ก่อน |
| `destination-blocked:<destination>` | "The destination <destination> cannot create VMs (see its check)" | ดูผลตรวจของปลายทาง (`hcimig ctl check hci-a`) |
| `destination-full:<destination>` | "The destination <destination> has no room now" | เพิ่มพื้นที่หรือ memory บน HCI แล้วจะทำต่อเอง |
| `handover:<tenant>` | "Cut over, not yet in tenant <tenant>" | ดูหัวข้อ 7.6 |
| `handover:admin` | "Cut over, not yet in its SCP group and networks" | ดูหัวข้อ 7.6 |
| `retrying:<step>` | "Failed at <step>; tried again by itself" | ส่วนใหญ่รอได้ จะลองใหม่ที่ 1, 2, 5, 10, 15 นาที |
| `failed:<step>` | "Failed at <step>" | อ่าน trail (หัวข้อ 12) |

สรุปของหน้า Today (`/api/summary`) แสดงทุก cause พร้อมจำนวน และชื่อเครื่องสูงสุดห้าเครื่อง ส่วน
`hcimig ctl machines --group problem` แสดงรายการเครื่องพร้อมคอลัมน์ cause

### 8.3 ก่อนเข้า window

1. ทุกเครื่องใน wave เป็น `ready` (In sync): `hcimig ctl machines --wave w-finance --group ready`
2. ไม่มี `problem` ใน wave: `hcimig ctl machines --wave w-finance --group problem`
3. อ่าน **การประเมิน cutover** ในหน้าต่าง cutover ของแต่ละเครื่อง (หรือ `cutover_forecast` ใน
   `GET /api/jobs/{id}`):
   - "The final copy reads only what changed since the last copy." (VMware change tracking)
   - "If nothing changed since the last copy, nothing is re-read." (VM ที่ปิดอยู่ หรือเครื่องที่บูตจาก boot image)
   - "This source can't track changes, so every disk is compared in full." (ต้นทางนี้ติดตามส่วนที่เปลี่ยนไม่ได้
     จึงเทียบทุกดิสก์ทั้งหมด)
   - "Expected cutover time: about 3 min." หรือ "Expect about 25 min, over 5 minutes. Plan the downtime for
     that." เป้าคือ 5 นาทีตั้งแต่กดจนถึง VM ใหม่เปิด ค่าประเมินมาจากรอบคัดลอกล่าสุดแบบเดียวกัน บวกประมาณ 60
     วินาทีสำหรับการปรับระบบและการสลับดิสก์
   - "No estimate yet. Run one more copy to get one." (ยังประเมินไม่ได้ ให้คัดลอกอีกรอบ)
   - "If the last copy is over 10 minutes old, recent changes go first." (คัดลอกส่วนที่เปลี่ยนก่อนรอบสุดท้าย
     ขณะที่ต้นทางยังทำงาน)
4. ตรวจว่าแต่ละเครื่องจะทำอะไรกับต้นทาง (ค่าเริ่มต้น `keep`) ถ้าเลือก `keep` ต้องเอาต้นทางออกจากเครือข่ายเอง
   ก่อนเปิด VM ใหม่
5. สำหรับ SCP: การตรวจ quota จะรันอีกครั้งตอน cutover ให้รัน dry run (หัวข้อ 5.4) ตั้งแต่วันก่อน
6. ดู **Short cutover** ของแต่ละเครื่อง (`short_cutover` ใน `GET /api/machines`): yes หรือ no พร้อมเหตุผล
   ถ้าเป็น no แปลว่ารอบคัดลอกสุดท้ายของเครื่องนั้นต้องอ่านดิสก์ทั้งหมด ให้วางเวลาหยุดระบบตามขนาดดิสก์
   หรือแก้สาเหตุก่อน (ดูตารางด้านล่าง)

**อะไรทำให้ cutover สั้น แยกตามชนิดต้นทาง** cutover คือรอบคัดลอกสุดท้าย การปรับระบบ guest และการสลับ VM ใหม่
ไปใช้ดิสก์ของตัวเอง ส่วนที่ยาวขึ้นตามขนาดดิสก์ได้มีแค่รอบคัดลอกสุดท้าย และเฉพาะเมื่อต้นทางบอกไม่ได้ว่าเขียนอะไรไป
ตั้งแต่รอบที่แล้ว "ยังไม่พิสูจน์" แปลว่าสร้างและทดสอบกับของจำลองแล้ว แต่ยังไม่เคยรันกับระบบจริงชนิดนั้น

| ต้นทาง | อะไรทำให้ cutover สั้น | อะไรทำให้ไม่สั้น (รอบถัดไปจะเทียบทั้งหมดหนึ่งครั้ง) | พิสูจน์แล้ว |
|---|---|---|---|
| VMware VM ที่ปิดอยู่ | ไม่มีการเขียน: ตรวจ 256 บล็อกต่อดิสก์ | มีคนเปิด VM ระหว่างนั้น | ใช่ (cutover 67 วินาที) |
| VMware VM ที่ทำงานอยู่ | Changed-block tracking (รอบคัดลอกแรกเปิดให้) | ปิด tracking ใน Settings, คนอื่น reset tracking หรือ snapshot, ขยายดิสก์ | ใช่ (แล็บ: ESXi 6.5 ผ่าน vCenter 6.7; VM ที่ทำงานอยู่ 2 เครื่อง เทียบทั้งดิสก์ก่อน cutover ทุกเครื่อง ไม่พบส่วนที่ตกหล่น) |
| Hyper-V VM | Resilient change tracking: เก็บ reference point หลังแต่ละรอบ (ไม่เกินสองจุดต่อ job ลบเมื่อลบหรือย้าย job และแสดงในการตรวจ host) | configuration version ต่ำกว่า 8.0 (ให้อัปเกรด), ปิด checkpoint, คนอื่นลบ reference point, บันทึก reference point บน host หาย, ขยายดิสก์ | ใช่ (แล็บ: host Windows Server 2022 หนึ่งเครื่อง; guest Linux และ guest Windows Server 2022 ที่ทำงานอยู่สองเครื่องซึ่งมีการเขียนต่อเนื่อง เทียบทั้งดิสก์ก่อน cutover ทุกเครื่อง ไม่มีอะไรตกหล่น, 2026-12-10) ดิสก์ที่ Hyper-V ไม่รับ id (พบกับไฟล์ `.vhd`) จะถูกเทียบทั้งดิสก์ |
| Nutanix AHV VM | ค่า "ติดตามการเปลี่ยนแปลงด้วย protection domain" ของเครื่อง (ค่าเริ่มต้นคืออัตโนมัติ: เพิ่ม protection domain ที่มีเฉพาะ VM นี้บน cluster สำหรับ VM ที่ไม่อยู่ใน domain ใด "ใช้ protection domain เดิมของ VM ด้วย" จะเพิ่ม snapshot ในเครื่องของ hcimig ลงใน domain ที่ VM อยู่แล้ว ปิด: ไม่ใช้): Changed regions ระหว่าง snapshot ของ protection domain ที่เก็บจากรอบที่แล้วกับตัวใหม่ (ไม่เกินสองอันต่อ job รอบที่ล้มเหลวหรือลองใหม่จึงยังถาม Prism ได้ ลบหลัง Cutover และเมื่อลบหรือย้าย job) ถ้าปิด หรือ VM อยู่ใน domain อยู่แล้วเมื่อเป็นอัตโนมัติ ทุกการคัดลอกเทียบทั้งดิสก์ | ปิดค่านี้, VM อยู่ใน protection domain อื่น (อัตโนมัติ) หรือใน domain แบบ Metro Availability, synchronous หรือไม่ active, snapshot ที่เก็บไว้ถูกลบหรือหมดอายุ (7 วัน), ขยายดิสก์, Prism ตอบผิดพลาด | ยัง (บน cluster จริง AOS 7.3: ทุก call ของ Prism ทางนี้ และ snapshot สองตัวที่อ่านผ่าน iSCSI โดยตรวจ changed regions กับข้อมูลจริงแล้ว ยังไม่เคยย้ายทั้งเครื่อง และยังไม่ได้ทดสอบกรณี domain เดิม) |
| Agent ใน Linux ที่ทำงานอยู่ (managed) | block trace ของ kernel ตั้งแต่รอบที่แล้ว | agent หรือเครื่อง restart, event ของ trace หาย, kernel ไม่มี trace | ยัง (ทดสอบกับ kernel จริงเท่านั้น) |
| Agent ใน Windows ที่ทำงานอยู่ (managed) | disk I/O event trace (ETW) ตรวจด้วย self-test ตอน agent เริ่ม | self-test ไม่ผ่าน, event หาย, agent หรือเครื่อง restart, ตัวนับการเขียนไม่ตรงกับ trace | รันบนแล็บกับ Windows Server 2022 (ย้าย 2 ครั้งขณะมีการเขียนหนัก ไม่พบส่วนที่ตกหล่น) และ Windows 7 SP1 หนึ่งครั้ง; ยังไม่ได้รันกับ Windows รุ่นอื่น จึงยังเทียบทั้งดิสก์ก่อน cutover |
| เครื่องที่บูตจาก hcimig image | ตัวนับการเขียนของ kernel ไม่ขยับ: ตรวจ 256 บล็อกต่อดิสก์ | มีการเขียนลงดิสก์ระหว่างนั้น | ใช่ (แล็บ: เครื่อง CentOS 3.9, 4.8 และ 5.4; การเทียบทั้งดิสก์หลังรอบที่ "ไม่เปลี่ยน" ทุกครั้งไม่พบส่วนต่าง) |

เมื่อรอบคัดลอกใช้ tracking ไม่ได้ log ของรอบนั้นจะบอกเหตุผล (step `source.changed-areas`) และ Short cutover
ของเครื่องจะเป็น "no" จนกว่าจะมีรอบที่ใช้ได้อีกครั้ง

**บันทึกที่ยังไม่พิสูจน์จะถูกตรวจ** บันทึกการเปลี่ยนแปลงที่บอกไม่ครบ แปลว่ามีบล็อกที่ไม่เคยถูกคัดลอก
VM ใหม่จะบูตได้แต่ข้อมูลต่างจากต้นทางโดยไม่มีใครรู้ ต้นทางแต่ละชนิดจึงมีโหมด (`change_record` ใน
`POST /api/options` และตั้งรายเครื่องได้ด้วย action `change-record`):

- **Checked** (ค่าเริ่มต้นของทุกบันทึกที่ตารางข้างบนเขียนว่า "ยัง") รอบคัดลอกใช้บันทึก และเทียบบล็อกสุ่มนอกส่วนที่บันทึกบอกด้วย
  สุ่มตำแหน่งใหม่ทุกรอบ (ประมาณ 0.1 % ของดิสก์ อ่านไม่เกินราวหนึ่งนาที) ก่อน Cutover hcimig จะเทียบทั้งดิสก์ก่อน
  ระหว่างนั้นเครื่องยังทำงาน หน้าต่าง Cutover จะบอกว่า "บันทึกการเปลี่ยนแปลงของต้นทางนี้ยังไม่ได้พิสูจน์บนระบบจริง:
  hcimig เทียบทั้งดิสก์ก่อน ประมาณ 20 นาที เครื่องยังทำงาน จากนั้นตัว Cutover ใช้เวลาประมาณ 3 นาที"
  ถ้าตั้งเวลา Cutover ไว้ หรือใช้ "วางแผน Cutover ทั้งหมด" ของ wave การเทียบนี้จะเริ่มเองให้เสร็จก่อนเวลาที่ตั้งไว้
  15 นาที เครื่องบน host เดียวกันจะเทียบทีละเครื่อง และแผนจะแสดงเครื่องที่เทียบไม่ทันเวลา หลังเทียบเสร็จ
  รอบสุดท้ายพึ่งบันทึกเฉพาะช่วงไม่กี่นาทีหลังจากนั้น
- **Trusted** (ค่าเริ่มต้นของบันทึกที่พิสูจน์แล้ว) ใช้บันทึก และตรวจเฉพาะบล็อกตรวจที่กำหนดไว้
- **Off** ทุกรอบเทียบทั้งหมด เหมือนต้นทางไม่มีบันทึก

ถ้าบล็อกที่สุ่มหรือการเทียบทั้งดิสก์เจอความต่างที่บันทึกไม่ได้บอก รอบนั้นจะซ่อมให้ และจะไม่เชื่อบันทึกของเครื่องนั้นอีกเลย
ทุกรอบหลังจากนั้นเทียบทั้งหมด หน้าเครื่องและหน้า Today จะบอกว่าบันทึกการเปลี่ยนแปลงของ ... ตกหล่น N บล็อก
ซ่อมแล้ว และปิด Cutover แบบสั้นของเครื่องนี้ ถ้าเจอในการเทียบก่อน Cutover จะไม่เริ่ม Cutover
ให้กด Cutover อีกครั้งเพื่อไปต่อด้วยรอบสุดท้ายที่เทียบทั้งหมด ชุดข้อมูลวินิจฉัยเก็บทุกกรณีไว้ใน `records.json`
(ชนิด รุ่นของแพลตฟอร์ม ตำแหน่ง และสิ่งที่บันทึกบอก) และ `/api/summary` นับแยกตามชนิด
กรุณาส่งชุดข้อมูลนี้มา เพราะเป็นวิธีพิสูจน์หรือแก้บันทึกนั้น

### 8.4 ระหว่าง window

- cutover ที่ตั้งเวลาไว้จะเริ่มเอง (หัวข้อ 6) ถ้าจะเริ่มเอง: `hcimig ctl cutover <job> --yes` หรือทั้ง wave
  `POST /api/waves/w-finance/plan-cutover`
- เฝ้ากลุ่ม **Problems** แต่ละปัญหาบอก cause และ action ที่ใช้แก้
- `hcimig ctl wait <job> --state done` จะกลับมาหลังการส่งมอบ SCP จบแล้วเท่านั้น
- **ยืนยันไม่ได้ว่าต้นทางปิดแล้ว** เมื่อเลือก "ปิดเครื่องต้นทาง" หรือ "ตัดออกจากเครือข่าย" VM ใหม่จะเปิดก็ต่อเมื่อรู้ว่าต้นทางปิดแล้ว
  ถ้าแพลตฟอร์มของต้นทางบอกว่าคำสั่งล้มเหลว ไม่ตอบภายใน 90 วินาที หรือ agent ที่ถูกสั่งให้ตัดเครือข่ายไม่ตอบเลย cutover จะหยุดที่ขั้นสุดท้าย:
  คัดลอกครบแล้ว VM ใหม่บูตจากดิสก์ของตัวเอง และ**ยังไม่ถูกเปิด** เครื่องจะอยู่ในกลุ่ม Problems และหน้าของเครื่องบอกเหตุผล ทางไปต่อมีสามทาง:
  - ไม่ต้องทำอะไร: VM ใหม่จะเปิดเองเมื่อแพลตฟอร์มรายงานว่าต้นทางปิดแล้ว (guest ที่ใช้เวลาปิดนาน)
  - **สั่งต้นทางอีกครั้ง** (`POST /api/jobs/<id>/source-off`) สำหรับต้นทางที่อ่านผ่านแพลตฟอร์ม: สั่งซ้ำ รอคำตอบ แล้วเปิด VM ใหม่
  - ตรวจเครื่องต้นทางเอง ปิดเครื่องหรือถอดเครือข่ายด้วยมือ แล้วกด **เปิด VM ใหม่** (`POST /api/jobs/<id>/boot`)
    บันทึกจะระบุว่าคนเป็นผู้เลือกเปิด
  ก่อนวันที่ 2026-12-04 VM ใหม่ถูกเปิดอยู่ดี และมีเพียงบันทึกที่บอก

### 8.5 Verify: การคัดลอกที่เทียบทุกบล็อก

ปกติ receiver เชื่อบันทึกของตัวเองว่าดิสก์ของ VM ใหม่มีอะไร **verify** จะเริ่มการคัดลอกที่อ่านดิสก์ของ VM ใหม่
ทั้งหมดอีกครั้งแล้วเทียบทุกบล็อกกับต้นทาง (อ่านทั้งสองฝั่งเต็มๆ ใช้เวลาพอๆ กับการคัดลอกครั้งแรก) ใช้กับเครื่องสำคัญ
ก่อน cutover หรือเมื่อสงสัยการคัดลอก

```sh
hcimig ctl verify <job>
hcimig ctl act verify --wave w-finance --group ready --yes
```

ใช้ระหว่างหรือหลัง cutover ไม่ได้ ("the cutover has started or is over") manager จะทำแบบนี้เองด้วยหลังการ
คัดลอกที่จับได้ว่ารายงานส่วนที่เปลี่ยนของต้นทางผิด log จะเขียนว่า
"the next copy also re-reads the new VM's disks and compares every block with the source"

**พื้นที่ว่างของต้นทาง Windows** agent ถาม shadow copy ของแต่ละ volume NTFS ว่า cluster ไหนว่าง แล้วไม่อ่านส่วนนั้น
VM ใหม่จะได้ศูนย์ตรงนั้น การคัดลอก verify และ cutover จึงใช้เวลาตามปริมาณข้อมูล ไม่ใช่ตามขนาดดิสก์ ขั้นตอนของต้นทาง
บอกทีละ volume เช่น "C: NTFS 39.7 GiB, 8.2 GiB in use; 31.5 GiB of free space is not read" volume ReFS และ FAT,
volume ที่สร้าง shadow copy ไม่ได้ และทุกอย่างนอก volume (ตารางพาร์ทิชัน, พาร์ทิชัน EFI) ยังอ่านทั้งหมด และบรรทัดนั้นจะบอก
เหตุผล verify เทียบพื้นที่ว่างเป็นศูนย์ พื้นที่ที่เพิ่งว่างหลังการคัดลอกครั้งก่อน (ไฟล์ที่ถูกลบ) จึงถูกเขียนเป็นศูนย์บน VM ใหม่
และไม่นับว่าบันทึกส่วนที่เขียนของต้นทางผิด

**ไฟล์ page file และไฟล์ hibernation** VSS ไม่เก็บเนื้อหาของ page file (`pagefile.sys`, `swapfile.sys` และไฟล์อื่นที่
registry ระบุ) และ `hiberfil.sys` ไว้ อ่านผ่าน shadow copy แต่ละครั้งจึงได้ค่าต่างกันโดยไม่มีการเขียนที่ถูกบันทึก ซึ่งเดิมทำให้
cutover ทุกครั้งต้องเทียบทั้งดิสก์ ตอนนี้ cluster ของไฟล์เหล่านี้ถูกถือเหมือนพื้นที่ว่าง คือไม่อ่าน และเป็นศูนย์บน VM ใหม่ ตัวไฟล์ยังอยู่
Windows ตั้ง page file ใหม่ตอนเปิดเครื่อง และไฟล์ hibernation ที่เป็นศูนย์หมายถึงการเปิดเครื่องตามปกติ สิ่งเดียวที่หายไปคือ crash dump
ที่จอฟ้า (blue screen) ทิ้งไว้ใน page file และ Windows ยังไม่ได้บันทึกเป็น `MEMORY.DMP` ถ้ามี ให้เก็บ dump นั้นก่อน cutover
ขั้นตอนของต้นทางบอกทีละ volume เช่น "C: page file and hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys
1.4 GiB)" ไฟล์ที่หาตำแหน่งไม่ได้จะถูกอ่านเหมือนเดิม และบรรทัดนั้นจะบอกเหตุผล

### 8.6 ทำให้คืนนั้นเงียบ

การคัดลอกของ wave อื่นยังรันตามรอบเวลา ถ้าจะหยุดไว้ก่อน:

```sh
hcimig ctl act pause --wave w-payroll --yes      # การคัดลอกที่กำลังรันจะหยุด และไม่มีอะไรเริ่มเอง
hcimig ctl act resume --wave w-payroll --yes
```

pause หยุดการคัดลอกที่กำลังรันหรือรอคิว และหยุดทุกอย่างที่จะเริ่มเอง (รอบเวลา, การสร้าง VM, การลองใหม่,
cutover ที่ตั้งเวลาไว้) จนกว่าจะ resume pause ไม่แตะ cutover ที่เริ่มไปแล้ว

### 8.7 สั่งงานหลายเครื่องอย่างปลอดภัย

`hcimig ctl act` แบบใช้ตัวกรอง จะนับจำนวนเครื่องที่ตรงก่อน แล้วส่งจำนวนนั้นไปเป็น `expect` ถ้าจำนวนเปลี่ยน
ระหว่างนั้น manager ตอบ `409` และไม่ทำอะไร ให้รันใหม่แล้วดูจำนวนใหม่ คำตอบจะบอกว่าทำกับเครื่องไหนแล้ว และ
เครื่องไหนถูกปฏิเสธพร้อมเหตุผล CLI จะจบด้วย exit code 5 ถ้ามีเครื่องถูกปฏิเสธ

### 8.8 ย้อนกลับหลัง Cutover

hcimig คัดลอกทางเดียวและไม่ย้อนกลับให้: การย้อนกลับเป็นการเปลี่ยนเครื่อง production จึงต้องให้คนทำ หน้าของเครื่องที่เสร็จแล้ว
มีขั้นตอนอยู่ใต้ **Going back to the source** ตามสิ่งที่ Cutover ครั้งนั้นทำไว้ เรียงตามลำดับ:

1. **ปิด VM ใหม่ก่อน** (บน HCI ของมัน หรือใน SCP ภายใน tenant ของมัน) เครื่องต้นทางและ VM ใหม่ใช้ที่อยู่เดียวกัน
   ห้ามอยู่บนเครือข่ายพร้อมกัน
2. **นำเครื่องต้นทางกลับมา** ตามสิ่งที่ Cutover ทำกับมัน (หน้าของเครื่องและ migration report บอกว่าเป็นแบบใด):

   | Cutover... | วิธีย้อน |
   |---|---|
   | ปล่อยให้เครื่องต้นทางทำงานและอยู่บนเครือข่าย (ค่าเริ่มต้น) | ไม่มีอะไรถูกเปลี่ยนบนเครื่อง: ตรวจว่าแอปพลิเคชันตอบสนอง และไม่มีเครื่องอื่นใช้ที่อยู่ของมัน |
   | ปิดเครื่องต้นทาง | เปิดเครื่องอีกครั้งบนแพลตฟอร์มของมัน |
   | ตัด VM ของ VMware ออกจากเครือข่าย | ใน vSphere ติ๊ก "Connected" และ "Connect at power on" อีกครั้งที่การ์ดแต่ละใบ |
   | ตัด VM ของ Hyper-V ออกจากเครือข่าย | ต่อ adapter แต่ละตัวเข้ากับ switch ที่ระบุใน Notes ของ VM (hcimig บันทึก switch และ VLAN เดิมไว้ที่นั่น) |
   | ตัดเครื่อง Windows ที่มี agent ออกจากเครือข่าย | ที่ console ของเครื่อง: `Enable-NetAdapter -Name *` |
   | ตัดเครื่อง Linux ที่มี agent ออกจากเครือข่าย | ที่ console ของเครื่อง: `nmcli networking on` หากไม่มี NetworkManager ให้ restart เครื่อง |

   ทุกการเปลี่ยนแปลงที่ hcimig ทำกับเครื่องต้นทาง พร้อมวิธีย้อน อยู่ใน docs/changes.th.md
3. **ข้อมูลที่เขียนลง VM ใหม่หลัง Cutover มีอยู่ที่นั่นเท่านั้น** การย้ายข้อมูลนั้นกลับเป็นงานของทีมแอปพลิเคชัน
   ตัดสินใจให้เร็ว ก่อนที่จะมีข้อมูลเขียนลงไปมาก
4. **ใน hcimig เครื่องยังคงสถานะเสร็จแล้ว** เป็นบันทึกของสิ่งที่ทำไป ไม่มีอะไรต้องย้อนที่นั่น หากจะย้ายอีกครั้งภายหลัง
   ให้ลบเครื่องออก (เลือกได้ว่าจะลบ VM ใหม่หรือไม่ ดูหัวข้อ 7.8) แล้วเพิ่มใหม่: การคัดลอกครั้งแรกจะทำเต็มอีกครั้ง
   หาก agent ถูกลบตอน Cutover ให้ติดตั้ง agent ใหม่ก่อน

### 8.9 ทดสอบเปิดเครื่อง: ดูเครื่องที่ย้ายแล้ว โดยไม่แตะต้นทาง

Cutover ทำให้ธุรกิจหยุดไม่กี่นาที เพราะการคัดลอกรอบสุดท้ายต้องให้ต้นทางนิ่ง ถ้าต้องการแค่ **ดู** เครื่องบนแพลตฟอร์มใหม่ก่อน
ให้ใช้ **ทดสอบเปิดเครื่อง** ในหน้าของเครื่อง (`hcimig ctl test-start <job>`) hcimig ไม่สั่งอะไรต้นทางเลย: ไม่มีการคัดลอกรอบสุดท้าย
ไม่มีการพักการเขียน ไม่มีคำสั่งใดไปที่ต้นทาง

สิ่งที่เกิดขึ้น (ขั้นตอน `test.*` ในบันทึกของเครื่อง):

1. แพลตฟอร์มทำสำเนาของ VM ใหม่ตามสภาพหลังการคัดลอกครั้งล่าสุด ชื่อ `<VM ใหม่>-test` ตัว VM ใหม่ไม่ถูกเปลี่ยน
   และไม่มีการคัดลอกระหว่างที่แพลตฟอร์มทำสำเนา
2. VM ทดสอบเริ่มจาก boot image รายงานตัว แล้วได้รับคำสั่งเดียว: ปรับระบบบนดิสก์ของตัวเองเหมือนที่ Cutover ทำ
   VM ทดสอบไม่รับการคัดลอก และเป็น VM ใหม่ของงานใดไม่ได้
3. hcimig สลับให้บูตจากดิสก์ของตัวเอง **โดยถอดการเชื่อมต่อ network card ทุกใบ** อ่านกลับเพื่อยืนยัน แล้วจึงเปิดเครื่อง
   ถ้าแพลตฟอร์มยังปล่อยให้การ์ดเชื่อมต่ออยู่ VM ทดสอบจะไม่ถูกเปิด
4. คุณดูเครื่องได้จาก console ของแพลตฟอร์ม หน้าของเครื่องแสดง VM ทดสอบ สถานะ และข้อมูลมาจากการคัดลอกครั้งใด
5. **จบการทดสอบ** (`hcimig ctl test-end <job>`) ปิดเครื่องและลบ VM ทดสอบ Sangfor HCI เก็บไว้ใน Recycle Bin จนกว่าจะล้าง

ระหว่างนั้นการย้ายเดินต่อ: งานอยู่ในสถานะเดิม การคัดลอกทำต่อได้ และ Cutover ได้แม้ยังมี VM ทดสอบ
เครื่องที่มี VM ทดสอบจะลบออกจาก hcimig ไม่ได้จนกว่าจะจบการทดสอบ

สิ่งที่ VM ทดสอบไม่ใช่:

- มีข้อมูลถึงการคัดลอกครั้งล่าสุด ไม่รวมสิ่งที่ต้นทางเขียนหลังจากนั้น
- มี MAC address ของตัวเอง และ Windows ในนั้นไม่ได้รับ IP แบบ fixed ของต้นทางคืน ส่วน Linux ยังใช้ไฟล์ network ของตัวเอง
  IP แบบ fixed ในไฟล์จึงเป็นของต้นทาง: ต่อ VM ทดสอบเฉพาะกับ network ที่ต้นทางไม่ได้อยู่ hcimig ไม่ต่อให้เอง
- ใช้พื้นที่ datastore เท่าดิสก์ของเครื่องจนกว่าจะจบการทดสอบ
- Guest tools ถูกตั้งเวลาติดตั้งเหมือนตอน Cutover แต่ VM ทดสอบไม่รายงานผลกลับ manager

ใช้ได้กับ: Sangfor HCI ที่ hcimig sign in อยู่ (รันบน lab กับ HCI 6.12.0) ยังไม่รองรับผ่าน SCP อย่างเดียว และไม่รองรับ VM
ที่สร้างด้วยมือ: กรณีนั้นให้ clone VM ใหม่บนแพลตฟอร์มเองขณะไม่มีการคัดลอก โดย clone นั้นมีระบบที่คัดลอกมาก่อนการปรับ

---

## 9. อัปเกรด manager และ collector

### 9.1 ลำดับ

1. ทำ backup (หัวข้อ 10.1) แล้วคัดลอกออกไปเก็บนอก manager
2. เลือกช่วงที่เงียบ: ไม่มี cutover กำลังรัน และไม่มี cutover ที่ตั้งเวลาไว้ใน 30 นาทีข้างหน้า
3. อัปเกรด manager ถ้ามี data disk state, รหัสผ่านที่เก็บไว้ และ connection ของ SCP จะยังอยู่
   (เห็นจากการอัปเกรดทุกครั้งใน lab) เก็บ image เดิมไว้เผื่อต้องย้อนกลับ
4. หลังเปิดขึ้นมา: log in ใหม่ (restart แล้วทุก session หมด) ถ้า manager ไม่ได้เก็บรหัสผ่านไว้ ต้อง log in ทุก
   connection ใหม่ ระหว่างนั้นเครื่องจะแสดง "The connection <name> needs its sign-in"
5. collector อัปเดตตัวเอง (9.2)
6. VM ใหม่ที่ยังรัน boot image รุ่นเก่า: ดู 9.3

ครั้งแรกที่เปิด release ที่เก็บ state แบบ job ละไฟล์ manager จะแปลง `state.json` เดิมครั้งเดียว (ที่ 20,000 เครื่อง
ช้ากว่าการเปิดปกติราว 10 วินาที) และเก็บไฟล์เดิมไว้เป็น `state.json.before-split` จนถึงการเปิดครั้งถัดไป หลังจากนั้น
จะถอยกลับไปใช้ release เก่าไม่ได้: release เก่าจะเจอประโยคนี้ใน `state.json` แล้วหยุด แทนที่จะเปิดขึ้นมาแบบไม่มี job
เลย "This data directory was written by hcimig with one file per job (state/index.json, state/jobs,
state/nodes). This release cannot read it: start the release that wrote it, or a newer one. Nothing here
was changed." ถ้าจำเป็นต้องถอยกลับจริง ๆ ให้ restore backup ที่ทำไว้ก่อนอัปเกรด

ถ้าตอนเปิด manager อ่านไฟล์ของ job ไหนไม่ได้ (ดิสก์มีปัญหา) manager จะเปิดต่อพร้อม job อื่นทั้งหมด และบอกชื่อ job
นั้นใน log ("job <name> (<id>) could not be read from state/jobs/<id>.json: ... The manager started without
it; the other jobs are as they were.") และในช่อง `unreadable` ของ `GET /api/manager` ไฟล์เดิมเก็บไว้เป็น
`<id>.json.unreadable-<time>` ให้ restore จาก backup หรือเพิ่มเครื่องนั้นใหม่

สิ่งที่หายไปเมื่อ restart: batch ที่กำลังรัน (ส่ง batch เดิมอีกครั้ง จะเพิ่มเฉพาะที่ยังขาด), operation ที่สั่งหลาย
เครื่อง (audit ยังเก็บผลของแต่ละเครื่อง) และ session ทั้งหมด ส่วนการส่งมอบ SCP ที่กำลังรันตอน restart จะถูก
ตั้งเป็นล้มเหลว ให้สั่ง Hand over again

### 9.2 Collector: อะไรรออะไร

collector ที่รายงานรุ่นเก่ากว่าจะแสดง *Update available* ถ้าไม่มีการคัดลอกผ่าน collector นั้นอยู่ manager จะ
อัปเดตให้เอง (ปิดได้ที่ *Settings → Other sites → Automatic updates*) การอัปเดตเก็บชื่อ, host, datastore,
เครือข่าย, address และรายการ VM ไว้เหมือนเดิม

- **การคัดลอกรอการอัปเดต** ที่กำลังทำอยู่: "waits: the collector col-north of vc-north is being updated (step
  upload); the copy starts after it, at the latest at 23:10 on the old collector" ถ้ารอครบ 10 นาที จะเริ่มบน
  collector ตัวเก่าและเลื่อนการอัปเดตออกไป
- **cutover ไม่รอการอัปเดตที่ยังไม่ได้แตะ VM ของ collector** การอัปเดตจะถูกเลื่อน ("the update of collector
  col-north is put off: a cutover goes first")
- ถ้าการอัปเดตลบ VM collector ตัวเก่าไปแล้ว cutover ที่สั่งจะกลายเป็น cutover ที่ตั้งเวลาเป็นตอนนี้:
  "the cutover waits: ...; it starts by itself as soon as the collector is back"
- **การอัปเดตไม่แตะ VM ของ collector** ระหว่างที่มีการคัดลอกของ reader ของมัน มี cutover กำลังรัน หรือมี
  cutover ตั้งเวลาไว้ใน 30 นาทีข้างหน้า จะเลื่อนออกไป และลองใหม่อย่างเร็วที่สุดอีก 15 นาที
- การอัปเดตหรือการลบ collector ที่คนสั่งเอง (`hcimig ctl collector update vc-north`, `collector remove vc-north
  --yes`) จะถูกปฏิเสธถ้ามีการคัดลอกวิ่งผ่าน collector นั้นอยู่ มี cutover กำลังรัน หรือมี cutover ตั้งเวลาไว้ใน 30 นาที:
  "2 copies run through this collector (fin-web01, fin-db02): it is updated when they end; say --force to
  interrupt them now" หรือ "not now: the cutover of fin-db01 is planned for 23:00, and a cutover goes first;
  say --wait to have it updated after that"
  - `--wait` (แนะนำ): manager จะทำให้เองเมื่อการคัดลอกเหล่านั้นจบ ระหว่างรอ การคัดลอกใหม่ที่ผ่าน collector นี้จะรอ
    ไม่เกิน 10 นาที ส่วน cutover ไม่ต้องรอ
  - `--force`: ทำเลยแม้มีการคัดลอกอยู่ (การคัดลอกจะหยุดแล้วทำต่อเองเมื่อ collector กลับมา) แต่จะไม่ทำทับ cutover
- การอัปเดตต้องใช้รหัสผ่าน vSphere หลัง manager restart จะรอจนมีคน log in connection นั้นใหม่

### 9.3 VM ใหม่ที่สร้างก่อนอัปเดต

VM ใหม่ยังรัน boot image ตัวที่บูตมา และขั้นตอนสุดท้ายของ cutover (การปรับระบบ) เป็นส่วนหนึ่งของ image นั้น
หน้าของเครื่องจะบอกว่ารันรุ่นไหน และมีปุ่ม **Restart from the current image** VM ที่ยังไม่เคยเริ่มคัดลอกจะถูก
restart ให้เองโดยไม่ถาม VM ที่มีการคัดลอกแล้วจะ restart เมื่อสั่งเท่านั้น การคัดลอกครั้งถัดไปจะเทียบดิสก์เต็มๆ
หนึ่งรอบ (ไม่มีอะไรถูกคัดลอกซ้ำ)

### 9.4 คำสั่งติดตั้ง, คีย์ของ VM ใหม่ และ agent แบบ service (round 11)

ไม่มีอะไรต้องทำตอนอัปเดต สิ่งที่เปลี่ยน:

- **คำสั่งติดตั้งมีวันหมดอายุ** *Add a machine* ให้คำสั่งที่ใช้ได้ 24 ชั่วโมง (หรือ 7 / 30 วัน จากตัวเลือก
  *Valid for* สำหรับการติดตั้งหลายเครื่อง) ถ้าขึ้นว่าหมดอายุให้คัดลอกใหม่ คำสั่งเดียวใช้ได้กับกี่เครื่องก็ได้
  คำสั่งของบัญชีที่มีชื่อจะเพิ่มเครื่องเข้าในขอบเขตของบัญชีนั้นเท่านั้น admin ดูและยกเลิกรหัสได้ใน *Settings*
- **คำสั่งที่คัดลอกไว้ก่อนอัปเดต** ใช้ได้อีก 7 วัน หน้า console แจ้งวันที่ เครื่องที่เพิ่มไว้แล้วไม่ได้รับผลกระทบ
- คำสั่งที่หมดอายุจะแสดงบนเครื่องว่า "คำสั่งติดตั้งนี้หมดอายุแล้ว คัดลอกคำสั่งใหม่จากคอนโซล (Add a machine)
  ที่ https://… แล้วรันอีกครั้ง"
- **agent ติดตั้งค้างไว้เป็น service** เมื่อรันด้วย root (`sudo`) หรือ PowerShell แบบ Administrator คำสั่งจะ
  ลงทะเบียนเครื่องแล้วทิ้ง service ไว้ที่เริ่มเองตอนบูตและเริ่มใหม่เมื่อล้ม: Linux คือ `hcimig-agent.service`
  (หรือบรรทัดใน `/etc/rc.local` ถ้าไม่มี systemd), Windows คือ startup task `hcimig-agent` ที่รันเป็น SYSTEM
  ตัวตนของเครื่องอยู่ใน `/var/lib/hcimig/node.json` หรือ `%ProgramData%\hcimig\node.json` อ่านได้เฉพาะ
  root / SYSTEM และ Administrators และไม่มีการเขียนรหัสติดตั้งลงดิสก์ `--foreground` รันใน terminal อย่างเดียวแบบเดิม
- **การถอนออก**: `hcimig agent --uninstall` บนเครื่องนั้น (หรือการถอนหลัง cutover) ลบ service, ไฟล์ตัวตน
  และตัวโปรแกรม สำเนาบน VM ใหม่ก็ถูกลบด้วย
- **host agent ของ Hyper-V เป็น service แล้วเช่นกัน (2026-12-07)** รันใน lab แล้วบน host เดียว
  (Windows Server 2022) คำสั่งใน *Add a machine → Hyper-V VM* เมื่อรันใน PowerShell แบบ Administrator
  จะลงทะเบียน host วางโปรแกรมไว้ที่ `%ProgramFiles%\hcimig\hcimig.exe` เก็บ id และ secret ของ host ไว้ใน
  `%ProgramData%\hcimig\hyperv-host.json` (อ่านได้เฉพาะ SYSTEM และ Administrators ไม่มีการเขียน join code ลงดิสก์)
  สร้าง startup task `hcimig-hyperv-host` (SYSTEM เริ่มตอน Windows เริ่มและทุกหนึ่งนาที ครั้งละตัวเดียว
  เหมือนของ agent) เริ่ม task รอจน manager เห็น แล้วจบ หลังจากนั้นปิดหน้าต่างได้ และ sign out ก็ไม่ทำให้หยุด
  การรีสตาร์ต host จะหยุดการคัดลอกที่กำลังทำอยู่ตอนนั้น หลังรีสตาร์ต service เริ่มเอง ลงทะเบียนใหม่ด้วยตัวตนเดิม
  และ manager ส่ง VM ให้ใหม่เหมือนกับ collector (ไม่ต้องรันคำสั่งจาก console ซ้ำ) log ของ service และของตัวอ่าน
  อยู่ในโฟลเดอร์ cache ของบัญชี system (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`)
  service ไม่เก็บรหัสลงทะเบียน ตัวอ่านแต่ละตัวขอรหัสใช้ครั้งเดียวจาก manager เอง `--foreground` รัน host agent
  ในหน้าต่างแบบเดิมและไม่ติดตั้งอะไร ถ้า PowerShell ไม่ได้รันแบบ Administrator ก็เป็นแบบนั้นเช่นกัน และจะแจ้งไว้
- **รันคำสั่ง Hyper-V ซ้ำ** บน host ที่ติดตั้ง service ไว้แล้ว (เพื่ออัปเดตหรือซ่อม) host จะใช้ตัวตนเดิม service ตัวเก่า
  จะถูกขอให้หยุด ตัวอ่านหยุดก่อนและลบ checkpoint ของการคัดลอกที่กำลังทำ การคัดลอกที่ทำอยู่ตอนนั้นจึงจบและจะถูก
  ลองใหม่ ถ้า hcimig hyperv-host ยังรันอยู่ในหน้าต่าง PowerShell จากครั้งก่อน ให้ปิดหน้าต่างนั้นก่อน
- **การถอน host agent ของ Hyper-V**: กด **Remove** ที่ host ใน console (service หยุดตัวอ่าน ลบ task ไฟล์ตัวตน
  โปรแกรม และ spool คืน reference point แล้วรายงาน) ถ้าไม่มี manager แล้ว ให้รัน
  `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` ใน PowerShell แบบ Administrator บน host
  ถ้า service รันอยู่ จะถูกขอให้ถอนแบบเดียวกันและคำสั่งจะรอ (merge checkpoint อาจใช้เวลา ระหว่างนั้นปิดหน้าต่างได้
  แล้วรันคำสั่งอีกครั้งภายหลังเพื่อดูว่าเหลืออะไร) สิ่งที่ยังเหลือหลังจากนั้น หรือทั้งหมดถ้าไม่มี service รันอยู่
  คำสั่งจะลบเอง ตัวอ่านที่ถูกหยุดแบบบังคับ (Task Manager หรือ Windows หยุดพร้อม service) จะทิ้ง checkpoint
  ของการคัดลอกที่กำลังทำไว้บน VM ชื่อ `hcimig-<job>-...` การคัดลอกครั้งถัดไปของการย้ายเดียวกันจะลบให้
  ถ้าไม่มีครั้งถัดไป ให้ลบใน Hyper-V Manager
- **host agent ของ Hyper-V ไม่อัปเดตตัวเอง** รันคำสั่งจาก console บน host อีกครั้งเพื่ออัปเดต (ตามข้างบน)
- **คีย์ของ VM ใหม่** อยู่เฉพาะใน boot image ที่ manager อัปโหลดไปยังปลายทางเอง ต่ออายุเองทุก 30 วัน
  ปลายทางได้ image ใหม่ตอนสร้าง VM ใหม่ครั้งถัดไป ถ้าต้องการต่ออายุทันที (เช่น มีคนคัดลอก image ออกจาก datastore):
  ใน console ที่ *Settings > This manager > The new VMs' key > Renew now…* (แสดงรุ่นและวันที่ของคีย์ ไม่แสดงตัวคีย์)
  หรือ `hcimig ctl enroll renew` (เติม `now` เพื่ออัปโหลดทุกที่ทันที) VM ใหม่ที่สร้างไว้แล้วยังทำงานต่อได้
- **มีสองเครื่องอ้างว่าเป็น VM ใหม่เดียวกัน**: เครื่องนั้นแสดงปัญหาและหยุดการคัดลอกจนกว่าจะเลือก
  *ใช้เครื่องที่รายงานตัวก่อน* หรือ *สร้าง VM ใหม่อีกครั้ง* (ลบแล้วสร้างใหม่ การคัดลอกเริ่มใหม่)
  ให้เลือกสร้างใหม่ เว้นแต่รู้แน่ว่าอีกเครื่องเป็นความผิดพลาด
- image สำหรับเครื่องต้นทางที่ปิดอยู่ (*Download*) ใช้ได้ 30 วัน หน้าดาวน์โหลดแจ้งวันหมดอายุ
- **agent อัปเดตตัวเอง** เมื่อ manager ถูกอัปเดต: ระหว่างรอบการคัดลอก ไม่ทำระหว่างที่กำลังคัดลอก และเฉพาะเมื่อรันเป็น
  service (*Settings*: `agent_auto_update`) การคัดลอกจะรอได้ไม่เกิน 10 นาที ถ้าคัดลอกบน agent รุ่นเก่า job log จะแจ้ง
  agent ที่รันใน terminal ให้รันคำสั่งติดตั้งอีกครั้งเพื่ออัปเดต
- **สำเนาที่ย้ายแล้ว** ของเครื่องต้นทางจะไม่ขึ้นเป็นต้นทางที่สอง: ตอน cutover จะลบ service ออกจากสำเนา และ agent ที่
  รายงานตัวจาก VM ใหม่ที่ cutover แล้วจะถูกปฏิเสธ ("this is the migrated copy")
  **ถ้าต้องการย้าย VM นั้นต่อ** (ตอนนี้เป็นต้นทางของตัวเองแล้ว): คัดลอกคำสั่งติดตั้งใหม่จากคอนโซล (Add a machine)
  แล้วรันบน VM นั้น คำสั่งที่สร้างหลัง cutover ครั้งนั้นจะได้รับการยอมรับ เพราะไม่มีทางติดมากับดิสก์ ส่วนคำสั่งเก่ากว่า
  หรือไฟล์ของต้นทางเดิมจะไม่ได้รับ หน้า Add a machine จะแสดงคำสั่งใหม่ทุกครั้งที่มี cutover เสร็จไปแล้ว
  (คำสั่งที่แจกไปก่อนหน้ายังใช้กับเครื่องอื่นได้) และการติดตั้งบน VM แบบนี้ด้วยคำสั่งเก่าจะหยุดและบอกเหตุผล ไม่ลองซ้ำไปเรื่อย ๆ การอ่าน VM จาก platform (agentless) หรือการเปิดจาก source boot image ไม่ต้องทำอะไรเพิ่ม

### 9.5 Console กับ manager รุ่นเก่า

console ถาม `GET /api/capabilities` manager รุ่นก่อนที่จะมี call นี้จะตอบ `404` console จะแจ้งครั้งเดียวว่า
manager เก่ากว่า แล้วซ่อนสิ่งที่ไม่มี script ก็ควรทำแบบเดียวกัน: ตรวจ `features` ด้วยการ "contains" ก่อนใช้ API
กลุ่มนั้น

---

## 10. Backup, restore และ manager ตัวที่สอง

### 10.1 Backup

```sh
hcimig ctl backup /secure/place/mgr-2026-12-12.json      # เขียนด้วย mode 600
```

ได้ไฟล์ JSON ไฟล์เดียว มี id ของ manager, job, wave, archive และ log ของ job มี token ของทุก job เสมอ
(ถ้าไม่มี ต้นทางจะต่อกลับไม่ได้) ถ้า manager เก็บรหัสผ่านไว้ ไฟล์จะมีรหัสผ่านของแพลตฟอร์มที่เก็บไว้และ admin
token ด้วย **เก็บไฟล์นี้เหมือนรหัสผ่าน** admin เท่านั้นที่ดาวน์โหลดได้

### 10.2 Restore

```sh
hcimig ctl restore /secure/place/mgr-2026-12-12.json --yes
```

ไฟล์จะถูกตรวจ (รูปแบบ และ state ตรงกับ id ของ manager) แล้วเตรียมไว้ จะมีผล **ตอน manager เปิดครั้งถัดไป**:
ต้อง restart manager ไฟล์ `state.json`, โฟลเดอร์ `state/`, `archive.json` และ log ของ job ตัวเดิมจะถูกเก็บไว้เป็น
`*.before-restore-<time>` ไฟล์ที่ไม่มี admin token จะใช้ token ของ manager ที่ restore ลงไป ข้อความปฏิเสธ:
"this is not an hcimig backup file" (ไม่ใช่ไฟล์ backup), "the backup's state does not belong to its manager
id" (state ไม่ตรงกับ id)

id ของ manager ติดไปกับ backup ดังนั้น manager ที่ restore แล้วคือ manager ตัวเดิมในสายตาของแพลตฟอร์ม
(มันหาและลบ snapshot ของตัวเองได้)

### 10.3 manager หลายตัว และการรับช่วง (take over)

manager ทุกตัวมี id (เลขฐานสิบหก 8 หลัก) และชื่อที่แสดง (`hcimig ctl manager --name "Site East"`) snapshot
มี id ติดอยู่ และ manager ลบเฉพาะของตัวเอง ถ้า VM มี snapshot ของ manager ตัวอื่น การคัดลอกจะหยุด ไม่มีอะไร
ถูกลบ และรายละเอียดเขียนประมาณนี้:

"manager "Site East" (aaaa1111) is copying this VM: VM "web01" has its snapshot
"hcimig-maaaa1111-20261203T081500Z". Nothing was removed. If that manager is gone for good, take this
machine over from it (Take over, or: hcimig ctl takeover <job> aaaa1111)"

cause คือ `other-manager:aaaa1111` ("Another manager (aaaa1111) is copying these VMs")

**ทำเฉพาะเมื่อ manager ตัวนั้นหายไปถาวร** (หรือไม่ได้คัดลอกเครื่องนี้แล้ว):

```sh
hcimig ctl takeover <job> aaaa1111 --yes
```

การคัดลอกครั้งถัดไปของ manager ตัวนี้ จะลบ snapshot ของ manager ตัวนั้น **เฉพาะเครื่องนี้เท่านั้น** admin
เท่านั้นที่สั่งได้ สั่งซ้ำได้ไม่มีผลเสีย

**manager ตัวใหม่แทนตัวที่เสียไป**: restore backup ของตัวที่เสียลงตัวใหม่ จะกลายเป็น manager ตัวเดิม (id
เดียวกัน) จึงไม่ต้อง take over การ take over มีไว้สำหรับเครื่องที่ manager *ตัวอื่น* เคยคัดลอก

---

## 11. บันทึกการตรวจสอบ (audit)

ทุกการเปลี่ยนแปลงผ่าน API คือหนึ่งบรรทัด: ใคร (`actor`: ชื่อบัญชี หรือ `admin` สำหรับบัญชีฉุกเฉิน), ทำอะไร
(`action`), กับอะไร (`target`), จากที่ไหน (`remote`) และ `result` (`""` ถ้าทำสำเร็จ ไม่เช่นนั้นคือเหตุผลที่ถูก
ปฏิเสธ) การ log in และการ log in ไม่สำเร็จก็อยู่ในนี้ (`account.login`, `console.login`) การส่งมอบ SCP ที่
manager ทำเองตอน cutover คือ `scp.handover` พร้อมข้อความของ SCP ถ้าล้มเหลว

ใน console: บันทึกการตรวจสอบอยู่ใน *Settings* ผ่าน API (admin เท่านั้น):

```sh
# op-finance ทำอะไรไปบ้างในคืนนั้น
curl -sk -H "Authorization: Bearer $TOKEN" \
 'https://192.0.2.10:8443/api/audit?actor=op-finance&since=2026-12-12T14:00:00Z&until=2026-12-12T22:00:00Z'
# ทุก action ที่สั่งหลายเครื่อง
curl -sk -H "Authorization: Bearer $TOKEN" 'https://192.0.2.10:8443/api/audit?action_prefix=machines.'
```

ตัวกรองใช้ร่วมกันได้: `actor`, `action`, `action_prefix`, `target`, `since`, `until`, `before` (หน้าถัดไป
ใช้ค่าจาก `next_before`), `limit` (1 ถึง 5000 ค่าเริ่มต้น 200) เรียงจากใหม่ไปเก่า

ชื่อ action ที่จะเห็น: `job.<action>`, `jobs.batch`, `machines.<action>`, `wave.*`, `mappings.set`,
`scp.link`, `account.*`, `archive.run`, `manager.backup`, `manager.restore`, `manager.rename`,
`manager.network.*`, `destination.add` / `.change` / `.remove` / `.check`, `connection.add` / `.signin` /
`.remove`, `settings.change` (พร้อมค่าที่ส่งมาและค่าใหม่), `node.remove` ส่วน path ที่ยังไม่มีชื่อจะเป็น
`api.<method>` พร้อม path การเปลี่ยนแปลงที่ถูกปฏิเสธจะเก็บข้อความตอบกลับไว้

ใน console (*Settings > Housekeeping > Audit record*) กรองบันทึกเดียวกันนี้ได้ตามเรื่อง (เครื่อง, wave, ปลายทาง,
การเชื่อมต่อ, การตั้งค่า, บัญชี ฯลฯ) ตามผู้ทำ ตามช่วงวัน (**ตั้งแต่**, **ถึง**) และ "เฉพาะที่ถูกปฏิเสธ"
รายการของปลายทางหรือการตั้งค่าจะบอกว่าอะไรเปลี่ยน

---

## 12. แก้ปัญหาตามอาการ

เริ่มจากนี้ก่อนเสมอ สำหรับเครื่องที่ล้มเหลว:

```sh
hcimig ctl job <job>                         # state, รายละเอียด, log สั้นๆ
hcimig ctl trail <job>                       # ทุกขั้นตอนจาก manager, ต้นทาง และ VM ใหม่
hcimig ctl bundle <job> -o job.tar.gz        # สำหรับเปิด ticket เริ่มอ่านที่ steps.txt
hcimig ctl bundle -o manager.tar.gz          # ปัญหาที่เกิดก่อนมีเครื่องใดๆ
```

ใน `hcimig ctl trail <job>` ให้หาบรรทัดแรกที่ step ลงท้ายด้วย `:fail` (เช่น `disk.send:fail`) ในรอบล่าสุด
(`p3` ต้นบรรทัดคือรอบที่ 3) step บอกว่ากำลังทำอะไร ข้อความและ `ERROR:` ที่ตามมาบอกว่าผิดพลาดอะไร
ใน `trail.jsonl` event เดียวกันมี `"ph":"fail"` ดู reference.md หัวข้อ "Logs and troubleshooting"

**วิธีอ่าน steps.txt** (ใน bundle): หนึ่งบรรทัดต่อหนึ่งขั้นตอน ต่อรอบ ต่อดิสก์ `PASS` 0 คือก่อนการคัดลอกครั้งแรก
(สร้าง VM, boot image) `WHERE` คือบทบาทและเครื่องที่ทำ (`manager/`, `source/web07`, `receiver/vm-...`)
`START` เป็นเวลาตามนาฬิกาของ manager ใน time zone ที่บอกไว้ในหัวคอลัมน์ `RESULT` คือ `ok`, `FAILED`, `skipped`
หรือ `running/unfinished` (ขั้นตอนไม่จบ: ดูบรรทัดท้ายๆ ของเครื่องนั้นใน trail.txt) ให้อ่านบรรทัด `FAILED`
แรกจากด้านบน ความล้มเหลวที่ตามมามักเป็นผลของบรรทัดนั้น

**เวลาและ time zone**

- ทุกที่บอก zone ของตัวเอง: log สั้นของ job และรายละเอียด ("trying again at 23:15 UTC+07:00") ใช้ zone ใน
  *Settings* (ถ้าไม่ได้ตั้ง ใช้ UTC) `hcimig ctl job` และ `ctl trail` แสดงตาม zone ของเครื่องที่รันคำสั่งและบอกไว้ใน
  บรรทัดแรก console ใช้ zone ของ browser
- นาฬิกาของ manager เป็นตัวอ้างอิง แต่ละเครื่องวัดว่านาฬิกาของตัวเองต่างจาก manager เท่าไรและรายงาน หน้าของเครื่อง
  แสดง *นาฬิกา: ช้ากว่า manager 3 min* เมื่อต่างกันตั้งแต่ 2 วินาที (API: `clock_off_ms` ของ node ค่าบวกคือช้ากว่า)
- trail แสดงทุกบรรทัดตามนาฬิกาของ manager (เวลาของเครื่องเองยังอยู่ใน `t` ใน trail.jsonl) เครื่องที่นาฬิกาคลาด
  ตั้งแต่ 2 นาทีขึ้นไปจะมี `(clock -10m)` ต่อท้ายชื่อ และ manager เตือนครั้งเดียว: "the clock of source "web07" is
  10m0s behind the manager's ..."
- appliance ของ hcimig เอง (boot image ของ VM ใหม่หรือของต้นทางที่ boot จาก image และ collector) ตั้งนาฬิกาตาม
  manager เมื่อติดต่อได้ และตั้งใหม่เมื่อคลาดเกิน 5 วินาที เว้นแต่มี NTP ดูแลอยู่ จะมีบรรทัด "set this appliance's clock
  from the manager's: ... -> ..." บอกไว้ ไม่เขียนนาฬิกา hardware ของ VM ใหม่
- นาฬิกาของต้นทางที่กำลังทำงานเป็นของลูกค้า hcimig รายงานแต่ไม่เปลี่ยน ทำอย่างไร: ตั้งเวลาให้ถูก (NTP) ถ้ามีอะไร
  บนเครื่องนั้นขึ้นกับเวลา การคัดลอก การลองใหม่ รหัส และ certificate ของ manager ไม่ขึ้นกับนาฬิกาของเครื่องใด
  จึงไม่มีอะไรล้มเหลวเพราะเรื่องนี้

---

**สร้าง VM ใหม่ไม่สำเร็จ**

- สิ่งที่เห็น: สถานะ failed ที่ `provision.create` รายละเอียด "the new VM could not be created: HCI task
  "create VM" (VM 4711): failed after 39s: ... What to do: ..." ถ้า HCI เหลือ VM ที่สร้างค้างไว้ จะมีต่อว่า
  "HCI may have kept a half-made VM (id 4711, named "..."): look for it there and delete it before the VM is
  created again"
- สาเหตุ: platform ปฏิเสธ (พื้นที่ไม่พอ, memory ไม่เป็นทวีคูณของ 512 MB, มี VM ชื่อนี้อยู่แล้ว, สิทธิ์, license)
  คำแนะนำหลัง "What to do:" บอกว่าเป็นข้อไหน
- ทำอย่างไร: แก้ที่ platform แล้วกด **ลองสร้าง VM อีกครั้ง** (หรือ *Start* สำหรับหลายเครื่อง; `hcimig ctl provision <job>`)
  หน้าของเครื่องขึ้นหัวว่า "สร้าง VM ใหม่ไม่สำเร็จ" ยังไม่มีอะไรถูกคัดลอกและต้นทางไม่ถูกแตะ ระบบไม่ลองใหม่เอง
  (ถ้า datastore ไม่มีที่ว่าง เครื่องจะรอคิวและถูกตรวจใหม่เอง)
- **VM ที่สร้างค้าง** เมื่อ platform ให้ id แล้วแจ้งว่าล้มเหลว อาจยังเก็บ VM นั้นไว้ hcimig จะไม่สร้าง VM ตัวที่สองข้าง ๆ:
  การสร้างอีกครั้งถูกปฏิเสธจนกว่าจะเคลียร์ ปุ่มบนหน้าคือ **ลบ VM ที่สร้างค้าง…**
  (`hcimig ctl remove-half-made <job> --yes`, action `remove-half-made`) hcimig ดูก่อน: ถ้า platform ไม่มี VM id นั้นแล้ว
  จะไม่ลบอะไร ถ้า VM id นั้นมีชื่ออื่น จะปฏิเสธและไม่ลบ นอกนั้นลบพร้อมดิสก์เปล่า (ใน SCP: ไปที่ recycle bin)
  ถ้าถาม platform ไม่ได้ หน้าจะเสนอ "ลบแล้ว: ล้างบันทึกนี้" สำหรับกรณีที่คุณลบเอง (`--gone`) ซึ่ง hcimig จะไม่ลบอะไร
  การนำเครื่องออก "พร้อม VM ใหม่" จะเคลียร์ VM ที่สร้างค้างแบบเดียวกัน

**VM ใหม่ไม่รายงานตัว**

- สิ่งที่เห็น: cause "The new VM on hci-a was started but has not reported in: open its console on the
  platform" อยู่ในกลุ่ม Problems และใน log ของ job "the new VM "..." was started 6m0s ago from the boot image
  and has not reported in (allowed: 5m0s)"
- สาเหตุ: boot image ติดต่อ manager ไม่ได้: ไม่มีการ์ดเครือข่ายในเครือข่ายที่ถูก, ไม่ได้ address (DHCP), firewall
  หรือ VM ไม่ได้ boot จาก image เวลาที่ยอมให้คือสองเท่าของเวลานานที่สุดที่ VM ใหม่เคยใช้บน manager นี้ อย่างน้อย 5 นาที
- ทำอย่างไร: เปิดหน้าจอ console ของ VM บน HCI หน้าจอของ boot image บอกว่าขาดอะไร
- **จอดำมีแค่ cursor** บน VM ที่เป็น **UEFI และมี core เดียว**: boot image เปิดไม่ขึ้นบน VM แบบนี้บน HCI
  เมื่อ display adapter เป็น **Cirrus** (firmware UEFI ของ HCI จะไม่เหลือหน่วยความจำต่ำกว่า 1 MB ให้ kernel
  และ kernel หยุดก่อนที่จอจะแสดงผล) ตั้งแต่ 2026-12-06 hcimig สร้าง VM แบบ UEFI ด้วย Standard VGA
  (และกันไว้อีกชั้นด้วย 2 core ระหว่างที่ boot image ทำงาน แล้วคืนเป็น 1 core ให้ระบบตอน cutover)
  สำหรับ VM ที่สร้างก่อนหน้านั้น ให้กด **เริ่มจาก boot image อีกครั้ง**: VM จะได้ Standard VGA และ 2 core
  สำหรับการคัดลอก ส่วน VM ที่สร้างเอง: เลือก Standard VGA เป็น display adapter (หรือตั้งเป็น 2 core ตอนคัดลอก)
- **ระบบ UEFI ที่ย้ายมาแล้วค้างอยู่ที่ boot loader** (Debian 12 และระบบอื่นที่ใช้ GRUB 2.06:
  `error: cannot allocate real mode pages` แล้วค้างที่เมนู boot): สาเหตุเดียวกัน คือ VM แบบ UEFI ที่ใช้
  display adapter แบบ Cirrus ให้ปิด VM ตั้ง display adapter เป็น Standard VGA บน HCI
  (หรือบน SCP: การตั้งค่าของ VM หัวข้อ graphics card) แล้วเปิดใหม่ hcimig ตั้งค่านี้เองตอน cutover
  บน HCI ตั้งแต่ 2026-12-06 และผ่าน SCP ตั้งแต่ 2026-12-07
  VM ที่คุณสร้างเองจะคงค่าที่คุณเลือก: คำแนะนำสำหรับ VM นั้นระบุ Standard VGA ไว้
- ถ้า VM ไม่ได้รัน boot image เลย (เริ่มจาก image ไม่ได้: "VM created but could not be booted from the hcimig
  ISO" หรือถูก restart ไปเป็นอย่างอื่น) ให้กด **เริ่มจาก boot image อีกครั้ง** บนหน้าของเครื่อง hcimig จะแนบ
  boot image ปัจจุบันแล้ว restart VM เครื่องจะกลับไปรอ VM และรับ VM เองเมื่อมันรายงานตัว ปุ่มนี้มีสำหรับ VM
  ที่ไม่เคยรายงานตัว VM ที่เงียบนานหลังเริ่ม และ VM ที่เคยรายงานตัวแล้วเงียบไป (กรณีหลัง รอบคัดลอกถัดไปจะเทียบ
  ดิสก์ทั้งสองฝั่งทั้งหมดหนึ่งครั้ง ไม่มีอะไรถูกคัดลอกซ้ำ) ไม่มีปุ่มนี้สำหรับ VM ที่คนสร้างเอง (ปลายทาง `manual`):
  ให้บูตจาก ISO เอง

**agent ลงทะเบียนไม่ได้ หรือ "does not match the pinned fingerprint"**

- สิ่งที่เห็นบนต้นทาง (`hcimig logs` หรือ `agent.log`): "the manager certificate does not match the pinned
  fingerprint" หรือการลงทะเบียนถูกปฏิเสธ บน manager ขั้นตอน `api.tls` "admin listener: ... bad certificate: a
  program at that address refused this manager's certificate"
- สาเหตุ: agent ถูกเริ่มด้วย address และ fingerprint ของ manager ที่ certificate เปลี่ยนไปแล้ว (data disk ใหม่,
  restore) หรือของ manager ตัวอื่น
- ทำอย่างไร: เริ่ม agent ใหม่ด้วย address และ fingerprint ที่ console แสดงตอนนี้ (*Add machine*) อย่าปิดการตรวจสอบ

**การปรับระบบที่คัดลอกไปล้มเหลว**

- สิ่งที่เห็น: failed ที่ขั้นตอน `finalize.*` (เช่น `finalize.initramfs`) มีบรรทัดท้ายๆ ของเครื่องมืออยู่ใน error
- สาเหตุ: เตรียมระบบของ VM ใหม่ให้เข้ากับ HCI ไม่ได้ (driver, boot loader, ชื่อเครือข่าย)
- ทำอย่างไร: อ่านบรรทัด `FAILED` แรกของ steps.txt และบรรทัด `finalize.output` ก่อนหน้านั้นใน trail.txt
  ต้นทางไม่ถูกแตะต้อง แก้สาเหตุที่ระบบต้นทาง (บ่อยครั้งคือ `/boot` เต็ม) แล้วคัดลอกใหม่

**service ของ agent ไม่เคยติดต่อ manager**

- สิ่งที่เห็น: ต้นทางอยู่ใน Problems ว่า "Installed, but its service has not reached the manager" มีขั้นตอน
  `agent.install-failed` ใน trail และบนเครื่อง คำสั่งติดตั้งบอกว่า "its service ... has NOT reached the manager"
  แล้วจบด้วย status 1
- สาเหตุ: ตอนนี้คำสั่งติดตั้งรอจน service ที่มันวางไว้ลงทะเบียนกับ manager ก่อน จึงจะบอกว่า "installed" ไม่มี
  deadline สั้นๆ ถ้านานกว่าปกติจะพิมพ์ "still waiting" หนึ่งบรรทัด และเลิกรอหลัง 10 นาที ใน lab พบสองสาเหตุ:
  SELinux จำกัด service จนเชื่อมต่อไม่ได้ และ startup task บน Windows ที่ไม่เคยเริ่มทำงาน
- ทำอย่างไร: อ่านหลักฐานใน event (หรือ `install.text` ของ node): `systemctl status` และ journal หรือรายการของ
  Task Scheduler (เป็นภาษาของระบบ) บรรทัดท้ายๆ ของ log ของ service และ SELinux denial ล่าสุดถ้ามี แก้ที่เครื่อง
  แล้วรันคำสั่งติดตั้งอีกครั้ง "unconfirmed" แปลว่าถาม manager ไม่ได้ service อาจปกติดี ให้ดูเครื่องใน console
  ถ้า service มาทีหลัง ปัญหาจะหายเอง

**guest tools ใน VM ใหม่: เกิดอะไรขึ้นข้างใน**

- สิ่งที่เห็น: บน job "guest tools: installed, seen at ... UTC" (คำของ platform) หรือขั้นตอน `tools.install`,
  `tools.install-failed`, `tools.gave-up` พร้อมรอบที่ลอง exit code ของตัวติดตั้งของผู้ผลิต ช่วงที่ล้ม (unpacking,
  packages, initramfs, service, vendor installer) และ output ช่วงท้าย
- "guest tools: not reported yet" นานกว่า 20 นาทีหลัง VM ใหม่เริ่มทำงาน: ยังไม่ถือว่าล้มเหลว แต่ระบบอาจยังไม่ได้
  เริ่มทำงาน (อาจค้างอยู่ที่ boot loader หรือ firmware) ให้เปิด console ของ VM บนแพลตฟอร์ม เมื่อมีหลายเครื่อง:
  หน้า Today นับให้ และรายการเครื่องมีตัวกรอง "Cutover แล้ว ยังไม่เห็นระบบเริ่มทำงาน" (`unseen=yes`)
- "No report received from the new VM": ปกติเมื่อ VM ใหม่อยู่ในเครือข่ายที่ติดต่อ manager ไม่ได้ การติดตั้งไม่ได้รับ
  ผลกระทบ log ของมันอยู่ใน guest: Linux `/var/log/hcimig-vmtools.log`, Windows
  `%SystemRoot%\Temp\hcimig-vmtools.log`
- หลัง `tools.gave-up` ตัวติดตั้งยังอยู่ใน guest ให้รันเองได้ (Linux `/var/lib/hcimig-tools/install.sh`)

**os-results.jsonl: ระบบไหนผ่าน เทียบข้ามไซต์**

bundle ทั้งสองแบบมี `os-results.jsonl`: หนึ่งบรรทัด JSON แบบแบนต่อเครื่องที่ cutover แล้ว (`"kind":"migration"`)
และใน bundle ของ manager ต่อการติดตั้ง agent หนึ่งครั้ง (`"kind":"agent-install"`) ไม่มีชื่อเครื่อง address หรือ MAC
มีแค่ job id จึงเอาบรรทัดจากหลายไซต์มาเทียบกันได้ว่าระบบปฏิบัติการไหนผ่านตลอดทาง และที่เหลือหยุดตรงไหน
ความหมายของแต่ละ field ดูใน `docs/operations.md` §12 (ฉบับภาษาอังกฤษ)

**อ่านบางส่วนของต้นทางไม่ได้**

- สิ่งที่เห็น: "4.0 MiB of the source could not be read in the copy of ...; it went over as zeros. The next copy
  reads the whole source again; a cutover is refused while this stays"
- สาเหตุ: อ่านดิสก์ต้นทางหรือ storage ของมันผิดพลาด
- ทำอย่างไร: ตรวจ storage ของต้นทาง การ cutover ทั้งที่ยังมี error ต้องเป็นการเลือกของคุณเอง

**ดิสก์ต้นทางหยุดตอบระหว่างการ copy**

- สิ่งที่เห็น: "the source disk stopped answering during the copy (disk 0, at offset ...: places that were
  read moments before can no longer be read) ... Nothing was replaced by zeros" และการ copy ล้มเหลว
- สาเหตุ: ไม่ใช่จุดเสียจุดเดียว แต่เป็นทั้งดิสก์: snapshot, shadow copy หรือ checkpoint ที่การ copy
  อ่านอยู่ถูกลบระหว่างที่ทำงาน หรืออุปกรณ์หายไป ค่าศูนย์ใช้แทนเฉพาะจุดที่ดิสก์ซึ่งยังตอบอยู่อ่านคืนไม่ได้
  ก่อนจะแทนจุดใด ตัวส่งจะอ่าน block ที่เพิ่งอ่านได้เมื่อครู่ซ้ำ ถ้าอ่านไม่ได้เช่นกัน การ copy จะจบ
  และ VM ใหม่คงข้อมูลเดิมไว้
- ทำอย่างไร: ไม่ต้องทำอะไรกับ VM ใหม่ manager จะลองใหม่เอง และการ copy รอบนั้นจะเปิดต้นทางใหม่
  ถ้าเกิดซ้ำ ให้ดูว่าอะไรลบ snapshot หรือ checkpoint บนต้นทาง (โปรแกรม backup, งาน clean-up)
- การหยุด agent, reader หรือ service ของ Hyper-V host ระหว่าง copy ไม่ทำให้เกิดอาการนี้:
  การหยุดจะตัด connection ของการ copy ก่อน รอให้การ copy จบไม่เกิน 10 วินาที แล้วจึงลบ snapshot หรือ
  checkpoint ("this program was told to stop while the copy ran")

**บรรทัดบน VM ใหม่ที่ดูเหมือน error แต่ไม่ใช่**

- "connection test from ..." และ "a connection closed without being used" (debug): manager หรือ collector
  ทดสอบ port ไม่ต้องทำอะไร
- "refused a connection from ...": โปรแกรมที่ไม่รู้ token ของ job มีอย่างอื่นในเครือข่ายลอง port นี้
- "the manager is out of reach through the relay ...: open TCP port 7443 from this VM to the manager"
  (บอกครั้งเดียวหลังหนึ่งนาที): VM ใหม่ติดต่อ relay ไม่ได้ ให้เปิด port

**verify ซ่อมส่วนที่ต่างกัน**

- สิ่งที่เห็น: "compared every block: 60 GiB, differences repaired: 14.0 MiB (12.0 MiB in what the source's
  record reported as written since the last copy, expected while the machine runs; 2.0 MiB the record had not
  reported: ...)"
- สาเหตุ: เครื่องยังทำงานอยู่ block ที่ถูกเขียนหลังการคัดลอกครั้งก่อนจึงต่างกัน เป็นเรื่องปกติ ส่วน block ที่บันทึกไม่ได้
  รายงาน คือถูกเขียนหลัง verify เริ่ม หรือบันทึกพลาดไป ถ้าเป็นอย่างหลัง `source.record-missed` จะบอก และการคัดลอก
  ครั้งต่อๆ ไปจะเทียบทุก block
- ทำอย่างไร: ส่วนที่เป็นปกติไม่ต้องทำอะไร การคัดลอกครั้งสุดท้ายตอน cutover จะครอบคลุมสิ่งที่เขียนภายหลัง

---

**หลายเครื่องขึ้นว่า "Waiting for its turn" (รอคิว)**

- สิ่งที่เห็น: "this copy waits its turn: "web07" is being copied from the same host (esx-07), which takes 1
  at once (...). It starts by itself" หรือ "waits its turn: datastore ... takes 4 at once; place 3 of 40 in
  its line"
- สาเหตุ: ประตูเต็ม (หัวข้อ 2.2) host ที่งานหนัก manager ตั้งใจให้คัดลอกทีละหนึ่ง
- ทำอย่างไร: ปกติไม่ต้องทำอะไร ดูที่ *Settings → Copies at the same time from one host* กระจาย wave ไป
  หลาย host เพิ่มเพดานเฉพาะเมื่อลูกค้าตกลง

**การลองเพิ่มถูกถอยกลับ**

- สิ่งที่เห็น (log ของ job ขั้นตอน `copy.pace`): "with 2 copies at once host esx-07 delivered 60 MB/s in
  total (55 MB/s with 1) and answered 80% slower ..." แล้วการคัดลอกกลับไปรอคิว
- สาเหตุ: เพิ่มอีกหนึ่งไม่คุ้ม หรือทำให้ host ช้าลง
- ทำอย่างไร: ไม่ต้องทำอะไร จะลองใหม่อีก 30 นาทีหรือนานกว่านั้น

**เครื่องรอการสร้าง VM**

- สิ่งที่เห็น: "waits for its new VM to be created: place 12 of 300 in the line for hci-a, which takes 4
  creations at once" หรือ "waits for room: hci-a has room for 20 of the 300 new VMs planned there (...):
  ... It is created by itself once there is room (copies finish, VMs are removed, or the ceiling is raised
  on the platform)"
- สาเหตุ: คิวการสร้าง หรือ datastore หรือ memory บน HCI เต็มเมื่อนับรวมสิ่งที่จองไว้แล้ว
- ทำอย่างไร: เพิ่มพื้นที่บน HCI หรือแบ่ง wave cause คือ `destination-full:hci-a`

**batch มี VM ที่ถูกปฏิเสธ**

- สิ่งที่เห็น: `reason` ของรายการเป็น "its reader did not report in within 10m0s"
- สาเหตุ: reader บน collector (หรือ manager) เริ่มไม่ได้หรือเข้าถึง VM ไม่ได้
- ทำอย่างไร: ตรวจ collector (`hcimig ctl collector status vc-north`) แล้วส่ง batch เดิมอีกครั้ง จะเพิ่มเฉพาะที่ขาด
- สิ่งที่เห็น: "no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine
  goes to" ทำอย่างไร: ดูหัวข้อ 5.5

**การคัดลอกขึ้นว่า connection lost**

- สิ่งที่เห็น: "connection lost — trying again at 23:15 (2 of 5)"
- สาเหตุ: ปัญหาเครือข่าย (reset, timeout, relay) manager จะลองใหม่ที่ 1, 2, 5, 10, 15 นาที สูงสุด 5 ครั้ง
  block ที่เขียนไปแล้วยังอยู่
- ก่อนถึงขั้นนั้น ภายในการคัดลอกหนึ่งรอบ ต้นทางจะต่อใหม่เอง: สูงสุด 20 ครั้งติดกันที่ไม่มีข้อมูลใหม่ไปถึง VM ใหม่
  โดยเว้นช่วง 5 วินาทีถึง 1 นาที ครั้งที่ส่งข้อมูลไปถึงเพิ่มได้จะเริ่มนับใหม่ การคัดลอกยาว ๆ ผ่านสายที่หลุดเป็นครั้งคราว
  จึงไม่จบเพราะจำนวนครั้งที่หลุด block ที่ไปถึงแล้วไม่ส่งซ้ำ และตัวเลขของรอบนั้น ("changed", "on the wire")
  รวมทุกช่วงที่ส่ง บรรทัดที่เครื่องเขียนไว้ตอนติดต่อ manager ไม่ได้ จะแสดงในบันทึกด้วยเวลาที่เขียนจริง
- ทำอย่างไร: รอ ถ้าครบทุกครั้งแล้วยังไม่ได้ ตรวจ link แล้วสั่งคัดลอกใหม่

**การคัดลอกจบเพราะ reader หายไป**

- สิ่งที่เห็น: "the reader was restarted while the pass ran (it enrolled again from ...)" หรือ "the copy
  stopped: the new VM ended its session (...) and the reader has sent nothing for ..."
- สาเหตุ: reader restart หรือ VM ใหม่ตัด session
- ทำอย่างไร: ถ้าสาเหตุเป็น connection ไม่ต้องทำอะไร การลองใหม่อัตโนมัติจะเริ่มรอบใหม่ให้

**connection ต้อง log in ใหม่หลัง restart**

- สิ่งที่เห็น: cause "The connection vc-north needs its sign-in" และในผลตรวจหรือ call
  "sign in to this connection again: this manager does not have its password any more"
- สาเหตุ: manager ไม่ได้เก็บรหัสผ่านไว้ (*Settings → What this manager keeps*) หรือไม่มี data disk
- ทำอย่างไร: log in ใหม่ใน console สำหรับ SCP: "sign in to SCP scp-one again: this manager does not
  have its secret key any more"

**แพลตฟอร์มปฏิเสธการเข้าสู่ระบบที่ manager เก็บไว้ (เปลี่ยนรหัสผ่าน หรือบัญชีถูกล็อก)**

- สิ่งที่เห็น: หน้า Today แสดง "<name> refused the sign-in kept here" และกล่องเดียวกันบน card ของ connection
  (ใน *Add a machine*, *Destinations* หรือ card ของ SCP) พร้อมข้อความจากแพลตฟอร์ม และ badge
  "Sign-in refused" เครื่องที่อ่านผ่าน connection นั้นแสดง "The connection <name> needs its sign-in"
- สาเหตุ: รหัสผ่านหรือ key ถูกเปลี่ยนที่แพลตฟอร์ม หรือบัญชีถูกล็อก ปิดใช้งาน หรือหมดอายุ
- สิ่งที่ manager ทำ: หยุดใช้การเข้าสู่ระบบนั้นเอง เพื่อไม่ให้การลองซ้ำทำให้บัญชีถูกล็อก และลองอีกครั้งทุก 15 นาที
  ถ้าแพลตฟอร์มรับอีกครั้ง (เช่น identity source กลับมา) กล่องจะหายไปเอง ข้อมูลที่คัดลอกแล้วยังอยู่
- ทำอย่างไร: กด **Sign in again** ในกล่อง แล้วใส่รหัสผ่านใหม่ ภายใต้ชื่อเดิม เครื่องจะทำต่อจากจุดเดิม
  collector ที่ไซต์ VMware และ reader ที่กำลังทำงานอยู่ยังใช้การเข้าสู่ระบบที่ได้รับไว้ ส่วนอันใหม่จะใช้กับทุกอย่างที่
  manager เริ่มหลังจากนั้น

**เพิ่ม connection ด้วยชื่อแล้วไม่ได้**

- สิ่งที่เห็น: "this manager cannot look up names (no DNS server is set, or it does not answer): set one in
  the manager's network settings (Settings > Network, PUT /api/manager/network, hcimig ctl network
  --dns, or key 2 on the manager's console screen), or use the address instead of the name"
- ทำอย่างไร: `hcimig ctl network --dns "192.0.2.53 192.0.2.54"` หรือใช้ IP แทน manager ที่ได้ IP
  จาก DHCP จะใช้ DNS server จาก DHCP ด้วย ถ้า network นั้นไม่แจก DNS server ให้กำหนด IP แบบคงที่ให้ manager
  พร้อมกับ DNS server: `hcimig ctl network --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53`
  (เมื่อระบุ IP ถือว่าเป็น IP แบบคงที่ การเปลี่ยนจะถูกยืนยันจากเครื่องที่คุณสั่ง หรือย้อนกลับเองหลัง 60 วินาที)
- สิ่งที่เห็น: "the DNS server of this manager does not know the name vcenter.example.com: check the name,
  or use the address instead" (DNS ไม่รู้จักชื่อนี้)
- สิ่งที่เห็น: "192.0.2.30 did not answer on its address; if it is behind a proxy it may only answer under
  its name: use the name (and make sure this manager can look names up), or give the name as server_name
  on the connection"
- ทำอย่างไร: ใช้ชื่อแทน หรือสำหรับ SCP ใส่ `server_name`

**collector ออฟไลน์**

- สิ่งที่เห็น: cause "The collector or Hyper-V host col-north is offline" ถ้ากำลังอัปเดตอยู่ ตอนเพิ่ม VM จะขึ้นว่า
  "the collector col-north is being updated; add the VM again when it reports in (a few minutes)"
- ทำอย่างไร: เปิด console ของ VM collector ใน vSphere เมนูแสดงสถานะเครือข่าย ถ้า collector restart ไม่ต้อง
  ทำอะไร manager ส่ง VM ให้ใหม่และการคัดลอกที่ค้างจะทำต่อเอง
- Hyper-V host: บน host ดู task `hcimig-hyperv-host` ใน Task Scheduler (ควรอยู่ในสถานะ running) และ log ใน
  `C:\Windows\System32\config\systemprofile\AppData\Local\hcimig` host agent ที่เริ่มด้วย `--foreground`
  ทำงานเฉพาะตอนที่หน้าต่างยังเปิดอยู่

**cutover ที่ตั้งเวลาไว้ไม่เริ่ม**

- สิ่งที่เห็น (log ของ job): "the cutover planned for ... was NOT started: ... Nothing was changed. Plan it
  again, or cut over by hand"
- สาเหตุ: ยังคัดลอกอยู่, เครื่องยังไม่พร้อม, ต้นทางออฟไลน์ หรือ window ของ wave หมดแล้ว ตลอดหนึ่งชั่วโมงหลัง
  เวลาที่ตั้ง
- ทำอย่างไร: แก้สาเหตุ แล้วตั้งเวลาใหม่หรือ cutover เอง

**Cutover แล้ว แต่ยังไม่อยู่ใน tenant**

- สิ่งที่เห็น: สถานะ "Hand-over failed" cause "Cut over, not yet in tenant tenant-one"
- ทำอย่างไร: ดูหัวข้อ 7.5 และ 7.6

**manager ตัวอื่นกำลังคัดลอก**

- สิ่งที่เห็น: "manager "..." (aaaa1111) is copying this VM: ... Nothing was removed. ..."
- ทำอย่างไร: ดูหัวข้อ 10.3 ห้าม take over จาก manager ที่ยังทำงานอยู่

**operator มองไม่เห็นเครื่อง**

- สิ่งที่เห็น: `404` กับเครื่องที่มีอยู่จริง หรือเครื่องไม่อยู่ในรายการ
- สาเหตุ: อยู่นอก scope ของบัญชี (หัวข้อ 4.2)
- ทำอย่างไร: admin เพิ่ม connection, ปลายทาง, tenant หรือ wave เข้า scope

**สั่งงานหลายเครื่องแล้วได้ 409**

- สาเหตุ: จำนวนเครื่องที่ตรงกับตัวกรองเปลี่ยนไประหว่างที่นับ
- ทำอย่างไร: สั่งใหม่และดูจำนวนใหม่

**log in เข้า console ช้ามากเมื่อมีเครื่องเยอะ**

- สาเหตุ: script หรือหน้าเก่าอ่าน `/api/state` แบบเต็ม
- ทำอย่างไร: ใช้ API แบบเบา (หัวข้อ 3) ตัว console เองโหลดประมาณ 3.5 MB ที่ 20,000 เครื่อง

---

## 13. สรุปคำสั่ง

ตั้ง manager ครั้งเดียว:

```sh
export HCIMIG_MANAGER='https://192.0.2.10:8443#sha256=<fingerprint>'
```

| งาน | คำสั่ง |
|---|---|
| ปัญหาตอนนี้ | `hcimig ctl machines --group problem` |
| ตาม cause | `hcimig ctl machines --cause connection-locked:vc-north` |
| ทั้ง wave เป็น CSV | `hcimig ctl machines --wave w-finance --csv -o w-finance.csv` |
| เพิ่มทั้ง cluster | `hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance --auto-start --key w-finance-a` |
| เพิ่มจากรายการ | `hcimig ctl batch vc-north --from vms.csv --destination hci-a` (มีคอลัมน์ `ref` หรือ `name`) |
| เริ่มหลายเครื่อง | `hcimig ctl act start --wave w-finance --group to-start --yes` |
| pause, resume | `hcimig ctl act pause --wave w-payroll --yes` |
| ตั้งเวลา cutover | `hcimig ctl act plan-cutover --wave w-finance --arg "2026-12-12 22:00" --yes` |
| ทำอะไรกับต้นทาง | `hcimig ctl act source-after --wave w-finance --arg disconnect --yes` |
| Verify | `hcimig ctl verify <job>` |
| ทดสอบเปิดเครื่อง, จบการทดสอบ (8.9) | `hcimig ctl test-start <job>`, `hcimig ctl test-end <job>` |
| Cutover หนึ่งเครื่อง | `hcimig ctl cutover <job> --yes && hcimig ctl wait <job> --state done` |
| Hand over again | `hcimig ctl handover <job>` หรือ `hcimig ctl act handover --cause handover:tenant-one --yes` |
| Start outside the tenant | `hcimig ctl act start-anyway --ids <job> --yes` |
| เปลี่ยน target | `hcimig ctl target <job> --pool Pool-A --tenant tenant-one --vm-group finance --network vpc:sub-1` |
| Collector | `hcimig ctl collector status vc-north`, `collector update vc-north` |
| ตรวจแพลตฟอร์ม | `hcimig ctl check hci-a` |
| Backup, restore | `hcimig ctl backup FILE`, `hcimig ctl restore FILE --yes` |
| Take over | `hcimig ctl takeover <job> <manager-id> --yes` |
| รายงาน | `hcimig ctl report -o report.html` |

Exit code: 0 สำเร็จ, 1 error, 3 หมดเวลารอ, 4 job ล้มเหลว (หรือผลตรวจเป็น blocked), 5 มีบางรายการถูกปฏิเสธ
ใน `act` หรือ `batch`

ไม่มีคำสั่ง CLI สำหรับบัญชีผู้ใช้, mapping rules, การสร้าง wave, การตั้งค่า (options) และ audit ให้ใช้ console
หรือ API (docs/api.md)
