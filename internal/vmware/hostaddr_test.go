package vmware

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/vmware/nfc"
)

// hostNets: the VMkernel adapters of a host as vSphere lists them, with the
// ones that are switched on for a kind of traffic.
func hostNets(management, backup string) string {
	nic := func(kind, ip string) string {
		s := `<VirtualNicManagerNetConfig><nicType>` + kind + `</nicType><multiSelectAllowed>true</multiSelectAllowed>`
		for i, a := range []string{"192.0.2.10", "192.0.2.110"} {
			s += fmt.Sprintf(`<candidateVnic><device>vmk%d</device><key>%s.key-vim.host.VirtualNic-vmk%d</key><portgroup>x</portgroup><spec><ip><dhcp>false</dhcp><ipAddress>%s</ipAddress></ip></spec></candidateVnic>`, i, kind, i, a)
			if a == ip {
				s += fmt.Sprintf(`<selectedVnic>%s.key-vim.host.VirtualNic-vmk%d</selectedVnic>`, kind, i)
			}
		}
		return s + `</VirtualNicManagerNetConfig>`
	}
	return val("ArrayOfVirtualNicManagerNetConfig", nic("vmotion", "")+nic("management", management)+nic("vSphereBackupNFC", backup))
}

// fakeHosts: what answers on the network, by address.
type fakeHosts struct {
	mu     sync.Mutex
	no     map[string]error // connecting fails with it; not in it: answers
	tls    map[string]bool  // another machine is there
	looks  []string
	dialed []string
}

func (f *fakeHosts) lookedAt(where string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.looks {
		if l == where {
			n++
		}
	}
	return n
}

func useFakeHosts(t *testing.T, f *fakeHosts) {
	look, dial := nfcAnswers, nfcDial
	nfcAnswers = func(ctx context.Context, where string) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.looks = append(f.looks, where)
		return f.no[where]
	}
	nfcDial = func(ctx context.Context, addr string, tk nfc.Ticket, o nfc.Options) (*nfc.Conn, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		where := joinPort(addr, nfcPort)
		f.dialed = append(f.dialed, where)
		if f.no[where] != nil {
			return nil, fmt.Errorf("%w: %w", nfc.ErrConnect, f.no[where])
		}
		if f.tls[where] {
			return nil, fmt.Errorf("nfc: TLS with the host: %w", nfc.ErrTLS)
		}
		return &nfc.Conn{}, nil
	}
	t.Cleanup(func() { nfcAnswers, nfcDial = look, dial })
}

var (
	noName  = &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "esx01.example", IsNotFound: true}}
	noReply = &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("i/o timeout")}
)

// The host is looked for on its network for backups, by the name in the
// ticket and at its management address, in this order; what answered is
// remembered. The advice fits the reason.
func TestAddressOfTheHost(t *testing.T) {
	const backup, name, management = "192.0.2.110:902", "esx01.example:902", "192.0.2.10:902"
	for _, x := range []struct {
		what   string
		tagged string
		denied bool // the account may not read the host's settings
		net    *fakeHosts
		want   string
		dialed int
		say    []string
		not    string
	}{
		{what: "a network for backups", tagged: "192.0.2.110", want: backup, dialed: 1},
		{what: "it is not reached from here", tagged: "192.0.2.110", net: &fakeHosts{no: map[string]error{backup: noReply}}, want: name, dialed: 1},
		{what: "another machine has its address here", tagged: "192.0.2.110", net: &fakeHosts{tls: map[string]bool{backup: true}}, want: name, dialed: 2},
		{what: "no such network", want: name, dialed: 1},
		{what: "the name does not resolve", net: &fakeHosts{no: map[string]error{name: noName}}, want: management, dialed: 1},
		{what: "nor is the port open", net: &fakeHosts{no: map[string]error{name: noName, management: noReply}},
			say: []string{"esx01.example: this name does not resolve here", "192.0.2.10: i/o timeout", "open TCP port 902"}, not: "DNS"},
		{what: "only the name is known", denied: true, net: &fakeHosts{no: map[string]error{name: noName}},
			say: []string{"esx01.example: this name does not resolve here", "DNS server"}, not: "open TCP port"},
	} {
		x := x
		t.Run(x.what, func(t *testing.T) {
			f := newFake(t)
			f.webVM("vm-1", "poweredOn")
			if !x.denied {
				f.set("host-9", "config.virtualNicManagerInfo.netConfig", hostNets("192.0.2.10", x.tagged))
			}
			c := connect(t, f)
			h := x.net
			if h == nil {
				h = &fakeHosts{}
			}
			useFakeHosts(t, h)
			tk := nfc.Ticket{Host: "esx01.example", SSLThumbprint: "x", SessionID: "one"}
			_, where, err := c.connectNFC(context.Background(), vmRef("vm-1"), tk, nfc.Options{})
			if len(x.say) > 0 {
				for _, s := range x.say {
					if err == nil || !strings.Contains(err.Error(), s) {
						t.Fatalf("error %v, want %q in it", err, s)
					}
				}
				if strings.Contains(err.Error(), x.not) {
					t.Fatalf("wrong advice: %v", err)
				}
				return
			}
			if err != nil || where != x.want || len(h.dialed) != x.dialed {
				t.Fatalf("%s after %v (%v), want %s", where, h.dialed, err, x.want)
			}
			// The next session goes there without a look around, and
			// around again when it does not answer any more.
			n := h.lookedAt(x.want)
			if _, where, err = c.connectNFC(context.Background(), vmRef("vm-1"), tk, nfc.Options{}); err != nil || where != x.want || h.lookedAt(x.want) != n {
				t.Fatalf("again: %s, looked at %d times more (%v)", where, h.lookedAt(x.want)-n, err)
			}
			h.mu.Lock()
			if h.no == nil {
				h.no = map[string]error{}
			}
			h.no[x.want] = noReply
			h.mu.Unlock()
			_, where, err = c.connectNFC(context.Background(), vmRef("vm-1"), tk, nfc.Options{})
			if x.want == management {
				if err == nil {
					t.Fatalf("nothing answers, and it was reached at %s", where)
				}
			} else if err != nil || where == x.want {
				t.Fatalf("%s does not answer any more: %s (%v)", x.want, where, err)
			}
		})
	}
}

// The connection check looks at one connected host of every cluster.
func TestProbeLooksAtTheNFCPort(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	f.objs["host-10"] = fakeObj{"HostSystem", "esx02.example", "domain-c8", ""}
	f.objs["domain-c18"] = fakeObj{"ClusterComputeResource", "Second", "group-h4", ""}
	f.objs["host-21"] = fakeObj{"HostSystem", "esx21.example", "domain-c18", ""}
	f.objs["host-22"] = fakeObj{"HostSystem", "esx22.example", "domain-c18", ""}
	f.set("host-21", "runtime.connectionState", val("HostSystemConnectionState", "disconnected"))
	f.set("host-9", "config.product.version", val("xsd:string", "7.0.3"))
	f.set("host-22", "config.product.version", val("xsd:string", "6.5.0"))
	h := &fakeHosts{}
	useFakeHosts(t, h)
	var hosts []NFCHost
	_, c := probe(f, "pw", ProbeOptions{NFCHosts: &hosts})
	ck := c["nfc-port"]
	if ck.Status != compat.OK || !strings.Contains(ck.Detail, "2 of 2 answer") || len(hosts) != 2 || hosts[0].Name != "esx01.example" || !hosts[0].Needed || hosts[1].Name != "esx22.example" || hosts[1].Needed {
		t.Fatalf("%+v %+v", ck, hosts)
	}
	// Not reached: a warning where running VMs need it, a word elsewhere.
	h.no = map[string]error{"esx22.example:902": noReply}
	r, c := probe(f, "pw", ProbeOptions{})
	if ck = c["nfc-port"]; ck.Status != compat.OK || !strings.Contains(ck.Detail, "1 of 2 answer") || !strings.Contains(ck.Detail, "esx22.example: i/o timeout") {
		t.Fatalf("%+v", ck)
	}
	h.no = map[string]error{"esx01.example:902": noName}
	if r, c = probe(f, "pw", ProbeOptions{}); c["nfc-port"].Status != compat.Warn || !strings.Contains(c["nfc-port"].Detail, "does not resolve") || r.Blocking(compat.NeedLive) != nil {
		t.Fatalf("%+v", c["nfc-port"])
	}
}
