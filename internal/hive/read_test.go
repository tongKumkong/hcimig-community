package hive

import (
	"encoding/binary"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// builder makes a small hive with keys and values.
type builder struct{ b []byte }

func (h *builder) cell(data []byte) uint32 {
	at := len(h.b)
	n := (len(data) + 4 + 7) &^ 7
	h.b = append(h.b, make([]byte, n)...)
	binary.LittleEndian.PutUint32(h.b[at:], uint32(-int32(n)))
	copy(h.b[at+4:], data)
	return uint32(at - headLen)
}

func (h *builder) list(kind string, keys ...uint32) uint32 {
	b := append([]byte(kind), 0, 0)
	binary.LittleEndian.PutUint16(b[2:], uint16(len(keys)))
	for _, k := range keys {
		b = binary.LittleEndian.AppendUint32(b, k)
		if kind == "lf" || kind == "lh" {
			b = append(b, 1, 2, 3, 4)
		}
	}
	return h.cell(b)
}

func (h *builder) value(name string, data []byte) uint32 {
	b := make([]byte, 20)
	copy(b, "vk")
	binary.LittleEndian.PutUint16(b[2:], uint16(len(name)))
	binary.LittleEndian.PutUint32(b[4:], uint32(len(data)))
	if len(data) <= 4 {
		binary.LittleEndian.PutUint32(b[4:], uint32(len(data))|0x80000000)
		copy(b[8:12], data)
	} else {
		binary.LittleEndian.PutUint32(b[8:], h.cell(data))
	}
	b[16] = 1
	return h.cell(append(b, name...))
}

func (h *builder) key(name string, wide bool, list uint32, n int, values ...uint32) uint32 {
	raw, flag := []byte(name), byte(0x20)
	if wide {
		raw, flag = nil, 0
		for _, c := range utf16.Encode([]rune(name)) {
			raw = binary.LittleEndian.AppendUint16(raw, c)
		}
	}
	b := make([]byte, 76)
	copy(b, "nk")
	b[2] = flag
	binary.LittleEndian.PutUint64(b[4:], 0x01d5a4c2b3000000)
	binary.LittleEndian.PutUint32(b[20:], uint32(n))
	binary.LittleEndian.PutUint32(b[28:], list)
	binary.LittleEndian.PutUint32(b[36:], uint32(len(values)))
	binary.LittleEndian.PutUint32(b[40:], 0xffffffff)
	binary.LittleEndian.PutUint16(b[72:], uint16(len(raw)))
	if len(values) > 0 {
		var l []byte
		for _, v := range values {
			l = binary.LittleEndian.AppendUint32(l, v)
		}
		binary.LittleEndian.PutUint32(b[40:], h.cell(l))
	}
	return h.cell(append(b, raw...))
}

func (h *builder) done(root uint32) []byte {
	for len(h.b)%page != 0 {
		h.b = append(h.b, 0)
	}
	head := newHive(1, 1)[:headLen]
	copy(h.b, head)
	binary.LittleEndian.PutUint32(h.b[36:], root)
	binary.LittleEndian.PutUint32(h.b[40:], uint32(len(h.b)-headLen))
	seal(h.b, 1)
	return h.b
}

func TestTree(t *testing.T) {
	h := &builder{b: make([]byte, headLen+32)}
	const none = 0xffffffff
	long := []byte(strings.Repeat("0123456789", 30))
	a := h.key("Spooler", false, none, 0, h.value("Start", []byte{2, 0, 0, 0}), h.value("ImagePath", long), h.value("", []byte("default value")))
	b := h.key("Größe", true, none, 0)
	c := h.key("Third", false, none, 0)
	services := h.key("Services", false, h.list("ri", h.list("lh", a, b), h.list("li", c)), 3)
	root := h.key("ROOT", false, h.list("lf", services), 1)
	whole := h.done(root)

	tr, err := NewTree(whole)
	if err != nil {
		t.Fatal(err)
	}
	if got := tr.Keys(""); !reflect.DeepEqual(got, []string{"Services"}) {
		t.Errorf("keys of the root %q", got)
	}
	for i := 0; i < 2; i++ { // the second time from what was found before
		if got := tr.Keys(`SERVICES`); !reflect.DeepEqual(got, []string{"Spooler", "Größe", "Third"}) {
			t.Errorf("keys %q", got)
		}
	}
	if tr.keys[`services\third`] == nil {
		t.Error("a key that was listed is searched for again")
	}
	if got := tr.Names(`Services\spooler`); !reflect.DeepEqual(got, []string{"Start", "ImagePath", ""}) {
		t.Errorf("names %q", got)
	}
	if got := tr.Value(`Services\Spooler`, "start"); !reflect.DeepEqual(got, []byte{2, 0, 0, 0}) {
		t.Errorf("a short value % x", got)
	}
	if got := tr.Value(`Services\Spooler`, "ImagePath"); string(got) != string(long) {
		t.Errorf("a long value %q", got)
	}
	if got := tr.Value(`Services\Spooler`, ""); string(got) != "default value" {
		t.Errorf("the default value %q", got)
	}
	if got := tr.Written(`Services\Spooler`); got != 0x01d5a4c2b3000000 {
		t.Errorf("written %#x", got)
	}
	for _, p := range []string{`Services\None`, `None\Spooler`, `Services\Spooler\x`} {
		if tr.Keys(p) != nil || tr.Names(p) != nil || tr.Value(p, "Start") != nil || tr.Written(p) != 0 {
			t.Errorf("%s is not there", p)
		}
	}

	// A damaged hive: whatever byte is wrong, it answers or says nothing.
	for at := headLen + 32; at < len(whole); at++ {
		for _, v := range []byte{0x00, 0x7f, 0xff} {
			d := append([]byte(nil), whole...)
			d[at] = v
			tr, err := NewTree(d)
			if err != nil {
				continue
			}
			for _, k := range tr.Keys("Services") {
				tr.Keys(`Services\` + k)
				tr.Names(`Services\` + k)
				tr.Value(`Services\`+k, "ImagePath")
			}
		}
	}
	if _, err := NewTree(whole[:headLen]); err == nil {
		t.Error("a hive that is cut short was read")
	}
	if _, err := NewTree(nil); err == nil {
		t.Error("nothing was read as a hive")
	}
}
