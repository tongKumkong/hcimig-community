package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"hcimig/internal/manager"
)

// The new VM was started at 07:00; the source had run for three weeks and was shut down for
// the final copy ten minutes before.
var whyStart = time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)

func whyAt(hhmm string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", "2026-12-26 "+hhmm)
	if err != nil {
		panic(err)
	}
	return t
}

func whyFile(t *testing.T, root, name, text string, at time.Time) {
	t.Helper()
	p := filepath.Join(root, name)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	if !at.IsZero() {
		os.Chtimes(p, at, at)
	}
}

func inUTF16(s string) string {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return string(b)
}

func inFileTime(t time.Time) uint64 { return uint64(t.UnixNano()/100) + 116444736000000000 }

type logged struct {
	n    uint64
	at   time.Time
	text string
}

var (
	oldStart = logged{100, whyStart.AddDate(0, 0, -21), "10.00.\x0017763\x00Multiprocessor Free"}
	oldEnd   = logged{900, whyAt("06:50"), "The Event log service was stopped"}
)

// evtxOf writes an event log with one chunk for each list, in this order in the file.
func evtxOf(chunks ...[]logged) string {
	b := make([]byte, 4096)
	copy(b, "ElfFile\x00")
	for _, l := range chunks {
		c := make([]byte, 512)
		copy(c, "ElfChnk\x00")
		for i, e := range l {
			body := inUTF16(e.text)
			if i%2 == 1 {
				body = "\x05" + body // at an odd place
			}
			size := 24 + len(body) + 4
			c = append(c, "**\x00\x00"...)
			c = binary.LittleEndian.AppendUint32(c, uint32(size))
			c = binary.LittleEndian.AppendUint64(c, e.n)
			c = binary.LittleEndian.AppendUint64(c, inFileTime(e.at))
			c = binary.LittleEndian.AppendUint32(append(c, body...), uint32(size))
		}
		b = append(b, append(c, make([]byte, evtxChunk-len(c))...)...)
	}
	return string(b)
}

// evtOf writes an event log of Windows Server 2003.
func evtOf(l ...logged) string {
	b := make([]byte, 48)
	binary.LittleEndian.PutUint32(b, 48)
	copy(b[4:], "LfLe")
	for _, e := range l {
		r := make([]byte, 56)
		copy(r[4:], "LfLe")
		binary.LittleEndian.PutUint32(r[8:], uint32(e.n))
		binary.LittleEndian.PutUint32(r[12:], uint32(e.at.Unix()))
		r = append(r, inUTF16(e.text)...)
		binary.LittleEndian.PutUint32(r, uint32(len(r)+4))
		b = append(b, binary.LittleEndian.AppendUint32(r, uint32(len(r)+4))...)
	}
	return string(b)
}

func dumpOf(sign string, code uint32, at time.Time) string {
	b := make([]byte, 8192)
	copy(b, sign)
	c, t := 0x38, 0xFA8
	if sign == "PAGEDUMP" {
		c, t = 0x28, 0xFC0
	}
	binary.LittleEndian.PutUint32(b[c:], code)
	binary.LittleEndian.PutUint64(b[t:], inFileTime(at))
	return string(b)
}

// whyTold: the codes that were found, each with its parts, in the order of the letters.
func whyTold(w whyFacts) string {
	var out []string
	for _, f := range w.Found {
		var keys []string
		for k := range f.Args {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		s := f.Code
		for _, k := range keys {
			s += " " + k + "=" + f.Args[k]
		}
		out = append(out, s)
	}
	sort.Strings(out)
	return strings.Join(out, " | ")
}

const oneDisk = `{"blockdevices":[{"name":"/dev/vda","type":"disk"},{"name":"/dev/vda1","type":"part","fstype":"ntfs"},{"name":"/dev/sr0","type":"rom"}]}`

func TestGuestWhyWindows(t *testing.T) {
	const (
		evtx = "Windows/System32/winevt/Logs/System.evtx"
		page = "pagefile.sys"
		srt  = "Windows/System32/LogFiles/Srt/SrtTrail.txt"
		cmd  = "Windows/Temp/hcimig-firstboot/hcimig-run.cmd"
	)
	source := []logged{oldStart, oldEnd}
	newStart := logged{901, whyAt("07:01"), "10.00.\x0017763\x00Multiprocessor Free"}
	trail := func(cause string) string {
		return "\xff\xfe" + inUTF16("Startup Repair diagnosis and repair log\r\n---------------------------\r\nRoot cause found: \r\n---------------------------\r\n"+cause+"\r\n\r\nRepair action: \r\nResult: Failed\r\n")
	}
	for _, c := range []struct {
		name   string
		files  map[string]string // name, or name@15:04 for its time
		args   []string
		update bool
		want   string
		log    string // begins with
	}{
		{name: "a stop, from the head of the page file", want: "stop at=2026-12-26 07:02 UTC code=0x7E",
			files: map[string]string{evtx: evtxOf(source), page: dumpOf("PAGEDU64", 0x7E, whyAt("07:02")), cmd: "x"}},
		{name: "a stop of a 32 bit Windows in MEMORY.DMP", want: "stop at=2026-12-26 07:02 UTC code=0xC000021A",
			files: map[string]string{evtx: evtxOf(source), "Windows/MEMORY.DMP": dumpOf("PAGEDUMP", 0xC000021A, whyAt("07:02"))}},
		{name: "a stop of the source, long ago, says nothing", want: "ran-windows to=2026-12-26 07:30 UTC",
			files: map[string]string{evtx: evtxOf(source, []logged{newStart, {950, whyAt("07:30"), "x"}}), page: dumpOf("PAGEDU64", 0x7E, whyStart.AddDate(0, -9, 0))}},
		{name: "the VM's clock is behind: a stop after everything else in the log", want: "stop at=2026-12-26 06:52 UTC code=0xD1",
			files: map[string]string{evtx: evtxOf(source), page: dumpOf("PAGEDU64", 0xD1, whyAt("06:52"))}},
		{name: "Windows wrote down itself how it stopped", want: "stop at=2026-12-26 07:05 UTC code=0x3B",
			files: map[string]string{evtx: evtxOf(source, []logged{newStart, {902, whyAt("07:05"), "0x0000003b (0x00000000c0000005, 0xfffff80000b95320, 0x0, 0x0)\x00C:\\Windows\\MEMORY.DMP"}})}},
		{name: "it runs", want: "ran-windows to=2026-12-26 07:30 UTC",
			files: map[string]string{evtx: evtxOf([]logged{newStart, {950, whyAt("07:30"), "x"}}, source)}},
		{name: "it runs, and hcimig's script for the first start was never let run", want: "ran-windows to=2026-12-26 07:30 UTC | unrun",
			files: map[string]string{evtx: evtxOf([]logged{newStart, {950, whyAt("07:30"), "x"}}, source), cmd: "x"}},
		{name: "the same two minutes after its start: the script may be on its way", want: "ran-windows to=2026-12-26 07:03 UTC",
			files: map[string]string{evtx: evtxOf([]logged{newStart, {950, whyAt("07:03"), "x"}}, source), cmd: "x"}},
		{name: "the source's clock is ahead: its last entries are no start of the new VM", want: "mute-windows",
			files: map[string]string{evtx: evtxOf([]logged{oldStart, {900, whyAt("07:04"), "x"}}), cmd: "x"}},
		{name: "the same without hcimig's scripts for the first start", want: "mute-windows",
			files: map[string]string{evtx: evtxOf([]logged{oldStart, {900, whyAt("07:04"), "x"}})}},
		{name: "the source was restarted this morning: whose start it was is not told", want: "",
			files: map[string]string{evtx: evtxOf([]logged{oldStart, {890, whyAt("05:00"), "Multiprocessor Free"}, oldEnd})}},
		{name: "no log that can be read: nothing is said of it", want: "",
			files: map[string]string{evtx: "ElfFile", cmd: "x"}},
		{name: "the automatic repair met a stop code", want: "stop-undated code=0x7B", log: "Startup Repair diagnosis",
			files: map[string]string{evtx: evtxOf(source), srt + "@07:03": trail("Unspecified changes to system configuration might have caused the problem.\r\n\r\nRoot cause found: \r\n---------------------------\r\nBugcheck 7b. Parameters = 0xfffff880009a9928, 0xffffffffc0000034, 0x0, 0x0.")}},
		{name: "the automatic repair found a damaged file", want: `repair cause=Boot critical file c:\windows\system32\drivers\fltmgr.sys is corrupt`, log: "Startup Repair diagnosis",
			files: map[string]string{evtx: evtxOf(source), srt + "@07:03": trail(`Boot critical file c:\windows\system32\drivers\fltmgr.sys is corrupt.`)}},
		{name: "a repair of the source, last year", want: "ran-windows to=2026-12-26 07:01 UTC",
			files: map[string]string{evtx: evtxOf(source, []logged{newStart}), srt + "@": trail("Bugcheck 7b. Parameters = 0x0.")}},
		{name: "hcimig's script for the first start", want: "first-start line=hcimig-vmtools.log: the installer ended with 1603 | ran-windows to=2026-12-26 07:01 UTC", log: "waiting for the drive\nthe installer ended with 1603",
			files: map[string]string{evtx: evtxOf(source, []logged{newStart}), "Windows/Temp/hcimig-net.log@07:02": "network set\r\n", "Windows/Temp/hcimig-vmtools.log@07:03": "waiting for the drive\r\nthe installer ended with 1603\r\n\r\n"}},
		{name: "a driver in front of the disks that is gone, and an update", want: "filter class=disks driver=oldbackup | mute-windows | update", args: []string{"disks: oldbackup"}, update: true,
			files: map[string]string{evtx: evtxOf(source), cmd: "x"}},
		{name: "the same driver, and Windows runs all the same", want: "ran-windows to=2026-12-26 07:01 UTC", args: []string{"disks: oldbackup"},
			files: map[string]string{evtx: evtxOf(source, []logged{newStart})}},
		{name: "Windows Server 2003", want: "stop at=2026-12-26 07:02 UTC code=0xA5",
			files: map[string]string{"Windows/System32/config/SysEvent.Evt": evtOf(source...), page: dumpOf("PAGEDUMP", 0xA5, whyAt("07:02"))}},
		{name: "Windows Server 2003 runs", want: "ran-windows to=2026-12-26 07:09 UTC",
			files: map[string]string{"Windows/System32/config/SysEvent.Evt": evtOf(append(source, newStart, logged{902, whyAt("07:09"), "x"})...)}},
	} {
		root := t.TempDir()
		whyFile(t, root, "Windows/System32/config/x", "", time.Time{})
		for name, text := range c.files {
			name, at, has := strings.Cut(name, "@")
			when := whyStart.AddDate(-1, 0, 0)
			if at != "" {
				when = whyAt(at)
			} else if !has {
				when = whyStart
			}
			whyFile(t, root, name, text, when)
		}
		run := func(name string, args ...string) string {
			return map[string]string{"lsblk": oneDisk, "df": "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 100 1 90000 1% /mnt\n"}[name]
		}
		w := guestWhy(whyAsked{task: manager.LookTask{Since: whyStart, Virtio: true, Disks: 1}, dev: "/dev/vda1", args: append([]string{root}, c.args...), update: c.update, run: run})
		if got := whyTold(w); got != c.want || !strings.HasPrefix(w.Log, c.log) || (w.Log == "") != (c.log == "") {
			t.Errorf("%s:\n got  %s\n want %s\n log %q from %s", c.name, got, c.want, w.Log, w.LogFrom)
		}
	}
}

// fakeRegistry: keys with the time they were written.
type fakeRegistry map[string]time.Time

func (r fakeRegistry) Keys(key string) (out []string) {
	seen := map[string]bool{}
	for k := range r {
		if rest := strings.TrimPrefix(k, key+`\`); rest != k {
			if n, _, _ := strings.Cut(rest, `\`); !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}
func (r fakeRegistry) Names(string) []string       { return nil }
func (r fakeRegistry) Value(string, string) []byte { return nil }
func (r fakeRegistry) Written(key string) uint64 {
	if t := r[key]; !t.IsZero() {
		return inFileTime(t)
	}
	return 0
}

// HCI does not tell what the disks of a Windows without its tools are on, and moves them to
// IDE with any change that a person saves there. Its registry says what it ran on.
func TestGuestWhyLastBus(t *testing.T) {
	const pci, ide = `SYSTEM\CurrentControlSet\Enum\PCI\VEN_1AF4&DEV_1001&SUBSYS_0002\3&13`, `SYSTEM\CurrentControlSet\Enum\IDE\DiskQEMU_HARDDISK\5&1`
	const arrived = `\Properties\{83da6326-97a6-4088-9453-a1923f573b29}\0066`
	other := `SYSTEM\CurrentControlSet\Enum\PCI\VEN_1AF4&DEV_1000&SUBSYS_0001\3&14` // a network card
	for _, c := range []struct {
		r    fakeRegistry
		want string
	}{
		{fakeRegistry{pci: whyAt("07:01"), other: whyAt("07:09")}, "virtio"},
		{fakeRegistry{pci: whyAt("07:01"), pci + arrived: whyAt("07:01"), ide: whyAt("07:20")}, "ide"},
		{fakeRegistry{pci: whyAt("07:01"), pci + arrived: whyAt("08:00"), ide: whyAt("07:20")}, "virtio"},
		{fakeRegistry{ide: whyStart.AddDate(0, 0, -21), other: whyAt("07:09")}, ""}, // the source's
		{nil, ""},
	} {
		if got := lastBus(c.r, whyStart); got != c.want {
			t.Errorf("%v: %q, want %q", c.r, got, c.want)
		}
	}
}

// zone7 is the file of a time zone seven hours ahead.
func zone7() string {
	b := append([]byte("TZif\x00"), make([]byte, 15)...)
	for _, n := range []uint32{0, 0, 0, 0, 1, 4} {
		b = binary.BigEndian.AppendUint32(b, n)
	}
	b = binary.BigEndian.AppendUint32(b, 7*3600)
	return string(append(b, 0, 0)) + "+07\x00"
}

func TestGuestWhyLinux(t *testing.T) {
	const (
		blk = `{"blockdevices":[{"name":"/dev/vda","type":"disk"},{"name":"/dev/vda1","type":"part","fstype":"ext4","uuid":"1111-aaaa","label":"root"},
 {"name":"/dev/vda2","type":"part","fstype":"crypto_LUKS","uuid":"2222-bbbb"},{"name":"/dev/mapper/vg-var--log","type":"lvm","fstype":"xfs","uuid":"3333-cccc"},{"name":"/dev/sr0","type":"rom","label":"HCIMIG"}]}`
		full    = "Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/vda1 100 1 90000 1% /mnt\n"
		seed    = "var/lib/systemd/random-seed"
		oldBoot = "2026-12-05T07:00:00+0000 web01 kernel: Linux version 5.14\n2026-12-26T06:50:00+0000 web01 systemd[1]: Reached target Power-Off.\n"
		newBoot = "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14\n"
	)
	tab := "UUID=1111-aaaa / ext4 defaults 0 1\n"
	for _, c := range []struct {
		name    string
		files   map[string]string
		journal string
		super   string
		df      string
		ide     bool
		want    string
		log     string // the first line
		from    string
	}{
		{name: "a disk that fstab wants is on no disk of the VM", journal: newBoot + "2026-12-26T07:02:31+0000 web01 systemd[1]: Timed out waiting for device /dev/disk/by-uuid/9999.\n2026-12-26T07:02:32+0000 web01 systemd[1]: Reached target Emergency Mode.\n",
			files: map[string]string{"etc/fstab": tab + "UUID=9999-zzzz /data\\040old xfs defaults 0 0\n"}, log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl",
			want: "fstab what=UUID=9999-zzzz where=/data old | stopped line=Timed out waiting for device /dev/disk/by-uuid/9999."},
		{name: "the same without a log on the disk", journal: oldBoot, files: map[string]string{"etc/fstab": tab + "/dev/disk/by-label/data /data xfs defaults 0 0\n", seed + "@07:01": "x"},
			want: "fstab what=/dev/disk/by-label/data where=/data | opened to=2026-12-26 07:01 UTC"},
		{name: "what Linux starts without, or what cannot be told here", journal: oldBoot, files: map[string]string{seed + "@06:50": "x",
			"etc/crypttab": "secret UUID=2222-bbbb /root/key luks\n",
			"etc/fstab":    tab + "UUID=9 /a xfs nofail 0 0\nLABEL=9 /b xfs noauto 0 0\nnas:/x /c nfs defaults 0 0\n//nas/x /d cifs defaults 0 0\n/dev/md7 /e xfs defaults 0 0\n/dev/mapper/secret /f xfs defaults 0 0\n/swapfile none swap sw 0 0\nUUID=8 none swap sw 0 0\ntmpfs /tmp tmpfs defaults 0 0\n#UUID=7 /g xfs defaults 0 0\n/a/b /h none bind 0 0\nUUID=9 /i xfs defaults,x-systemd.automount 0 0\n"},
			want: "mute-linux"},
		{name: "an older system goes on without a disk that it does not check first", journal: oldBoot, files: map[string]string{"sbin/init": "x", seed + "@06:50": "x", "etc/fstab": tab + "UUID=9 /a ext3 defaults 0 0\nUUID=8 /b ext3 defaults 1 2\n"},
			want: "fstab what=UUID=8 where=/b | mute-linux"},
		{name: "a disk by the name that it has in the new VM", journal: oldBoot, files: map[string]string{seed + "@06:50": "x", "etc/fstab": tab + "/dev/vda1 /a ext4 defaults 0 0\n/dev/vdb1 /b ext4 defaults 0 0\n/dev/vg/var-log /c xfs defaults 0 0\n/dev/vg/gone /d xfs defaults 0 0\n"},
			want: "fstab what=/dev/vdb1 where=/b | fstab what=/dev/vg/gone where=/d | mute-linux"},
		{name: "the system has its disks on IDE, and this image on VirtIO", ide: true, journal: oldBoot, files: map[string]string{seed + "@06:50": "x", "etc/fstab": tab + "/dev/sdb1 /b ext4 defaults 0 0\n"},
			want: "mute-linux"},
		{name: "a line of fstab that cannot be carried out: systemd says that the start is finished all the same", // Ubuntu 18.04 on the lab
			journal: newBoot + "2026-12-26T07:01:05+0000 web01 mount[590]: mount: /srv/cache: wrong fs type, bad option, bad superblock on tmpfs, missing codepage or helper program, or other error.\n" +
				"2026-12-26T07:01:05+0000 web01 systemd[1]: srv-cache.mount: Mount process exited, code=exited status=32\n2026-12-26T07:01:05+0000 web01 systemd[1]: Failed to mount /srv/cache.\n" +
				"2026-12-26T07:01:05+0000 web01 systemd[1]: Dependency failed for Local File Systems.\n2026-12-26T07:01:06+0000 web01 systemd[1]: Failed to mount /old.\n" + strings.Repeat("2026-12-26T07:01:07+0000 web01 systemd[1]: Started something.\n", 60) +
				"2026-12-26T07:01:10+0000 web01 systemd[1]: Startup finished in 7.688s (kernel) + 2.957s (userspace) = 10.646s.\n2026-12-26T07:01:10+0000 web01 systemd[502]: emergency.service: Failed to set up standard input: Inappropriate ioctl for device\n",
			files: map[string]string{"etc/fstab": tab + "tmpfs /srv/cache tmpfs size=2Q,mode=755 0 0\n/dev/vda1 /old ext4 nofail 0 0\n"}, log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl",
			want: "mount line=wrong fs type, bad option, bad superblock on tmpfs, missing codepage or helper program, or other error where=/srv/cache"},
		{name: "the same, and the log has no word of mount", journal: newBoot + "2026-12-26T07:01:05+0000 web01 systemd[1]: Failed to mount data-x.mount - /data x.\n2026-12-26T07:01:06+0000 web01 systemd[1]: Reached target emergency.target - Emergency Mode.\n2026-12-26T07:01:07+0000 web01 systemd[1]: Startup finished in 9s.\n",
			files: map[string]string{"etc/fstab": tab + "/dev/vda1 /data\\040x/ xfs defaults 0 0\n"}, log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl",
			want: "mount line=Failed to mount data-x.mount - /data x where=/data x/"},
		{name: "it starts into a target of its own", journal: newBoot + "2026-12-26T07:01:05+0000 web01 systemd[1]: Failed to mount /old.\n2026-12-26T07:01:20+0000 web01 systemd[1]: Startup finished in 9s.\n",
			files: map[string]string{"etc/fstab": tab + "/dev/vda1 /old ext4 nofail 0 0\n"}, want: "ran-linux to=2026-12-26 07:01 UTC", log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl"},
		{name: "it runs", journal: newBoot + "2026-12-26T07:01:20+0000 web01 systemd[1]: Dependency failed for Old Share.\n2026-12-26T07:01:40+0000 web01 systemd[1]: Reached target multi-user.target - Multi-User System.\n continued\n2026-12-26T07:30:00+0000 web01 cron[7]: x\n",
			files: map[string]string{"etc/fstab": tab + "UUID=9 /a xfs defaults 0 0\n", ".autorelabel": ""}, want: "ran-linux to=2026-12-26 07:30 UTC", log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl"},
		{name: "a syslog in the system's own time", files: map[string]string{"etc/fstab": tab, "etc/localtime": zone7(),
			"var/log/messages@07:02": "Dec  5 14:00:00 web01 kernel: Linux version 4.18\nDec 26 13:50:00 web01 systemd: Stopped\nDec 26 14:01:05 web01 kernel: Linux version 4.18\nDec 26 14:01:09 web01 kernel: EXT4-fs (vda1): mounted\n"},
			want: "log-ends line=EXT4-fs (vda1): mounted to=2026-12-26 07:01 UTC", log: "Dec 26 14:01:05 web01 kernel: Linux version 4.18", from: "/var/log/messages"},
		{name: "the source's clock was ahead: the end of its log is not the new VM's", files: map[string]string{"etc/fstab": tab, "etc/localtime": zone7(),
			"var/log/messages@07:04": "Dec  5 14:00:00 web01 kernel: Linux version 4.18\nDec 26 14:04:00 web01 systemd: Stopped\n"},
			want: "mute-linux"},
		{name: "the source was restarted this morning", journal: "2026-12-26T05:00:00+0000 web01 kernel: Linux version 5.14\n", files: map[string]string{"etc/fstab": tab}, want: ""},
		{name: "nothing can be read: nothing is said", files: map[string]string{"etc/fstab": tab}, want: ""},
		{name: "a passphrase, errors, new labels, no room", journal: oldBoot, super: "Filesystem features: x\nFilesystem state:         clean with errors\n", df: "a\n/dev/vda1 100 1 2048 100% /mnt\n",
			files: map[string]string{seed + "@06:50": "x", "etc/fstab": tab, "etc/crypttab": "# x\nsecret UUID=2222-bbbb none luks\nother UUID=2222-bbbb none nofail\nkey UUID=2222-bbbb /k luks\n", ".autorelabel": ""},
			want:  "damaged dev=/dev/vda1 why=it has noted errors in itself | full free=2 where=/ | luks dev=/dev/vda2 | mute-linux | relabel"},
		{name: "hcimig's script for the first start", journal: newBoot, files: map[string]string{"etc/fstab": tab, "var/log/hcimig-vmtools.log@07:02": "a\nthe installer ended with 1\n"},
			want: "first-start line=the installer ended with 1", log: "2026-12-26T07:01:00+0000 web01 kernel: Linux version 5.14", from: "journalctl"},
	} {
		root := t.TempDir()
		for _, d := range []string{"etc", "var/log/journal"} {
			os.MkdirAll(filepath.Join(root, d), 0o755)
		}
		if c.files["sbin/init"] == "" {
			whyFile(t, root, "usr/lib/systemd/systemd", "x", whyStart.AddDate(0, 0, -30))
		}
		for name, text := range c.files {
			name, at, _ := strings.Cut(name, "@")
			when := whyStart.AddDate(0, 0, -30)
			if at != "" {
				when = whyAt(at)
			}
			whyFile(t, root, name, text, when)
		}
		df := c.df
		if df == "" {
			df = full
		}
		run := func(name string, args ...string) string {
			return map[string]string{"lsblk": blk, "df": df, "journalctl": c.journal, "dumpe2fs": c.super}[name]
		}
		w := guestWhy(whyAsked{task: manager.LookTask{Since: whyStart, Virtio: !c.ide, Disks: 1}, dev: "/dev/vda1", args: []string{root}, run: run})
		first, _, _ := strings.Cut(w.Log, "\n")
		if got := whyTold(w); got != c.want || first != c.log || w.LogFrom != c.from {
			t.Errorf("%s:\n got  %s\n want %s\n log %q from %q", c.name, got, c.want, w.Log, w.LogFrom)
		}
	}
}

// Logs on a volume of their own are read too: it is mounted below the system's root, read-only
// and without the journal of its file system, and taken out again.
func TestGuestWhyOpensTheVolumeOfTheLogs(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "var/log"), 0o755)
	whyFile(t, root, "etc/fstab", "/dev/vda1 / xfs defaults 0 0\n/dev/vg/log /var/log xfs defaults 0 0\nUUID=22 /var btrfs subvol=/@/var,compress=zstd 0 0\nUUID=33 /var/log/journal ext4 defaults 0 0\n", time.Time{})
	var said []string
	run := func(name string, args ...string) string {
		if name == "mount" || name == "umount" {
			said = append(said, strings.ReplaceAll(name+" "+strings.Join(args, " "), root, "ROOT"))
		}
		return map[string]string{"lsblk": `{"blockdevices":[{"name":"/dev/vda","type":"disk"},{"name":"/dev/vda2","type":"part","fstype":"btrfs","uuid":"22"},{"name":"/dev/mapper/vg-log","type":"lvm","fstype":"xfs"}]}`}[name]
	}
	guestWhy(whyAsked{task: manager.LookTask{Since: whyStart, Virtio: true}, args: []string{root}, run: run})
	want := "mount -t btrfs -o ro,rescue=nologreplay,subvol=/@/var /dev/vda2 ROOT/var|mount -t xfs -o ro,norecovery /dev/mapper/vg-log ROOT/var/log|umount ROOT/var/log|umount ROOT/var"
	if got := strings.Join(said, "|"); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// No system was found on the disks.
func TestGuestWhyNoSystem(t *testing.T) {
	disk := func(name, more string) string { return fmt.Sprintf(`{"name":"/dev/%s","type":"disk"%s}`, name, more) }
	part := func(fs string) string { return `{"name":"/dev/vda2","type":"part","fstype":"` + fs + `"}` }
	for _, c := range []struct {
		name, disks string
		want        int
		args        []string
		told        string
	}{
		{"BitLocker", disk("vda", "") + "," + part("BitLocker"), 1, []string{"/dev/vda3", "x"}, "bitlocker"},
		{"LUKS", disk("vda", "") + "," + part("crypto_LUKS"), 1, nil, "luks dev=/dev/vda2"},
		{"a file system that does not open", disk("vda", "") + "," + part("xfs"), 1, []string{"/dev/vda2", "Metadata CRC error"}, "unread dev=/dev/vda2 why=Metadata CRC error"},
		{"nothing", disk("vda", ""), 1, nil, "no-system"},
		{"a disk is missing", disk("vda", "") + "," + disk("sdb", `,"tran":"usb"`) + "," + disk("zram0", "") + "," + disk("vdc", `,"label":"HCIMIG_BOOT"`), 2, nil, "disks have=1 want=2 | no-system"},
		{"no disk at all is known", "", 2, nil, "no-system"},
	} {
		run := func(name string, args ...string) string {
			return map[string]string{"lsblk": `{"blockdevices":[` + c.disks + `]}`}[name]
		}
		if got := whyTold(guestWhy(whyAsked{task: manager.LookTask{Since: whyStart, Disks: c.want}, none: true, args: c.args, run: run})); got != c.told {
			t.Errorf("%s: got %s, want %s", c.name, got, c.told)
		}
	}
}

// Every code that is sent is one that the manager has a sentence for.
func TestGuestWhyCodesAreKnown(t *testing.T) {
	src, err := os.ReadFile("guestwhy.go")
	if err != nil {
		t.Fatal(err)
	}
	said, err := os.ReadFile("../../internal/manager/nostartsaid.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(src), "\n") {
		if _, code, ok := strings.Cut(l, `w.add("`); ok {
			code, _, _ = strings.Cut(code, `"`)
			if n++; !strings.Contains(string(said), "\t{\""+code+"\", ") {
				t.Errorf("the manager has no sentence for %q", code)
			}
		}
	}
	if n < 15 {
		t.Fatalf("only %d codes were looked at", n)
	}
}
