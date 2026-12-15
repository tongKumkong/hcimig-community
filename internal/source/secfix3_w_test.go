package source

import (
	"strings"
	"testing"
)

// A shadow copy id from the record on disk reaches PowerShell only when it
// is exactly a GUID in braces; anything else is said and dropped.
func TestStaleShadowIDsOnlyGUIDs(t *testing.T) {
	good := "{3F2504E0-4F89-11D3-9A0C-0305E82C3301}"
	planted := `x'};New-Item('C:\Windows\Temp\marker.txt');@()|%{'`
	var said []string
	got := staleShadowIDs(good+"\n"+planted+"\n{3F2504E0-4F89-11D3-9A0C-0305E82C3301}x\n", func(f string, a ...interface{}) { said = append(said, f) })
	if len(got) != 1 || got[0] != good || len(said) != 2 {
		t.Fatalf("ids %q, said %d", got, len(said))
	}
	for _, l := range said {
		if strings.Contains(l, "New-Item") {
			t.Fatalf("the planted text was logged: %s", l)
		}
	}
	if _, ok := shadowDeleteScript(planted); ok {
		t.Fatal("a script was made for a planted id")
	}
	s, ok := shadowDeleteScript(good)
	if !ok || !strings.Contains(s, "$_.ID -eq '"+good+"'") {
		t.Fatalf("script %q", s)
	}
}
