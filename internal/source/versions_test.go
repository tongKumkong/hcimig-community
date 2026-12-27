package source

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// What counts as an earlier state for the users: made for them, on a volume that is read.
func TestEarlierStatesKeptForUsers(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 10, n, 7, 0, 0, 0, time.UTC) }
	const forUsers, restorePoint, backupProgram = 0x2001d, 0x2000d, 0x20019
	kept := []keptShadow{
		{`\\?\Volume{D}\`, forUsers, day(9)}, {`\\?\Volume{D}\`, forUsers, day(8)}, {`\\?\Volume{D}\`, forUsers, day(10)},
		{`\\?\Volume{C}\`, forUsers, day(7)}, {`\\?\volume{c}\`, forUsers, day(9)},
		{`\\?\Volume{C}\`, restorePoint, day(1)}, {`\\?\Volume{D}\`, backupProgram, day(2)}, {`\\?\Volume{D}\`, 0x2, day(11)},
		{`\\?\Volume{E}\`, forUsers, day(3)}, // not read
	}
	v := versionsOf(kept, func(name string) bool { return !strings.EqualFold(name, `\\?\Volume{E}\`) })
	if v.States != 3 || !v.Since.Equal(day(7)) {
		t.Fatalf("%+v", v)
	}
	if v = versionsOf(kept[5:8], func(string) bool { return true }); v.States != 0 || !v.Since.IsZero() {
		t.Fatalf("restore points and a backup program's: %+v", v)
	}
}

// Windows is asked only when more stores lie on the volumes than those of the shadow
// copies that the set itself made, and an answer that does not come is not "none".
func TestEarlierStatesAreAskedForWhereThereAreStores(t *testing.T) {
	at := time.Date(2026, 10, 3, 7, 0, 0, 0, time.UTC)
	f := &fakeVSS{t: t, plans: []fakeSession{{kept: []keptShadow{{threeVols[1].name, 0x1d, at}, {threeVols[1].name, 0x1d, at.AddDate(0, 0, 1)}}}, {keptErr: errors.New("0x80042308")}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	asked := func() int { return strings.Count(strings.Join(f.calls, "\n"), "kept") }
	if v, err := set.versions(3); err != nil || v == nil || v.States != 0 || asked() != 0 {
		t.Fatalf("only its own stores: %+v %v, asked %d times", v, err, asked())
	}
	v, err := set.versions(5)
	if err != nil || v == nil || v.States != 2 || !v.Since.Equal(at) || asked() != 1 {
		t.Fatalf("two more: %+v %v, asked %d times", v, err, asked())
	}
	if l := versionsLine(v); !strings.Contains(l, "2 earlier states of its files for its users (Previous Versions), back to 2026-10-03 07:00 UTC") {
		t.Fatalf("the record: %q", l)
	}
	if v, err := makeShadowSet(f.opener, threeVols, "", quick()).versions(5); err == nil || v != nil {
		t.Fatalf("no answer: %+v %v", v, err)
	}
	if v, err := makeShadowSet(nil, threeVols, "switched off", quick()).versions(5); err != nil || v != nil {
		t.Fatalf("no session: %+v %v", v, err)
	}
}
