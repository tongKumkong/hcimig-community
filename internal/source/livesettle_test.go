package source

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
	"hcimig/internal/wintrack"
)

const liveGiB = int64(1) << 30

func liveExt(off, n int64) transfer.Extent { return transfer.Extent{Offset: off, Length: n} }

// liveCase is a machine with a system disk read from shadow copies but for its
// EFI partition, and two volumes on a data disk that are read as Windows runs.
func liveCase() *liveEnd {
	return &liveEnd{
		vols: []liveVol{
			{label: "D:", fs: "NTFS", parts: []VolPiece{{Disk: 1, Start: liveGiB, Length: liveGiB}}},
			{label: "F:", fs: "FAT32", parts: []VolPiece{{Disk: 1, Start: 3 * liveGiB, Length: liveGiB}}},
		},
		disks: []endDisk{
			{num: 0, name: "PhysicalDrive0", cut: "a0", drives: []uint32{0}, live: []transfer.Extent{liveExt(0, 1<<20)}, known: true},
			{num: 1, name: "PhysicalDrive1", cut: "b0", drives: []uint32{1}, live: []transfer.Extent{liveExt(0, 2*liveGiB), liveExt(3*liveGiB, liveGiB)}, known: true},
		},
		can: func([]uint32) error { return nil },
	}
}

// Which volumes the end of a final copy can bring to one moment is found out
// before it, because the cutover is not held for those: what is not known to be
// recorded is not promised.
func TestLiveVolumesThatCanSettle(t *testing.T) {
	for _, c := range []struct {
		name string
		set  func(e *liveEnd)
		ok   string
		not  map[string]string // label: a part of why
	}{
		{"both", func(*liveEnd) {}, "D:, F:", nil},
		{"the disk has no record", func(e *liveEnd) { e.disks[1].cut = "" }, "", map[string]string{"D:": "the writes to PhysicalDrive1 are not recorded", "F:": "are not recorded"}},
		{"another disk has none", func(e *liveEnd) { e.disks[0].cut = "" }, "D:, F:", nil},
		{"the table cannot be read", func(e *liveEnd) { e.disks[1].known = false }, "", map[string]string{"D:": "partition table", "F:": "partition table"}},
		{"the disk copies by itself", func(e *liveEnd) { e.disks[1].copies = true }, "F:", map[string]string{"D:": "copy files by itself"}},
		{"a cluster's shared volume", func(e *liveEnd) { e.vols[0].fs = "CSVFS" }, "F:", map[string]string{"D:": "CSVFS"}},
		{"BitLocker", func(e *liveEnd) { e.disks[1].sealed = []int64{liveGiB, 3 * liveGiB} }, "D:", map[string]string{"F:": "encrypted"}},
		{"the disk is never at rest", func(e *liveEnd) {
			e.can = func(d []uint32) error { return fmt.Errorf("PhysicalDrive%d was never without a write", d[0]) }
		}, "", map[string]string{"D:": "PhysicalDrive1 was never", "F:": "PhysicalDrive1 was never"}},
		{"from a shadow copy at the final copy", func(e *liveEnd) { e.later = []string{"D:"} }, "F:", nil},
		{"pieces, one without a record", func(e *liveEnd) {
			e.vols[0].parts = append(e.vols[0].parts, VolPiece{Disk: 0, Start: liveGiB, Length: liveGiB})
			e.disks[0].cut = ""
		}, "F:", map[string]string{"D:": "the writes to PhysicalDrive0"}},
		{"a piece on a disk that is left out", func(e *liveEnd) {
			e.vols[0].parts = append(e.vols[0].parts, VolPiece{Disk: 7, Start: liveGiB, Length: liveGiB})
		}, "F:", map[string]string{"D:": "a disk that is not copied"}},
	} {
		e := liveCase()
		c.set(e)
		ok, not := e.able()
		if strings.Join(ok, ", ") != c.ok || len(not) != len(c.not) {
			t.Errorf("%s: %q, not %v", c.name, ok, not)
		}
		for l, why := range c.not {
			if !strings.Contains(not[l], why) {
				t.Errorf("%s: %s: %q, want %q", c.name, l, not[l], why)
			}
		}
	}
	// A disk is tried once, whatever lies on it; and not without need: a try
	// waits for the disk to come to rest.
	e, tries := liveCase(), 0
	e.can = func([]uint32) error { tries++; return nil }
	if e.able(); tries != 1 {
		t.Errorf("%d tries for one disk", tries)
	}
	if e.later, tries = []string{"D:", "F:"}, 0; tries != 0 {
		t.Errorf("%d tries for nothing", tries)
	}
	if ok, not := e.able(); len(ok)+len(not)+tries != 0 {
		t.Errorf("%v %v, %d tries", ok, not, tries)
	}
}

// The rounds read again what was written to the volumes that are read live, and
// to the rest of their disk that is; nothing of what a shadow copy holds still.
// A disk without such a volume is never asked about.
func TestLiveSettlerSteps(t *testing.T) {
	e := liveCase()
	e.vols = append(e.vols, liveVol{label: "G:", fs: "RAW?", parts: []VolPiece{{Disk: 1, Start: liveGiB / 2, Length: liveGiB / 4}}})
	when := time.Date(2026, 12, 25, 21, 0, 0, 0, time.UTC)
	var asked []string
	lost := error(nil)
	e.step = func(drives []uint32, since []string, before, after []func()) []wintrack.Stepped {
		asked = append(asked, fmt.Sprint(drives, since))
		var late, soon [][]transfer.Extent
		for i, look := range before {
			look()
			late = append(late, []transfer.Extent{liveExt(3*liveGiB, 4096<<i)})
		}
		for _, look := range after {
			look()
			soon = append(soon, []transfer.Extent{liveExt(3*liveGiB, 1<<20)})
		}
		return []wintrack.Stepped{{Token: fmt.Sprintf("b%d", len(asked)), At: when, Unseen: "u", Err: lost, Late: late, Soon: soon,
			Written: []transfer.Extent{liveExt(0, 4096), liveExt(liveGiB/2, 4096), liveExt(2*liveGiB-4096, 8192), liveExt(3*liveGiB, 4096)},
			Begun:   []transfer.Extent{liveExt(2*liveGiB, 4096), liveExt(3*liveGiB, 4096)}}}
	}
	ok, not := e.able()
	if strings.Join(ok, ", ") != "D:, F:" || !strings.Contains(not["G:"], "RAW?") {
		t.Fatalf("%v %v", ok, not)
	}
	z, of := e.settler(ok, true)
	if of != "D:, F:" {
		t.Fatalf("of %q", of)
	}
	at, areas, err := z.Step(true)
	if err != nil || !at.Equal(when) || len(areas) != 2 || areas[0].Written != nil || areas[1].Unseen != "u" {
		t.Fatalf("%v %+v %v", at, areas, err)
	}
	if want := []transfer.Extent{liveExt(0, 4096), liveExt(2*liveGiB-4096, 4096), liveExt(3*liveGiB, 4096)}; !reflect.DeepEqual(areas[1].Written, want) {
		t.Fatalf("written %v, want %v", areas[1].Written, want)
	}
	if want := []transfer.Extent{liveExt(3*liveGiB, 4096)}; !reflect.DeepEqual(areas[1].Begun, want) {
		t.Fatalf("begun %v, want %v", areas[1].Begun, want)
	}
	looks := 0
	look := func() { looks++ }
	if _, areas, err = z.StepAround([]func(){look, look}, []func(){look}); err != nil || !z.Looks() || looks != 3 ||
		!reflect.DeepEqual(areas[1].Late, [][]transfer.Extent{{liveExt(3*liveGiB, 4096)}, {liveExt(3*liveGiB, 8192)}}) || !reflect.DeepEqual(areas[1].Soon, [][]transfer.Extent{{liveExt(3*liveGiB, 1<<20)}}) {
		t.Fatalf("with looks around it: %+v %v, %d looks", areas, err, looks)
	}
	z.Step(true)
	if want := []string{"[1] [b0]", "[1] [b1]", "[1] [b0]"}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
	if z.Still() || z.WillPause() || z.WillStop() {
		t.Fatal("nothing says that nothing was written, and nothing is paused or stopped here")
	}
	// The record fails: a person decides, no copy is made again by itself.
	lost = errors.New("PhysicalDrive1: 3 events were lost")
	var none *transfer.NoRecordError
	if _, _, err = z.Step(false); !errors.As(err, &none) || !none.Lost || !strings.Contains(none.Why, "3 events were lost") {
		t.Fatalf("a lost event: %v", err)
	}
}

// What the outcome says it is about: the volumes, unless there is nothing else.
func TestLiveSettlerIsAboutAll(t *testing.T) {
	e := liveCase()
	ok, _ := e.able()
	if _, of := e.settler(ok, false); of != "D:, F:" {
		t.Errorf("the system disk's volumes are not among them, and it says it is about all: %q", of)
	}
	e.vols = append(e.vols, liveVol{label: "C:", fs: "NTFS", parts: []VolPiece{{Disk: 0, Start: 1 << 20, Length: liveGiB}}})
	if ok, _ = e.able(); len(ok) != 3 {
		t.Fatal(ok)
	}
	if _, of := e.settler(ok, false); of != "" {
		t.Errorf("all is read live: %q", of)
	}
	if _, of := e.settler(ok, true); of != "D:, F:, C:" {
		t.Errorf("another volume has a shadow copy: %q", of)
	}
	e.disks[0].copies = true // C: cannot
	if ok, _ = e.able(); len(ok) != 2 {
		t.Fatal(ok)
	}
	if _, of := e.settler(ok, false); of != "D:, F:" {
		t.Errorf("C: is read live and stays as it is: %q", of)
	}
}

// A volume of Windows' disk management that is read as a plain disk: its record
// is that of the drives its pieces lie on, each cut once although two pieces, or
// two such volumes, lie on it.
func TestLiveSettlerOfAPlainDisk(t *testing.T) {
	const mib = int64(1) << 20
	piece := func(disk int, start, n, voff int64) plainPiece {
		return plainPiece{VolPiece: VolPiece{Disk: disk, Start: start, Length: n}, run: pieceRun{Voff: voff}}
	}
	s := []plainPiece{piece(1, 10*mib, 100*mib, 0), piece(2, 20*mib, 100*mib, 100*mib), piece(1, 500*mib, 50*mib, 200*mib)}
	u := []plainPiece{piece(2, 300*mib, 10*mib, 0)}
	vol := func(num int, label string) liveVol {
		return liveVol{label: label, fs: "NTFS", parts: []VolPiece{{Disk: num, Start: winPlainPartStart, Length: 250 * mib}}}
	}
	e := &liveEnd{
		vols: []liveVol{vol(1<<20, "S:"), vol(1<<20+1, "U:")},
		disks: []endDisk{
			{num: 1 << 20, name: "vol-S", cut: plainToken(s, []string{"x0", "y0", "x0"}), drives: []uint32{1, 2}, pieces: s, volLen: 250 * mib, known: true},
			{num: 1<<20 + 1, name: "vol-U", cut: plainToken(u, []string{"y0"}), drives: []uint32{2}, pieces: u, volLen: 10 * mib, known: true},
		},
		can: func([]uint32) error { return nil },
	}
	n := 0
	var asked []string
	e.step = func(drives []uint32, since []string, before, after []func()) []wintrack.Stepped {
		n++
		asked = append(asked, fmt.Sprint(drives, since))
		return []wintrack.Stepped{
			{Token: fmt.Sprintf("x%d", n), Written: []transfer.Extent{liveExt(0, mib), liveExt(12*mib, mib), liveExt(501*mib, mib)}, Begun: []transfer.Extent{liveExt(501*mib, mib)}, Late: [][]transfer.Extent{{liveExt(501*mib, mib)}}},
			{Token: fmt.Sprintf("y%d", n), Written: []transfer.Extent{liveExt(20*mib, mib), liveExt(301*mib, mib)}, Late: [][]transfer.Extent{{liveExt(20*mib, mib)}}},
		}
	}
	ok, not := e.able()
	if len(ok) != 2 {
		t.Fatal(ok, not)
	}
	z, of := e.settler(ok, false)
	if of != "" {
		t.Fatalf("of %q", of)
	}
	_, areas, err := z.Step(true)
	if err != nil {
		t.Fatal(err)
	}
	at := func(v int64) transfer.Extent { return liveExt(winPlainPartStart+v, mib) }
	if want := []transfer.Extent{at(2 * mib), at(100 * mib), at(201 * mib)}; !reflect.DeepEqual(areas[0].Written, want) || !reflect.DeepEqual(areas[0].Begun, want[2:]) || !reflect.DeepEqual(areas[0].Late, [][]transfer.Extent{want[1:]}) {
		t.Fatalf("S: %+v, want %v", areas[0], want)
	}
	if want := []transfer.Extent{at(mib)}; !reflect.DeepEqual(areas[1].Written, want) || len(areas[1].Begun) != 0 || len(areas[1].Late) != 1 || len(areas[1].Late[0]) != 0 {
		t.Fatalf("U: %+v, want %v", areas[1], want)
	}
	if _, _, err = z.Step(false); err != nil {
		t.Fatal(err)
	}
	if want := []string{"[1 2] [x0 y0]", "[1 2] [x1 y1]"}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("asked %v, want %v", asked, want)
	}
	// Its pieces are not known (RAID-5): no record is kept of it.
	e.disks[0].cut, e.disks[0].pieces, e.disks[0].drives = "", nil, nil
	if ok, not = e.able(); len(ok) != 1 || !strings.Contains(not["S:"], "are not recorded") {
		t.Fatal(ok, not)
	}
}

// What the record says of such a volume: a warning only where a person has to
// do something about it.
func TestLiveVolumeLines(t *testing.T) {
	const text = "volume F: (FAT32, 1.0 GiB) on PhysicalDrive1 is read while Windows runs (x)"
	n := &ShadowNote{Live: []string{"D: (x)", "E: (x)", "F: (x)"}, Later: []string{"D:"}, Settles: []string{"E:"}}
	why := map[string]string{"F:": "the writes to PhysicalDrive1 are not recorded"}
	for _, l := range []string{"D:", "E:"} {
		if got := n.liveLine(liveSaid{l, text}, why, false); got != text {
			t.Errorf("%s: %q", l, got)
		}
	}
	got := n.liveLine(liveSaid{"F:", text}, why, false)
	if !strings.HasPrefix(got, "WARNING: "+text+". ") || !strings.Contains(got, "(the writes to PhysicalDrive1 are not recorded)") || !strings.Contains(got, "accept-live yes") {
		t.Errorf("held: %q", got)
	}
	if got = n.liveLine(liveSaid{"F:", text}, why, true); !strings.HasPrefix(got, "WARNING: ") || strings.Contains(got, "accept-live") {
		t.Errorf("in the final copy nothing is held any more: %q", got)
	}
}

// What a copy does about the volumes it reads while Windows runs, from what is
// known of them and from what it was ordered with.
func TestWhatBecomesOfVolumesReadLive(t *testing.T) {
	for _, c := range []struct {
		name    string
		o       Options
		set     func(e *liveEnd, n *ShadowNote)
		settles string
		of      string // of the rounds ("-": none)
		err     string
		said    []string // parts of the record's lines, "WARNING" or not
	}{
		{name: "before the cutover", o: Options{LiveRounds: true}, settles: "D:, F:", of: "-",
			said: []string{"line D", "line F", "the end of the final copy reads again what is written to D:, F: while it runs"}},
		{name: "the final copy", o: Options{LiveRounds: true, Final: true, NeedMoment: []string{"D:", "F:"}}, settles: "D:, F:", of: "D:, F:",
			said: []string{"line D", "line F", "the end of this copy reads again what is written to D:, F: meanwhile"}},
		// A manager from before this holds the cutover for them, and knows no
		// outcome of such an end.
		{name: "an older manager", o: Options{}, of: "-", said: []string{"WARNING: line D", "WARNING: line F"}},
		{name: "its final copy", o: Options{Final: true}, of: "-", said: []string{"WARNING: line D", "WARNING: line F"}},
		// F: writes without a break, which a person has accepted. It must not
		// keep D: from its moment.
		{name: "one was promised, the other accepted", o: Options{LiveRounds: true, Final: true, NeedMoment: []string{"D:"}}, settles: "D:", of: "D:",
			said: []string{"line D", "WARNING: line F", "to D: meanwhile"}},
		{name: "both accepted", o: Options{LiveRounds: true, Final: true}, settles: "D:, F:", of: "D:, F:", said: []string{"line D", "line F", "to D:, F: meanwhile"}},
		{name: "no longer possible", o: Options{LiveRounds: true, Final: true, NeedMoment: []string{"D:", "F:"}}, set: func(e *liveEnd, n *ShadowNote) { e.disks[1].cut = "" }, of: "-",
			err: "it has to read D: (x; the writes to PhysicalDrive1 are not recorded); F: (x; the writes to PhysicalDrive1 are not recorded) while Windows runs", said: []string{"WARNING: line D", "WARNING: line F"}},
		{name: "no longer possible, and accepted", o: Options{LiveRounds: true, Final: true}, set: func(e *liveEnd, n *ShadowNote) { e.disks[1].cut = "" }, of: "-", said: []string{"WARNING: line D", "WARNING: line F"}},
		{name: "D: has its shadow copy in the final copy", o: Options{LiveRounds: true}, set: func(e *liveEnd, n *ShadowNote) { n.Later = []string{"D:"} }, settles: "F:", of: "-", said: []string{"line D", "line F", "to F: while it runs"}},
		{name: "a look by hand, without a record", o: Options{Detail: func(string, ...interface{}) {}}, of: "-", said: []string{"line D, and what is written there during the final copy is read again at its end", "line F, and"}},
		// More volumes than the note names: nobody would hear of the others.
		{name: "too many to name", o: Options{LiveRounds: true}, set: func(e *liveEnd, n *ShadowNote) {
			for len(n.Live) < shadowLiveMax {
				n.Live = append(n.Live, "x (y)")
			}
		}, of: "-", said: []string{"WARNING: line D", "WARNING: line F"}},
	} {
		e, n := liveCase(), &ShadowNote{Live: []string{"D: (x)", "F: (x)"}}
		if c.set != nil {
			c.set(e, n)
		}
		var lines []string
		c.o.TrackWrites = c.o.Detail == nil
		c.o.Logf = func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }
		z, of, err := e.decide(&c.o, n, []liveSaid{{"D:", "line D"}, {"F:", "line F"}}, true)
		if z == nil {
			of = "-"
		}
		if strings.Join(n.Settles, ", ") != c.settles || of != c.of || (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: settles %v, of %q, %v", c.name, n.Settles, of, err)
		}
		if !c.o.LiveRounds && strings.Join(n.Live, ", ") != "D: (x), F: (x)" {
			t.Errorf("%s: %q", c.name, n.Live)
		}
		if len(lines) != len(c.said) {
			t.Errorf("%s: %q", c.name, lines)
			continue
		}
		for i, want := range c.said {
			if !strings.Contains(lines[i], want) || strings.Contains(lines[i], "WARNING") != strings.Contains(want, "WARNING") {
				t.Errorf("%s: %q, want %q", c.name, lines[i], want)
			}
		}
	}
}

// The cutover was let go on the word of the copy before the final one. When it
// is not so any more, nothing is read, and the reason says what to do.
func TestFinalCopyThatCannotKeepTheWord(t *testing.T) {
	n := &ShadowNote{Live: []string{"D: (no shadow copy: x; PhysicalDrive1 was never without a write on its way)", "F: (it is FAT32)"}, Settles: []string{"F:"}}
	if err := n.missedMoment([]string{"F:", "G:"}); err != nil {
		t.Fatalf("F: is brought to one moment, G: has a shadow copy: %v", err)
	}
	err := n.missedMoment([]string{"D:", "F:"})
	if err == nil || !strings.HasPrefix(err.Error(), "the final copy did not start, and the cutover did not happen: it has to read D: (") ||
		!strings.Contains(err.Error(), "never without a write") || strings.Contains(err.Error(), "FAT32") {
		t.Fatalf("%v", err)
	}
	if transfer.IsMixed(err) || transfer.IsRecordLost(err) || transfer.IsHeld(err.Error()) {
		t.Fatalf("taken for something that is tried again: %v", err)
	}
}

// The volumes are written out after the registry, whose files lie on one of them.
// One that cannot be is said once, and does not keep the others from it.
func TestLiveFlush(t *testing.T) {
	var did, lines []string
	f := &liveFlush{vols: []liveVol{{name: "v1", label: "C:"}, {name: "v2", label: "D:"}, {name: "v3", label: "F:"}},
		registry: func() { did = append(did, "registry") },
		out: func(name string) error {
			did = append(did, name)
			if name == "v2" {
				return errors.New("Access is denied.")
			}
			return nil
		},
		logf: func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) }}
	for i := 0; i < 2; i++ {
		if f.within(time.Minute) {
			t.Fatal("D: was not written out")
		}
	}
	if want := "registry v1 v2 v3 registry v1 v2 v3"; strings.Join(did, " ") != want {
		t.Fatalf("%v, want %s", did, want)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "for D: (Access is denied.): ") {
		t.Fatalf("%q", lines)
	}
	if err := f.all(); err == nil || !strings.Contains(err.Error(), "D: (Access is denied.)") {
		t.Fatal(err)
	}
	f.vols = f.vols[:1]
	if !f.within(time.Minute) || f.all() != nil {
		t.Fatal("C: was written out")
	}
}

func TestFlushWithin(t *testing.T) {
	var running int32
	hold, ran := make(chan struct{}), make(chan struct{}, 2)
	if flushWithin(&running, 5*time.Millisecond, func() { <-hold; ran <- struct{}{} }) {
		t.Fatal("it has not ended")
	}
	if flushWithin(&running, time.Minute, func() { t.Error("a second one beside it") }) {
		t.Fatal("the first still runs")
	}
	close(hold)
	<-ran
	for i := 0; !flushWithin(&running, time.Second, func() { ran <- struct{}{} }); i++ {
		if i > 100 {
			t.Fatal("never again")
		}
		time.Sleep(time.Millisecond)
	}
	if len(ran) != 1 {
		t.Fatal("it did not run")
	}
}
