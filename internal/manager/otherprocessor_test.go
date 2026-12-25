package manager

import (
	"testing"

	"hcimig/internal/inventory"
)

// An ARM Linux or Windows is told so before anything is copied; nobody else is
// held up.
func TestOtherProcessor(t *testing.T) {
	for _, c := range []struct {
		platform, arch string
		asIs, refused  bool
	}{{"linux", "arm64", false, true}, {"linux", "arm64", true, false}, {"linux", "amd64", false, false}, {"linux", "386", false, false}, {"linux", "", false, false}, {"vmware", "", false, false},
		{"windows", "arm64", false, true}, {"windows", "arm64", true, false}, {"windows", "amd64", false, false}, {"windows", "386", false, false}} {
		if got := otherProcessor(&inventory.Machine{Platform: c.platform, Arch: c.arch}, c.asIs) != ""; got != c.refused {
			t.Errorf("%+v: refused %v", c, got)
		}
	}
}
