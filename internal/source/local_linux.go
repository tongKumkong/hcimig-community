//go:build linux

package source

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/ownthread"
	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

func readTrim(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func localOS() (osName, kernel string, memMB int64) {
	kernel = readTrim("/proc/sys/kernel/osrelease")
	if f, err := os.Open("/etc/os-release"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "PRETTY_NAME=") {
				osName = strings.Trim(strings.TrimPrefix(sc.Text(), "PRETTY_NAME="), `"'`)
			}
		}
		f.Close()
	}
	for _, p := range []string{"/etc/redhat-release", "/etc/SuSE-release", "/etc/issue"} {
		if osName != "" {
			break
		}
		if s := readTrim(p); s != "" {
			osName = strings.TrimSpace(strings.Split(s, "\n")[0])
		}
	}
	if osName == "" {
		osName = "Linux"
	}
	if f, err := os.Open("/proc/meminfo"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) >= 2 && fs[0] == "MemTotal:" {
				kb, _ := strconv.ParseInt(fs[1], 10, 64)
				memMB = (kb + 1023) / 1024
			}
		}
		f.Close()
	}
	memMB = installedOr(installedMemMB("/sys/devices/system/memory"), memMB)
	return
}

// installedMemMB is the memory the machine was given, counted from the
// kernel's memory blocks. MemTotal leaves out what the kernel keeps for
// itself (a 4 GiB machine reports about 3.6), so the new VM would be made
// smaller than the source. 0 when the kernel does not show its blocks.
func installedMemMB(dir string) int64 {
	bs, err := strconv.ParseInt(readTrim(dir+"/block_size_bytes"), 16, 64)
	if err != nil || bs <= 0 {
		return 0
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var n int64
	for _, e := range ents {
		name := e.Name()
		if !strings.HasPrefix(name, "memory") {
			continue
		}
		if _, err := strconv.Atoi(name[len("memory"):]); err != nil {
			continue
		}
		if readTrim(dir+"/"+name+"/online") == "1" {
			n++
		}
	}
	return n * bs >> 20
}

// localTPM: whether this machine has a TPM, as the kernel shows it.
func localTPM() string { return tpmFromSys("/sys/class/tpm") }

func localFirmware() string {
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		return "uefi"
	}
	return "bios"
}

// localNICs lists interfaces backed by a device (physical or virtual
// hardware), not bridges, bonds, tunnels or containers: those are followed
// down to their cards (nicstack.go).
func localNICs() ([]inventory.NIC, []string, []cardFacts) {
	var ifs []netIf
	routers, leased := DefaultRouters(), leasedAddrs()
	l, _ := net.Interfaces()
	for _, i := range l {
		if len(i.HardwareAddr) != 6 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		n := netIf{name: i.Name, mac: i.HardwareAddr.String(), gw: routers[i.Name], leased: leased[i.Index], down: i.Flags&net.FlagUp == 0}
		if addrs, err := i.Addrs(); err == nil {
			for _, a := range addrs {
				n.addrs = append(n.addrs, a.String())
			}
		}
		ifs = append(ifs, n)
	}
	nics, notes := nicStack{root: "/", perm: permMAC}.nics(ifs)
	facts := make([]cardFacts, len(nics))
	for i, n := range nics {
		facts[i] = sysCard("/sys/class/net", n.Name)
	}
	return nics, notes, facts
}

// leasedAddrs: by interface index, the first IPv4 address that is there for a time only. A DHCP
// client sets the time of its lease with the address, and the kernel does not call it
// permanent then. Clients that set none (busybox, those of the time before Linux 3.9) are not
// seen here.
func leasedAddrs() map[int]string {
	const permanent = 0x80 // IFA_F_PERMANENT
	rib, err := syscall.NetlinkRIB(syscall.RTM_GETADDR, syscall.AF_INET)
	if err != nil {
		return nil
	}
	msgs, err := syscall.ParseNetlinkMessage(rib)
	if err != nil {
		return nil
	}
	out := map[int]string{}
	for i := range msgs {
		if msgs[i].Header.Type != syscall.RTM_NEWADDR || len(msgs[i].Data) < syscall.SizeofIfAddrmsg {
			continue
		}
		a := (*syscall.IfAddrmsg)(unsafe.Pointer(&msgs[i].Data[0]))
		if a.Family != syscall.AF_INET || a.Flags&permanent != 0 || out[int(a.Index)] != "" {
			continue
		}
		attrs, err := syscall.ParseNetlinkRouteAttr(&msgs[i])
		if err != nil {
			continue
		}
		for _, x := range attrs {
			if x.Attr.Type == syscall.IFA_LOCAL && len(x.Value) == 4 {
				out[int(a.Index)] = net.IP(x.Value).String()
			}
		}
	}
	return out
}

// permMAC asks a card's driver for the address the card was built with
// ("": it does not say).
func permMAC(card string) string {
	const (
		siocEthtool       = 0x8946
		ethtoolGPermAddr  = 0x20
		cmdAndSize, bytes = 8, 32
	)
	if len(card) > 15 {
		return ""
	}
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return ""
	}
	defer syscall.Close(fd)
	var ask [cmdAndSize + bytes]byte // struct ethtool_perm_addr
	*(*uint32)(unsafe.Pointer(&ask[0])) = ethtoolGPermAddr
	*(*uint32)(unsafe.Pointer(&ask[4])) = bytes
	var ifr struct { // struct ifreq
		name [16]byte
		data unsafe.Pointer
		_    [16]byte
	}
	copy(ifr.name[:], card)
	ifr.data = unsafe.Pointer(&ask[0])
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), siocEthtool, uintptr(unsafe.Pointer(&ifr))); e != 0 {
		return ""
	}
	mac := net.HardwareAddr(ask[cmdAndSize : cmdAndSize+6]).String()
	if *(*uint32)(unsafe.Pointer(&ask[4])) != 6 || mac == "00:00:00:00:00:00" || mac == "ff:ff:ff:ff:ff:ff" {
		return ""
	}
	return mac
}

func localHardware() *inventory.Hardware { return inventory.ReadHardware("") }

var skipPrefixes = []string{"loop", "ram", "zram", "dm-", "md", "sr", "fd", "nbd", "zd", "pmem", "mtdblock", "rbd"}

func localDisks(o *Options) ([]inventory.Disk, error) {
	out, err := listDisks(sysBlock, "/dev", "/proc/self/mountinfo", o)
	if err != nil {
		return nil, err
	}
	// Ask the running system which disk it booted from.
	boot := map[string]bool{}
	for _, mp := range []string{"/boot/efi", "/boot", "/"} {
		if dev := mountSource(mp); dev != "" {
			for _, w := range wholeDisks(dev, 0) {
				boot[w] = true
			}
			if len(boot) > 0 {
				break
			}
		}
	}
	for i := range out {
		if boot[sysDev(sysBlock, out[i].Name)] && out[i].Bootable {
			out[i].Boot = true
			break
		}
	}
	var starts map[string]bool
	if runs := systemDisks(); len(runs) > 0 {
		starts = map[string]bool{}
		for _, d := range out {
			starts[d.Name] = runs[sysDev(sysBlock, d.Name)]
		}
	}
	asideUSB(out, starts, joined(sysBlock, out), o)
	return out, nil
}

// localShares: the folders that this machine shares through Samba.
func localShares() []sharedFolder { return sambaShares("/") }

// folderDisks: the disks that a folder lies on, by their names. The folder itself is
// not looked at: one on a network share whose server is gone would never answer.
func folderDisks(path string) (out []string) {
	for _, n := range wholeDisks(mountOf(readTrim(mountInfo), path), 0) {
		out = append(out, strings.ReplaceAll(n, "!", "/"))
	}
	return out
}

// mountOf: what is mounted where the folder path lies, by the list of mounts info.
// Of several at one place the last one covers the others.
func mountOf(info, path string) (what string) {
	path = filepath.Clean(path)
	at := 0
	for _, l := range strings.Split(info, "\n") {
		where, fs, _ := strings.Cut(l, " - ") // "47 28 8:17 / /mnt/usb rw,relatime shared:1", "ext4 /dev/sdb1 rw"
		w, f := strings.Fields(where), strings.Fields(fs)
		if len(w) < 5 || len(f) < 2 {
			continue
		}
		p := unescapeMount(w[4])
		if (p == path || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/")) && len(p) >= at {
			at, what = len(p), unescapeMount(f[1])
		}
	}
	return what
}

// systemDisks: the disks, by their names in /sys/block, under the file systems
// that the running system starts from.
func systemDisks() map[string]bool {
	out := map[string]bool{}
	for _, mp := range []string{"/", "/usr", "/boot", "/boot/efi", "/efi"} {
		if dev := mountSource(mp); dev != "" {
			for _, w := range wholeDisks(dev, 0) {
				out[w] = true
			}
		}
	}
	return out
}

// listDisks: the disks among the block devices in sysBlock, and the views of
// them (inventory.Disk.View; blockdev_linux.go).
func listDisks(sysBlock, dev, mountinfo string, o *Options) ([]inventory.Disk, error) {
	ents, err := os.ReadDir(sysBlock)
	if err != nil {
		return nil, err
	}
	mpath, isPath := mpathDisks(sysBlock, ents, o)
	var out []inventory.Disk
	for _, e := range ents {
		name := e.Name()
		skip := false
		for _, p := range skipPrefixes {
			if strings.HasPrefix(name, p) {
				skip = true
			}
		}
		paths := mpath[name]
		if isPath[name] || (skip && len(paths) == 0) {
			continue
		}
		sys := filepath.Join(sysBlock, name)
		if hiddenDev(sys) {
			continue
		}
		sectors, _ := strconv.ParseInt(readTrim(sys+"/size"), 10, 64)
		if sectors <= 0 {
			continue
		}
		d := inventory.Disk{
			Name:      strings.ReplaceAll(name, "!", "/"),
			Size:      sectors * 512,
			Removable: readTrim(sys+"/removable") == "1",
		}
		hw := sys
		if len(paths) > 0 {
			d.Name = "mapper/" + readTrim(sys+"/dm/name")
			hw, name = filepath.Join(sysBlock, paths[0]), paths[0]
		}
		d.Model = strings.TrimSpace(readTrim(hw+"/device/vendor") + " " + readTrim(hw+"/device/model"))
		d.Path = dev + "/" + d.Name
		d.Place, d.Serial = diskPlace(sys, d.Name), diskSerial(hw)
		d.SectorSize, _ = strconv.Atoi(readTrim(sys + "/queue/logical_block_size"))
		if d.SectorSize == 0 {
			d.SectorSize = 512
		}
		switch {
		case strings.HasPrefix(name, "vd"):
			d.Bus = "virtio"
		case strings.HasPrefix(name, "nvme"):
			d.Bus = "nvme"
		case strings.HasPrefix(name, "xvd"):
			d.Bus = "xen"
		case strings.HasPrefix(name, "hd"):
			d.Bus = "ide"
		default:
			d.Bus = "scsi"
		}
		if inventory.OnUSB(hw) {
			d.Bus = "usb"
		}
		if f, err := os.Open(d.Path); err == nil {
			// The stick or virtual disk this machine was started from (a
			// physical server as a source): not one of its disks.
			if inventory.IsBootImage(f) {
				f.Close()
				continue
			}
			d.Table, d.HasESP, d.Bootable, d.BIOSBoot = inventory.ProbeDisk(f, d.SectorSize)
			d.Encrypted = inventory.ProbeEncrypted(f, d.SectorSize)
			f.Close()
		} else {
			o.logf("cannot open %s: %v (are you root?)", d.Path, err)
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return natLess(out[i].Name, out[j].Name) })
	markViews(sysBlock, dev, mountinfo, out)
	ownSerials(sysBlock, out)
	return followPlaces(out, o, natLess)
}

// diskSerial is the serial number the disk behind sys gives, "" for none: a VirtIO or
// NVMe disk as the kernel shows it, a SCSI or SATA disk in its page 80h (Linux 3.15).
func diskSerial(sys string) string {
	for _, f := range []string{"/serial", "/device/serial"} {
		if s := readTrim(sys + f); s != "" {
			return s
		}
	}
	b, err := os.ReadFile(sys + "/device/vpd_pg80")
	if err != nil || len(b) < 4 {
		return ""
	}
	if n := 4 + int(b[2])<<8 + int(b[3]); n < len(b) {
		b = b[:n]
	}
	s := strings.Trim(string(b[4:]), " \x00")
	if strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r > '~' }) >= 0 {
		return ""
	}
	return s
}

// ownSerials: a VirtIO disk is known by its serial number where its platform
// gives each disk one of its own. It stays with the disk when the platform
// counts the places anew after another disk was taken away.
func ownSerials(sysBlock string, disks []inventory.Disk) {
	of, n := map[int]string{}, map[string]int{}
	for i, d := range disks {
		if d.Bus == "virtio" {
			of[i] = readTrim(filepath.Join(sysBlock, sysDev(sysBlock, d.Name), "serial"))
			n[of[i]]++
		}
	}
	for i, s := range of {
		if s != "" && n[s] == 1 {
			disks[i].Place = "serial " + s
		}
	}
}

// diskPlace: what stays with a disk over a restart (inventory.Disk.Place). The
// kernel looks at SCSI, SATA and NVMe disks all at once (5.3 and later) and
// names them as they answer: sdb can be another disk at every start. VirtIO disks
// have their names in the order of their places: one that is added before
// others moves theirs. The names of the other kinds stay.
func diskPlace(sys, name string) string {
	p, _ := filepath.EvalSymlinks(sys)
	if i := strings.LastIndex(p, "/virtio"); i > 0 && strings.HasPrefix(name, "vd") {
		return p[:i] // ".../0000:00:0a.0" of ".../0000:00:0a.0/virtio3/block/vda"
	}
	if !strings.HasPrefix(name, "sd") && !strings.HasPrefix(name, "nvme") {
		return name
	}
	for _, f := range []string{"/device/wwid", "/wwid"} {
		if id := readTrim(sys + f); id != "" {
			return id
		}
	}
	// No id (VMware shows a VM none unless it is told to): the controller and
	// the disk's address on it, ".../host2/target2:0:1/2:0:1:0/block/sdb"
	// without the number of the host, which is given anew as well. With more
	// than that between the two (SAS, FC, iSCSI), or a controller that has only
	// a number itself, nothing is known to stay.
	e := strings.Split(p, "/")
	n := len(e)
	if n < 7 || !strings.HasPrefix(e[n-5], "host") || !strings.HasPrefix(e[n-4], "target") || strings.HasPrefix(e[n-6], "vmbus_") {
		return ""
	}
	i := strings.IndexByte(e[n-3], ':')
	if i < 0 {
		return ""
	}
	return strings.Join(e[:n-5], "/") + e[n-3][i:]
}

// localNotes lists things an operator should know before migrating this
// machine: storage that is not copied, and storage that needs a decision.
func localNotes(disks []inventory.Disk) []string {
	var notes, net []string
	if f, err := os.Open("/proc/self/mounts"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			fs := strings.Fields(sc.Text())
			if len(fs) < 3 {
				continue
			}
			switch fs[2] {
			case "nfs", "nfs4", "cifs", "smb3", "smbfs", "glusterfs", "ceph", "lustre", "gfs2", "ocfs2", "fuse.sshfs", "9p":
				net = append(net, fs[1]+" ("+fs[2]+" "+fs[0]+")")
				if fs[2] == "gfs2" || fs[2] == "ocfs2" {
					notes = append(notes, "cluster filesystem "+fs[2]+" on "+fs[1]+": the disk under it is shared with other nodes; do not copy it from every node")
				}
			}
		}
		f.Close()
	}
	if len(net) > 0 {
		notes = append(notes, "network mounts are not copied; the new VM reconnects to them if it can reach the server: "+strings.Join(net, ", "))
	}
	for _, d := range disks {
		if f, err := os.Open(d.Path); err == nil {
			f.Close()
		} else if !os.IsPermission(err) {
			notes = append(notes, "disk "+d.Name+" ("+transfer.Human(d.Size)+") cannot be opened ("+err.Error()+"): every copy that includes it will end with this error. Leave it out when you add this machine, if nothing on it is needed")
		}
		sys := filepath.Join(sysBlock, sysDev(sysBlock, d.Name))
		if softDev(sys) {
			notes = append(notes, "disk "+d.Name+" ("+transfer.Human(d.Size)+"): the system names no hardware behind it. If it is another way to what lies on the disks listed here (DRBD, PowerPath), leave it out when you add this machine: its data arrives with them")
		}
		how := ". Without the system's multipath service a LUN with several paths shows up as several disks: then leave out all but one"
		if paths := mpathPaths(sys); len(paths) > 0 {
			how = ". It is read through the system's multipath service (" + strconv.Itoa(len(paths)) + " paths: " + strings.Join(paths, ", ") + ")"
			sys = filepath.Join(sysBlock, paths[0])
		}
		if tgt, _ := filepath.EvalSymlinks(sys + "/device"); strings.Contains(tgt, "/session") || strings.Contains(tgt, "/rport-") {
			kind := "iSCSI"
			if strings.Contains(tgt, "/rport-") {
				kind = "Fibre Channel"
			}
			l := "disk " + d.Name + " (" + transfer.Human(d.Size) + ") lies on a SAN (" + kind + "). It is copied like a local disk. If the new VM is to use the SAN itself, leave this disk out when you add this machine" + how
			if kind == "iSCSI" {
				l += ". Copied, the new VM no longer signs in to its target by itself"
			}
			notes = append(notes, l)
		}
	}
	if p := clusterHere(); p != "" && !ownDisksCluster() {
		notes = append(notes, "cluster software is configured here ("+p+"): shared disks and the other nodes need a migration plan of their own. What another node writes to a shared disk is in no record of this machine: when such a disk was with another node, make a copy after it is mounted here again, before the cutover")
	}
	have := map[string]bool{}
	for _, d := range disks {
		have[d.Name] = true
	}
	var sets []mdSet
	for _, s := range mdSets("/sys") {
		for _, d := range s.Disks {
			if have[d] {
				sets = append(sets, s) // one on disks on USB that stay aside is not copied
				break
			}
		}
	}
	notes = append(notes, mdNotes(sets)...)
	notes = append(notes, hardwareBoundNotes()...)
	notes = append(notes, lowSpaceNotes(freeBytes)...)
	return notes
}

// toolsNeedFree: what the platform's guest tools need free to unpack and
// install at the first start of the new VM. On a CentOS 6.6 whose root file
// system was full the install failed at unpacking with nothing said before
// the cutover (the lab, 2026-12-05).
const toolsNeedFree = 300 << 20

// freeBytes: free bytes of the file system that holds path, and an id that
// is the same for two paths on one file system.
func freeBytes(path string) (free int64, fsid string, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, "", false
	}
	return int64(st.Bavail) * int64(st.Bsize), fmt.Sprint(st.Fsid, st.Blocks), true
}

// lowSpaceNotes: the file systems the guest tools are unpacked and
// installed on have little room. The disks are copied as they are, so the
// new VM has the same room.
func lowSpaceNotes(free func(string) (int64, string, bool)) []string {
	var notes []string
	seen := map[string]bool{}
	for _, p := range []string{"/", "/var/lib"} {
		n, id, ok := free(p)
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		if n < toolsNeedFree {
			notes = append(notes, fmt.Sprintf("the file system of %s has only %s free: the new VM will have the same, and the platform's guest tools need about %s there to install at its first start. Free some space before the cutover, or install the tools yourself afterwards", p, transfer.Human(n), transfer.Human(toolsNeedFree)))
		}
	}
	return notes
}

// localAliases records the device names that carry this hardware's identity
// (serial number, controller position) for the selected disks and their
// partitions. They vanish on the new hardware; the cutover rewrites
// references to them, and needs this list to know what each one was.
func localAliases(disks []inventory.Disk) map[string]string {
	mine := map[string]bool{}
	for _, d := range disks {
		mine[filepath.Base(strings.ReplaceAll(d.Name, "/", "!"))] = true
	}
	out := map[string]string{}
	parts := mpathParts(sysBlock, disks)
	for dm, p := range parts {
		out["/dev/mapper/"+readTrim(filepath.Join(sysBlock, dm, "dm/name"))] = p
	}
	for _, dir := range []string{"/dev/disk/by-id", "/dev/disk/by-path"} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if len(out) >= 4096 {
				return out
			}
			tgt, err := filepath.EvalSymlinks(filepath.Join(dir, e.Name()))
			if err != nil || !strings.HasPrefix(tgt, "/dev/") {
				continue
			}
			k := strings.TrimPrefix(tgt, "/dev/")
			if p := parts[k]; p != "" {
				out[filepath.Join(dir, e.Name())] = p
				continue
			}
			sys := "/sys/class/block/" + strings.ReplaceAll(k, "/", "!")
			disk := filepath.Base(sys)
			if _, err := os.Stat(sys + "/partition"); err == nil {
				if real, err := filepath.EvalSymlinks(sys); err == nil {
					disk = filepath.Base(filepath.Dir(real))
				}
			}
			if mine[disk] {
				out[filepath.Join(dir, e.Name())] = k
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// hardwareBoundNotes points out configuration that names the old hardware:
// what the cutover fixes by itself, and what somebody has to look at.
func hardwareBoundNotes() []string {
	var notes []string
	grepAny := func(files []string, words ...string) (hit []string) {
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil || len(b) > 4<<20 {
				continue
			}
			for _, line := range strings.Split(string(b), "\n") {
				t := strings.TrimSpace(line)
				if t == "" || strings.HasPrefix(t, "#") {
					continue
				}
				for _, w := range words {
					if strings.Contains(t, w) {
						hit = append(hit, f)
						break
					}
				}
				if len(hit) > 0 && hit[len(hit)-1] == f {
					break
				}
			}
		}
		return hit
	}
	if hit := grepAny([]string{"/etc/fstab", "/etc/crypttab", "/etc/default/grub", "/boot/grub/menu.lst", "/boot/grub2/grub.cfg", "/boot/grub/grub.cfg"},
		"/dev/disk/by-id/", "/dev/disk/by-path/"); len(hit) > 0 {
		notes = append(notes, strings.Join(hit, ", ")+" names disks by serial number or by their place on the controller. The new VM's disks have other names: hcimig writes UUID= there at the cutover")
	}
	rules, _ := filepath.Glob("/etc/udev/rules.d/*.rules")
	var hit []string
	for _, f := range rules {
		if b, err := os.ReadFile(f); err == nil && len(b) <= 4<<20 && diskRules(string(b)) {
			hit = append(hit, f)
		}
	}
	if len(hit) > 0 {
		notes = append(notes, "rules of udev give disks their names or owners by serial number here ("+strings.Join(hit, ", ")+
			"), as Oracle ASM and raw devices often have it. For partitions hcimig adds rules that fit the new VM. Those for whole disks: check them on the new VM after the cutover")
	}
	if _, err := os.Stat("/etc/sysconfig/oracleasm"); err == nil {
		notes = append(notes, "Oracle ASMLib finds its disks by labels that are on the disks, so they come along. After the cutover, check on the new VM that all disk groups are mounted")
	}
	return notes
}

var (
	udevDisk   = regexp.MustCompile(`SUBSYSTEMS?=="block"|KERNELS?=="[^"]*(\bsd|\bhd|\bvd|\bxvd|\bdm-|\bnvme|\bemcpower|\bcciss)`)
	udevSerial = regexp.MustCompile(`ID_(SCSI_)?SERIAL|ID_WWN|ATTRS?\{(serial|wwid|wwn)\}`)
)

// diskRules: does this file of udev rules know a disk by its number? Many rules know a USB
// device so (a modem, a serial converter), and snapd writes one of those on every Ubuntu.
func diskRules(file string) bool {
	onlyDisks := false // rules after SUBSYSTEM!="block", GOTO="end"
	for _, l := range strings.Split(strings.ReplaceAll(file, "\\\n", " "), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		onlyDisks = onlyDisks || strings.Contains(l, `SUBSYSTEM!="block"`)
		if strings.Contains(l, "scsi_id") || strings.Contains(l, "oracleasm") || strings.Contains(l, "ENV{DM_UUID}") ||
			udevSerial.MatchString(l) && (onlyDisks || udevDisk.MatchString(l)) {
			return true
		}
	}
	return false
}

// mountSource returns the device mounted at mp.
func mountSource(mp string) string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return ""
	}
	defer f.Close()
	dev := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) >= 2 && fs[1] == mp && strings.HasPrefix(fs[0], "/dev/") {
			dev = fs[0]
		}
	}
	return dev
}

// wholeDisks resolves a device (partition, LVM volume, md array) to the
// names of the whole disks underneath it, as they appear in /sys/block. For a
// disk with several paths it names both, the disk and its paths.
func wholeDisks(dev string, depth int) []string {
	if depth > 6 {
		return nil
	}
	var st syscall.Stat_t
	if err := syscall.Stat(dev, &st); err != nil {
		return nil
	}
	major, minor := (st.Rdev>>8)&0xfff, (st.Rdev&0xff)|((st.Rdev>>12)&0xfff00)
	sys, err := filepath.EvalSymlinks(fmt.Sprintf("/sys/dev/block/%d:%d", major, minor))
	if err != nil {
		return nil
	}
	if slaves, _ := os.ReadDir(sys + "/slaves"); len(slaves) > 0 {
		var out []string
		for _, s := range slaves {
			out = append(out, wholeDisks("/dev/"+strings.ReplaceAll(s.Name(), "!", "/"), depth+1)...)
		}
		if len(mpathPaths(sys)) > 0 {
			out = append(out, filepath.Base(sys))
		}
		return out
	}
	if _, err := os.Stat(sys + "/partition"); err == nil {
		return []string{filepath.Base(filepath.Dir(sys))}
	}
	return []string{filepath.Base(sys)}
}

// natLess orders sda < sdb < sdaa and nvme0n1 < nvme0n2 < nvme1n1.
func natLess(a, b string) bool {
	if len(a) != len(b) && strings.TrimRight(a, "0123456789") == a && strings.TrimRight(b, "0123456789") == b {
		return len(a) < len(b)
	}
	return a < b
}

// ShadowBusy: shadow copies are a Windows matter.
func ShadowBusy(Options, time.Duration) error { return nil }

func openLocal(s *Session, o *Options) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("reading raw disks needs root")
	}
	direct := true
	for _, info := range s.Machine.Disks {
		// Direct I/O keeps hundreds of gigabytes of reads out of the page
		// cache of a production machine. Fall back to buffered reads where
		// the device does not support it.
		f, err := os.OpenFile(info.Path, os.O_RDONLY|syscall.O_DIRECT, 0)
		if err != nil {
			direct = false
			f, err = os.OpenFile(info.Path, os.O_RDONLY, 0)
		}
		if err != nil {
			return fmt.Errorf("open %s: %v", info.Path, err)
		}
		d := &transfer.FileDisk{F: f, DiskInfo: info}
		ld := &localDisk{FileDisk: d}
		for _, b := range info.Blank {
			ld.blank = append(ld.blank, transfer.Extent{Offset: b.Offset, Length: b.Length})
			o.logf("%s: %s (%s) is not read and arrives as zeros: what it held is copied as the plain disk %s", info.Name, b.Name, transfer.Human(b.Length), b.Of)
		}
		sort.Slice(ld.blank, func(i, j int) bool { return ld.blank[i].Offset < ld.blank[j].Offset })
		if p := info.Plain; p != nil {
			o.logf("%s: the content of the %s set, read from %s as one plain disk (%s); its members on %s are not copied", info.Name, p.Level, p.Dev, transfer.Human(info.Size), strings.Join(p.Under, ", "))
		}
		s.Disks = append(s.Disks, ld)
		s.onClose(d.Close)
	}
	// An md RAID set with one of its disks left out of this migration
	// arrives incomplete: said at every copy. Not for a set that travels
	// as a plain disk, or whose members were left empty for one.
	have := map[string]bool{}
	for _, info := range s.Machine.Disks {
		have[info.Name] = true
	}
	plain := map[string]bool{}
	if o.Plain && s.Machine.Plain != nil {
		for _, c := range s.Machine.Plain.Changes {
			plain[c.Disk] = true
		}
	}
	var asIs []mdSet
	for _, set := range mdSets("/sys") {
		if !plain[set.Name] {
			asIs = append(asIs, set)
		}
	}
	for _, w := range mdLeftOut(asIs, have) {
		o.logf("WARNING: %s", w)
	}
	// Write tracking starts with the first pass and keeps running between
	// passes; a disk joins it before anything is cut.
	var tr *track.Tracker
	if o.TrackWrites {
		tr = localTracker(o)
	}
	var tracked []*localDisk
	if tr != nil {
		for _, sd := range s.Disks {
			d := sd.(*localDisk)
			// A RAID set read as a plain disk is recorded on the set's own
			// device (/sys/block/mdN): everything that changes what the set
			// holds reaches it as a write to that device, from a file
			// system, a partition of the set or LVM on it, and the kernel
			// counts those writes there, so the record is checked like any
			// other disk's. What md itself writes to the members (a
			// rebuild, its superblocks) does not change what the set holds
			// and is not asked for.
			d.trackAs = trackedAs(d.DiskInfo)
			if d.trackAs != d.DiskInfo.Name {
				o.logf("write tracking: %s is read from %s, so what is written to %s is its record", d.DiskInfo.Name, d.DiskInfo.Path, d.trackAs)
			}
			if err := tr.Add(d.trackAs); err != nil {
				trackingOff(o, d.DiskInfo.Name, err)
				d.compareAll, d.whyNot = true, err.Error()
				continue
			}
			tracked = append(tracked, d)
		}
	}
	// The end of a final copy of a running machine (transfer/settle.go). A
	// pause of all writes that was asked for is made there, for the moment
	// that is left to read, when every disk's writes are recorded until then.
	// Services are stopped there too, but never within a pause: they could
	// not end on file systems that take no writes.
	settles := o.Final && !s.Machine.BootImage
	recorded := settles && direct && len(tracked) == len(s.Disks)
	late := recorded && o.Freeze && o.LatePause && len(pausable()) > 0
	s.LateStop = recorded && o.Stop != nil && (late || !o.Freeze)
	paused := false
	pause := func() error {
		if o.Turn != nil {
			if err := o.Turn(); err != nil {
				return err
			}
		}
		thaw, held, err := freezeAll(o)
		if err != nil {
			return err
		}
		s.Held, paused = held, held != nil
		s.onClose(func() error { thaw(); return nil })
		return nil
	}
	// hold does what is not left for the end of the copy.
	hold := func() error {
		if o.Stop != nil && !s.LateStop {
			if err := o.Stop(); err != nil {
				return err
			}
		}
		if o.Freeze && !late {
			return pause()
		}
		flushOnly(o)
		return nil
	}
	if err := hold(); err != nil {
		return err
	}
	// The cut that this pass's written areas are counted from, and the
	// state of each disk (see writeState). Both come before the pass reads
	// anything, and AFTER the freeze: freezing writes out what the
	// filesystems still held in memory. A cut before that would leave those
	// writes in the generation that ends, which this pass does not read
	// (it reads the areas of the generation before) and the next pass does
	// not ask for; a state named before that would call a disk unchanged
	// that is about to change.
	cut := func() (all bool) {
		names := make([]string, len(tracked))
		for i, d := range tracked {
			names[i] = d.trackAs
		}
		all = true
		toks, errs := tr.CutDisks(names)
		for i, d := range tracked {
			var rep *track.Replaced
			if errors.As(errs[i], &rep) {
				// The device under this name was replaced (a RAID set
				// stopped and put together again): it is tracked anew
				// right here, before this pass reads, so that only this
				// pass compares it in full. Seen on the lab: two sets
				// that swapped their numbers were compared in full in
				// every later pass.
				o.logf("write tracking: %v", rep)
				if err := tr.Add(d.trackAs); err != nil {
					errs[i] = err
				} else {
					toks[i], errs[i] = tr.Cut(d.trackAs)
				}
			}
			if errs[i] != nil {
				trackingOff(o, d.DiskInfo.Name, errs[i])
				d.tracker, d.change, d.compareAll, d.whyNot = nil, "", true, errs[i].Error()
				all = false
				continue
			}
			d.tracker, d.change = tr, toks[i]
		}
		return all
	}
	if len(tracked) > 0 && !cut() && (late || s.LateStop) {
		// A disk's writes are not recorded after all: the services have to
		// be stopped, and the pause has to last, for as long as the copy.
		late, s.LateStop = false, false
		if err := hold(); err != nil {
			return err
		}
		cut()
	}
	if clusterHere() != "" {
		threads := mountThreads("/proc")
		for _, d := range tracked {
			d.mounted = lastMount(threads, sysBlock, sysName(d.trackAs))
		}
	}
	for _, sd := range s.Disks {
		if d, ok := sd.(*localDisk); ok {
			// A disk the tracker gave up on is compared in full, as its line
			// says: the reason is often that the kernel does not count its
			// writes, and then unmoved counters are no proof either. Nor are
			// they where a program wrote with commands of its own.
			if !d.compareAll && (d.tracker == nil || !d.tracker.OwnWrites(d.trackAs)) {
				d.state = diskState(sysBlock, d.DiskInfo)
			}
		}
	}
	// unrecorded: why it is not known what is written to a disk while this
	// copy reads ("": it is recorded).
	unrecorded := func(d *localDisk) string {
		switch {
		case !direct:
			// Read again through the system's memory it could show what was
			// there before.
			return "this machine's disks cannot be read past its memory"
		case d.change != "":
			return ""
		case d.whyNot == "" && tr == nil:
			return trackingWhyNot()
		}
		return d.whyNot
	}
	if o.TrackWrites && !s.Machine.BootImage {
		s.Live = true
		for _, sd := range s.Disks {
			d := sd.(*localDisk)
			if why := unrecorded(d); why != "" {
				s.Unrecorded = append(s.Unrecorded, d.DiskInfo.Name+" ("+why+")")
			}
		}
	}
	// What the mounted file systems call free is left out (fsmap.go) by a copy
	// that another one follows, and by a final one whose end reads again what was
	// written while it ran.
	if !s.Machine.BootImage && !paused && (!o.Final || o.TrackWrites && !o.NoRecord && len(s.Unrecorded) == 0) {
		for _, sd := range s.Disks {
			d := sd.(*localDisk)
			d.free = func() []transfer.Extent { return freeOn(trackedAs(d.DiskInfo), o.logf) }
			d.onlyWhole = o.Final && !o.Audit
		}
	}
	if settles {
		z := &settler{step: tr.Step, flush: syncFor, late: late, allHeld: paused && len(unheld()) == 0,
			room: func() int64 { return roomFor(memAvailable(readTrim("/proc/meminfo"))) },
			whole: func() error {
				return flushDisks(readTrim(mountInfo), s.Disks, besides(sysBlock, s.Disks), flushOne, syncAll)
			},
			freeze: func() (func(), func() error, error) { return freezeAll(o) }}
		for _, sd := range s.Disks {
			d := sd.(*localDisk)
			q := settleDisk{name: d.DiskInfo.Name, as: trackedAs(d.DiskInfo), cut: d.change, why: unrecorded(d), opened: d.state, wants: d.notBlank}
			if q.why != "" {
				q.cut = ""
			}
			z.disks = append(z.disks, q)
		}
		z.state = func(i int) string { return diskState(sysBlock, s.Disks[i].(*localDisk).DiskInfo) }
		z.past = pastPause(sysBlock, "/proc", z.disks)
		s.Settle, s.LatePause = z, late
		if late {
			s.Held = z.stillHeld
			s.onClose(func() error { z.Resume(false); return nil })
		}
		if o.Freeze {
			if l := unheld(); len(l) > 0 {
				o.logf("freeze: the pause does not hold %s: such a file system cannot be paused. What is written there meanwhile is read again as long as the writes are recorded", strings.Join(l, ", "))
			}
		}
	}
	return nil
}

func unheld() []string { return notHeld(readTrim("/proc/self/mounts")) }

// freezeSync: how long the flush before a pause is waited for. The pause
// itself writes out what each file system holds; this one keeps it short.
const freezeSync = 30 * time.Second

// syncing is 1 while a flush of syncFor runs.
var syncing int32

var syncAll = syscall.Sync // the tests take another

// syncFor writes out what the file systems hold in memory and waits for it no
// longer than limit; false: it has not ended. One that did not end in time (a
// network mount whose server is gone holds every flush) is not waited for a
// second time.
func syncFor(limit time.Duration) bool {
	if !atomic.CompareAndSwapInt32(&syncing, 0, 1) {
		return false
	}
	done := make(chan struct{})
	go func() { syncAll(); atomic.StoreInt32(&syncing, 0); close(done) }()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// flushShort flushes until little is left to write out: a pause of a file
// system begins with writing out what is left, and every program waits that
// long. So one flush that still runs is waited for, and one that took long is
// followed by another: it went on while new data came. false: not within limit.
func flushShort(limit time.Duration) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); {
		began := time.Now()
		if !syncFor(time.Until(end)) {
			time.Sleep(20 * time.Millisecond) // another one runs, or limit is over
		} else if time.Since(began) < time.Second {
			return true
		}
	}
	return false
}

// trackedAs: the kernel's name of the device a disk is read from, which is
// where its writes are recorded. For all but one case that is the disk's
// own name. A RAID set read as a plain disk keeps the name the migration
// gave it when the system numbers its sets otherwise later
// (inventory.FollowIDs) and is read from the device the system has it on
// now: the record asked for must be that device's. Seen on the lab
// (2026-12-07, two sets that had swapped their numbers): each disk was
// read from the right set and given the other set's record of what was
// written. The check blocks caught it one copy later and everything was
// compared; without them the new VM would have kept stale blocks.
func trackedAs(d inventory.Disk) string {
	if p := d.Plain; p != nil && strings.HasPrefix(p.Dev, "/dev/") && len(p.Dev) > len("/dev/") {
		return strings.TrimPrefix(p.Dev, "/dev/")
	}
	if strings.HasPrefix(d.Name, "mapper/") {
		return sysDev(sysBlock, d.Name)
	}
	return d.Name
}

// localDisk is a disk of this machine with the state of its content named
// (transfer.Stater) and, where the kernel's block trace can be used, the
// areas written since an earlier pass (transfer.ChangeTracker).
type localDisk struct {
	*transfer.FileDisk
	state   string
	tracker *track.Tracker
	change  string // the cut of this pass; "" = not tracked
	mounted uint64 // clusterdisk.go; 0 on a machine without cluster software
	// compareAll: write tracking is not in use for this disk (trackingOff),
	// and whyNot.
	compareAll bool
	whyNot     string
	// trackAs: the name the tracker knows this disk by (trackedAs).
	trackAs string
	// blank: parts that are not copied and read as zeros (the members of
	// sets that travel as plain disks of their own), sorted.
	blank []transfer.Extent
	probe []byte // for ProbeRead, which one goroutine calls
	// free asks what is free on the disk (nil: this copy reads that too),
	// onlyWhole: not when the copy goes by the record of writes. named: what
	// that says was written since the last copy, when it was asked (answered).
	free      func() []transfer.Extent
	onlyWhole bool
	answered  bool
	named     []transfer.Extent
}

// ReadAt answers zeros for the blank parts, whatever the disk holds there.
func (d *localDisk) ReadAt(p []byte, off int64) (int, error) {
	n, err := d.FileDisk.ReadAt(p, off)
	zeroParts(p[:n], off, d.blank)
	return n, err
}

// Allocated (transfer.AllocHinter): a block that lies wholly in a blank
// part is not read at all. No statement for a disk without such parts.
func (d *localDisk) Allocated() ([]transfer.Extent, bool) {
	if len(d.blank) == 0 {
		return nil, false
	}
	var out []transfer.Extent
	at := int64(0)
	for _, b := range d.blank {
		if b.Offset > at {
			out = append(out, transfer.Extent{Offset: at, Length: b.Offset - at})
		}
		if e := b.Offset + b.Length; e > at {
			at = e
		}
	}
	if at < d.DiskInfo.Size {
		out = append(out, transfer.Extent{Offset: at, Length: d.DiskInfo.Size - at})
	}
	return out, true
}

// zeroParts clears the bytes of p (read from offset off) that lie in parts.
func zeroParts(p []byte, off int64, parts []transfer.Extent) {
	for _, b := range parts {
		lo, hi := b.Offset-off, b.Offset+b.Length-off
		if lo < 0 {
			lo = 0
		}
		if hi > int64(len(p)) {
			hi = int64(len(p))
		}
		for i := lo; i < hi; i++ {
			p[i] = 0
		}
	}
}

// diskState: writeState for a disk of the source; for a RAID set read as a
// plain disk, the states of the disks under it together (every write to
// the set is a write to them, and their counters are the ones known to be
// kept by every kernel). The same for a disk with several paths. "" as soon as
// one of them gives no proof.
func diskState(sys string, d inventory.Disk) string {
	kind, under := "mpath v1", mpathPaths(filepath.Join(sys, sysDev(sys, d.Name)))
	if d.Plain != nil {
		kind, under = "plain v1", d.Plain.Under
	} else if len(under) == 0 {
		return writeState(sys, d)
	}
	if len(under) == 0 {
		return ""
	}
	parts := []string{kind, d.Name, strconv.FormatInt(d.Size, 10)}
	for _, u := range under {
		st := writeState(sys, inventory.Disk{Name: u, Size: sysBytes(filepath.Join(sys, sysName(u), "size"))})
		if st == "" {
			return ""
		}
		parts = append(parts, st)
	}
	return strings.Join(parts, "||")
}

// StateToken: two passes that see the same token read the same bytes.
func (d *localDisk) StateToken() string { return withMount(d.state, d.mounted) }

// ProbeRead (transfer.SharedDisk): one small read past the page cache, as a
// database reads.
func (d *localDisk) ProbeRead(off int64) (time.Duration, error) {
	if d.probe == nil {
		d.probe = transfer.AlignedBuf(transfer.ProbeBytes)
	}
	_, took, err := ownthread.ReadAt(d.F, d.probe, off)
	return took, err
}

// DiskLoad (transfer.SharedDisk): what the kernel has counted on the device
// that is read.
func (d *localDisk) DiskLoad() (transfer.DiskLoad, bool) { return loadOf(sysBlock, d.DiskInfo) }

// loadOf: diskLoad of what a disk of the source is read from. The writes to a RAID
// set are those to its disks: for the set itself many kernels count neither how long
// they take nor which are not finished.
func loadOf(sys string, d inventory.Disk) (l transfer.DiskLoad, ok bool) {
	l, ok = diskLoad(sys, trackedAs(d))
	if p := d.Plain; ok && p != nil && len(p.Under) > 0 {
		l.Writes, l.WriteMS, l.Waiting = 0, 0, 0
		for _, u := range p.Under {
			m, counted := diskLoad(sys, u)
			ok, l.Timed = ok && counted, l.Timed && m.Timed
			l.Writes, l.WriteMS, l.Waiting = l.Writes+m.Writes, l.WriteMS+m.WriteMS, l.Waiting+m.Waiting
		}
	}
	return l, ok
}

// diskLoad reads /sys/block/<disk>/stat: sectors read (field 3), writes finished
// (field 5), the ms these took (field 8) and requests that are not finished (field
// 9). Which of those are writes tells the file inflight, where the driver counts it.
// ok is false when the kernel was told not to count.
func diskLoad(sys, name string) (l transfer.DiskLoad, ok bool) {
	dir := filepath.Join(sys, sysName(name))
	if readTrim(filepath.Join(dir, "queue", "iostats")) == "0" {
		return l, false
	}
	f := strings.Fields(readTrim(filepath.Join(dir, "stat")))
	if len(f) < 11 {
		return l, false
	}
	sectors, err1 := strconv.ParseUint(f[2], 10, 64)
	writes, err2 := strconv.ParseUint(f[4], 10, 64)
	l = transfer.DiskLoad{Writes: writes, ReadBytes: sectors * 512}
	ms, err3 := strconv.ParseUint(f[7], 10, 64)
	waiting, err4 := strconv.Atoi(f[8])
	if l.Timed = err3 == nil && err4 == nil; l.Timed {
		l.WriteMS, l.Waiting = uint32(ms), waiting
		if q := strings.Fields(readTrim(filepath.Join(dir, "inflight"))); len(q) == 2 {
			reads, e1 := strconv.Atoi(q[0])
			if w, e2 := strconv.Atoi(q[1]); e1 == nil && e2 == nil && reads+w > 0 {
				l.Waiting = w
			}
		}
	}
	return l, err1 == nil && err2 == nil
}

// ChangeToken names the cut this pass reads from.
// ReadsLive: the disk is read while the machine runs (transfer.LiveReader).
func (d *localDisk) ReadsLive() bool { return true }

func (d *localDisk) ChangeToken() string { return withMount(d.change, d.mounted) }

// ChangedSince returns what was written between an earlier pass's cut and
// this pass's.
func (d *localDisk) ChangedSince(token string) ([]transfer.Extent, error) {
	ext, err := d.AskChangedSince(token)
	d.answered, d.named = err == nil, ext
	return ext, err
}

// AskChangedSince (transfer.ChangeAsker) only asks. A copy that goes on from one
// that did not end does so, and may compare the whole disk all the same: what is
// free is left out then as in any other (FreeAreas).
func (d *localDisk) AskChangedSince(token string) ([]transfer.Extent, error) {
	if d.tracker == nil {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	token, again := mountedSince(token, d.mounted)
	if again {
		return nil, errors.New("this machine is a node of a cluster, and a file system on this disk was mounted here after that copy: another node can have written to the disk before")
	}
	ext, err := d.tracker.Since(d.trackAs, token)
	return d.notBlank(ext), err
}

// FreeAreas (transfer.FreeSpaceHinter): whole blocks that are free in a mounted
// file system. What was written since the last copy is read all the same, and a
// final copy that goes by the record leaves nothing out: a record that proves
// wrong only then has nothing to make it good.
func (d *localDisk) FreeAreas() []transfer.Extent {
	if d.free == nil || d.onlyWhole && d.answered {
		return nil
	}
	free := leftOutFree(d.free(), append(append([]transfer.Extent(nil), d.named...), d.blank...))
	if d.tracker != nil {
		d.tracker.LeftOut(d.trackAs, free)
	}
	return free
}

// notBlank takes the parts that are not copied out of a list of written
// areas: a write to a RAID set shows on its members too, and those are
// zeros on the new VM whatever is written to them.
func (d *localDisk) notBlank(ext []transfer.Extent) []transfer.Extent {
	if len(d.blank) == 0 || len(ext) == 0 {
		return ext
	}
	return subtractExtents(mergeExtents(ext), d.blank)
}

// LiveAreas (transfer.LiveAreaHinter): blocks in which a file system gave
// something up, or that a copy left out as free, and that were not written all
// over since. They read otherwise than what the copies brought, and the record
// missed nothing.
func (d *localDisk) LiveAreas() []transfer.Extent {
	if d.tracker == nil {
		return nil
	}
	return d.tracker.Discarded(d.trackAs)
}

// WrittenSinceCut: what was written since this pass's cut, up to now (a
// new cut; the next pass still asks from this pass's cut, which covers it), and
// what can read otherwise without a write (LiveAreas).
func (d *localDisk) WrittenSinceCut() ([]transfer.Extent, error) {
	if d.tracker == nil || d.change == "" {
		return nil, errors.New("writes to this disk are not tracked in this run of the agent")
	}
	if _, err := d.tracker.Cut(d.trackAs); err != nil {
		return nil, err
	}
	ext, err := d.tracker.Since(d.trackAs, d.change)
	if err != nil {
		return nil, err
	}
	return mergeExtents(append(d.notBlank(ext), d.LiveAreas()...)), nil
}

var (
	_ transfer.Stater          = (*localDisk)(nil)
	_ transfer.ChangeTracker   = (*localDisk)(nil)
	_ transfer.ChangeAsker     = (*localDisk)(nil)
	_ transfer.DuringTracker   = (*localDisk)(nil)
	_ transfer.LiveAreaHinter  = (*localDisk)(nil)
	_ transfer.FreeSpaceHinter = (*localDisk)(nil)
	_ transfer.SharedDisk      = (*localDisk)(nil)
)

// tracking is the one write tracker of this process (internal/track). It is
// started at the first pass and kept running, because only a tracker that
// ran without a break since the last pass can say what that pass missed.
var tracking struct {
	sync.Mutex
	ended  bool // StopTracking: never started again in this process
	t      *track.Tracker
	old    bool // t was begun with Options.PerfEvents
	said   map[string]bool
	whyNot string
}

// trackingLog is where the tracker's own messages go: the current pass's log.
// It has its own lock: the tracker speaks while it is being started, with the
// lock of tracking held by whoever starts it.
var trackingLog struct {
	sync.Mutex
	logf func(string, ...interface{})
}

// trackingWhyNot: why this process records no writes.
func trackingWhyNot() string {
	tracking.Lock()
	defer tracking.Unlock()
	if tracking.whyNot != "" {
		return tracking.whyNot
	}
	return "this copy was made without a record"
}

// trackerNow is tracking.t for RecordSession, without the lock.
var trackerNow atomic.Pointer[track.Tracker]

// startTrack and closeTrack are replaced in tests.
var startTrack, closeTrack = track.Start, (*track.Tracker).Close

// localTracker returns the process's write tracker, starting it at the
// first call; nil when tracking is not possible in this pass.
func localTracker(o *Options) *track.Tracker {
	tracking.Lock()
	defer tracking.Unlock()
	trackingLog.Lock()
	trackingLog.logf = o.Logf // the tracker's own messages go to the current pass's log
	trackingLog.Unlock()
	if tracking.old && !o.PerfEvents {
		endRecord() // switched off since the copy before
	}
	if tracking.t == nil && !tracking.ended {
		t, err := startTrack(track.Config{Instance: o.TrackName, PerfEvents: o.PerfEvents, Mounted: mountedNow, Logf: func(f string, a ...interface{}) {
			trackingLog.Lock()
			l := trackingLog.logf
			trackingLog.Unlock()
			if l != nil {
				l(f, a...)
			}
		}})
		if err != nil {
			// Tried again at the next pass: what stood in the way (no memory
			// for the trace buffer, a machine too busy to answer in time) may
			// be gone by then.
			tracking.whyNot = err.Error()
			o.logf("write tracking is not in use in this pass: %v. The next pass compares the whole disks, as before, and tries again.", err)
			return nil
		}
		tracking.t, tracking.old, tracking.whyNot = t, o.PerfEvents, ""
		trackerNow.Store(t)
		o.logf("write tracking: later passes read only the areas written since the pass before (%s)", t.Describe())
	}
	return tracking.t
}

// StopTracking ends write tracking for good in this process: the kernel's
// tracing instance is removed, so that nothing keeps tracing the disks after
// the agent has gone. Later passes of this process compare everything.
func StopTracking() {
	tracking.Lock()
	t := tracking.t
	tracking.t, tracking.ended = nil, true
	trackerNow.Store(nil)
	tracking.Unlock()
	if t != nil {
		t.Close()
	}
}

// EndRecord ends the record of this machine's writes between two copies. A later copy
// that may have one begins it anew.
func EndRecord() {
	tracking.Lock()
	defer tracking.Unlock()
	endRecord()
}

// endRecord: tracking held.
func endRecord() {
	if t := tracking.t; t != nil {
		tracking.t, tracking.old = nil, false
		trackerNow.Store(nil)
		closeTrack(t)
	}
}

// trackingOff says, once per disk and reason, why a disk's written areas
// are not known.
func trackingOff(o *Options, disk string, err error) {
	tracking.Lock()
	defer tracking.Unlock()
	if tracking.said == nil {
		tracking.said = map[string]bool{}
	}
	k := disk + "\x00" + err.Error()
	if tracking.said[k] {
		return
	}
	tracking.said[k] = true
	o.logf("write tracking is not in use for %s: %v. Later passes compare this disk in full.", disk, err)
}

// sysBlock is where the kernel shows its block devices (a variable for the
// tests).
var sysBlock = "/sys/block"

// writeState names the state of a disk's content by what the kernel has
// written to it since this boot: the counters of completed write and discard
// requests and of the sectors they covered (/sys/block/<disk>/stat), with
// the boot's own id. Every write that goes through the kernel's block layer,
// from any partition, volume or RAID set on the disk, moves them. A disk put
// in the place of another under the same name has another number (diskseq,
// kernel 5.15+), also when nobody wrote to either of them. So two
// passes that find the same counters read the same bytes, and the second
// one need not read the disk again (transfer.PassMemo): the cutover of a
// machine started from the hcimig image, whose disks nobody writes to, is a
// matter of seconds whatever their size. A disk of a running system that
// was written to gives a new token, and everything is compared as before.
//
// "" (no proof) when the counters cannot be read, while a request is still
// on its way to the disk, or when the kernel was told not to count this
// disk (queue/iostats 0, a tuning for fast disks): its counters stand still
// whatever is written.
func writeState(sys string, d inventory.Disk) string {
	if d.Name == "" || d.Size <= 0 {
		return ""
	}
	boot := readTrim("/proc/sys/kernel/random/boot_id")
	if boot == "" {
		return ""
	}
	dir := filepath.Join(sys, strings.ReplaceAll(d.Name, "/", "!"))
	if readTrim(filepath.Join(dir, "queue", "iostats")) == "0" {
		return ""
	}
	f := strings.Fields(readTrim(filepath.Join(dir, "stat")))
	// Fields: reads(4), then write requests, merges, sectors, ticks; in
	// flight; two times; then (kernel 4.18+) discard requests, merges,
	// sectors, ticks.
	if len(f) < 11 {
		return ""
	}
	for _, v := range f {
		if _, err := strconv.ParseUint(v, 10, 64); err != nil {
			return ""
		}
	}
	if f[8] != "0" {
		return "" // something is being written right now
	}
	discards := "-"
	if len(f) >= 15 {
		discards = f[11] + "/" + f[13]
	}
	st := fmt.Sprintf("linux-writes v1|boot=%s|%s|%d|w=%s/%s|d=%s", boot, d.Name, d.Size, f[4], f[6], discards)
	if seq := readTrim(filepath.Join(dir, "diskseq")); seq != "" {
		st += "|seq=" + seq
	}
	return st
}

// ---------------------------------------------------------------------------
// Filesystem freeze

const (
	fiFreeze = 0xC0045877 // _IOWR('X', 119, int)
	fiThaw   = 0xC0045878 // _IOWR('X', 120, int)
)

func ioctlFS(mount string, req uintptr) error {
	f, err := os.Open(mount)
	if err != nil {
		return err
	}
	defer f.Close()
	var arg int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), req, uintptr(unsafe.Pointer(&arg))); e != 0 {
		return e
	}
	return nil
}

// frozenMounts returns one mount point per freezable filesystem, deepest
// first so that the root filesystem is frozen last and thawed first.
func frozenMounts() []string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	seen := map[string]bool{}
	var mounts []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) < 3 || !freezable[fs[2]] || !strings.HasPrefix(fs[0], "/dev/") || seen[fs[0]] {
			continue
		}
		seen[fs[0]] = true
		mounts = append(mounts, mountPath(fs[1]))
	}
	sort.SliceStable(mounts, func(i, j int) bool {
		return strings.Count(filepath.Clean(mounts[i]), "/")+len(mounts[i]) > strings.Count(filepath.Clean(mounts[j]), "/")+len(mounts[j])
	})
	// "/" always last.
	sort.SliceStable(mounts, func(i, j int) bool { return mounts[i] != "/" && mounts[j] == "/" })
	return mounts
}

// freezeAll freezes every local filesystem. A separate guard process holds
// the list and thaws when this process dies or the time limit passes, so a
// crash can never leave the machine frozen (thawguard_linux.go).
//
// held says whether the freeze is still in place. The guard thaws after the
// limit without a word to this process, which went on reading a system that
// was writing again and handed the result to the cutover as if it were from
// one moment (found by reading the code after a CentOS 6.6 run whose final
// copy read every disk under the freeze, 2026-12-05). A final pass asks.
func freezeAll(o *Options) (thaw func(), held func() error, err error) {
	mounts := pausable()
	if len(mounts) == 0 {
		o.logf("freeze: no freezable filesystems are mounted")
		return func() {}, nil, nil
	}
	limit := o.FreezeMaxMinutes
	if limit <= 0 {
		limit = 60
	}
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	guard := exec.Command(self, append([]string{"thaw-guard", strconv.Itoa(limit)}, mounts...)...)
	pipe, err := guard.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	ready := make(guardReady, 1)
	guard.Stdout = ready
	guard.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	list := notePaused(mounts)
	if list != nil {
		defer list.Close() // the guard keeps it open, and with it the lock
		guard.ExtraFiles = []*os.File{list}
	}
	if err := guard.Start(); err != nil {
		return nil, nil, fmt.Errorf("freeze: cannot start the thaw guard: %v", err)
	}
	// The guard ends when it has thawed: by the limit, or after thaw()
	// below closed its pipe.
	exited := make(chan struct{})
	go func() { guard.Wait(); close(exited) }()
	// One that comes after all would let go what a later copy paused.
	giveUp := func() { pipe.Close(); guard.Process.Kill() }
	began, said := time.Now(), false
	look := time.NewTicker(200 * time.Millisecond)
	defer look.Stop()
	for there := false; !there; {
		select {
		case <-ready:
			there = true
		case <-exited:
			return nil, nil, errors.New("freeze: the thaw guard ended at once; nothing was paused")
		case <-look.C:
			switch late := time.Since(began); {
			case o.Stopped != nil && o.Stopped():
				giveUp()
				return nil, nil, errors.New("freeze: the copy was stopped before the thaw guard was there; nothing was paused")
			case late >= guardStart:
				giveUp()
				return nil, nil, fmt.Errorf("freeze: the thaw guard did not start within %s; nothing was paused", guardStart)
			case late >= guardLate && !said:
				said = true
				o.logf("freeze: the thaw guard is not there yet, %s after its start: this machine is slow to start programs now. Nothing is paused before it is; waiting for up to %s", late.Round(time.Second), guardStart)
			}
		}
	}
	var mu sync.Mutex
	done := false
	thaw = func() {
		mu.Lock()
		if done {
			mu.Unlock()
			return
		}
		done = true
		mu.Unlock()
		for i := len(mounts) - 1; i >= 0; i-- {
			fsCall(mounts[i], fiThaw)
		}
		pipe.Close()
		<-exited
		o.logf("freeze: filesystems thawed")
	}
	held = func() error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			return nil // released on purpose
		}
		select {
		case <-exited:
			return &FreezeExpiredError{Minutes: limit}
		default:
			return nil
		}
	}
	if !flushShort(freezeSync) {
		o.logf("freeze: the system still writes out what it held in memory, after %s: the pause lasts until that is done", freezeSync)
	}
	o.logf("freeze: stopping writes on %s (auto-thaw after %d min)", strings.Join(mounts, ", "), limit)
	for _, m := range mounts {
		if err := fsCall(m, fiFreeze); err != nil && err != syscall.EBUSY {
			thaw()
			return nil, nil, fmt.Errorf("freeze %s: %v", m, err)
		}
	}
	return thaw, held, nil
}

// flushOnly writes out what the filesystems still hold in memory, without
// stopping anyone from writing (owner 2026-12-09: a freeze holds every
// writing program for the whole final copy, too much for a proof of
// concept; for production the services are stopped first). It is what a
// pass does when it does not freeze. A system that cannot finish in a
// minute is read as it is.
func flushOnly(o *Options) {
	t0 := time.Now()
	if syncFor(time.Minute) {
		o.logf("flushed the filesystems to disk in %s (writes are not paused)", time.Since(t0).Round(time.Millisecond))
		return
	}
	o.logf("flushing the filesystems to disk is still running after a minute: reading on (writes are not paused)")
}
