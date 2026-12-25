package main

import (
	"strings"
	"testing"
)

// Windows' low disk priority is the "idle" class of its disk driver: one
// request in the disk at a time, and while the machine's own requests come
// less than 50 ms apart one every half second or so. A file server of 15 TiB
// was read at 1.75 MiB/s that way (2026-12-23). So the agent never asks for
// it, whether it runs below the machine's programs or not.
func TestWindowsAgentNeverReadsAtLowDiskPriority(t *testing.T) {
	if class, io := winPriority(true); class != 0x4000 || io != 2 {
		t.Fatalf("below the machine's programs: class %#x, disk priority %d; want below normal and normal", class, io)
	}
	if class, io := winPriority(false); class != 0x20 || io != 2 {
		t.Fatalf("a final copy: class %#x, disk priority %d; want normal and normal", class, io)
	}
}

// A startup task that names no priority starts its program at 7: low disk
// priority (and low memory priority). Both tasks name 4, normal.
func TestStartupTaskNamesNormalPriority(t *testing.T) {
	for _, task := range []winTask{agentTask, hostTask} {
		x := task.xml(`C:\Program Files\hcimig\hcimig.exe`, []string{"agent"})
		settings := x[strings.Index(x, "<Settings>"):strings.Index(x, "</Settings>")]
		if !strings.Contains(settings, "<Priority>4</Priority>") || strings.Count(x, "<Priority>") != 1 {
			t.Fatalf("%s:\n%s", task.name, x)
		}
		if why := taskOutdated(x); why != "" {
			t.Fatalf("%s: a task made now is made anew at the next start: %s", task.name, why)
		}
	}
}

// An agent that updated itself is still started by the task its installer
// made. The task is made anew where it holds the agent back, and left alone
// otherwise.
func TestTaskOfAnEarlierBuildIsMadeAnew(t *testing.T) {
	now := agentTask.xml(`C:\Program Files\hcimig\hcimig.exe`, []string{"agent"})
	prio := func(p string) string { return strings.Replace(now, "<Priority>4</Priority>", p, 1) }
	noMinute := now[:strings.Index(now, "<TimeTrigger>")] + now[strings.Index(now, "</TimeTrigger>")+len("</TimeTrigger>"):]
	for _, c := range []struct {
		what, def string
		want      []string // words of the reason; none: left alone
	}{
		{"as made now", now, nil},
		{"no priority, as every build before made it", prio(""), []string{"normal disk priority"}},
		{"the default spelled out, as Windows shows it", prio("<Priority>7</Priority>"), []string{"normal disk priority"}},
		{"with line breaks", prio("<Priority>\r\n 8 </Priority>"), []string{"normal disk priority"}},
		{"set by hand to another normal one", prio("<Priority>5</Priority>"), nil},
		{"no every-minute trigger", noMinute, []string{"every-minute trigger"}},
		{"neither", strings.Replace(noMinute, "<Priority>4</Priority>", "", 1), []string{"every-minute trigger", "normal disk priority"}},
		{"UTF-16 as schtasks may print it", utf16Text(prio("")), []string{"normal disk priority"}},
		{"UTF-16, as made now", utf16Text(now), nil},
	} {
		got := taskOutdated(c.def)
		if (got == "") != (len(c.want) == 0) {
			t.Fatalf("%s: %q", c.what, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Fatalf("%s: %q does not say %q", c.what, got, w)
			}
		}
	}
}

// utf16Text is s with a zero after each byte, as UTF-16 LE text of ASCII is.
func utf16Text(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		b.WriteByte(s[i])
		b.WriteByte(0)
	}
	return b.String()
}
