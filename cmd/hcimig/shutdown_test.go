package main

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// "Shut the source down after cutover" must never switch off the computer
// that runs the reader when the source is a VM read through its platform.
// A Nutanix source has no power-off call in this build: before this check
// the reader fell back to the operating system's own "shutdown", which
// would have taken down the machine running "hcimig agent --nutanix".
func TestShutdownNeverHitsTheReadersOwnComputer(t *testing.T) {
	if !shutsDownThisMachine(&passSource{name: "srv1"}) {
		t.Fatal("an agent on the machine itself shuts that machine down")
	}
	called := false
	withCall := &passSource{name: "vm", platform: "hyperv", shutdown: justShut(func() error { called = true; return nil })}
	if shutsDownThisMachine(withCall) {
		t.Fatal("a source with its platform's power-off call must use that call")
	}
	if offIn, err := shutdownSource(withCall, manager.Command{Job: "j", Pass: 1}); err != nil || !called || offIn != 0 {
		t.Fatalf("the platform's power-off call was not used: err=%v called=%v", err, called)
	}
	nx := &passSource{name: "vm", platform: "nutanix"}
	if shutsDownThisMachine(nx) {
		t.Fatal("a platform VM without a power-off call was taken for this computer")
	}
	_, err := shutdownSource(nx, manager.Command{Job: "j", Pass: 1})
	if err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("want a refusal that says to shut the VM down by hand, got %v", err)
	}
}

// An agent's own computer is told to shut down in ten seconds: on Windows
// by "shutdown /t 10", on Linux by a one-off systemd timer. Where that
// timer cannot be made, the system's own shutdown is used, which takes a
// minute, and the time said is that minute.
func TestAgentShutsItsComputerDownQuickly(t *testing.T) {
	var ran [][]string
	fail := ""
	run := func(name string, args ...string) error {
		ran = append(ran, append([]string{name}, args...))
		if name == fail {
			return errors.New("no")
		}
		return nil
	}
	d, err := shutThisComputerDown("windows", false, run)
	if err != nil || d != 10*time.Second || strings.Join(ran[0][:4], " ") != "shutdown /s /t 10" {
		t.Fatalf("windows: %v %v %v", d, err, ran)
	}
	ran = nil
	d, err = shutThisComputerDown("linux", true, run)
	if err != nil || d != 10*time.Second || len(ran) != 1 || ran[0][0] != "systemd-run" || ran[0][1] != "--on-active=10" ||
		ran[0][2] != "--timer-property=AccuracySec=1s" || strings.Join(ran[0][len(ran[0])-2:], " ") != "systemctl poweroff" {
		t.Fatalf("linux with systemd: %v %v %v", d, err, ran)
	}
	ran, fail = nil, "systemd-run"
	d, err = shutThisComputerDown("linux", true, run)
	if err != nil || d != time.Minute || len(ran) != 2 || strings.Join(ran[1][:3], " ") != "shutdown -h +1" {
		t.Fatalf("linux, timer refused: %v %v %v", d, err, ran)
	}
	ran, fail = nil, ""
	d, err = shutThisComputerDown("linux", false, run)
	if err != nil || d != time.Minute || len(ran) != 1 || ran[0][0] != "shutdown" {
		t.Fatalf("linux without systemd: %v %v %v", d, err, ran)
	}
	fail = "shutdown"
	if _, err = shutThisComputerDown("linux", false, run); err == nil {
		t.Fatal("a shutdown that could not be requested must be an error")
	}
}

// "Disconnect the source's network" must never cut off the computer that
// runs the reader: a VM read through its platform is disconnected there,
// or not at all.
func TestDisconnectNeverHitsTheReadersOwnComputer(t *testing.T) {
	called := false
	vm := &passSource{name: "vm", platform: "hyperv", disconnect: func() (string, []manager.NetCard, error) {
		called = true
		return "disconnected: a was on \"s\"", nil, nil
	}}
	if offIn, err := disconnectSource(vm, manager.Command{Job: "j", Pass: 1}); err != nil || !called || offIn != 0 {
		t.Fatalf("the platform's call was not used: err=%v called=%v in=%v", err, called, offIn)
	}
	// Not all came off: those that did are said, to be connected again.
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	vm.disconnect = func() (string, []manager.NetCard, error) {
		return "", []manager.NetCard{{ID: "vif1", Name: "02:00:00:00:00:01"}}, errors.New("scp: no answer for the second card")
	}
	if _, err := disconnectSource(vm, manager.Command{Job: "j", Pass: 1}); err == nil {
		t.Fatal("the failure is not said")
	}
	var said interface{}
	for _, e := range tl().Recent(50) {
		if e.Step == "power.source-off" && e.Ph == trace.PhFail {
			said = e.F["net_cards"]
		}
	}
	if got := fmt.Sprint(said); got != "[map[id:vif1 name:02:00:00:00:00:01]]" {
		t.Fatalf("the cards that came off: %s", got)
	}
	nx := &passSource{name: "vm", platform: "nutanix"}
	if _, err := disconnectSource(nx, manager.Command{Job: "j", Pass: 1}); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("want a refusal that says to disconnect the VM by hand, got %v", err)
	}
}

// An agent's own computer disables its network cards ten seconds later, so
// that the agent can say so first; by something that outlives the agent's
// removal. Nothing is stopped and no configuration is rewritten: Windows
// adapters are disabled, Linux cards are set down (and NetworkManager's
// networking switched off where it runs, which stays across a restart).
func TestAgentDisablesItsOwnNetworkCards(t *testing.T) {
	var ran, det [][]string
	failRun := false
	run := func(name string, args ...string) error {
		ran = append(ran, append([]string{name}, args...))
		if failRun {
			return errors.New("no")
		}
		return nil
	}
	detached := func(name string, args ...string) error {
		det = append(det, append([]string{name}, args...))
		return nil
	}
	// Windows: nothing is started that would have to outlive the agent
	// (seen on the lab, Windows 7: such a helper died with the agent and the
	// card stayed enabled). The step waits for the agent to take it after
	// its word, and says when cards are still enabled.
	takePendingOff()
	d, back, stays, err := disconnectThisComputer("windows", false, false, run, detached)
	if err != nil || d != 10*time.Second || !stays || len(ran) != 0 || len(det) != 0 || !strings.Contains(back, "Enable-NetAdapter") {
		t.Fatalf("windows: %v %q %v %v %v %v", d, back, stays, err, ran, det)
	}
	if takePendingOff() == nil || takePendingOff() != nil {
		t.Fatal("windows: the step is not left for the agent, once")
	}
	ps := windowsCardsOff
	if strings.Contains(ps, "Start-Sleep -Seconds 10") || !strings.Contains(ps, "Disable-NetAdapter -Confirm:$false") || !strings.Contains(ps, "Win32_NetworkAdapter") || !strings.Contains(ps, "'LEFT|'") ||
		strings.Contains(ps, "Remove-") || strings.Contains(ps, "Stop-Computer") || strings.Contains(ps, "shutdown") {
		t.Fatalf("windows script:\n%s", ps)
	}
	answer := func(o string, e error) func(string, ...string) (string, error) {
		return func(name string, args ...string) (string, error) {
			if name != "powershell.exe" || args[len(args)-2] != "-EncodedCommand" {
				t.Fatalf("command: %s %v", name, args)
			}
			return o, e
		}
	}
	if err := windowsCardsOffNow(answer("LEFT|0\r\n", nil)); err != nil {
		t.Fatalf("all cards off: %v", err)
	}
	if err := windowsCardsOffNow(answer("noise\r\nLEFT|2\r\n", nil)); err == nil || !strings.Contains(err.Error(), "2 network card(s) of this machine are still enabled") {
		t.Fatalf("two cards left: %v", err)
	}
	if err := windowsCardsOffNow(answer("", errors.New("exit status 1"))); err == nil || !strings.Contains(err.Error(), "did not say") {
		t.Fatalf("no answer: %v", err)
	}
	det = nil
	defer func(f func() (string, string)) { hangUpLines = f }(hangUpLines)
	hangUpLines = func() (string, string) { return "", "" } // a system that cannot
	d, back, stays, err = disconnectThisComputer("linux", true, true, run, detached)
	if err != nil || d != 10*time.Second || !stays || back != "nmcli networking on" || len(det) != 0 || len(ran) != 1 || ran[0][0] != "systemd-run" || ran[0][1] != "--on-active=10" ||
		strings.Join(ran[0][len(ran[0])-3:len(ran[0])-1], " ") != "/bin/sh -c" || ran[0][len(ran[0])-1] != linuxCardsOff {
		t.Fatalf("linux, systemd: %v %q %v %v %v %v", d, back, stays, err, ran, det)
	}
	// Without NetworkManager the cards come back at a restart: that is said.
	ran = nil
	if _, back, stays, _ = disconnectThisComputer("linux", true, false, run, detached); stays || !strings.Contains(back, "ip link set dev") {
		t.Fatalf("linux without NetworkManager: %q %v", back, stays)
	}
	// No systemd, or its timer cannot be made: a detached shell that waits itself.
	ran, det, failRun = nil, nil, true
	d, _, _, err = disconnectThisComputer("linux", true, false, run, detached)
	if err != nil || d != 10*time.Second || len(det) != 1 || det[0][0] != "/bin/sh" || !strings.HasPrefix(det[0][2], "sleep 10; ") {
		t.Fatalf("linux, fallback: %v %v %v", d, err, det)
	}
	// Its programs' connections to others are closed right before the cards go down, by
	// either way.
	hangUpLines = func() (string, string) { return "close; ", "; again" }
	want := "close; " + linuxCardsOff + "; again"
	ran, det, failRun = nil, nil, false
	disconnectThisComputer("linux", true, true, run, detached)
	failRun = true
	disconnectThisComputer("linux", true, true, run, detached)
	if ran[0][len(ran[0])-1] != want || len(det) != 1 || det[0][2] != "sleep 10; "+want {
		t.Fatalf("linux, what its programs had opened: %v %v", ran, det)
	}
	// The loopback stays, and only cards that are devices of their own are set down.
	if !strings.Contains(linuxCardsOff, `[ "$n" = lo ] && continue`) || !strings.Contains(linuxCardsOff, `[ -e "$d/device" ] || continue`) || strings.Contains(linuxCardsOff, "poweroff") || strings.Contains(linuxCardsOff, "rm ") {
		t.Fatalf("linux script: %s", linuxCardsOff)
	}
}

// "ctl create" never decides for the person what happens to a production
// source: without a flag nothing is done to it.
func TestCreateLeavesTheSourceAloneUnlessTold(t *testing.T) {
	for _, c := range []struct {
		after          string
		keep, shutdown bool
		want           string
		bad            bool
	}{
		{"", false, false, "keep", false},
		{"", true, false, "keep", false},
		{"", false, true, "shutdown", false},
		{"disconnect", false, false, "disconnect", false},
		{"shutdown", false, true, "shutdown", false},
		{"keep", false, false, "keep", false},
		{"", true, true, "", true},
		{"disconnect", false, true, "", true},
		{"shutdown", true, false, "", true},
		{"poweroff", false, false, "", true},
	} {
		got, err := sourceAfterFlag(c.after, c.keep, c.shutdown)
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%+v: got %q %v", c, got, err)
		}
	}
}
