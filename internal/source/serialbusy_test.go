package source

import (
	"encoding/binary"
	"reflect"
	"testing"
	"unicode/utf16"
)

// serialNode is what one driver answers for its ports (WNODE_ALL_DATA).
func serialNode(sameSize bool, last bool, ports map[string]bool, order ...string) []byte {
	le := binary.LittleEndian
	n := len(order)
	b := make([]byte, 60+8*n)
	le.PutUint32(b[52:], uint32(n))
	pad := func() {
		for len(b)%8 != 0 {
			b = append(b, 0)
		}
	}
	pad()
	if sameSize {
		le.PutUint32(b[44:], 0x10)
		le.PutUint32(b[60:], 61)
		le.PutUint32(b[48:], uint32(len(b)))
	}
	for i, p := range order {
		if !sameSize {
			le.PutUint32(b[60+8*i:], uint32(len(b)))
			le.PutUint32(b[64+8*i:], 64)
		}
		data := make([]byte, 64)
		le.PutUint32(data, 9600)
		if ports[p] {
			data[60] = 1
		}
		b = append(b, data...)
	}
	var at []uint32
	for _, p := range order {
		at = append(at, uint32(len(b)))
		u := utf16.Encode([]rune(p))
		b = le.AppendUint16(b, uint16(2*len(u)))
		for _, c := range u {
			b = le.AppendUint16(b, c)
		}
	}
	pad()
	le.PutUint32(b[56:], uint32(len(b)))
	for _, o := range at {
		b = le.AppendUint32(b, o)
	}
	pad()
	if !last {
		le.PutUint32(b[12:], uint32(len(b)))
	}
	return b
}

func TestBusySerial(t *testing.T) {
	ports := map[string]bool{`ACPI\PNP0501\1_0`: false, `ACPI\PNP0501\2_0`: true, `PCI\VEN_1415&DEV_9501\4&1_0`: true}
	for _, same := range []bool{false, true} {
		b := append(serialNode(same, false, ports, `ACPI\PNP0501\1_0`, `ACPI\PNP0501\2_0`), serialNode(!same, true, ports, `PCI\VEN_1415&DEV_9501\4&1_0`)...)
		if got, want := busySerial(b), []string{`ACPI\PNP0501\2`, `PCI\VEN_1415&DEV_9501\4&1`}; !reflect.DeepEqual(got, want) {
			t.Errorf("records of one size %v: %q, want %q", same, got, want)
		}
		// Whatever is wrong in it: it answers or says nothing.
		for at := 0; at < len(b); at++ {
			for _, v := range []byte{0, 1, 0x7f, 0xff} {
				bad := append([]byte(nil), b...)
				bad[at] = v
				busySerial(bad)
			}
			busySerial(b[:at])
		}
	}
	if got := busySerial(nil); got != nil {
		t.Errorf("no answer: %q", got)
	}
}
