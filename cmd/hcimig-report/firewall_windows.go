//go:build go1.18
// +build go1.18

package main

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

// fireNow reads why these ports may be silent, with Windows' own programs; nothing is
// changed. nil: it cannot be told.
func fireNow(ports []int) *fireWord {
	ctx, cancel := context.WithTimeout(context.Background(), fireLimit)
	defer cancel()
	sys := filepath.Join(os.Getenv("SystemRoot"), "System32")
	said := func(program string, args ...string) (string, bool) {
		c := exec.CommandContext(ctx, filepath.Join(sys, program), args...)
		c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		o, err := c.Output()
		return string(o), err == nil
	}
	current, ok := said("netsh.exe", "advfirewall", "show", "currentprofile")
	public, ok2 := said("netsh.exe", "advfirewall", "show", "publicprofile")
	if !ok || !ok2 { // the firewall's service does not run, or this is another one's
		return nil
	}
	w := &fireWord{Closed: []int{}}
	if !appliesTo(current, public) {
		return w
	}
	own, ok := said("reg.exe", "query", `HKLM\SYSTEM\CurrentControlSet\Services\SharedAccess\Parameters\FirewallPolicy`, "/s")
	if !ok {
		return nil
	}
	policy, _ := said("reg.exe", "query", `HKLM\SOFTWARE\Policies\Microsoft\WindowsFirewall`, "/s") // most have none
	var f fireRules
	f.read(own)
	f.read(policy)
	member := inADomain()
	w.Closed = f.closed(ports, member)
	if domain, ok := said("netsh.exe", "advfirewall", "show", "domainprofile"); member && ok {
		w.Domain = !appliesTo(current, domain)
	}
	w.Card = oneCard()
	_, err := os.Stat(filepath.Join(sys, `WindowsPowerShell\v1.0\Modules\NetConnection`))
	w.Old = err != nil
	return w
}

func inADomain() bool {
	var name *uint16
	var kind uint32
	if err := syscall.NetGetJoinInformation(nil, &name, &kind); err != nil {
		return false
	}
	syscall.NetApiBufferFree((*byte)(unsafe.Pointer(name)))
	return kind == syscall.NetSetupDomainName
}

// oneCard: the number of the one card that is up and has an address; 0: there are others.
func oneCard() (n int) {
	cards, _ := net.Interfaces()
	for _, c := range cards {
		if as, _ := c.Addrs(); c.Flags&net.FlagUp == 0 || c.Flags&net.FlagLoopback != 0 || len(as) == 0 {
			continue
		}
		if n != 0 {
			return 0
		}
		n = c.Index
	}
	return n
}
