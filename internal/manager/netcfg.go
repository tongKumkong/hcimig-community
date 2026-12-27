package manager

// The manager machine's own network (docs/api.md,
// "PUT /api/manager/network"): see and change its address, gateway and DNS server on a
// running manager booted from the hcimig image, the way its console
// screen does (hcimig-menu keys 1 and 2), guarded: a change is applied,
// then rolled back unless it is confirmed within a minute (a wrong address
// must not lock the person out).

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// netEnv: where the boot image keeps the network, and how it is applied.
// Tests point it elsewhere.
type netEnv struct {
	modeFile string // present on a manager booted from the image
	static   string // systemd-networkd file of a static address
	resolv   string
	route    string // /proc/net/route
	apply    func(nic string) error
	wait     time.Duration // to confirm
}

func defaultNetEnv() *netEnv {
	return &netEnv{modeFile: "/run/hcimig/mode.manager", static: "/run/systemd/network/10-hcimig-static.network",
		resolv: "/etc/resolv.conf", route: "/proc/net/route", wait: 60 * time.Second,
		apply: func(nic string) error {
			if out, err := exec.Command("networkctl", "reload").CombinedOutput(); err != nil {
				return fmt.Errorf("networkctl reload: %v %s", err, strings.TrimSpace(string(out)))
			}
			if nic != "" {
				exec.Command("networkctl", "reconfigure", nic).Run()
			}
			return nil
		}}
}

type netPending struct {
	old    map[string][]byte // path -> content (nil: did not exist)
	nic    string
	saved  []byte // console-settings.json to keep when confirmed
	until  time.Time
	timer  *time.Timer
	change NetSettings
	made   bool // the network is changed: from then on it can be confirmed
}

// netAnswer: how long a change that takes the address away waits after the
// answer to its order. The answer leaves from that address: made at once, the
// change left the person with a page that waited, without the new address and
// the minute to confirm it there (the lab, 2026-12-26).
var netAnswer = time.Second

// onCard: ip is on the card nic now.
func onCard(live []addrView, nic, ip string) bool {
	for _, a := range live {
		if a.NIC == nic && strings.HasPrefix(a.Addr, strings.SplitN(ip, "/", 2)[0]+"/") {
			return true
		}
	}
	return false
}

type netState struct {
	mu      sync.Mutex
	env     *netEnv
	pending *netPending
}

// NetSettings: what the console screen sets.
type NetSettings struct {
	Net string `json:"net"`           // static | dhcp
	IP  string `json:"ip,omitempty"`  // with /prefix
	GW  string `json:"gw,omitempty"`  // gateway
	DNS string `json:"dns,omitempty"` // servers, space separated
	NIC string `json:"nic,omitempty"` // card name
}

func (m *Manager) netEnv() *netEnv {
	m.netst.mu.Lock()
	defer m.netst.mu.Unlock()
	if m.netst.env == nil {
		m.netst.env = defaultNetEnv()
	}
	return m.netst.env
}

// readStatic: the static settings in force, from the networkd file.
func readStatic(path string) (NetSettings, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return NetSettings{Net: "dhcp"}, false
	}
	s := NetSettings{Net: "static"}
	for _, l := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), "=")
		if !ok {
			continue
		}
		switch k {
		case "Name":
			if !strings.Contains(v, "*") {
				s.NIC = v
			}
		case "Address":
			s.IP = v
		case "Gateway":
			s.GW = v
		case "DNS":
			s.DNS = strings.TrimSpace(s.DNS + " " + v)
		}
	}
	return s, true
}

func nameservers(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) >= 2 && fs[0] == "nameserver" {
			out = append(out, fs[1])
		}
	}
	return out
}

func defaultGateway(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, l := range strings.Split(string(b), "\n")[1:] {
		f := strings.Fields(l)
		if len(f) > 2 && f[1] == "00000000" && len(f[2]) == 8 {
			var x [4]byte
			for i := 0; i < 4; i++ {
				fmt.Sscanf(f[2][2*i:2*i+2], "%02X", &x[3-i])
			}
			return net.IP(x[:]).String()
		}
	}
	return ""
}

type addrView struct {
	NIC  string `json:"nic"`
	MAC  string `json:"mac,omitempty"`
	Addr string `json:"addr"`
}

func liveAddrs() []addrView {
	out := []addrView{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				out = append(out, addrView{NIC: i.Name, MAC: i.HardwareAddr.String(), Addr: n.String()})
			}
		}
	}
	return out
}

// nicName: what a Linux interface name may be (it is written into the
// network file as is).
var nicName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,14}$`)

// nicMustExist: the card named must be one of this computer's (tests
// with made-up names turn it off).
var nicMustExist = true

func checkNet(s NetSettings) error {
	if s.Net != "static" && s.Net != "dhcp" {
		return errors.New(`net: "static" or "dhcp"`)
	}
	if s.Net == "static" {
		if ip, _, err := net.ParseCIDR(s.IP); err != nil || ip.To4() == nil {
			return fmt.Errorf("ip: an IPv4 address with its prefix, e.g. 192.0.2.50/24 (not %q)", s.IP)
		}
		if s.GW != "" && net.ParseIP(s.GW).To4() == nil {
			return fmt.Errorf("gw: an IPv4 address (not %q)", s.GW)
		}
	}
	for _, d := range strings.Fields(s.DNS) {
		if net.ParseIP(d) == nil {
			return fmt.Errorf("dns: addresses of DNS servers, space separated (not %q)", d)
		}
	}
	if s.Net == "dhcp" && s.DNS != "" {
		return errors.New("with DHCP the DNS server comes from DHCP: set a static address (ip, gw, dns) to choose one")
	}
	if s.NIC != "" && !nicName.MatchString(s.NIC) {
		return fmt.Errorf("nic: a card name such as ens18 (not %q)", s.NIC)
	}
	if s.NIC != "" && nicMustExist {
		if _, err := net.InterfaceByName(s.NIC); err != nil {
			return fmt.Errorf("nic: this manager has no card called %q", s.NIC)
		}
	}
	return nil
}

// hNetwork: GET|PUT /api/manager/network, POST /api/manager/network/confirm.
func (m *Manager) hNetwork(w http.ResponseWriter, r *http.Request) {
	env := m.netEnv()
	_, err := os.Stat(env.modeFile)
	managed := err == nil
	confirm := strings.HasSuffix(r.URL.Path, "/confirm")
	switch {
	case r.Method == http.MethodGet && !confirm:
		cur, _ := readStatic(env.static)
		out := map[string]interface{}{"managed": managed, "settings": cur, "addresses": liveAddrs(), "gateway": defaultGateway(env.route),
			"dns": nameservers(env.resolv), "kept": !m.cfg.DataInMemory}
		m.netst.mu.Lock()
		if p := m.netst.pending; p != nil {
			out["pending"] = map[string]interface{}{"settings": p.change, "rolls_back_at": p.until.UTC()}
		}
		m.netst.mu.Unlock()
		writeJSON(w, 200, out)
	case !managed:
		fail(w, 409, errors.New("this manager was not started from the hcimig boot image: its network is the operating system's to set"))
	case r.Method == http.MethodPost && confirm:
		m.netst.mu.Lock()
		p := m.netst.pending
		if p == nil {
			m.netst.mu.Unlock()
			fail(w, 409, errors.New("there is no network change waiting to be confirmed (it may have been rolled back)"))
			return
		}
		if !p.made {
			m.netst.mu.Unlock()
			fail(w, 409, errors.New("the network is only now being changed: confirm it in a second, at this manager's new address"))
			return
		}
		p.timer.Stop()
		m.netst.pending = nil
		m.netst.mu.Unlock()
		m.setOwnNext("", 0)
		kept := false
		if !m.cfg.DataInMemory {
			f := filepath.Join(m.cfg.DataDir, "console-settings.json")
			kept = writeSynced(f, m.savedNet()) == nil
			os.Chmod(f, 0o600)
		}
		m.audit(r, "manager.network.confirm", "", trace.F{"settings": p.change, "kept": kept})
		writeJSON(w, 200, map[string]interface{}{"ok": true, "kept": kept})
	case r.Method == http.MethodPut && !confirm:
		var in NetSettings
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
		if err := json.Unmarshal(body, &in); err != nil {
			fail(w, 400, err)
			return
		}
		// "dns" left out keeps the DNS servers; "dns": "" removes them.
		var sent map[string]json.RawMessage
		json.Unmarshal(body, &sent)
		_, dnsSent := sent["dns"]
		cur, _ := readStatic(env.static)
		if in.Net == "" {
			in.Net = cur.Net
			if in.IP != "" {
				// An address given is a static address: "hcimig ctl network
				// --ip A/P --gw G --dns D" on a manager that has its address
				// by DHCP was refused with "with DHCP the DNS server comes
				// from DHCP: set a static address", which is what it did
				// (the lab, 2026-12-07, a DHCP network without a DNS server).
				in.Net = "static"
			}
		}
		if in.Net == "static" && cur.Net == "static" {
			// Only what is given changes.
			if in.IP == "" {
				in.IP = cur.IP
			}
			if in.GW == "" {
				in.GW = cur.GW
			}
			if in.NIC == "" {
				in.NIC = cur.NIC
			}
			if !dnsSent {
				in.DNS = cur.DNS
			}
		}
		if in.Net == "static" && in.NIC == "" {
			if a := liveAddrs(); len(a) > 0 {
				in.NIC = a[0].NIC
			}
		}
		if err := checkNet(in); err != nil {
			fail(w, 400, err)
			return
		}
		m.netst.mu.Lock()
		if m.netst.pending != nil {
			m.netst.mu.Unlock()
			fail(w, 409, errors.New("a network change is waiting to be confirmed or rolled back: confirm it first"))
			return
		}
		m.netst.mu.Unlock()
		if next := m.nextOwn(in, liveAddrs()); next != "" {
			// The machines that report hear of the new address while this one still works.
			m.tellNext(next, env.wait+tellMost+time.Minute)
		}
		m.netst.mu.Lock()
		if m.netst.pending != nil {
			m.netst.mu.Unlock()
			fail(w, 409, errors.New("a network change is waiting to be confirmed or rolled back: confirm it first"))
			return
		}
		p := &netPending{old: map[string][]byte{}, nic: in.NIC, change: in, made: in.Net == "static" && onCard(liveAddrs(), in.NIC, in.IP)}
		for _, f := range []string{env.static, env.resolv} {
			b, err := os.ReadFile(f)
			if err != nil {
				b = nil
			}
			p.old[f] = b
		}
		err := writeNet(env, in)
		if err == nil && p.made {
			err = env.apply(in.NIC)
		}
		if err != nil {
			restoreNet(env, p)
			m.netst.mu.Unlock()
			m.setOwnNext("", 0)
			m.auditResult(r, "manager.network.set", "", err.Error(), trace.F{"settings": in})
			fail(w, 500, fmt.Errorf("the network could not be changed (the old settings are back): %v", err))
			return
		}
		wait := env.wait
		if !p.made {
			wait += netAnswer
			time.AfterFunc(netAnswer, func() { m.netMake(p) })
		}
		p.until = time.Now().Add(wait)
		p.timer = time.AfterFunc(wait, func() { m.netRollback(p, "was not confirmed in time") })
		m.netst.pending = p
		m.netst.mu.Unlock()
		m.audit(r, "manager.network.set", "", trace.F{"settings": in})
		m.tr.Event(trace.Warn, "network", fmt.Sprintf("this manager's network was changed (%s %s gw %s dns %s); it goes back unless confirmed by %s", in.Net, in.IP, in.GW, in.DNS, p.until.UTC().Format("15:04:05 UTC")), nil)
		writeJSON(w, 200, map[string]interface{}{"applied": in, "rolls_back_at": p.until.UTC(),
			"confirm": "POST /api/manager/network/confirm within " + env.wait.String() + " (at the new address if it changed), or the old settings come back"})
	default:
		if confirm {
			wrongMethod(w, "POST")
		} else {
			wrongMethod(w, "GET or PUT")
		}
	}
}

// savedNet: the console-settings.json the boot image reads at start
// (load-config), as hcimig-menu writes it.
func (m *Manager) savedNet() []byte {
	env := m.netEnv()
	cur, _ := readStatic(env.static)
	at := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	o := map[string]string{"net": cur.Net, "set_at": at}
	if cur.Net == "static" {
		o["ip"], o["gw"], o["dns"] = cur.IP, cur.GW, cur.DNS
		if i, err := net.InterfaceByName(cur.NIC); err == nil && len(i.HardwareAddr) > 0 {
			o["nic"] = i.HardwareAddr.String()
		}
		for k, v := range o {
			if v == "" {
				delete(o, k)
			}
		}
	}
	b, _ := json.Marshal(o)
	return b
}

func writeNet(env *netEnv, s NetSettings) error {
	if s.Net == "dhcp" {
		if err := os.Remove(env.static); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	var b strings.Builder
	b.WriteString("[Match]\nName=" + s.NIC + "\n[Network]\nAddress=" + s.IP + "\n")
	if s.GW != "" {
		b.WriteString("Gateway=" + s.GW + "\n")
	}
	if s.DNS != "" {
		b.WriteString("DNS=" + s.DNS + "\n")
	}
	os.MkdirAll(filepath.Dir(env.static), 0o755)
	if err := os.WriteFile(env.static, []byte(b.String()), 0o644); err != nil {
		return err
	}
	if s.DNS != "" {
		var r strings.Builder
		for _, d := range strings.Fields(s.DNS) {
			r.WriteString("nameserver " + d + "\n")
		}
		return os.WriteFile(env.resolv, []byte(r.String()), 0o644)
	}
	return nil
}

func restoreNet(env *netEnv, p *netPending) {
	for f, b := range p.old {
		if b == nil {
			os.Remove(f)
		} else {
			os.WriteFile(f, b, 0o644)
		}
	}
	old, _ := readStatic(env.static)
	nic := old.NIC
	if nic == "" {
		nic = p.nic
	}
	env.apply(nic)
}

func (m *Manager) netRollback(p *netPending, why string) {
	m.netst.mu.Lock()
	if m.netst.pending != p {
		m.netst.mu.Unlock()
		return
	}
	m.netst.pending = nil
	env := m.netst.env
	m.netst.mu.Unlock()
	restoreNet(env, p)
	m.setOwnNext("", 0)
	m.audit(nil, "manager.network.rollback", "", trace.F{"settings": p.change})
	m.tr.Event(trace.Warn, "network", "the network change "+why+": the old settings are back", nil)
}

// netMake makes a change whose answer has gone out.
func (m *Manager) netMake(p *netPending) {
	m.netst.mu.Lock()
	defer m.netst.mu.Unlock()
	if m.netst.pending != p {
		return
	}
	if err := m.netst.env.apply(p.nic); err != nil {
		p.timer.Stop()
		go m.netRollback(p, "could not be made ("+err.Error()+")")
		return
	}
	p.made = true
}
