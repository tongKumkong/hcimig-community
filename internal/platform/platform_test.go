package platform

import "testing"

// A system at work is told from one that hangs by what its VM does, on a large
// one too, and a figure that is not there says nothing.
func TestASystemThatWorks(t *testing.T) {
	for _, c := range []struct {
		l            Load
		works, known bool
		says         string
	}{
		{Load{CPUs: 0.9, Of: 4, Writes: 85}, true, true, "processors 22% busy, 85 writes a second"},
		{Load{CPUs: 0.02, Of: 4, Writes: 40}, true, true, "processors 0% busy, 40 writes a second"},
		{Load{CPUs: 1, Of: 2, Writes: -1}, true, true, "processors 50% busy"},
		{Load{CPUs: -1, Of: 2, Writes: 12}, true, true, "12 writes a second"},
		{Load{CPUs: 0.02, Of: 4, Writes: 0.4}, false, true, "processors 0% busy, 0 writes a second"},
		{Load{CPUs: 0.6, Of: 128, Writes: 1}, false, true, "processors 0% busy, 1 writes a second"},
		{NoLoad, false, false, ""},
	} {
		if c.l.Works() != c.works || c.l.Known() != c.known || c.l.String() != c.says {
			t.Errorf("%+v: works %v, known %v, %q", c.l, c.l.Works(), c.l.Known(), c.l)
		}
	}
}

// Which machines have the setting of their own: a kernel before 3.10, as its release says.
func TestOldLinux(t *testing.T) {
	for release, want := range map[string]bool{
		"2.6.32-754.el6.x86_64":     true,
		"2.6.18-419.el5":            true,
		"3.0.101-108.129-default":   true, // SLES 11
		"3.8.13-118.el6uek.x86_64":  true,
		"3.9.0":                     true,
		"3.10.0-1160.el7.x86_64":    false,
		"3.13.0-24-generic":         false,
		"4.1.12-124.48.6.el6uek":    false,
		"6.8.0-45-generic":          false,
		"":                          false,
		"unknown":                   false,
		"10.0.17763":                false,
		"4.18.0-553.el8_10.x86_64 ": false,
	} {
		if got := OldLinux(release); got != want {
			t.Errorf("%q: %v", release, got)
		}
	}
}
