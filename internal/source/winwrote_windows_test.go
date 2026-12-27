package source

import (
	"sort"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// On a real Windows, as an administrator (go test -c, and started there): Windows says of
// every process what it has written, and the list that the cutover dialog gets is made from
// that. What it names is printed: which programs run there only a person knows.
func TestWhatWritesOnARealWindows(t *testing.T) {
	if n := writtenBy(4); n == 0 {
		t.Error("nothing was written by the process System")
	}
	w := localWrites(&inventory.Machine{Platform: "windows"})
	sort.Slice(w, func(a, b int) bool { return w[a].bytes > w[b].bytes })
	for _, p := range w {
		t.Logf("%s (process %d, service %q): %d MB in %s", p.name, p.pid, p.service, p.bytes>>20, time.Duration(p.age)*time.Second)
	}
	all, own := processes(), 0
	for pid, p := range all {
		if n := writtenBy(pid); n >= writerLeast {
			own++
			t.Logf("  counted: %s (process %d, session %d, services %q): %d MB", p.name, pid, sessionOf(pid), servicesByPID()[pid], n>>20)
		}
	}
	t.Logf("%d of %d processes have written %d bytes or more", own, len(all), writerLeast)
	var l writersLook
	for _, x := range l.take(time.Now(), func() []wrote { return w }) {
		t.Logf("named: %+v", x)
	}
}
