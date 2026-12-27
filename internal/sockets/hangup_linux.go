package sockets

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

const (
	// reservedPorts holds the ports that this system gives to nobody by itself.
	reservedPorts, allPorts = "/proc/sys/net/ipv4/ip_local_reserved_ports", "1-65535"
	// hangUpMax: the cards do not wait longer for it.
	hangUpMax = 2 * time.Second
)

// ssKill: ss that closes what the filter names; ok: this system may know how (a kernel
// from 4.5 on, and ss). One that turns out not to know does nothing. was: what
// reservedPorts holds.
func ssKill() (args []string, was string, ok bool) {
	var major, minor int
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	fmt.Sscanf(string(b), "%d.%d", &major, &minor)
	if major < 4 || major == 4 && minor < 5 {
		return nil, "", false
	}
	r, err := os.ReadFile(reservedPorts)
	if _, no := exec.LookPath("ss"); err != nil || no != nil {
		return nil, "", false
	}
	return []string{"-K", "-n", "-t", "state", "established", ssFilter(openTCP(), ownAddrs())}, strings.TrimSpace(string(r)), true
}

// HangUp has this system close the connections that its programs opened to other machines,
// and says how many it closed. Until again is called, which is once the cards are down, no
// program can open a new one.
func HangUp() (closed int, again func()) {
	args, was, ok := ssKill()
	if !ok || os.WriteFile(reservedPorts, []byte(allPorts+"\n"), 0o644) != nil {
		return 0, func() {}
	}
	var said bytes.Buffer
	cmd, over := exec.Command("ss", args...), make(chan bool, 1)
	cmd.Stdout = &said
	if cmd.Start() == nil {
		go func() { cmd.Wait(); over <- true }()
		select {
		case <-over: // it prints what it has closed, and nothing of what the kernel cannot close
			closed = strings.Count(said.String(), "\n") - strings.Count(said.String(), "Recv-Q")
		case <-time.After(hangUpMax):
			cmd.Process.Kill()
		}
	}
	return closed, func() { os.WriteFile(reservedPorts, []byte(was+"\n"), 0o644) }
}

// HangUpLines: the same as the shell's lines before the cards go down, and after. "": it
// cannot.
func HangUpLines() (before, after string) {
	args, was, ok := ssKill()
	if !ok {
		return "", ""
	}
	return fmt.Sprintf("echo %s > %s; ss %s '%s' >/dev/null 2>&1; ", allPorts, reservedPorts, strings.Join(args[:len(args)-1], " "), args[len(args)-1]),
		fmt.Sprintf("; echo '%s' > %s", was, reservedPorts)
}
