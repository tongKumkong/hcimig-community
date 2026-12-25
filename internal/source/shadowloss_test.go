package source

import (
	"errors"
	"strings"
	"testing"
)

// Windows dropped the shadow copy of a volume twice while a copy read it: the
// copies until one got through read it while Windows runs, the final copy
// never does.
func TestAVolumeWhoseShadowCopiesDoNotLast(t *testing.T) {
	const d, e = `\\?\Volume{2a4f3f3e-0000-0000-0000-100000000000}\`, `\\?\Volume{2a4f3f3e-0000-0000-0000-200000000000}\`
	var l lostShadows
	said := func(line string, words ...string) {
		t.Helper()
		for _, w := range words {
			if !strings.Contains(line, w) {
				t.Errorf("%q does not say %q", line, w)
			}
		}
	}
	said(l.lost(d, "D:", ""), "dropped the shadow copy of D:", "The next copy makes a new one", "vssadmin resize shadowstorage")
	if l.live(d, false) != nil {
		t.Fatal("one loss: the next copy tries a shadow copy again")
	}
	said(l.lost(strings.ToUpper(d), "D:", "its storage area may hold 320.0 MiB"), "for the second time (its storage area may hold 320.0 MiB)", "D: is read while Windows runs")
	why := l.live(d, false)
	if why == nil || l.live(e, false) != nil || l.live(d, true) != nil {
		t.Fatalf("after two losses: D %v, E %v, D in the final copy %v", why, l.live(e, false), l.live(d, true))
	}
	n := ShadowNote{Mode: ShadowWriters, Volumes: []string{"C:", "D:"}}
	if !n.later("D:", why) || n.later("E:", errors.New("Win32_ShadowCopy.Create returned 9")) {
		t.Fatal("only a volume whose shadow copies do not last is one the final copy reads from a shadow copy")
	}
	n.readLive("D:", "no shadow copy: "+why.Error())
	if len(n.Later) != 1 || n.Later[0] != "D:" || len(n.Live) != 1 || len(n.Volumes) != 1 {
		t.Fatalf("%+v", n)
	}
	said(n.Live[0], "during 2 copies", "320.0 MiB", "the final copy reads what was written since then from a shadow copy")
	// One copy got through: short copies follow, from a shadow copy again.
	l.lost(e, "E:", "")
	l.copied()
	if l.live(d, false) != nil {
		t.Fatal("after a copy that got through a shadow copy is tried again")
	}
	l.lost(d, "D:", "")
	if l.live(d, false) == nil {
		t.Fatal("lost again: read while Windows runs again, without a further loss")
	}
	l.lost(e, "E:", "")
	if l.live(e, false) != nil {
		t.Fatal("losses with a good copy between them do not add up")
	}
}

func TestShadowStorageRoom(t *testing.T) {
	const vol = `\\?\Volume{2a4f3f3e-0000-0000-0000-100000000000}\`
	out := "AREA|\\\\SRV\\root\\cimv2:Win32_Volume.DeviceID=\"\\\\\\\\?\\\\Volume{2A4F3F3E-0000-0000-0000-200000000000}\\\\\"|1|2|18446744073709551615\r\n" +
		"AREA|\\\\SRV\\root\\cimv2:Win32_Volume.DeviceID=\"\\\\\\\\?\\\\Volume{2A4F3F3E-0000-0000-0000-100000000000}\\\\\"|318767104|335544320|335544320\r\n"
	if got := parseShadowRoom(out, vol); got != "its storage area may hold 320.0 MiB" {
		t.Errorf("%q", got)
	}
	for _, c := range []string{"", "AREA|x|1|2|3", strings.ReplaceAll(out, "335544320", "18446744073709551615"), strings.ReplaceAll(out, "AREA", "AREA|")} {
		if got := parseShadowRoom(c, vol); got != "" {
			t.Errorf("%q: %q", c, got)
		}
	}
}
