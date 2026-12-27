package activation

import (
	"testing"
	"unsafe"

	"hcimig/internal/inventory"
)

// Windows lists all editions that it could be; the one that it is decides.
func TestOneOfManyEditionsDecides(t *testing.T) {
	none := licence{reason: 0xC004F014}
	for _, c := range []struct {
		what string
		all  []licence
		want inventory.Activation
	}{
		{"activated", []licence{none, {state: licensed, reason: 0}, none}, inventory.Activation{State: inventory.Activated, Key: "K"}},
		{"activated, with an addition that is not", []licence{{state: reminds, reason: 0xC004F014}, {state: licensed}}, inventory.Activation{State: inventory.Activated, Key: "K"}},
		{"bound to other hardware", []licence{none, {state: reminds, reason: 0xC004F00F}, none}, inventory.Activation{State: inventory.NotActivated, Why: "0xC004F00F", Key: "K"}},
		{"the same, with some days left", []licence{none, {state: inGrace, reason: 0x4004F00D}}, inventory.Activation{State: inventory.NotActivated, Why: "0x4004F00D", Key: "K"}},
		{"without any key", []licence{none, none}, inventory.Activation{State: inventory.NotActivated, Key: "K"}},
	} {
		if got := judge(c.all, "K"); got != c.want {
			t.Errorf("%s: %+v", c.what, got)
		}
	}
	if !judge([]licence{{state: inGrace, reason: 0x4004F00D}}, "").OtherHardware() {
		t.Error("the grace after a change of the hardware is that change")
	}
	// As Windows lays it out (slpublic.h).
	var l licence
	if unsafe.Sizeof(l) != 40 || unsafe.Offsetof(l.state) != 16 || unsafe.Offsetof(l.reason) != 28 || unsafe.Offsetof(l.ends) != 32 {
		t.Errorf("the record is %d bytes, state at %d, reason at %d", unsafe.Sizeof(l), unsafe.Offsetof(l.state), unsafe.Offsetof(l.reason))
	}
}
