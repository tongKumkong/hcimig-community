package manager

import (
	"strings"
	"testing"
	"time"
)

// kernelsRig: a Linux that is cut over; adapted is what the adaptation of its final copy said.
func kernelsRig(t *testing.T, adapted string) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-a", "192.0.2.60", true, "Rocky Linux 9.6")
	j := r.cut(t, "a", lookPlaced+adapted, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
	})
	return r, j
}

// hearRamdisks: the new system says what became of the ramdisks that waited. m.mu held.
func hearRamdisks(m *Manager, j *Job, all, failed int, words string) {
	secs := 118
	m.toolsReportIn(j, &toolsReportIn{Event: "ramdisks", Try: &all, Exit: &failed, Seconds: &secs, Wrapper: words, Text: "dracut: it failed"}, time.Now())
}

const (
	kernelA = "5.14.0-570.18.1.el9_6.x86_64"
	kernelB = "5.14.0-570.23.1.el9_6.x86_64"
)

// The source is not off for the kernels that it does not start by itself: the new system makes
// their ramdisks. Nobody hears of that, except of one that has none in the end.
func TestTheOtherKernelsOfANewSystem(t *testing.T) {
	many := ""
	for i := 10; i < 15; i++ {
		many += "tool:5.14.0-5" + itoa(i) + ".el9_6.x86_64,"
	}
	for name, c := range map[string]struct {
		all, failed int
		words, text string
	}{
		"all went well":            {4, 0, "tool=dracut;made=3;kept=1;left=", ""},
		"one, dracut":              {4, 1, "tool=dracut;made=2;kept=1;left=tool:" + kernelA + ",", "kernel " + kernelA + " may not start on the new VM: no new ramdisk could be made for it. The system does not start it by itself. If you still need it, run there: sudo dracut -f --kver " + kernelA},
		"one, Debian and Ubuntu":   {2, 1, "tool=update-initramfs;made=0;kept=1;left=tool:6.8.0-31-generic,", "If you still need it, run there: sudo update-initramfs -u -k 6.8.0-31-generic"},
		"no room for it":           {2, 1, "tool=dracut;made=0;kept=1;left=room:" + kernelA + ",", ": /boot has no room for its new ramdisk. The system does not start it by itself. If you still need it, make room in /boot there, then run: sudo dracut -f --kver " + kernelA},
		"no room for two":          {2, 2, "tool=update-initramfs;made=0;kept=0;left=room:6.8.0-31-generic,room:6.8.0-35-generic,", "2 kernels may not start on the new VM: /boot has no room for their new ramdisks (6.8.0-31-generic, 6.8.0-35-generic). The system starts none of them by itself. If you still need them, make room in /boot there, then run: sudo update-initramfs -u -k all"},
		"each for its own reason":  {2, 2, "tool=dracut;made=0;kept=0;left=room:" + kernelA + ",tool:" + kernelB + ",", "2 kernels may not start on the new VM: no new ramdisks could be made for them (" + kernelA + ", " + kernelB + "). The system starts none of them by itself. If you still need them, run there: sudo dracut -f --regenerate-all"},
		"too many for the report":  {12, 12, "tool=dracut;made=0;kept=0;left=" + many + "tool:5.14.0-5", "12 kernels may not start on the new VM: no new ramdisks could be made for them (5.14.0-510.el9_6.x86_64, 5.14.0-511.el9_6.x86_64, 5.14.0-512.el9_6.x86_64, 5.14.0-513.el9_6.x86_64, 5.14.0-514.el9_6.x86_64 +7). "},
		"a name that is no kernel": {1, 1, "tool=dracut;made=0;kept=0;left=tool:$(reboot),", ""},
		"a tool nobody knows":      {1, 1, "tool=rm;made=0;kept=0;left=tool:" + kernelA + ",", ""},
		"nothing":                  {0, 0, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, j := kernelsRig(t, "")
			tools := j.ToolsReport
			hearRamdisks(r.m, j, c.all, c.failed, c.words)
			row := j.Check.row(rowKernels)
			if c.text == "" {
				if row != nil || j.KernelsLeft != nil || j.Check.State == checkLook {
					t.Fatalf("a row for nothing: %+v, %s", row, j.Check.State)
				}
			} else if row == nil || row.State != rowLook || !strings.Contains(row.Text, c.text) || j.KernelsLeft == nil {
				t.Fatalf("the row: %+v", row)
			}
			if j.ToolsReport != tools {
				t.Fatalf("taken for a report on the platform's tools: %+v", j.ToolsReport)
			}
			if up := j.Check.row(rowUp); up == nil || up.State != rowChecked {
				t.Fatalf("a system that reports is up: %+v", up)
			}
			if c.text != "" && !j.Check.wayOnly() {
				t.Fatal("a kernel that nobody starts holds others up")
			}
			r.m.mu.Unlock()
			slim, all := string(r.m.view(stateOpts{slim: true})), string(r.m.view(stateOpts{}))
			r.m.mu.Lock()
			if strings.Contains(slim, `"kernels_left"`) || strings.Contains(all, `"kernels_left"`) != (c.text != "") {
				t.Fatal("the list of many holds what only the machine's own page needs, or that page lacks it")
			}
		})
	}
}

// Where nothing runs in the new system, its ramdisks are made before the start, and the
// adaptation's log says which could not be.
func TestTheOtherKernelsBeforeTheStart(t *testing.T) {
	for log, text := range map[string]string{
		"[finalize] RESULT ramdisks_left=dracut tool:" + kernelA + "\n":                      "kernel " + kernelA + " may not start on the new VM: no new ramdisk could be made for it",
		"[finalize] RESULT ramdisks_left=mkinitrd(SUSE) tool:4.4.21-69-default\n":            "run there: sudo mkinitrd",
		"[finalize] RESULT ramdisks_left=mkinitcpio tool:6.6.1-arch1-1 tool:6.1.60-1-lts\n":  "run there: sudo mkinitcpio -P",
		"[finalize] RESULT ramdisks_left=mkinitrd tool:2.6.18-8.el5\n":                       "",
		"[finalize] RESULT ramdisks_left=dracut\n[finalize] RESULT virtio=no (stays on IDE)": "",
		"": "",
	} {
		t.Run("", func(t *testing.T) {
			_, j := kernelsRig(t, log)
			row := j.Check.row(rowKernels)
			if (row != nil) != (text != "") || row != nil && (row.State != rowLook || !strings.Contains(row.Text, text)) {
				t.Errorf("%q: the row is %+v", log, row)
			}
		})
	}
}
