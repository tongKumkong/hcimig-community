package addrlook

import "testing"

func TestLeaseOf(t *testing.T) {
	log := "[finalize] RESULT addrs=192.0.2.10\n[finalize] RESULT dhcp-addrs=192.0.2.12=card 192.0.2.120=id 198.51.100.7=same\n"
	for ip, want := range map[string]string{"192.0.2.12": LeaseCard, "192.0.2.120": LeaseID, "198.51.100.7": LeaseSame, "192.0.2.10": "", "192.0.2.1": ""} {
		if got := LeaseOf(log, ip); got != want {
			t.Errorf("%s: %q, want %q", ip, got, want)
		}
	}
	// The adaptation ran again on the same disks: its last word counts.
	if got := LeaseOf(log+"[finalize] RESULT dhcp-addrs=192.0.2.12=same\n", "192.0.2.120"); got != "" {
		t.Errorf("a word of an earlier run is kept: %q", got)
	}
}
