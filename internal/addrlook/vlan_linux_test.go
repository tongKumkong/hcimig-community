package addrlook

import (
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// The question in a VLAN on real interfaces of this kernel: a cable (veth) whose other end has
// one address without a number and two in VLANs. It needs a container of its own:
//
//	scripts/go.sh test -c -o addrlook.test ./internal/addrlook/
//	docker run --rm --cap-add NET_ADMIN --cap-add NET_RAW -e HCIMIG_LINE=1 -v "$PWD":/w -w /w alpine ./addrlook.test -test.v -test.run TestAskInAVLAN
func TestAskInAVLAN(t *testing.T) {
	if os.Getenv("HCIMIG_LINE") == "" {
		t.Skip("needs a container that may make interfaces")
	}
	for _, c := range []string{"link add hc0 type veth", "link set veth0 name hc1", "link add link hc1 name hc1.20 type vlan id 20", "link add link hc1 name hc1.30 type vlan id 30",
		"addr add 192.0.2.10/24 dev hc1", "addr add 198.51.100.1/24 dev hc1.20", "addr add 203.0.113.1/24 dev hc1.30",
		"link set hc0 up", "link set hc1 up", "link set hc1.20 up", "link set hc1.30 up"} {
		if out, err := exec.Command("ip", strings.Fields(c)...).CombinedOutput(); err != nil {
			t.Fatalf("ip %s: %v %s", c, err, out)
		}
	}
	i, err := net.InterfaceByName("hc0")
	if err != nil {
		t.Fatal(err)
	}
	ips := []net.IP{net.ParseIP("192.0.2.10"), net.ParseIP("198.51.100.1"), net.ParseIP("203.0.113.1")}
	ask := func(tags map[string]int) string {
		got, err := System().Ask(Card{Name: "hc0", MAC: i.HardwareAddr, Tags: tags}, ips, 3, 900*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		var l []string
		for _, ip := range ips {
			if got[ip.String()] != nil {
				l = append(l, ip.String())
			}
		}
		return strings.Join(l, " ")
	}
	for _, x := range []struct {
		tags map[string]int
		want string
	}{
		{map[string]int{"198.51.100.1": 20, "203.0.113.1": 30}, "192.0.2.10 198.51.100.1 203.0.113.1"},
		// The machine at the other end answers for each address of its own wherever it is asked,
		// and in no VLAN that it is not in.
		{map[string]int{"192.0.2.10": 20, "198.51.100.1": 40}, "192.0.2.10 203.0.113.1"},
		{nil, "192.0.2.10 198.51.100.1 203.0.113.1"},
	} {
		if got := ask(x.tags); got != x.want {
			t.Errorf("asked with %v: %q answer, want %q", x.tags, got, x.want)
		}
	}
}
