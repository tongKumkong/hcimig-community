package vmware

import "testing"

// F3: vSphere's type for Windows Server 2016 is also that of every later
// Windows Server there: said as "2016 or later", never as a flat 2016.
func TestGuestWords(t *testing.T) {
	for _, c := range []struct{ full, id, want string }{
		{"Microsoft Windows Server 2016 (64-bit)", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)"},
		{"Microsoft Windows Server 2016 or later (64-bit)", "windows9Server64Guest", "Microsoft Windows Server 2016 or later (64-bit)"},
		{"Microsoft Windows 10 (64-bit)", "windows9_64Guest", "Microsoft Windows 10 or later (64-bit)"},
		{"Microsoft Windows Server 2019 (64-bit)", "windows2019srv_64Guest", "Microsoft Windows Server 2019 (64-bit)"},
		{"Microsoft Windows Server 2016 (64-bit)", "", "Microsoft Windows Server 2016 (64-bit)"}, // the type not known: as it says
		{"Ubuntu Linux (64-bit)", "ubuntu64Guest", "Ubuntu Linux (64-bit)"},
	} {
		if got := GuestWords(c.full, c.id); got != c.want {
			t.Errorf("%q %q: %q, want %q", c.full, c.id, got, c.want)
		}
	}
}
