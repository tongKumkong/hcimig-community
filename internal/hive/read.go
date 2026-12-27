package hive

// Reading the keys and values of a hive. The boot image's scripts edit the
// registry with hivex; this is for questions that the agent asks of a running
// Windows in the same words (inventory.Registry). A damaged hive answers less,
// never wrongly: a cell that does not lie inside the hive is none.

import (
	"encoding/binary"
	"strings"
	"unicode/utf16"
)

// Tree is a hive whose keys are read.
type Tree struct {
	b    []byte
	root []byte
	keys map[string][]byte // found already, by the path in lower case
	left int               // entries that one walk may still visit: lists can point at themselves
}

// NewTree reads the hive b, whose logs were applied before (Recover).
func NewTree(b []byte) (*Tree, error) {
	if _, err := readHive(b); err != nil {
		return nil, err
	}
	t := &Tree{b: b, keys: map[string][]byte{}}
	t.root = t.key(u32(b, 36))
	return t, nil
}

// cell returns the cell that begins at off, without its length; nil when it is
// not whole or shorter than least.
func (t *Tree) cell(off uint32, least int) []byte {
	at := int64(off) + headLen
	if off == 0xffffffff || at+4 > int64(len(t.b)) {
		return nil
	}
	n := -int64(int32(u32(t.b, int(at)))) // the length of a cell in use is below zero
	if n < int64(least)+4 || at+n > int64(len(t.b)) {
		return nil
	}
	return t.b[at+4 : at+n]
}

// key: the cell of a key.
func (t *Tree) key(off uint32) []byte {
	if c := t.cell(off, 76); c != nil && string(c[:2]) == "nk" {
		return c
	}
	return nil
}

func name(b []byte, at, n int, latin bool) string {
	if at+n > len(b) {
		return ""
	}
	b = b[at : at+n]
	if latin {
		r := make([]rune, len(b))
		for i, c := range b {
			r[i] = rune(c)
		}
		return string(r)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

func keyName(k []byte) string {
	return name(k, 76, int(binary.LittleEndian.Uint16(k[72:])), k[2]&0x20 != 0)
}

// each calls f for every key below k until it returns false.
func (t *Tree) each(k []byte, f func([]byte) bool) {
	if k != nil && u32(k, 20) > 0 {
		t.left = 1 << 18
		t.list(u32(k, 28), 0, f)
	}
}

// list walks a list of keys, or a list of such lists.
func (t *Tree) list(off uint32, deep int, f func([]byte) bool) bool {
	c := t.cell(off, 4)
	if c == nil || deep > 1 {
		return true
	}
	n, step := int(binary.LittleEndian.Uint16(c[2:])), 4
	kind := string(c[:2])
	if kind == "lf" || kind == "lh" {
		step = 8 // with a hash behind each
	}
	for i := 0; i < n && 4+(i+1)*step <= len(c) && t.left > 0; i++ {
		t.left--
		at := u32(c, 4+i*step)
		if kind == "ri" {
			if !t.list(at, deep+1, f) {
				return false
			}
		} else if k := t.key(at); k != nil && !f(k) {
			return false
		}
	}
	return true
}

func (t *Tree) find(path string) []byte {
	low := strings.ToLower(path)
	if path == "" {
		return t.root
	}
	if k, ok := t.keys[low]; ok {
		return k
	}
	up, last := "", path
	if i := strings.LastIndexByte(path, '\\'); i >= 0 {
		up, last = path[:i], path[i+1:]
	}
	var found []byte
	t.each(t.find(up), func(k []byte) bool {
		if strings.EqualFold(keyName(k), last) {
			found = k
		}
		return found == nil
	})
	t.keys[low] = found
	return found
}

// Written: when the key at path was last changed, in steps of 100 ns since 1601;
// 0 when it is not there.
func (t *Tree) Written(path string) uint64 {
	if k := t.find(path); k != nil {
		return u64(k, 4)
	}
	return 0
}

// Keys returns the names of the keys below the key at path ("" for the root).
func (t *Tree) Keys(path string) []string {
	var out []string
	up := strings.ToLower(path)
	if up != "" {
		up += `\`
	}
	t.each(t.find(path), func(k []byte) bool {
		n := keyName(k)
		// Whoever asks for the names goes on to the keys: to search all 20,000 of
		// them again for each took over a minute.
		if low := up + strings.ToLower(n); t.keys[low] == nil {
			t.keys[low] = k
		}
		out = append(out, n)
		return true
	})
	return out
}

// values calls f for every value of a key until it returns false.
func (t *Tree) values(path string, f func(v []byte, name string) bool) {
	k := t.find(path)
	if k == nil {
		return
	}
	l := t.cell(u32(k, 40), 4)
	for i, n := 0, int(u32(k, 36)); i < n && (i+1)*4 <= len(l); i++ {
		v := t.cell(u32(l, i*4), 20)
		if v == nil || string(v[:2]) != "vk" {
			continue
		}
		if !f(v, name(v, 20, int(binary.LittleEndian.Uint16(v[2:])), v[16]&1 != 0)) {
			return
		}
	}
}

// Names returns the names of the values of the key at path; "" is its default
// value.
func (t *Tree) Names(path string) []string {
	var out []string
	t.values(path, func(_ []byte, n string) bool {
		out = append(out, n)
		return true
	})
	return out
}

// Value returns a value as it is stored; nil when it is not there, or too long
// for one cell (above 16 KB, which none that is asked for is).
func (t *Tree) Value(path, want string) []byte {
	var out []byte
	t.values(path, func(v []byte, n string) bool {
		if !strings.EqualFold(n, want) {
			return true
		}
		size := u32(v, 4)
		if size&0x80000000 != 0 { // up to four bytes stand in the place of their address
			if size &= 0x7fffffff; size <= 4 {
				out = v[8 : 8+size]
			}
		} else if c := t.cell(u32(v, 8), int(size)); c != nil && size <= 16344 {
			out = c[:size]
		}
		return false
	})
	return out
}
