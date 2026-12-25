// Package inventory describes a source machine: what the destination VM has
// to look like and what the post-migration fixes need to know.
package inventory

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Machine is the inventory of one source.
type Machine struct {
	Hostname string `json:"hostname"`
	Platform string `json:"platform"` // linux | windows | vmware | image
	// Host: for a VM read through its platform, the host it runs on (the
	// ESXi host's name). The manager lets copies from one host take turns.
	Host string `json:"host,omitempty"`
	// StorageCluster: the cluster whose nodes share the storage this machine
	// is read from (a Nutanix cluster), and how many nodes serve it. Copies
	// from all its hosts take turns together.
	StorageCluster string `json:"storage_cluster,omitempty"`
	StorageNodes   int    `json:"storage_nodes,omitempty"`
	OS             string `json:"os"`
	// PlatformOS: what the source's platform calls the system (its guest
	// type), when the copied disks named it otherwise; OS is then theirs.
	PlatformOS string `json:"platform_os,omitempty"`
	Kernel     string `json:"kernel,omitempty"`
	Arch       string `json:"arch,omitempty"`
	Firmware   string `json:"firmware"` // bios | uefi
	// TPM: whether the machine has a TPM, and which: "2.0", "1.2", or
	// "none"; "" when its reader cannot say. The new VM gets a TPM 2.0 of
	// its own when the source has one (dest.SpecFor).
	TPM       string   `json:"tpm,omitempty"`
	CPUs      int      `json:"cpus"`
	MemoryMB  int64    `json:"memory_mb"`
	Disks     []Disk   `json:"disks"`
	NICs      []NIC    `json:"nics"`
	Notes     []string `json:"notes,omitempty"`
	AgentInfo string   `json:"agent,omitempty"`
	// Dynamic: MemoryMB is not a fixed size of the source: its platform
	// gives it more, and takes it back, while it runs (memory.go).
	Dynamic *DynamicMemory `json:"dynamic_memory,omitempty"`
	// NotCopied: disks of the source that this copy leaves out because the
	// job chose others ("Disks to copy"); set by the reader for one copy.
	NotCopied []Disk `json:"not_copied,omitempty"`
	// StayBehind: disks this machine uses that its reader sees and cannot
	// copy (a Nutanix VM's disks on a volume group). They are not among
	// Disks. A cutover waits until a person says that they stay behind on
	// purpose (manager/staybehind.go).
	StayBehind []OtherDisk `json:"stay_behind,omitempty"`
	// OffFirst: the reader of this VM can shut it down, or take its network
	// cards off, before the final copy, and put it back as it was when the
	// cutover does not happen. Set by the Nutanix reader, which could not in
	// earlier releases; those of VMware, Hyper-V and SCP always can.
	OffFirst bool `json:"off_first,omitempty"`
	// BootImage: the machine was powered off and read from the hcimig boot
	// image. Interface names in NICs are then the image's view of the
	// hardware, not the names the installed system uses.
	BootImage bool `json:"boot_image,omitempty"`
	// LastDisk (read from the boot image): the kind of disk the installed
	// Windows last ran on, "virtio" or "ide"; "" when it cannot be told. The
	// bus of Disks is what they are on now.
	LastDisk string `json:"last_disk,omitempty"`
	// DevAliases maps the device names that contain this hardware's identity
	// (/dev/disk/by-id/…, /dev/disk/by-path/…) to the kernel name they point
	// to ("sda2"). They do not exist on the new hardware, so references to
	// them are rewritten at cutover. Linux agents fill it in.
	DevAliases map[string]string `json:"dev_aliases,omitempty"`
	// Tracking: whether this source can say which areas were written
	// between two copies, which is what keeps a cutover short whatever the
	// size of the disks. nil: the reader does not say.
	Tracking *Tracking `json:"tracking,omitempty"`
	// ProtectionDomain (Nutanix): the protection domain the VM is already
	// in, one hcimig did not make; nil when it is in none.
	ProtectionDomain *ProtectionDomain `json:"protection_domain,omitempty"`
	// Sets: what the system has put together from several disks (an md
	// RAID set of Linux, a volume of Windows' disk management that is
	// spanned, striped, mirrored or RAID-5). The disks are copied whole, so
	// a set arrives as it is, if every one of its disks is copied: the
	// manager warns about a migration that leaves one of them out.
	Sets []DiskSet `json:"disk_sets,omitempty"`
	// Plain: what this machine's disks are when its software RAID is
	// turned into plain disks on the way (plain.go). nil: the reader has
	// nothing it can turn (no such set, or a reader that cannot yet).
	// Disks above stay the disks as they are; a migration that turns the
	// sets works on AsPlain().
	Plain *PlainPlan `json:"plain,omitempty"`
	// Hardware: whether this is a physical machine or a VM, and what the
	// firmware calls it (hardware.go). nil: the reader does not say.
	Hardware *Hardware `json:"hardware,omitempty"`
	// Roles: what the system is used for where that decides how it may be
	// migrated (a domain controller, a database server: roles.go). Filled
	// in by an agent in the running system and by the boot image on a
	// powered-off source; a VM read through its platform has none here
	// (the manager learns them from the copied disks).
	Roles []Role `json:"roles,omitempty"`
	// Domain: the directory domain a Windows is a member of, by its short
	// name; NoDomain when it is in none; "" when its reader cannot say (a VM
	// read through its platform, an older agent). The source and its new VM
	// are one computer account there, whose password each of them changes.
	Domain string `json:"domain,omitempty"`
	// Listens: the TCP ports the running system serves to other machines,
	// without those it hands out by itself (listens.go). An agent in the
	// running system fills it in.
	Listens []Listen `json:"listens,omitempty"`
	// ByHand (a running system read by its agent): what runs now and does
	// not start by itself (byhand.go).
	ByHand []ByHand `json:"by_hand,omitempty"`
	// StopCandidates: services of this machine that hold an application's
	// data and that a person is offered for "Services to stop for the
	// final copy" (their own names, as "sc query" or systemctl shows them).
	// Filled by whatever finds out what runs on the machine; nothing is
	// stopped because it is listed here.
	StopCandidates []string `json:"stop_candidates,omitempty"`
	// Writers: the programs that write the most to this machine's disks,
	// those with a service of their own first (an agent in a running Linux:
	// source/writers.go).
	Writers []Writer `json:"writers,omitempty"`
	// ISCSI: the iSCSI storage this machine is signed in to (an agent in a
	// running Linux: iscsi.go).
	ISCSI []ISCSI `json:"iscsi,omitempty"`
	// MachineID: who this machine is, from the machine itself and not from
	// its name: the firmware's hardware UUID (SMBIOS) and the system's own
	// id (/etc/machine-id), "dmi=<uuid>;mid=<id>"; on Windows the hardware
	// UUID and the MachineGuid Windows made at setup, "dmi=<uuid>;guid=<id>",
	// or "guid=<id>" when the firmware has no usable UUID
	// (WindowsMachineID). An agent installed again
	// on the same machine reports the same value, so the manager takes it as
	// the same source. Empty where the hardware UUID cannot be read (not
	// root, no DMI, a machine started from the boot image).
	MachineID string `json:"machine_id,omitempty"`
}

// Writer is a program that writes to the machine's disks.
type Writer struct {
	Program string `json:"program"`
	// Service: the unit or init script it belongs to ("": none, it runs in
	// a person's session or in a container).
	Service string `json:"service,omitempty"`
	// PerSec: about how many bytes it writes each second: 1 KB, 10 KB, 100
	// KB, 1 MB and so on (0: less).
	PerSec int64 `json:"per_sec,omitempty"`
}

// OtherDisk is a disk of the machine that its reader cannot copy.
type OtherDisk struct {
	Name string `json:"name"`           // as its platform names it
	Size int64  `json:"size,omitempty"` // 0: not known
	On   string `json:"on,omitempty"`   // what holds it: `volume group "sql-data"`
}

// NoDomain (Machine.Domain): a Windows that is a member of no domain. A
// domain's own short name is in capitals.
const NoDomain = "none"

// DiskSet is one such set: its name as the pre-check says it ("md RAID set
// md0 (raid1)", "volume M: (mirrored)") and the names of the disks it has
// parts on, as Machine.Disks names them.
type DiskSet struct {
	Name  string   `json:"name"`
	Disks []string `json:"disks"`
}

// LeftOut is the pre-check's warning for every set that has some of its
// disks among those that are copied (have) and some not. A set with none
// of its disks in the copy is the operator's choice and is not named.
func LeftOut(sets []DiskSet, have map[string]bool) []string {
	var out []string
	for _, s := range sets {
		var in, missing []string
		for _, d := range s.Disks {
			if have[d] {
				in = append(in, d)
			} else {
				missing = append(missing, d)
			}
		}
		if len(in) == 0 || len(missing) == 0 {
			continue
		}
		out = append(out, fmt.Sprintf("%s has parts on disks that are not in this migration: %s (copied: %s). On the new VM it would be degraded or not come up at all. "+
			"Add the missing disks to the migration, or take that part out of the set on the source first",
			s.Name, strings.Join(missing, ", "), strings.Join(in, ", ")))
	}
	return out
}

// Tracking is what a reader says about recording writes between copies.
type Tracking struct {
	// Short: the final copy can read only what was written since the last
	// copy (or nothing, for a source that cannot be written to).
	Short bool `json:"short"`
	// How: the mechanism ("VMware changed-block tracking", "Hyper-V
	// resilient change tracking", ...); Why: in plain words, why it is or
	// is not short, and what to do about it.
	How string `json:"how,omitempty"`
	Why string `json:"why"`
	// Proven: false while the mechanism has not yet been run on a real
	// system of that kind (built from documentation only).
	Proven bool `json:"proven"`
}

// ProtectionDomain is a Nutanix protection domain that holds a VM.
type ProtectionDomain struct {
	Name string `json:"name"`
	VMs  int    `json:"vms"` // how many VMs it holds
	// Usable: hcimig can add its own local snapshots to it (not a Metro
	// Availability or synchronously replicated domain, and active); Why
	// says why not.
	Usable bool   `json:"usable"`
	Why    string `json:"why,omitempty"`
}

// Disk is one source disk. Index is the position in the transfer session and
// the order in which the destination disks are created.
type Disk struct {
	Index int    `json:"index"`
	Name  string `json:"name"` // sda, PhysicalDrive0, "Hard disk 1"
	Path  string `json:"path,omitempty"`
	// Ident: the platform's own identity of this virtual disk, the same at
	// every copy while it is that disk and another for a disk put in its
	// place (Hyper-V: the disk identifier of the chain's base VHDX, else
	// that file's path; Nutanix: the vmdisk UUID). "" where the platform
	// gives none (transfer.CheckDiskSet then holds to names and number).
	Ident string `json:"ident,omitempty"`
	// Place: what stays with this disk when a restart of its system gives
	// its name to another one. Linux: its own id, or where it sits; its name
	// where that stays. Windows: the id in its partition table. "" where
	// nothing is known.
	Place      string `json:"place,omitempty"`
	Size       int64  `json:"size"`
	SectorSize int    `json:"sector_size,omitempty"`
	Model      string `json:"model,omitempty"`
	Bus        string `json:"bus,omitempty"`
	Removable  bool   `json:"removable,omitempty"`
	Table      string `json:"table,omitempty"` // gpt | mbr | none
	HasESP     bool   `json:"has_esp,omitempty"`
	BIOSBoot   bool   `json:"bios_boot,omitempty"` // GPT with a BIOS boot partition
	// Bootable: the disk content looks bootable (EFI system partition, BIOS
	// boot partition, or an MBR with an active partition).
	Bootable bool `json:"bootable,omitempty"`
	// Boot: this is the disk the machine boots from. It is always sent as
	// disk 0 so it lands on the first disk slot of the new VM.
	Boot bool `json:"boot,omitempty"`
	// View, when set, says why this is no disk of its own but a view of what
	// lies on others (bcache, a backup's snapshot). It is left out unless it
	// is named, and the machine's notes say so in these words.
	View string `json:"-"`
	// Windows: a volume on this disk is one that only Windows makes
	// (HoldsWindows). Looked for when a copy opens the disk, and only where
	// it decides: with sectors of another size than 512.
	Windows bool `json:"windows,omitempty"`
	// Encrypted: volumes on this disk that are encrypted on the disk itself
	// ("BitLocker, partition 3", several joined by "; "; ProbeEncrypted). They are copied as they
	// are and cannot be adapted at the cutover: said before the copy.
	Encrypted string `json:"encrypted,omitempty"`
	// Plain: this is not a disk of the source but what one of its software
	// RAID sets holds, read as one plain disk (plain.go).
	Plain *PlainDisk `json:"plain,omitempty"`
	// Blank: parts of this disk that are not copied and arrive as zeros:
	// the members of sets that became plain disks of their own.
	Blank []BlankPart `json:"blank,omitempty"`
}

// AgentFiles is what an hcimig program created on the machine it runs on,
// reported when it enrols so that removing it later is exact: nothing is
// found by pattern or by walking directories. Paths are as that machine
// writes them (C:\... on Windows).
type AgentFiles struct {
	OS      string `json:"os"`              // linux | windows | darwin ...
	Program string `json:"program"`         // the executable it was started from
	Spool   string `json:"spool,omitempty"` // its log spool directory
	// Dirs are directories it made for its own use (the parent of the
	// spool, a state directory). They are removed only when empty.
	Dirs []string `json:"dirs,omitempty"`
	// SystemDrive is the Windows system volume ("C:").
	SystemDrive string `json:"system_drive,omitempty"`
	// InGuest: the paths are on the disks being copied (an agent that reads
	// the machine it runs on), so the new VM has the same files.
	InGuest bool `json:"in_guest,omitempty"`
	// Units: the service the install command left on Linux (the unit file
	// and its enable link); RCLocal: the rc.local holding its start line
	// on a system without systemd (round 11). The copy on the new VM loses
	// them with the rest.
	Units   []string `json:"units,omitempty"`
	RCLocal string   `json:"rc_local,omitempty"`
	// Tasks: Windows scheduled tasks the install command registered, by
	// name ("hcimig-agent"; the Hyper-V host agent's is
	// "hcimig-hyperv-host"); the copy on the new VM loses them too.
	Tasks []string `json:"tasks,omitempty"`
	// Files: other files it made for itself, by full path (the Hyper-V
	// host agent's node file). Removed with it.
	Files []string `json:"files,omitempty"`
}

// NIC is one source network interface.
type NIC struct {
	Name string `json:"name"`
	MAC  string `json:"mac"`
	// UsedMAC: the address the card answers with now, where it is not its
	// own: in a bond it is the bond's.
	UsedMAC string `json:"used_mac,omitempty"`
	// PCI: where the card sits and what it is ("0000:02:05.0 8086:100f"), on
	// a machine started from the boot image: the Windows on its disks knows
	// its cards by that, not by their addresses (finalize.sh, wn_places).
	PCI     string   `json:"pci,omitempty"`
	Addrs   []string `json:"addrs,omitempty"`
	Network string   `json:"network,omitempty"` // port group on VMware
	// Left: why the new VM gets no card for this one unless a person says
	// so: a port without a cable, a VPN (source/cards.go). "": it gets one.
	Left string `json:"left_out,omitempty"`
}

// Key names a card: the ports of a bond share one address, and Hyper-V gives
// every adapter the same name.
func (n NIC) Key() string { return strings.ToLower(n.MAC) + " " + n.Name }

// WithoutCards is the machine without the cards named in left (NIC.Key): the
// others are, in their order, those the new VM has cards for. m is not changed.
func (m *Machine) WithoutCards(left []string) *Machine {
	if m == nil || len(left) == 0 {
		return m
	}
	out := map[string]bool{}
	for _, k := range left {
		out[k] = true
	}
	c := *m
	c.NICs = nil
	for _, n := range m.NICs {
		if !out[n.Key()] {
			c.NICs = append(c.NICs, n)
		}
	}
	return &c
}

// ESP partition type GUID C12A7328-F81F-11D2-BA4B-00A0C93EC93B, as stored on disk.
var espGUID = [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}

// ProbeTable looks at the partition table of a disk. It works the same for
// every source type because it only reads the first sectors: this is how the
// firmware type is detected without asking the operating system.
func ProbeTable(r io.ReaderAt, sectorSize int) (table string, hasESP bool) {
	table, hasESP, _ = Probe(r, sectorSize)
	return
}

// BIOS boot partition type GUID 21686148-6449-6E6F-744E-656564454649, as stored on disk.
var biosBootGUID = [16]byte{0x48, 0x61, 0x68, 0x21, 0x49, 0x64, 0x6f, 0x6e, 0x74, 0x4e, 0x65, 0x65, 0x64, 0x45, 0x46, 0x49}

// Probe is ProbeTable plus a guess whether the disk is bootable.
func Probe(r io.ReaderAt, sectorSize int) (table string, hasESP, bootable bool) {
	table, hasESP, bootable, _ = ProbeDisk(r, sectorSize)
	return
}

// ProbeDisk also reports a GPT BIOS boot partition (GRUB on BIOS).
func ProbeDisk(r io.ReaderAt, sectorSize int) (table string, hasESP, bootable, biosBoot bool) {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	for _, ss := range []int{sectorSize, 512, 4096} {
		buf := make([]byte, 64*1024)
		n, _ := r.ReadAt(buf, 0)
		if n < 2*ss+92 {
			continue
		}
		hdr := buf[ss:]
		if string(hdr[:8]) != "EFI PART" {
			continue
		}
		entLBA := binary.LittleEndian.Uint64(hdr[72:])
		num := int(binary.LittleEndian.Uint32(hdr[80:]))
		esz := int(binary.LittleEndian.Uint32(hdr[84:]))
		if esz < 128 || esz > 4096 || num <= 0 || num > 1024 {
			return "gpt", false, false, false
		}
		ents := make([]byte, num*esz)
		if _, err := r.ReadAt(ents, int64(entLBA)*int64(ss)); err != nil && err != io.EOF {
			return "gpt", false, false, false
		}
		for i := 0; i < num; i++ {
			var g [16]byte
			copy(g[:], ents[i*esz:])
			if g == espGUID {
				hasESP, bootable = true, true
			}
			if g == biosBootGUID {
				bootable, biosBoot = true, true
			}
		}
		return "gpt", hasESP, bootable, biosBoot
	}
	buf := make([]byte, 512)
	if n, _ := r.ReadAt(buf, 0); n == 512 && buf[510] == 0x55 && buf[511] == 0xaa {
		for i := 0; i < 4; i++ {
			e := buf[446+i*16:]
			if e[4] == 0xef {
				hasESP, bootable = true, true
			}
			if e[0] == 0x80 && e[4] != 0 {
				bootable = true
			}
		}
		return "mbr", hasESP, bootable, false
	}
	return "none", false, false, false
}

// TableID is the id in a disk's partition table, by which Windows knows the disk
// again: the GUID of a GPT, the signature of an MBR. "" when it has none.
func TableID(r io.ReaderAt, sectorSize int) string {
	b := make([]byte, 8192)
	if n, _ := r.ReadAt(b, 0); n < len(b) {
		return ""
	}
	for _, ss := range []int{sectorSize, 512, 4096} {
		if ss >= 512 && ss <= 4096 && string(b[ss:ss+8]) == "EFI PART" {
			return fmt.Sprintf("gpt %x", b[ss+56:ss+72])
		}
	}
	if b[510] != 0x55 || b[511] != 0xaa || binary.LittleEndian.Uint32(b[440:]) == 0 {
		return ""
	}
	return fmt.Sprintf("mbr %08x", binary.LittleEndian.Uint32(b[440:]))
}

// The partition types by which a GPT disk hands itself to Windows' disk
// management (a dynamic disk): its database and its data.
var (
	ldmMetaGUID = [16]byte{0xaa, 0xc8, 0x08, 0x58, 0x8f, 0x7e, 0xe0, 0x42, 0x85, 0xd2, 0xe1, 0xe9, 0x04, 0x34, 0xcf, 0xb3}
	ldmDataGUID = [16]byte{0xa0, 0x60, 0x9b, 0xaf, 0x31, 0x14, 0x62, 0x4f, 0xbc, 0x68, 0x33, 0x11, 0x71, 0x4a, 0x69, 0xad}
)

// ProbeDynamic: the disk is a dynamic disk of Windows' disk management,
// by its partition table: an MBR partition of type 0x42, or GPT
// partitions of the two types that belong to it. It reads the table only.
func ProbeDynamic(r io.ReaderAt, sectorSize int) bool {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	for _, ss := range []int{sectorSize, 512, 4096} {
		buf := make([]byte, 64*1024)
		n, _ := r.ReadAt(buf, 0)
		if n < 2*ss+92 || string(buf[ss:ss+8]) != "EFI PART" {
			continue
		}
		hdr := buf[ss:]
		entLBA := binary.LittleEndian.Uint64(hdr[72:])
		num := int(binary.LittleEndian.Uint32(hdr[80:]))
		esz := int(binary.LittleEndian.Uint32(hdr[84:]))
		if esz < 128 || esz > 4096 || num <= 0 || num > 1024 {
			return false
		}
		ents := make([]byte, num*esz)
		if _, err := r.ReadAt(ents, int64(entLBA)*int64(ss)); err != nil && err != io.EOF {
			return false
		}
		for i := 0; i < num; i++ {
			var g [16]byte
			copy(g[:], ents[i*esz:])
			if g == ldmMetaGUID || g == ldmDataGUID {
				return true
			}
		}
		return false
	}
	buf := make([]byte, 512)
	if n, _ := r.ReadAt(buf, 0); n == 512 && buf[510] == 0x55 && buf[511] == 0xaa {
		for i := 0; i < 4; i++ {
			if buf[446+i*16+4] == 0x42 {
				return true
			}
		}
	}
	return false
}

// ProbeEncrypted is EncryptedVolumes as Disk.Encrypted has it: one entry
// per volume, such as "BitLocker, partition 3", joined by "; ".
func ProbeEncrypted(r io.ReaderAt, sectorSize int) string {
	return EncryptedText(EncryptedVolumes(r, sectorSize))
}

// LUKSTPM is a LUKS volume that the machine opens at its start with a key from
// its TPM. No other machine has that key: a copy asks for the recovery key or
// a passphrase, which at the old machine nobody had to type.
const LUKSTPM = "LUKS with its key in the TPM"

// luksInTPM: a key of the LUKS volume at byte off is kept in a TPM. The second
// version of LUKS says it in the clear: b is the volume's first sector, and
// from byte 4096 on lies a text (JSON) that names what opens the volume.
func luksInTPM(r io.ReaderAt, off int64, b []byte) bool {
	size := int64(binary.BigEndian.Uint64(b[8:])) // of the header, this text included
	if binary.BigEndian.Uint16(b[6:]) != 2 || size <= 4096 || size > 4<<20 {
		return false
	}
	var text []byte
	for at := int64(4096); at < size; at += 64 << 10 { // a few KB of it are used, most often
		p := make([]byte, 64<<10)
		if size-at < int64(len(p)) {
			p = p[:size-at]
		}
		n, _ := r.ReadAt(p, off+at)
		if i := bytes.IndexByte(p[:n], 0); i >= 0 {
			text = append(text, p[:i]...)
			break
		}
		text = append(text, p[:n]...)
		if n < len(p) {
			break
		}
	}
	var head struct {
		Tokens map[string]struct {
			Type string `json:"type"`
			JWE  struct {
				Protected string `json:"protected"`
			} `json:"jwe"`
		} `json:"tokens"`
	}
	if json.Unmarshal(text, &head) != nil {
		return false
	}
	for _, t := range head.Tokens {
		switch t.Type {
		case "systemd-tpm2", "ubuntu-fde":
			return true
		case "clevis": // a TPM, or a server on the network (Tang), which goes on working
			var p struct {
				Clevis struct {
					Pin string `json:"pin"`
				} `json:"clevis"`
			}
			raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimRight(t.JWE.Protected, "="))
			if json.Unmarshal(raw, &p) == nil && p.Clevis.Pin == "tpm2" {
				return true
			}
		}
	}
	return false
}

// EncVolume is a volume that lies encrypted on a disk.
type EncVolume struct {
	Kind  string // "BitLocker", BitLockerSuspended, BitLockerLocked, "LUKS" or LUKSTPM
	Part  int    // the number of its partition; 0: the whole disk
	Start int64  // its first byte on the disk
}

// EncryptedText: the volumes as Disk.Encrypted has them.
func EncryptedText(vs []EncVolume) string {
	var out []string
	for _, v := range vs {
		if v.Part == 0 {
			out = append(out, v.Kind+", whole disk")
			continue
		}
		out = append(out, fmt.Sprintf("%s, partition %d", v.Kind, v.Part))
	}
	return strings.Join(out, "; ")
}

// NotOpen marks the BitLocker volumes that the running Windows does not have
// open (open: does it show a file system at this place of the disk?). The
// agent inside Windows gets every other one decrypted; one that is locked it
// can only copy as it lies on the disk.
func NotOpen(vs []EncVolume, open func(start int64) bool) []EncVolume {
	for i, v := range vs {
		if strings.HasPrefix(v.Kind, "BitLocker") && !open(v.Start) {
			vs[i].Kind = BitLockerLocked
		}
	}
	return vs
}

// EncryptedVolumes looks at the first bytes of the disk and of each of its
// partitions (the first 16) for the marks of volumes that are encrypted on
// the disk: BitLocker ("-FVE-FS-" where a file system has its name; also
// when BitLocker is suspended) and LUKS. A BitLocker volume whose key is
// kept in the clear (protection suspended, or not switched on yet) is
// "BitLocker suspended" (BitLockerClearKey); a LUKS volume with a key in the
// machine's TPM is LUKSTPM. It reads a few sectors only.
func EncryptedVolumes(r io.ReaderAt, sectorSize int) []EncVolume {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	kind := func(off int64) string {
		b := make([]byte, 512)
		if n, _ := r.ReadAt(b, off); n < 16 {
			return ""
		}
		switch {
		case string(b[3:11]) == "-FVE-FS-" && BitLockerClearKey(r, off, b):
			return BitLockerSuspended
		case string(b[3:11]) == "-FVE-FS-":
			return "BitLocker"
		case string(b[:4]) == "LUKS" && b[4] == 0xba && b[5] == 0xbe && luksInTPM(r, off, b):
			return LUKSTPM
		case string(b[:4]) == "LUKS" && b[4] == 0xba && b[5] == 0xbe:
			return "LUKS"
		}
		return ""
	}
	var out []EncVolume
	if k := kind(0); k != "" {
		return []EncVolume{{Kind: k}}
	}
	var starts []int64 // byte offsets, in table order; 0 = empty entry
	for _, ss := range []int{sectorSize, 512, 4096} {
		buf := make([]byte, 64*1024)
		n, _ := r.ReadAt(buf, 0)
		if n < 2*ss+92 || string(buf[ss:ss+8]) != "EFI PART" {
			continue
		}
		hdr := buf[ss:]
		entLBA := binary.LittleEndian.Uint64(hdr[72:])
		num := int(binary.LittleEndian.Uint32(hdr[80:]))
		esz := int(binary.LittleEndian.Uint32(hdr[84:]))
		if esz < 128 || esz > 4096 || num <= 0 || num > 1024 {
			return nil
		}
		if num > 128 {
			num = 128
		}
		ents := make([]byte, num*esz)
		if _, err := r.ReadAt(ents, int64(entLBA)*int64(ss)); err != nil && err != io.EOF {
			return nil
		}
		for i := 0; i < num; i++ {
			e := ents[i*esz:]
			var zero [16]byte
			if string(e[:16]) == string(zero[:]) {
				starts = append(starts, 0)
				continue
			}
			starts = append(starts, int64(binary.LittleEndian.Uint64(e[32:]))*int64(ss))
		}
		break
	}
	if starts == nil {
		buf := make([]byte, 512)
		if n, _ := r.ReadAt(buf, 0); n == 512 && buf[510] == 0x55 && buf[511] == 0xaa {
			for i := 0; i < 4; i++ {
				e := buf[446+i*16:]
				if e[4] == 0 || e[4] == 0xee {
					starts = append(starts, 0)
					continue
				}
				starts = append(starts, int64(binary.LittleEndian.Uint32(e[8:]))*int64(sectorSize))
			}
		}
	}
	looked := 0
	for i, off := range starts {
		if off <= 0 {
			continue
		}
		if looked++; looked > 16 {
			break
		}
		if k := kind(off); k != "" {
			out = append(out, EncVolume{Kind: k, Part: i + 1, Start: off})
		}
	}
	return out
}

// BitLockerSuspended is ProbeEncrypted's word for a BitLocker volume whose
// key is kept in the clear: Windows opens it at the start without asking
// for a key, on any machine.
const BitLockerSuspended = "BitLocker suspended"

// BitLockerLocked is a BitLocker volume that the running Windows does not
// have open (NotOpen): the agent inside Windows copies it encrypted.
const BitLockerLocked = "BitLocker locked"

// bitLockerW7 is the identifier a BitLocker volume header of Windows 7 /
// Server 2008 R2 and later carries at byte 160, as it is on the disk.
var bitLockerW7 = []byte{0x3b, 0xd6, 0x67, 0x49, 0x29, 0x2e, 0xd8, 0x4a, 0x83, 0x99, 0xf6, 0xa3, 0x39, 0xe3, 0xd0, 0x01}

// BitLockerClearKey: does the BitLocker volume that starts at off (its
// first sector hdr) keep its volume master key in the clear? Windows does
// that while protection is suspended (Suspend-BitLocker) and before it is
// switched on; the key protector is then of type 0 ("clear key"). Read from
// the volume's metadata (FVE metadata block, version 2: Windows 7 / Server
// 2008 R2 and later): the header names three copies at bytes 176, 184 and
// 192, each "-FVE-FS-" with its entries after a 48-byte header at byte 64;
// a volume master key is entry type 2, value type 8, its protection type
// at byte 26 of its value. The first copy that reads whole decides; one
// that cannot be read as such says nothing, and the volume is then taken
// for an encrypted one (the safe side).
func BitLockerClearKey(r io.ReaderAt, off int64, hdr []byte) bool {
	if len(hdr) < 200 || string(hdr[3:11]) != "-FVE-FS-" || !bytes.Equal(hdr[160:176], bitLockerW7) {
		return false
	}
	for i := 0; i < 3; i++ {
		mo := int64(binary.LittleEndian.Uint64(hdr[176+8*i:]))
		if mo <= 0 || mo > 1<<50 {
			continue
		}
		b := make([]byte, 64<<10)
		n, _ := r.ReadAt(b, off+mo)
		b = b[:n]
		if len(b) < 112 || string(b[:8]) != "-FVE-FS-" || binary.LittleEndian.Uint16(b[10:]) != 2 {
			continue
		}
		size := int(binary.LittleEndian.Uint32(b[64:]))
		if binary.LittleEndian.Uint32(b[68:]) != 1 || binary.LittleEndian.Uint32(b[72:]) != 48 || size < 48 || 64+size > len(b) {
			continue
		}
		end := 64 + size
		for p := 112; p+8 <= end; {
			es := int(binary.LittleEndian.Uint16(b[p:]))
			if es < 8 || p+es > end {
				break
			}
			if binary.LittleEndian.Uint16(b[p+2:]) == 2 && binary.LittleEndian.Uint16(b[p+4:]) == 8 && es >= 36 &&
				binary.LittleEndian.Uint16(b[p+34:]) == 0 {
				return true
			}
			p += es
		}
		return false
	}
	return false
}

// NamesNow looks the disks of a migration up among those of its machine by
// their places (places: the migration's name of each, and its Disk.Place): what
// each is called now. nil when all have their names still, and when one of them
// is not there exactly once.
func NamesNow(places map[string]string, disks []Disk) map[string]string {
	now, taken := map[string]string{}, map[string]bool{}
	moved := false
	for name, place := range places {
		n := 0
		for _, d := range disks {
			if place != "" && d.Place == place {
				now[name] = d.Name
				n++
			}
		}
		if n != 1 || taken[now[name]] {
			return nil
		}
		taken[now[name]] = true
		moved = moved || now[name] != name
	}
	if !moved {
		return nil
	}
	return now
}

// LeftOutNow: why the disks of a migration cannot be read by their names now,
// where they are not known again by their places (NamesNow): one of these names
// has gone to a disk that the migration leaves out. Its content would be
// written over the copy of the disk that had the name. nil when that is not so
// of any disk. left: the places of the disks left out, by their names then.
func LeftOutNow(places, left map[string]string, disks []Disk) error {
	for _, d := range disks {
		place, ours := places[d.Name]
		if !ours || d.Place == "" || d.Place == place {
			continue
		}
		for name, p := range left {
			if p == d.Place {
				return fmt.Errorf("the disk that this migration copies as %s is not on this machine now: %s is now the name of the disk that was %s when the migration was set up, and that one is left out. Nothing was read, so that it is not written over the copy of the other. "+
					"Put the missing disk back as it was and copy again. If the change is meant, remove this migration and add the machine again, so that the new VM is made for the disks it has now", d.Name, d.Name, name)
			}
		}
	}
	return nil
}

// OrderBootFirst marks the boot disk and moves it to the front, keeping the
// order of the others, then renumbers. If the platform already marked a disk
// (Boot), that wins; otherwise the first disk whose content is bootable;
// otherwise the first disk.
func OrderBootFirst(disks []Disk) []Disk {
	if len(disks) == 0 {
		return disks
	}
	pick := -1
	for i, d := range disks {
		if d.Boot {
			pick = i
			break
		}
	}
	if pick < 0 {
		for i, d := range disks {
			if d.Bootable {
				pick = i
				break
			}
		}
	}
	if pick < 0 {
		pick = 0
	}
	out := make([]Disk, 0, len(disks))
	b := disks[pick]
	b.Boot = true
	out = append(out, b)
	for i, d := range disks {
		if i != pick {
			d.Boot = false
			out = append(out, d)
		}
	}
	for i := range out {
		out[i].Index = i
	}
	return out
}

// GuessFirmware is used when no operating system can be asked (image files,
// cold sources). A GPT disk with an EFI system partition means UEFI, unless
// it also has a BIOS boot partition: such a disk boots either way and BIOS
// is the safer choice.
func GuessFirmware(disks []Disk) string {
	for _, d := range disks {
		if d.Table == "gpt" && d.HasESP && !d.BIOSBoot {
			return "uefi"
		}
	}
	return "bios"
}

// HasTPM: the source has a TPM (of either version).
func (m *Machine) HasTPM() bool { return m.TPM == "2.0" || m.TPM == "1.2" }
