package source

import (
	"strings"
	"testing"
)

// One small volume without room (Server 2008 R2's 100 MB with the start-up
// files) made Windows refuse the set of all: until 2026-12-24 C: and D: lost
// their common moment and the writers for it, at every copy.
func TestAVolumeWithoutRoomDoesNotCostTheOthersTheirSet(t *testing.T) {
	refused := hrError("making the shadow copy set", vssNoRoom)
	const mib = int64(1) << 20
	sys := shadowVol{name: `\\?\Volume{s}\`, label: `\\?\Volume{s}\`, size: 100 * mib, free: 20 * mib}
	c := shadowVol{name: `\\?\Volume{c}\`, label: "C:", path: true, size: 60 << 30, free: 9 << 30}
	d := shadowVol{name: `\\?\Volume{d}\`, label: "D:", path: true, size: 900 << 30, free: 100 * mib}
	good := fakeSession{before: prepWriters, after: okWriters}
	no := fakeSession{before: prepWriters, doErr: refused}

	f := &fakeVSS{t: t, plans: []fakeSession{no, good}}
	w := newFakeWait(false)
	set := makeShadowSet(f.opener, []shadowVol{sys, c}, "", w.shadowWait)
	if set.note.Mode != ShadowWriters || strings.Join(set.note.Volumes, " ") != "C:" || len(set.note.Apart) != 0 || set.note.Why != "" || w.waited() != 0 {
		t.Fatalf("%+v after %s", set.note, w.waited())
	}
	// Nothing for a person to do: no warning, and no hold when it is read
	// without a shadow copy.
	if l := strings.Join(set.lines, "\n"); strings.Contains(l, "WARNING") || !strings.Contains(l, "20.0 MiB free, and Windows begins with 32.0 MiB") {
		t.Fatal(l)
	}
	if !sys.readQuietly(wmiError("6")) || sys.readQuietly(wmiError("9")) || c.readQuietly(wmiError("6")) {
		t.Fatal("which volume is read quietly")
	}
	// A volume people use is named, with what to do.
	f = &fakeVSS{t: t, plans: []fakeSession{no, good}}
	set = makeShadowSet(f.opener, []shadowVol{sys, c, d}, "", quick())
	if strings.Join(set.note.Volumes, " ") != "C:" || strings.Join(set.note.Apart, " ") != "D:" || !strings.Contains(strings.Join(set.lines, "\n"), "WARNING: volume D: has no room for a shadow copy (100.0 MiB free, and Windows begins with 320.0 MiB)") {
		t.Fatalf("%+v %v", set.note, set.lines)
	}
	// Also in the set without the writers.
	noWriters := fakeSession{gatherErr: hrError("asking the writers to identify themselves", 0x80042318)}
	f = &fakeVSS{t: t, plans: []fakeSession{noWriters, noWriters, {doErr: refused}, {}}}
	if set = makeShadowSet(f.opener, []shadowVol{sys, c}, "", quick()); set.note.Mode != ShadowSet || strings.Join(set.note.Volumes, " ") != "C:" {
		t.Fatalf("%+v", set.note)
	}
	// None looks full, or every one does, or it is not known: as for any
	// other refusal, and then every volume gets one of its own.
	for _, vols := range [][]shadowVol{{c}, {sys, d}, threeVols} {
		f = &fakeVSS{t: t, plans: []fakeSession{no, no, no}}
		if set = makeShadowSet(f.opener, vols, "", quick()); set.note.Mode != ShadowVolumes || len(set.note.Volumes) != len(vols) || f.open != 3 {
			t.Fatalf("%+v in %d sessions", set.note, f.open)
		}
	}
}
