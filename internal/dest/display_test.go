package dest

import "testing"

func TestCutoverDisplay(t *testing.T) {
	for _, c := range []struct {
		set   string
		uefi  bool
		found string
		want  string
	}{
		{"", false, "", ""},                     // an old Windows or Linux: as before
		{"", false, "vmware,std,cirrus", "std"}, // a recent kernel
		{"", false, "vmware,cirrus", ""},        // vmwgfx alone proves nothing
		{"", false, "qxl", ""},                  //
		{"", true, "std", "std"},                // UEFI
		{"", true, "cirrus", ""},                // the driver's Standard VGA, never Cirrus
		{"vmware", false, "std", "vmware"},      // a person's choice
		{"cirrus", true, "", "std"},             // that would not start
	} {
		if got, _ := CutoverDisplay(c.set, c.uefi, c.found); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
