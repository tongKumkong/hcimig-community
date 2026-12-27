package manager

// The kernels that a Linux does not start by itself, on its new VM.
//
// Each of them has a ramdisk of its own, and that needs the driver of the new VM's disk. The
// source is off only for the one of the kernel that the system starts by itself. Those of the
// others are looked at after its first start, in the new system (finalize.sh, ramdisks_sh),
// which says then how it went. Where nothing would run there, or the first one failed, they are
// looked at before the start, and the adaptation's log says it ("RESULT ramdisks_left=").
// Nobody misses such a kernel before the day somebody starts it, and then it does not find its
// disk. So a person hears of one that got no ramdisk, with the command that makes it, and of
// nothing else.

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// rowKernels: a kernel that the new system does not start by itself got no ramdisk for the new
// VM. There is no such row otherwise.
const rowKernels = "kernels"

// KernelsLeft is Job.KernelsLeft: those kernels.
type KernelsLeft struct {
	Kernels []string `json:"kernels"`
	// More: not named, there were too many for the report.
	More int `json:"more,omitempty"`
	// Tool: what makes a ramdisk there: dracut, update-initramfs, ...
	Tool string `json:"tool"`
	// NoRoom: they were made, and /boot has no room for them.
	NoRoom bool      `json:"no_room,omitempty"`
	At     time.Time `json:"at"`
}

var kernelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]{0,120}$`)

// kernelsLeft reads the words "CODE:KERNEL" of list, of n in all. nil: there is none, or no
// command that makes a ramdisk there.
func kernelsLeft(tool string, list []string, n int, now time.Time) *KernelsLeft {
	k := &KernelsLeft{Tool: tool, NoRoom: true, At: now.UTC()}
	for _, w := range list {
		if code, name, ok := strings.Cut(w, ":"); ok && kernelName.MatchString(name) {
			k.Kernels, k.NoRoom = append(k.Kernels, name), k.NoRoom && code == "room"
		}
	}
	if k.More = n - len(k.Kernels); k.More < 0 || n > 1000 {
		k.More = 0
	}
	if len(k.Kernels) == 0 || k.order() == "" {
		return nil
	}
	return k
}

// kernelsLeftIn is what the adaptation's log says of them.
func kernelsLeftIn(log string, now time.Time) (k *KernelsLeft) {
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, "RESULT ramdisks_left="); i >= 0 {
			if f := strings.Fields(l[i+len("RESULT ramdisks_left="):]); len(f) > 1 {
				k = kernelsLeft(f[0], f[1:], len(f)-1, now)
			}
		}
	}
	return k
}

// order is the command that makes their ramdisks.
func (k *KernelsLeft) order() string {
	one := ""
	if len(k.Kernels) == 1 && k.More == 0 {
		one = k.Kernels[0]
	}
	switch k.Tool {
	case "dracut":
		if one != "" {
			return "sudo dracut -f --kver " + one
		}
		return "sudo dracut -f --regenerate-all"
	case "update-initramfs":
		if one != "" {
			return "sudo update-initramfs -u -k " + one
		}
		return "sudo update-initramfs -u -k all"
	case "mkinitcpio":
		return "sudo mkinitcpio -P"
	case "mkinitrd(SUSE)":
		return "sudo mkinitrd"
	}
	return "" // (of Red Hat's mkinitrd and of mkinitfs the adaptation's own words are all there is)
}

func (k *KernelsLeft) text() string {
	if len(k.Kernels) == 1 && k.More == 0 {
		if k.NoRoom {
			return fmt.Sprintf("kernel %s may not start on the new VM: /boot has no room for its new ramdisk. The system does not start it by itself. If you still need it, make room in /boot there, then run: %s", k.Kernels[0], k.order())
		}
		return fmt.Sprintf("kernel %s may not start on the new VM: no new ramdisk could be made for it. The system does not start it by itself. If you still need it, run there: %s", k.Kernels[0], k.order())
	}
	n, l := len(k.Kernels)+k.More, append([]string(nil), k.Kernels...)
	for i := 0; i < k.More; i++ {
		l = append(l, "")
	}
	if k.NoRoom {
		return fmt.Sprintf("%d kernels may not start on the new VM: /boot has no room for their new ramdisks (%s). The system starts none of them by itself. If you still need them, make room in /boot there, then run: %s", n, some(l), k.order())
	}
	return fmt.Sprintf("%d kernels may not start on the new VM: no new ramdisks could be made for them (%s). The system starts none of them by itself. If you still need them, run there: %s", n, some(l), k.order())
}

// kernelsRowBegin: what the adaptation of this cutover said of them. m.mu held.
func (m *Manager) kernelsRowBegin(j *Job, now time.Time) {
	j.KernelsLeft = nil
	if n := len(j.Passes); n > 0 {
		j.KernelsLeft = kernelsLeftIn(j.Passes[n-1].Finalize, now)
	}
	if j.KernelsLeft != nil {
		j.Check.set(rowKernels, rowLook, j.KernelsLeft.text(), now)
	}
}

// ramdisksIn takes what the new system says of the ramdisks that waited for its first start: how
// many (try), how many of them failed (exit), and words. m.mu held.
func (m *Manager) ramdisksIn(j *Job, in *toolsReportIn, now time.Time) {
	w := map[string]string{}
	for _, s := range strings.Split(clean(in.Wrapper, 300, false), ";") {
		k, v, _ := strings.Cut(s, "=")
		w[k] = v
	}
	num := func(n *int) int {
		if n == nil || *n < 0 || *n > 1000 {
			return 0
		}
		return *n
	}
	failed := num(in.Exit)
	list := strings.Split(w["left"], ",")
	list = list[:len(list)-1] // behind each stands a comma: what follows the last one was cut
	j.KernelsLeft = kernelsLeft(w["tool"], list, failed, now)
	f := trace.F{"kernels": num(in.Try), "failed": failed, "seconds": num(in.Seconds), "words": clean(in.Wrapper, 300, false), "output": clean(in.Text, 12<<10, true)}
	if failed > 0 {
		j.logStep(trace.Warn, "check.kernels", trace.PhFail, fmt.Sprintf("the new system made ramdisks for the kernels that it does not start by itself: %d of %d failed. Its log says why: %s", failed, num(in.Try), toolsLogLinux), f)
	} else {
		j.logStep(trace.Info, "check.kernels", trace.PhOK, fmt.Sprintf("the ramdisks of the kernels that the new system does not start by itself (%d) are ready for the new VM (%d s)", num(in.Try), num(in.Seconds)), f)
	}
	if j.KernelsLeft != nil && j.Check != nil {
		m.wayRow(j, rowKernels, rowLook, j.KernelsLeft.text(), false, nil)
	}
	m.checkUp(j, fmt.Sprintf("the new system itself reported to the manager at %s (its first-start script)", now.UTC().Format(checkTime)))
	m.heard(j)
	m.save()
}
