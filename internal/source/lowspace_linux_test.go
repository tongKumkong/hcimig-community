package source

import (
	"strings"
	"testing"
)

// A nearly full root file system is said before the cutover: the guest
// tools cannot unpack on it (seen on a CentOS 6.6). One file system is
// named once, whichever of its paths was asked first.
func TestLowSpaceNotes(t *testing.T) {
	fs := map[string][2]interface{}{}
	free := func(p string) (int64, string, bool) {
		v, ok := fs[p]
		if !ok {
			return 0, "", false
		}
		return v[0].(int64), v[1].(string), true
	}
	fs["/"], fs["/var/lib"] = [2]interface{}{int64(40 << 20), "a"}, [2]interface{}{int64(40 << 20), "a"}
	n := lowSpaceNotes(free)
	if len(n) != 1 || !strings.Contains(n[0], "file system of / has only 40") || !strings.Contains(n[0], "guest tools") {
		t.Fatalf("a full root: %q", n)
	}
	fs["/"] = [2]interface{}{int64(5 << 30), "a"}
	fs["/var/lib"] = [2]interface{}{int64(100 << 20), "b"}
	if n := lowSpaceNotes(free); len(n) != 1 || !strings.Contains(n[0], "/var/lib") {
		t.Fatalf("a full /var: %q", n)
	}
	fs["/var/lib"] = [2]interface{}{int64(5 << 30), "b"}
	if n := lowSpaceNotes(free); len(n) != 0 {
		t.Fatalf("room enough: %q", n)
	}
	delete(fs, "/var/lib")
	delete(fs, "/")
	if n := lowSpaceNotes(free); len(n) != 0 {
		t.Fatalf("nothing could be asked: %q", n)
	}
}
