package source

import (
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

func ex(v ...int64) []transfer.Extent {
	var out []transfer.Extent
	for i := 0; i+1 < len(v); i += 2 {
		out = append(out, transfer.Extent{Offset: v[i], Length: v[i+1]})
	}
	return out
}

func TestSubtractExtents(t *testing.T) {
	for _, c := range []struct{ a, b, want []transfer.Extent }{
		{ex(0, 100), nil, ex(0, 100)},
		{ex(0, 100), ex(0, 100), nil},
		{ex(0, 100), ex(10, 20), ex(0, 10, 30, 70)},
		{ex(0, 100), ex(0, 10, 90, 10), ex(10, 80)},
		{ex(0, 100, 200, 100), ex(50, 200), ex(0, 50, 250, 50)},
		{ex(10, 10, 30, 10, 50, 10), ex(0, 15, 35, 100), ex(15, 5, 30, 5)},
		{nil, ex(0, 10), nil},
		{ex(100, 50), ex(0, 10, 20, 10, 200, 10), ex(100, 50)},
	} {
		if got := subtractExtents(c.a, c.b); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v minus %v = %v, want %v", c.a, c.b, got, c.want)
		}
	}
	if got := mergeExtents(ex(50, 10, 0, 10, 10, 5, 55, 20, 90, 0)); !reflect.DeepEqual(got, ex(0, 15, 50, 25)) {
		t.Errorf("merge: %v", got)
	}
}

// Space that was free at the last pass and is in use now is named, whether
// or not anything was written there; space that is still free is not.
func TestFreeHistoryNamesSpaceTakenIntoUse(t *testing.T) {
	var h freeHist
	h.add("t1", ex(100, 100, 400, 100))
	h.add("t2", ex(150, 50, 400, 50)) // the current pass
	got, ok := h.usedSince("t1", "t2", ex(150, 50, 400, 50))
	if !ok || !reflect.DeepEqual(got, ex(100, 50, 450, 50)) {
		t.Fatalf("got %v %v", got, ok)
	}
	// A pass that failed half way zeroed some of its own free space on the
	// new VM: the next pass, asking from the last finished one, gets both.
	h.add("t3", ex(150, 50))
	got, ok = h.usedSince("t1", "t3", ex(150, 50))
	if !ok || !reflect.DeepEqual(got, ex(100, 50, 400, 100)) {
		t.Fatalf("after a failed pass: %v %v", got, ok)
	}
	// Asking from t2 forgets t1; asking from t1 again is then not known.
	if _, ok := h.usedSince("t2", "t3", nil); !ok {
		t.Fatal("t2 not known")
	}
	if _, ok := h.usedSince("t1", "t3", nil); ok {
		t.Fatal("t1 still known after a later pass was asked from")
	}
	// Only so many passes are kept.
	var k freeHist
	for i := 0; i < freeHistMost+3; i++ {
		k.add(string(rune('a'+i)), ex(int64(i)*10, 5))
	}
	if _, ok := k.usedSince("a", "zz", nil); ok {
		t.Fatal("the oldest pass was kept beyond the limit")
	}
	if got, ok := k.usedSince("d", "zz", nil); !ok || len(got) != freeHistMost {
		t.Fatalf("kept passes: %v %v", got, ok)
	}
}

func TestShadowStorageNames(t *testing.T) {
	for name, want := range map[string]bool{
		"{3808876b-c176-4e48-b7ae-04046e6cc752}":                                       true,
		"{2a8d7103-f067-11f1-aac2-fefcfe561e1b}{3808876b-c176-4e48-b7ae-04046e6cc752}": true,
		"{2A8D7103-F067-11F1-AAC2-FEFCFE561E1B}{3808876B-C176-4E48-B7AE-04046E6CC752}": true,
		"tracking.log": false,
		"{3808876b-c176-4e48-b7ae-04046e6cc752}.bak": false,
		"IndexerVolumeGuid":                          false,
	} {
		if isShadowStorage(name) != want {
			t.Errorf("%s: %v, want %v", name, !want, want)
		}
	}
	if storageLine("C:", nil, nil) != "" {
		t.Fatal("a line for no files")
	}
	// The stores of the shadow copies are not read; the catalogue is.
	svi := shadowStorageDir + `\`
	all := []skipFile{
		{Path: svi + "{2a8d7103-f067-11f1-aac2-fefcfe561e1b}" + shadowStorageSuffix, Bytes: 320 << 20, Ext: []transfer.Extent{{Offset: 1 << 30, Length: 320 << 20}}},
		{Path: svi + strings.ToUpper(shadowStorageSuffix), Bytes: 64 << 10, Ext: []transfer.Extent{{Offset: 4 << 30, Length: 64 << 10}}},
		{Path: svi + "{11111111-f067-11f1-aac2-fefcfe561e1b}" + shadowStorageSuffix, Bytes: 16 << 20, Ext: []transfer.Extent{{Offset: 2 << 30, Length: 16 << 20}}},
	}
	stores, cat := splitStores(all)
	if len(stores) != 2 || len(cat) != 1 || cat[0].Bytes != 64<<10 || skipBytes(stores) != 336<<20 {
		t.Fatalf("stores %+v, catalogue %+v", stores, cat)
	}
	l := storageLine("C:", stores, cat)
	if !strings.Contains(l, "C: shadow copy storage: 336.0 MiB in 2 file(s) in System Volume Information not read") || !strings.Contains(l, "previous versions do not come along") ||
		!strings.Contains(l, "catalogue (64.0 KiB) is read at every copy and is not used to check the record") {
		t.Fatal(l)
	}
	if l := storageLine("D:", nil, cat); !strings.Contains(l, "no shadow copy has a store") || !strings.Contains(l, "catalogue") {
		t.Fatal(l)
	}
	if n := storageNote(stores); n.Bytes != 336<<20 || !strings.Contains(n.Name, "2 file(s)") || !strings.Contains(n.Name, shadowStorageSuffix) {
		t.Fatalf("%+v", n)
	}
}
