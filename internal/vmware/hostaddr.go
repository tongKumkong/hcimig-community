package vmware

// Where the NFC service of a VM's host answers. A ticket names the host as
// vCenter knows it. That name may not resolve where this program runs, and a
// site may have built a network of its own for the traffic of backups (the
// VMkernel adapter tagged vSphereBackupNFC), which VMware's own library uses
// too. The ticket holds the fingerprint of the host's certificate, so that an
// address cannot lead to another machine unnoticed.

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/vmware/nfc"
)

const nfcPort = 902

// nfcAnswers connects once and hangs up: a firewall that drops connections
// says nothing, so an address has 5 seconds. Tests replace it.
var nfcAnswers = func(ctx context.Context, where string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", where)
	if err == nil {
		conn.Close()
	}
	return err
}

// nfcDial is replaced by tests.
var nfcDial = nfc.Dial

func joinPort(addr string, port int) string {
	return net.JoinHostPort(strings.Trim(addr, "[]"), strconv.Itoa(port))
}

// hostAddrs lists the addresses of a host in the order they are tried: its
// network for backups, its name, its management network. An account that may
// not read the host's settings gets the name alone.
func (c *Client) hostAddrs(ctx context.Context, host moRef, name string) []string {
	const prop = "config.virtualNicManagerInfo.netConfig"
	nets := map[string][]string{}
	if host.Value != "" {
		if p, err := c.props(ctx, host, prop); err == nil && p[prop] != nil {
			for _, nc := range p[prop].Kids {
				on := map[string]bool{}
				for _, k := range nc.children("selectedVnic") {
					on[strings.TrimSpace(k.Text)] = true
				}
				for _, v := range nc.children("candidateVnic") {
					ip := net.ParseIP(v.str("spec", "ip", "ipAddress"))
					if on[v.str("key")] && ip != nil && !ip.IsUnspecified() && !ip.IsLinkLocalUnicast() {
						nets[nc.str("nicType")] = append(nets[nc.str("nicType")], ip.String())
					}
				}
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range append(append(nets["vSphereBackupNFC"], name), nets["management"]...) {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out
}

// firstAnswer asks all addresses at once and returns the first of the list
// that answers. When none does the error says why, and what to do.
func firstAnswer(ctx context.Context, addrs []string, port int) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	said := make([]chan error, len(addrs))
	for i, a := range addrs {
		said[i] = make(chan error, 1)
		go func(where string, ch chan error) { ch <- nfcAnswers(ctx, where) }(joinPort(a, port), said[i])
	}
	var no []string
	advice := "give this machine a DNS server that knows the ESXi hosts"
	for i, a := range addrs {
		err := <-said[i]
		if err == nil {
			return i, nil
		}
		var dns *net.DNSError
		var op *net.OpError
		if errors.As(err, &dns) {
			no = append(no, a+": this name does not resolve here")
			continue
		}
		if errors.As(err, &op) {
			err = op.Err // without the address once more
		}
		no = append(no, fmt.Sprintf("%s: %v", a, err))
		advice = fmt.Sprintf("open TCP port %d from this machine to the ESXi hosts", port)
	}
	return -1, fmt.Errorf("%w: %s. To do: %s", nfc.ErrConnect, strings.Join(no, "; "), advice)
}

// connectNFC opens the session of a ticket at the first address of its host
// that answers, and remembers that address for the next ones.
func (c *Client) connectNFC(ctx context.Context, vm moRef, t nfc.Ticket, o nfc.Options) (*nfc.Conn, string, error) {
	port, name := t.Port, t.Host
	if port == 0 {
		port = nfcPort
	}
	if name == "" {
		name = c.host() // signed in to the host itself
	}
	// Another machine answers there, or nobody: the ticket was not shown yet
	// and is good for another address.
	elsewhere := func(err error) bool { return errors.Is(err, nfc.ErrConnect) || errors.Is(err, nfc.ErrTLS) }
	if a, ok := c.nfcAddr.Load(name); ok {
		conn, err := nfcDial(ctx, a.(string), t, o)
		if !elsewhere(err) {
			return conn, joinPort(a.(string), port), err
		}
		c.nfcAddr.Delete(name)
	}
	var host moRef
	if p, err := c.props(ctx, vm, "runtime.host"); err == nil {
		host = p["runtime.host"].ref()
	}
	addrs := c.hostAddrs(ctx, host, name)
	for {
		i, err := firstAnswer(ctx, addrs, port)
		if err != nil {
			return nil, joinPort(name, port), err
		}
		a := addrs[i]
		conn, err := nfcDial(ctx, a, t, o)
		if err == nil {
			c.nfcAddr.Store(name, a)
		}
		if !elsewhere(err) || len(addrs) == 1 {
			return conn, joinPort(a, port), err
		}
		c.logf("vmware: %s is not reached at %s: %v", name, joinPort(a, port), err)
		addrs = append(addrs[:i:i], addrs[i+1:]...)
	}
}

// NFCHost is a host whose NFC port the connection check looks at.
type NFCHost struct {
	Name  string   `json:"name"`
	Addrs []string `json:"addrs"`
	// Needed: its running VMs cannot be read without the port (ESXi 7 and
	// later, or a version that is not known).
	Needed bool `json:"needed,omitempty"`
}

// esxHost is a host that vSphere is connected to.
type esxHost struct {
	ref            moRef
	name, place    string // place: its cluster
	version, build string
}

// needsNFC: its running VMs cannot be read any other way (ESXi 7 and later, or
// a version that is not known).
func (h esxHost) needsNFC() bool {
	major, _ := strconv.Atoi(strings.SplitN(h.version, ".", 2)[0])
	return major == 0 || major >= 7
}

// esxHosts lists the connected hosts by name.
func (c *Client) esxHosts(ctx context.Context) ([]esxHost, error) {
	l, err := c.view(ctx, "HostSystem", "name", "parent", "runtime.connectionState", "config.product.version", "config.product.build")
	if err != nil {
		return nil, err
	}
	var out []esxHost
	for _, h := range l {
		if s := h.Props["runtime.connectionState"]; s == nil || s.str() == "connected" {
			out = append(out, esxHost{ref: h.Ref, name: h.Props["name"].str(), place: h.Props["parent"].ref().Value,
				version: h.Props["config.product.version"].str(), build: h.Props["config.product.build"].str()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// nfcHosts picks one host of every cluster, leaving out those whose NFC
// service is of no use (old): nothing is read over their port.
func (c *Client) nfcHosts(ctx context.Context, hosts []esxHost, old []oldRelease) []NFCHost {
	seen := map[string]bool{}
	for _, r := range old {
		for _, name := range r.hosts {
			seen["host "+name] = true
		}
	}
	var out []NFCHost
	var refs []moRef
	for _, h := range hosts {
		if seen["host "+h.name] || seen[h.place] {
			continue
		}
		seen[h.place] = true
		if c.sc.About.APIType == "HostAgent" {
			h.name = c.host()
		}
		out, refs = append(out, NFCHost{Name: h.name, Needed: h.needsNFC()}), append(refs, h.ref)
	}
	atOnce(len(out), 8, func(i int) { out[i].Addrs = c.hostAddrs(ctx, refs[i], out[i].Name) })
	return out
}

// atOnce runs f(0) to f(n-1), at most limit of them at a time.
func atOnce(n, limit int, f func(i int)) {
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		slots <- struct{}{}
		go func(i int) {
			defer wg.Done()
			f(i)
			<-slots
		}(i)
	}
	wg.Wait()
}

var nfcPortCheck = compat.Spec{ID: "nfc-port", Title: "Reach the ESXi hosts on TCP port 902", Timeout: 2 * time.Minute}

// CheckNFCHosts looks whether the hosts answer on their NFC port. from: who
// looks ("the manager", "the collector").
func CheckNFCHosts(hosts []NFCHost, from string) compat.Check {
	ck := compat.Check{ID: nfcPortCheck.ID, Title: nfcPortCheck.Title, Status: compat.OK}
	start := time.Now()
	ctx, cancel := ctxTimeout(90 * time.Second)
	defer cancel()
	errs := make([]error, len(hosts))
	atOnce(len(hosts), 32, func(i int) { _, errs[i] = firstAnswer(ctx, hosts[i].Addrs, nfcPort) })
	bad, needed := 0, false
	var why []string
	for i, err := range errs {
		if err == nil {
			continue
		}
		bad++
		needed = needed || hosts[i].Needed
		if len(why) < 3 {
			why = append(why, strings.TrimPrefix(err.Error(), nfc.ErrConnect.Error()+": "))
		}
	}
	ck.Detail = fmt.Sprintf("from %s, one host of every cluster: %d of %d answer", from, len(hosts)-bad, len(hosts))
	if bad > 0 {
		ck.Detail += ". " + strings.Join(why, ". ")
		if bad > len(why) {
			ck.Detail += fmt.Sprintf(". And %d more", bad-len(why))
		}
		ck.Fix = "the machine that reads the VMs (the collector, or the manager without one) needs TCP port 902 of the ESXi hosts, and a DNS server that knows their names"
		ck.Blocks = "disks on vSAN and vVol and disks encrypted by vSphere cannot be read; the others are read through the vSphere server only"
		if needed {
			ck.Status = compat.Warn
			ck.Blocks = "running VMs on ESXi 7 and later cannot be read, nor disks on vSAN and vVol and disks encrypted by vSphere"
		}
	}
	ck.DurMS = time.Since(start).Milliseconds()
	return ck
}
