//go:build go1.18
// +build go1.18

package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const fireRoot = `HKEY_LOCAL_MACHINE\SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy`

// fireReg: what reg.exe prints of the firewall that is on for all three kinds of network,
// with these rules.
func fireReg(root string, rules ...string) string {
	s := ""
	for _, p := range []string{"DomainProfile", "PublicProfile", "StandardProfile"} {
		s += "\r\n" + root + `\` + p + "\r\n    EnableFirewall    REG_DWORD    0x1\r\n    DisableNotifications    REG_DWORD    0x0\r\n" +
			"\r\n" + root + `\` + p + "\\Logging\r\n    LogFileSize    REG_DWORD    0x1000\r\n"
	}
	s += "\r\n" + root + "\\FirewallRules\r\n"
	for i, r := range rules {
		s += fmt.Sprintf("    rule-%d    REG_SZ    v2.30|%s|App=System|Name=@FirewallAPI.dll,-28511|EmbedCtxt=@FirewallAPI.dll,-28502|\r\n", i, r)
	}
	return s
}

// A port that a rule opens in private networks alone is closed in a public one, whatever
// serves there.
func TestPortsClosedInAPublicNetwork(t *testing.T) {
	const in = "Action=Allow|Active=TRUE|Dir=In|Protocol=6|"
	off := func(profile string) string {
		return strings.Replace(fireReg(fireRoot), profile+"\r\n    EnableFirewall    REG_DWORD    0x1", profile+"\r\n    EnableFirewall    REG_DWORD    0x0", 1)
	}
	for _, c := range []struct {
		name, own, policy string
		member            bool
		want              []int
	}{
		{"private only", fireReg(fireRoot, in+"Profile=Private|LPort=445", in+"LPort=3389"), "", false, []int{445}},
		{"for each network its own rule", fireReg(fireRoot, in+"Profile=Private|LPort=445", in+"Profile=Public|LPort=445"), "", false, []int{}},
		{"the public rule is switched off", fireReg(fireRoot, in+"Profile=Private|LPort=445", strings.Replace(in, "TRUE", "FALSE", 1)+"Profile=Public|LPort=445"), "", false, []int{445}},
		{"other rules", fireReg(fireRoot, "Action=Allow|Active=TRUE|Dir=Out|Protocol=6|Profile=Private|LPort=445", "Action=Allow|Active=TRUE|Dir=In|Protocol=17|Profile=Private|LPort=3389",
			"Action=Block|Active=TRUE|Dir=In|Protocol=6|Profile=Private|LPort=445"), "", false, []int{}},
		{"several ports in one", fireReg(fireRoot, in+"Profile=Domain|Profile=Private|LPort=80|LPort=445|LPort2_10=3380-3390"), "", false, []int{445, 3389}},
		{"no rule at all", fireReg(fireRoot), "", false, []int{}},
		{"of the domain", fireReg(fireRoot, in+"Profile=Domain|LPort=445"), "", true, []int{445}},
		{"of a domain that it is not in", fireReg(fireRoot, in+"Profile=Domain|LPort=445"), "", false, []int{}},
		{"off in private networks", off("StandardProfile"), "", false, []int{445, 3389}},
		{"off everywhere it is looked at", off("PublicProfile"), "", false, []int{}},
		{"switched off by a policy in the domain", fireReg(fireRoot), "\r\n" + `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\WindowsFirewall\DomainProfile` + "\r\n    EnableFirewall    REG_DWORD    0x0\r\n", true, []int{445, 3389}},
		{"switched off by a policy in private networks", fireReg(fireRoot), "\r\n" + `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\WindowsFirewall\PrivateProfile` + "\r\n    EnableFirewall    REG_DWORD    0x0\r\n", false, []int{445, 3389}},
		{"switched on by a policy where the machine has it off", off("StandardProfile"), "\r\n" + `HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\WindowsFirewall\PrivateProfile` + "\r\n    EnableFirewall    REG_DWORD    0x1\r\n", false, []int{}},
		{"opened by a policy", fireReg(fireRoot, in+"Profile=Private|LPort=445"), fireReg(`HKEY_LOCAL_MACHINE\SOFTWARE\Policies\Microsoft\WindowsFirewall`, in+"LPort=445"), false, []int{}},
		{"a Store app's", strings.Replace(fireReg(fireRoot, in+"Profile=Private|LPort=445"), `\FirewallRules`, `\RestrictedServices\AppIso\FirewallRules`, 1), "", false, []int{}},
	} {
		var f fireRules
		f.read(c.own)
		f.read(c.policy)
		if got := f.closed([]int{445, 3389}, c.member); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Which kinds of network this machine is in now is read from the headings alone, in
// whatever language Windows prints them.
func TestWhichProfileApplies(t *testing.T) {
	part := func(head string) string {
		return "\r\n" + head + " \r\n----------------------------------------\r\nState                                 ON\r\n"
	}
	public, domain := part("การตั้งค่าโพรไฟล์สาธารณะ:"), part("การตั้งค่าโพรไฟล์โดเมน:")
	for _, c := range []struct {
		current, one string
		want         bool
	}{{public + "Ok.\r\n", public, true}, {domain + public, public, true}, {domain, public, false}, {domain, "", false}, {"", public, false}} {
		if got := appliesTo(c.current, c.one); got != c.want {
			t.Errorf("%q in %q: %v", c.one, c.current, got)
		}
	}
}

// The manager asks for the ports that stay silent: the new system answers at its next
// word, says at once when that changes, and does not read its firewall more often than
// that is worth.
func TestLookSaysWhatTheFirewallKeepsClosed(t *testing.T) {
	r := newLookRig(t)
	start, reads := r.clock, 0
	r.shut = `[445,3389]`
	r.fire = func(ports []int) *fireWord {
		if fmt.Sprint(ports) != "[445 3389]" {
			t.Fatalf("asked for %v", ports)
		}
		reads++
		r.clock = r.clock.Add(time.Second)
		if r.clock.Sub(start) > 10*time.Minute { // somebody made the network a private one
			return &fireWord{Closed: []int{}}
		}
		return &fireWord{Closed: []int{445}, Card: 12}
	}
	r.answer = func(at time.Duration) (int, int) {
		if at > 11*time.Minute {
			return sent, 0
		}
		return sent, 300
	}
	rc := r.loop()
	if want := []string{"0s 514/udp 0", "16s 514/udp 0 closed [445] on card 12", "5m17s 514/udp 0 closed [445] on card 12", "10m18s 514/udp 0 closed [445] on card 12", "11m34s 514/udp 0 closed [] on card 0"}; rc != sent || !reflect.DeepEqual(r.said, want) {
		t.Errorf("%d %q\nwant %q", rc, r.said, want)
	}
	if reads != 4 {
		t.Errorf("read %d times", reads)
	}
}
