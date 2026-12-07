# Research note: a one-use code per new VM on a second small disc (round 11, F)

Not built. What it would close, and what each platform would need.

## What is left today

The new VMs' key is in the boot image on the destination datastore. A
person who can read that datastore and who learns the MAC addresses of a
new VM that has not reported yet could report first as that VM. Since round
11 the real VM then pauses the job and a person chooses, so nothing is
copied to the wrong machine silently, but it costs a recreate.

## The idea

Keep one shared boot image per destination (it is large: about 190 MB) and
give each new VM a **second tiny disc** (an ISO of a few KB, or a 1 MiB raw
disk) holding a code made for that VM only: one use, valid until its first
report, tied to the job. The boot image reads it at start and uses it
instead of the key. The receiver rule becomes "the code of this VM", and the
shared key is no longer needed at all. The small disc is detached at the
switch to disk, as the boot image is (rule 6).

## HCI

- A VM has several CD drives (`ide0`..`ide3`, `sata*`); the driver already
  sets `ide2` per VM (`SetCDAndBoot`). A second drive with its own ISO is one
  more key in the same create/edit form.
- Each code ISO has to be uploaded: the upload path exists
  (`restore/upload_init` + `upload`), about 3 calls per VM. With thousands
  of VMs that is thousands of small files in the datastore's `iso` folder,
  so they must be deleted after the first report, and that needs HCI's ISO
  delete call (not known yet; also needed for item H).
- Lighter alternative to check on the lab: a small raw data disk created
  with the VM (no upload: written by the manager through... nothing; HCI has
  no API to write a disk's content), so the ISO route is the practical one.

## SCP

What SCP would need, from the calls hcimig uses today:

- creating a VM through SCP (`CreateServer`) takes one `image_id` per CD
  drive (`cdroms: [{id, image_id}]`), so a second drive needs a second
  **image registered in SCP** per VM: an image upload API per VM, and its
  deletion afterwards. Not verified on the lab: whether a tenant may hold
  many small images, and how long registration takes.
- In the route hcimig offers (the VM is made on the pool's HCI and then
  handed to SCP) none of this applies: it is the HCI case above.

## Cost and verdict

Per VM: one small upload, one delete, one more CD drive to empty at
cutover. It removes the last shared credential from the destination. Worth
building once HCI's ISO delete call is known (it is needed for H anyway);
before that, leftover code ISOs would pile up on production datastores.
