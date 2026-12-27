package manager

// What the boot image can find on the disks of a new VM that does not start, in sentences
// for a person. The image sends codes and what belongs to them (cmd/hcimig/guestwhy.go):
// so an image of another build says nothing that this manager and its console do not know,
// and both have every sentence in Thai too (web/core.js, SAID).

import (
	"regexp"
	"sort"
	"strings"
)

// NoStartFound is one thing that was found: Text says what, Do what to do about it.
type NoStartFound struct {
	Code string `json:"code"`
	Text string `json:"text"`
	Do   string `json:"do,omitempty"`
}

const (
	nsNothing = "nothing on its disks says why"
	nsConsole = "open the new VM's console: what stands there says more"
)

// nsFinds: every code, in the order in which they are shown: what stopped the system comes
// before what may have, and that before how far it got. "adapt" is no code of the image: the
// adaptation said it before the cutover, of the same disks (a kernel without a driver for
// the new disk), and a person started the VM all the same. "firmware" is the manager's too
// (foundStart).
var nsFinds = []struct{ code, text, do string }{
	{"firmware", "the new VM starts with {vm}, and its system only with {needs}",
		"power the new VM off, set it to {needs} in its settings on the platform (Sangfor HCI: Other Hardware, BIOS Type) and start it. A computer has that in its setup"},
	{"bitlocker", "the disk with Windows is encrypted with BitLocker: on a new VM Windows waits at its start for the recovery key",
		"open the new VM's console and type the recovery key"},
	{"luks", "the disk {dev} is encrypted: Linux waits at its start for the passphrase",
		"open the new VM's console and type the passphrase"},
	{"disks", "the new VM's system sees {have} disks, and the source had {want}",
		"look on the platform whether a disk of the new VM is missing. On IDE a system sees no more than three"},
	{"no-system", "there is no Windows and no Linux on the new VM's disks",
		"look at the new VM's disks on its platform: whether one is missing, and which is the first"},
	{"stop", "Windows stopped at {at} with the stop code {stop}", ""},
	{"stop-undated", "Windows stopped with the stop code {stop}", ""},
	{"repair", "Windows tried to repair its start by itself and found: {cause}",
		"see the guide \"After the migration\", 4.3"},
	{"adapt", "before the cutover hcimig found that {why}", "fix that on the source and cut over again"},
	{"filter", "Windows starts its {class} through the driver {driver}, which is gone or switched off, and stops with 0x7B",
		"in the registry editor of Windows' repair console take {driver} out of UpperFilters and LowerFilters of that device class"},
	{"fstab", "/etc/fstab wants {what} at {where}, and no disk of the new VM has it: Linux stops there in emergency mode",
		"add that disk to the new VM. Or open its console, sign in as root, put # before that line of /etc/fstab and restart"},
	{"mount", "Linux stopped at its start, at the line for {where} in /etc/fstab: {line}",
		"open the new VM's console, sign in as root, correct that line or put # before it, and restart. If nobody can sign in there, choose Go back, correct the line on the source and cut over again"},
	{"stopped", "Linux stopped at its start: {line}",
		"open the new VM's console, sign in as root and look with journalctl -xb"},
	{"damaged", "the file system on {dev} is damaged: {why}",
		"open the new VM's console: the system repairs it at its start, or asks what to do"},
	{"unread", "the disk {dev} cannot be read: {why}",
		"go back to the source and cut over again, with the source shut down for the final copy"},
	{"update", "Windows had an update to finish at this start",
		"open the new VM's console: leave it on while it shows the update"},
	{"relabel", "SELinux gives every file its label again at this start",
		"leave the new VM on: this takes minutes to hours, and it restarts by itself"},
	{"full", "the system's disk is full: {free} MB are free at {where}",
		"make room there, or give the new VM a larger disk"},
	{"unrun", "hcimig's own script for the first start has not run, although Windows did start",
		"open the new VM's console and sign in. If a program there decides what may run, allow %SystemRoot%\\Temp\\hcimig-firstboot in it for one start and restart. If not, set the IP address there yourself"},
	{"ran-windows", "Windows did start: it wrote to its event log until {to}",
		"look at its network: open the new VM's console, sign in, and see whether its network card has its address"},
	{"ran-linux", "Linux did start: its log goes on until {to}",
		"look at its network: open the new VM's console, sign in, and see whether its network card has its address"},
	{"log-ends", "Linux began to start, and its log ends at {to}: {line}",
		"open the new VM's console: what stands there after that says more"},
	{"opened", "Linux opened its disk at {to}, and left no log of its start there",
		"open the new VM's console: the last lines there say where it stopped"},
	{"first-start", "hcimig's own script for the first start wrote last: {line}", ""},
	{"mute-windows", "Windows wrote nothing to its event log since the new VM was started: it stops early in its start",
		"open the new VM's console and look for a stop code. The guide \"After the migration\", 4.3, says what each means"},
	{"mute-linux", "Linux wrote nothing to its disk since the new VM was started: it stops before it opens the disk",
		"open the new VM's console: the last lines there say more"},
}

// nsCameUp: what only a system leaves on its disks that did come up on the new VM, however
// far.
var nsCameUp = map[string]bool{"stop": true, "stop-undated": true, "repair": true, "mount": true, "stopped": true,
	"ran-windows": true, "unrun": true, "ran-linux": true, "log-ends": true, "opened": true, "first-start": true}

// What to do about a stop code.
const (
	// It gets VirtIO disks back in any case (LookEnd), also where HCI had moved them to IDE.
	nsDoIDE     = "the new VM gets its disk on VirtIO again. If it stops with this code again, set the disk to IDE on its platform and start it"
	nsDoGuide   = "see the guide \"After the migration\", 4.3"
	nsDoMemory  = "switch the new VM off, give it 3 GB of memory or less and start it"
	nsDoDamaged = "go back to the source and cut over again, with the source shut down for the final copy: a file of Windows is damaged on the new VM"
	nsDoDriver  = "open the new VM's console. If a .sys file is named under the code, start Windows in Safe Mode and uninstall the program it belongs to: often one for the old hardware"
)

// stopNames: the stop codes that a Windows shows after a move to other hardware, or whose
// name says something.
var stopNames = map[string][2]string{
	"0xA":        {"IRQL_NOT_LESS_OR_EQUAL", nsDoDriver},
	"0x1E":       {"KMODE_EXCEPTION_NOT_HANDLED", nsDoDriver},
	"0x23":       {"FAT_FILE_SYSTEM", nsDoDamaged},
	"0x24":       {"NTFS_FILE_SYSTEM", nsDoDamaged},
	"0x3B":       {"SYSTEM_SERVICE_EXCEPTION", nsDoDriver},
	"0x50":       {"PAGE_FAULT_IN_NONPAGED_AREA", nsDoDriver},
	"0x5C":       {"HAL_INITIALIZATION_FAILED", nsDoGuide},
	"0x6B":       {"PROCESS1_INITIALIZATION_FAILED", nsDoDamaged},
	"0x74":       {"BAD_SYSTEM_CONFIG_INFO", nsDoDamaged},
	"0x77":       {"KERNEL_STACK_INPAGE_ERROR", nsDoIDE},
	"0x7A":       {"KERNEL_DATA_INPAGE_ERROR", nsDoIDE},
	"0x7B":       {"INACCESSIBLE_BOOT_DEVICE", nsDoIDE},
	"0x7E":       {"SYSTEM_THREAD_EXCEPTION_NOT_HANDLED", nsDoDriver},
	"0x7F":       {"UNEXPECTED_KERNEL_MODE_TRAP", nsDoDriver},
	"0x8E":       {"KERNEL_MODE_EXCEPTION_NOT_HANDLED", nsDoDriver},
	"0x9F":       {"DRIVER_POWER_STATE_FAILURE", nsDoDriver},
	"0xA5":       {"ACPI_BIOS_ERROR", nsDoMemory},
	"0xC2":       {"BAD_POOL_CALLER", nsDoDriver},
	"0xC5":       {"DRIVER_CORRUPTED_EXPOOL", nsDoDriver},
	"0xCE":       {"DRIVER_UNLOADED_WITHOUT_CANCELLING_PENDING_OPERATIONS", nsDoDriver},
	"0xD1":       {"DRIVER_IRQL_NOT_LESS_OR_EQUAL", nsDoDriver},
	"0xED":       {"UNMOUNTABLE_BOOT_VOLUME", nsDoDamaged},
	"0xEF":       {"CRITICAL_PROCESS_DIED", nsDoDamaged},
	"0xF4":       {"CRITICAL_OBJECT_TERMINATION", nsDoIDE},
	"0x101":      {"CLOCK_WATCHDOG_TIMEOUT", nsDoGuide},
	"0x133":      {"DPC_WATCHDOG_VIOLATION", nsDoDriver},
	"0x139":      {"KERNEL_SECURITY_CHECK_FAILURE", nsDoDriver},
	"0xC0000218": {"STATUS_CANNOT_LOAD_REGISTRY_FILE", nsDoDamaged},
	"0xC000021A": {"STATUS_SYSTEM_PROCESS_TERMINATED", nsDoDamaged},
	"0xC0000221": {"STATUS_IMAGE_CHECKSUM_MISMATCH", nsDoDamaged},
}

var stopCode = regexp.MustCompile(`^0x[0-9A-F]{1,8}$`)

// nsFound makes sentences of what the image sent. What this manager does not know, or what
// lacks a part, is left out; when nothing is left, that is said. m.mu held.
func nsFound(j *Job, in []LookFound) (out []NoStartFound) {
	rank, disk := map[string]int{}, false
	for i, f := range nsFinds {
		rank[f.code] = i
	}
	if why := strings.TrimPrefix(j.StartedAnyway, startedUnfit); why != j.StartedAnyway {
		f := nsFinds[rank["adapt"]]
		out = append(out, NoStartFound{Code: f.code, Text: strings.ReplaceAll(f.text, "{why}", why), Do: f.do})
	}
	for _, x := range in {
		i, known := rank[x.Code]
		if !known || len(out) == 12 || x.Code == "adapt" || x.Code == "no-system" && j.NotAdapted == "unknown" {
			continue // the last: that hcimig knows no system on these disks was so on the source
		}
		text, do, parts := nsFinds[i].text, nsFinds[i].do, map[string]string{}
		for k, v := range x.Args {
			parts[k] = strings.TrimSpace(clean(v, 200, false))
		}
		if x.Code == "stop" || x.Code == "stop-undated" {
			code := parts["code"]
			if !stopCode.MatchString(code) {
				continue
			}
			disk = disk || code == "0x7B"
			parts["stop"], do = code, nsDoDriver
			if n := stopNames[code]; n[0] != "" {
				parts["stop"], do = code+" "+n[0], n[1]
			}
			if do == nsDoIDE && j.NoStart != nil && j.NoStart.Was != nil && !j.NoStart.Was.Virtio {
				do = nsDoGuide // it is on IDE
			}
		}
		lacks := false
		fill := func(s string) string {
			return nsPart.ReplaceAllStringFunc(s, func(p string) string {
				v := parts[p[1:len(p)-1]]
				lacks = lacks || v == ""
				return v
			})
		}
		if f := (NoStartFound{Code: x.Code, Text: fill(text), Do: fill(do)}); !lacks {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return []NoStartFound{{Code: "nothing", Text: nsNothing, Do: nsConsole}}
	}
	if disk { // a driver that is gone is why it stops with that code: it comes first
		rank["filter"] = rank["no-system"]
	}
	sort.SliceStable(out, func(a, b int) bool { return rank[out[a].Code] < rank[out[b].Code] })
	return out
}

// nsPart is a part of a sentence of nsFinds.
var nsPart = regexp.MustCompile(`\{[a-z]+\}`)
