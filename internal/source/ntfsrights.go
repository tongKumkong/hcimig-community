package source

import (
	"errors"
	"fmt"
)

// Who owns the first folder of an NTFS volume and who may do what in it: its security
// descriptor. mkntfs gives a new volume one by which every account that has signed in
// may write and delete, so a disk that is new and empty on the new VM gets the one that
// was there.
//
// It lies in one of two places. The first folder of a volume that Windows has made has
// one of its own, attribute 0x50 of its file record. The others are in a list that all
// files share, the stream $SDS of the file $Secure (ntfssds.go): then the folder's
// standard information has the number of its entry, which is 0 before, and the index
// $SII of the same file says for every number where the entry begins.

const attrSecurity = 0x50

// rootRights is that descriptor, as rightsOnly makes it.
func (v *rawNTFS) rootRights() ([]byte, error) {
	b, err := v.Record(recRoot)
	if err != nil {
		return nil, err
	}
	attrs, err := parseRecord(b)
	if err != nil {
		return nil, err
	}
	number := uint32(0)
	for _, a := range attrs {
		if a.Type == attrStandard && len(a.Value) >= 72 { // 48 without what came with Windows 2000
			number = le32b(a.Value[52:])
		}
	}
	var sd []byte
	if number != 0 {
		sd, err = v.sharedRights(number)
	} else {
		sd, err = v.value(recRoot, attrSecurity, "")
	}
	if err != nil {
		return nil, err
	}
	return rightsOnly(sd)
}

// value is what an attribute of a file holds, wherever it lies.
func (v *rawNTFS) value(num int64, typ uint32, name string) ([]byte, error) {
	parts, err := recordAttrs(v, num, func(t uint32, n string) bool { return t == typ && n == name })
	if err != nil {
		return nil, err
	}
	if len(parts) == 0 {
		return nil, errNoContent
	}
	if !parts[0].NonResident {
		return parts[0].Value, nil
	}
	runs, size, valid, err := v.stream(num, typ, name, false)
	if err != nil {
		return nil, err
	}
	if size > sdsBlock || valid < size {
		return nil, errors.New("its length makes no sense")
	}
	b := make([]byte, size)
	return b, v.read(runs, 0, b)
}

// sharedRights is the descriptor of that number.
func (v *rawNTFS) sharedRights(number uint32) ([]byte, error) {
	place, length, err := v.rightsPlace(number)
	if err != nil {
		return nil, fmt.Errorf("the index of its descriptors: %v", err)
	}
	runs, _, valid, err := v.data(recSecure, "$SDS", true)
	if err != nil {
		return nil, fmt.Errorf("its list of descriptors: %v", err)
	}
	if place < 0 || length < sdsHeader || length > sdsBlock {
		return nil, fmt.Errorf("the index of its descriptors: number %d has a place that makes no sense", number)
	}
	b := make([]byte, length)
	for _, at := range []int64{place, place + sdsBlock} { // the second copy
		if at > valid-int64(length) || v.read(runs, at, b) != nil || sdsEntry(b, place) != length || le32b(b[4:]) != number {
			continue
		}
		return b[sdsHeader:], nil
	}
	return nil, fmt.Errorf("its list of descriptors: number %d is not where the index has it", number)
}

// rightsPlace looks a number up in $SII: where in $SDS its entry begins, and its length.
// The index is a tree, its keys the numbers, which go up. An entry of a node: where its
// data begin and how long they are (2 bytes each, and 4 that are not used), its own length,
// that of its key, flags (2 bytes each, and 2 not used), the key. Flags: 1: below it lies
// a node with what comes before it, whose place is the entry's last 8 bytes; 2: the last
// of the node, without a key. The data are the head of the entry in $SDS.
func (v *rawNTFS) rightsPlace(number uint32) (place int64, length int, err error) {
	node, err := v.value(recSecure, attrIndexRoot, "$SII")
	if err != nil {
		return 0, 0, err
	}
	bad := errors.New("it makes no sense")
	if len(node) < 32 {
		return 0, 0, bad
	}
	// Blocks smaller than a cluster are counted in pieces of 512 bytes, others in clusters.
	size, unit := int64(le32b(node[8:])), v.cs
	if size < v.cs {
		unit = 512
	}
	if size < 512 || size > 64<<10 || size&(size-1) != 0 {
		return 0, 0, bad
	}
	var runs []lcnRun
	for head, depth := 16, 0; depth < 16; depth++ {
		below := int64(-1)
		for at := head + int(le32b(node[head:])); below < 0; {
			if at < head || at > len(node)-16 {
				return 0, 0, bad
			}
			e, key, flags := node[at:], le16(node[at+10:]), le16(node[at+12:])
			n := le16(e[8:])
			if n < 16 || n > len(e) {
				return 0, 0, bad
			}
			e = e[:n]
			if flags&2 == 0 {
				data := le16(e)
				if key != 4 || data < 20 || data+sdsHeader > n {
					return 0, 0, bad
				}
				k := le32b(e[16:])
				if k == number {
					return leInt64(e[data+8:]), int(le32b(e[data+16:])), nil
				}
				if k < number {
					at += n
					continue
				}
			}
			if flags&1 == 0 {
				return 0, 0, fmt.Errorf("it has no number %d", number)
			}
			if n < 24 {
				return 0, 0, bad
			}
			if below = leInt64(e[n-8:]); below < 0 {
				return 0, 0, bad
			}
		}
		if runs == nil {
			if runs, _, _, err = v.stream(recSecure, attrIndexAlloc, "$SII", false); err != nil {
				return 0, 0, err
			}
		}
		if below > (1<<40)/unit {
			return 0, 0, bad
		}
		node, head = make([]byte, size), 24
		if err := v.read(runs, below*unit, node); err != nil {
			return 0, 0, err
		}
		if err := unprotect(node, "INDX"); err != nil {
			return 0, 0, err
		}
	}
	return 0, 0, bad
}

// rightsOnly puts a descriptor together anew from its owner, its group and its list of
// who may do what. What is to be audited stays behind, as does room that is not used:
// mkntfs leaves nearly 4 KB of it in the list.
func rightsOnly(sd []byte) ([]byte, error) {
	bad := errors.New("the descriptor of its first folder makes no sense")
	// The first byte is its version; the last bit of the third and fourth says that all of
	// it lies in one piece.
	if len(sd) < 20 || sd[0] != 1 || le16(sd[2:])&0x8000 == 0 {
		return nil, bad
	}
	account := func(at uint32) []byte {
		if at < 20 || int64(at) > int64(len(sd)-8) {
			return nil
		}
		b := sd[at:]
		n := 8 + 4*int(b[1])
		if b[0] != 1 || b[1] > 15 || n > len(b) {
			return nil
		}
		return b[:n]
	}
	owner, group := account(le32b(sd[4:])), account(le32b(sd[8:]))
	if owner == nil || group == nil {
		return nil, bad
	}
	var list []byte // none: everybody may do everything
	if at := le32b(sd[16:]); at != 0 && le16(sd[2:])&0x4 != 0 {
		if at < 20 || int64(at) > int64(len(sd)-8) {
			return nil, bad
		}
		b := sd[at:]
		size, end := le16(b[2:]), 8
		if b[0] != 2 && b[0] != 4 || size > len(b) {
			return nil, bad
		}
		for i := le16(b[4:]); i > 0; i-- {
			if end > size-4 {
				return nil, bad
			}
			n := le16(b[end+2:])
			if n < 8 || n%4 != 0 || n > size-end {
				return nil, bad
			}
			end += n
		}
		list = append(list, b[:end]...)
		put16(list[2:], end)
	}
	out := make([]byte, 20, 20+len(list)+len(owner)+len(group))
	out[0] = 1
	// Of its flags those that speak of these three: given by default (1, 2, 8), there is
	// a list (4), it came from above (0x100, 0x400), nothing is to come from there (0x1000).
	put16(out[2:], le16(sd[2:])&0x950f)
	put32(out[4:], len(out)+len(list))
	put32(out[8:], len(out)+len(list)+len(owner))
	if list != nil {
		put32(out[16:], len(out))
	}
	return append(append(append(out, list...), owner...), group...), nil
}
