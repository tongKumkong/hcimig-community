package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

// windowsCardsOff disables this computer's network adapters, now, and
// says how many are still enabled afterwards ("LEFT|n"). Disabled is a state
// Windows keeps across a restart, and nothing of an adapter's settings
// (address, VLAN, team) is changed: enabling it again brings everything
// back. Windows before 2012 has no Disable-NetAdapter: there the adapters'
// own Disable is called.
const windowsCardsOff = proto.PSSay + `$ErrorActionPreference='SilentlyContinue'
if (Get-Command Disable-NetAdapter) { Get-NetAdapter -Physical | Where-Object { $_.Status -ne 'Disabled' } | Disable-NetAdapter -Confirm:$false }
else { Get-WmiObject Win32_NetworkAdapter -Filter 'PhysicalAdapter=true and NetEnabled=true' | ForEach-Object { [void]$_.Disable() } }
$left = 0
for ($i = 0; $i -lt 5; $i++) {
  Start-Sleep -Seconds 1
  $left = @(Get-WmiObject Win32_NetworkAdapter -Filter 'PhysicalAdapter=true and NetEnabled=true').Count
  if ($left -eq 0) { break }
}
Say ('LEFT|' + $left)
`

// pendingOff is what a Windows machine still has to do after it has told
// the manager that it goes off the network: disable its cards, in this
// process, and look whether they are off.
//
// It used to be a helper process that waited ten seconds by itself. Seen
// on the lab (Windows 7, release 63): the agent said "in 10 s", removed
// itself and exited, and the card stayed enabled; the new VM was started
// with the same address. A process started by the agent does not outlive
// it there (the scheduled task the agent runs in ends with it). What must
// happen after the word is therefore done by the agent itself before it
// exits, and a card that is still enabled is said (cardsOffAfterWord).
var pendingOff struct {
	sync.Mutex
	do func() error
}

// takePendingOff returns the pending step once; nil: nothing is pending.
func takePendingOff() func() error {
	pendingOff.Lock()
	defer pendingOff.Unlock()
	do := pendingOff.do
	pendingOff.do = nil
	return do
}

// windowsCardsOffNow runs the script and reads its answer. out runs a
// program and returns what it printed (replaced in tests).
func windowsCardsOffNow(out func(name string, args ...string) (string, error)) error {
	o, err := out("powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", hyperv.EncodeCommand(windowsCardsOff))
	for _, l := range strings.Split(o, "\n") {
		l = strings.TrimSpace(l)
		if !strings.HasPrefix(l, "LEFT|") {
			continue
		}
		n, perr := strconv.Atoi(strings.TrimPrefix(l, "LEFT|"))
		if perr != nil {
			break
		}
		if n > 0 {
			return fmt.Errorf("%d network card(s) of this machine are still enabled after they were told to be disabled", n)
		}
		return nil
	}
	if err == nil {
		err = errors.New("no answer")
	}
	return fmt.Errorf("disabling the network cards: PowerShell did not say how many are left enabled (%v)", err)
}

// linuxCardsOff takes this computer's network cards down: every interface
// that is a device of its own (not the loopback, and not what is built on
// top of cards: bridges, bonds, VLANs). Where NetworkManager runs, its
// networking is switched off as well, which it remembers across a restart.
// No configuration file is changed.
const linuxCardsOff = `if command -v nmcli >/dev/null 2>&1 && [ "$(nmcli -t -f RUNNING general 2>/dev/null)" = running ]; then nmcli networking off; fi
for d in /sys/class/net/*; do n=${d##*/}; [ "$n" = lo ] && continue; [ -e "$d/device" ] || continue; ip link set dev "$n" down; done`

// hangUpLines (replaced in tests): what a Linux runs before linuxCardsOff and after it, so
// that its programs' connections to other machines are closed and not just silent.
var hangUpLines = sockets.HangUpLines

// disconnectThisComputer takes this computer off the network in
// agentOffDelay: time for the agent to tell the manager first. It says in
// how long, and how to go back. On Windows nothing is done yet: the step is
// left in pendingOff, for the agent to take once its word is with the
// manager (cardsOffAfterWord). stays: whether the cards stay off across a
// restart of the machine. run, detached, haveSystemd and haveNM are
// replaced in tests.
func disconnectThisComputer(goos string, haveSystemd, haveNM bool, run, detached func(name string, args ...string) error) (offIn time.Duration, back string, stays bool, err error) {
	const why = "hcimig: migrated to Sangfor HCI, network cards disabled"
	secs := int(agentOffDelay / time.Second)
	if goos == "windows" {
		// Done by this process once the manager has the word (pendingOff).
		pendingOff.Lock()
		pendingOff.do = func() error {
			return windowsCardsOffNow(func(name string, args ...string) (string, error) {
				b, err := exec.Command(name, args...).CombinedOutput()
				return string(b), err
			})
		}
		pendingOff.Unlock()
		return agentOffDelay, "enable the adapters again in Network Connections (ncpa.cpl) or with Enable-NetAdapter", true, nil
	}
	back = "ip link set dev <card> up"
	if haveNM {
		back, stays = "nmcli networking on", true
	}
	before, after := hangUpLines()
	off := before + linuxCardsOff + after
	if haveSystemd {
		// A one-off timer is not part of the agent's own service, so it
		// outlives the agent's removal.
		if err = run("systemd-run", "--on-active="+strconv.Itoa(secs), "--timer-property=AccuracySec=1s", "--description="+why, "/bin/sh", "-c", off); err == nil {
			return agentOffDelay, back, stays, nil
		}
	}
	err = detached("/bin/sh", "-c", "sleep "+strconv.Itoa(secs)+"; "+off)
	return agentOffDelay, back, stays, err
}

// disconnectSource takes the source off the network at the end of a
// cutover, without stopping it: its network cards are disabled, and nothing
// about where they are connected is changed, so that going back needs no
// memory of that. offIn is as for shutdownSource.
func disconnectSource(src *passSource, cmd manager.Command) (offIn time.Duration, err error) {
	sp := tl().With(cmd.Job, cmd.Pass).Step("power.source-off", trace.F{"os": runtime.GOOS, "how": "disconnect"})
	msg := "source network cards disabled"
	switch {
	case src.disconnect != nil:
		var did string
		var cards []manager.NetCard
		if did, cards, err = src.disconnect(); err != nil {
			logf("taking the source off the network failed: %v", err)
		} else {
			logf("source network cards: %s", did)
			sp.Set("cards", did)
			msg += ": " + did
		}
		if len(cards) > 0 {
			// Also those of an order that failed half way: the manager has them
			// connected again when the cutover does not happen.
			sp.Set("net_cards", cards)
		}
	case !shutsDownThisMachine(src):
		// Disabling cards here would cut off the computer that runs the
		// reader, not the source.
		err = fmt.Errorf("hcimig cannot take a %s source off the network: disconnect the VM's network cards on its platform by hand", src.platform)
		logf("%v", err)
	default:
		_, statErr := os.Stat("/run/systemd/system")
		out, _ := exec.Command("nmcli", "-t", "-f", "RUNNING", "general").Output()
		var back string
		var stays bool
		offIn, back, stays, err = disconnectThisComputer(runtime.GOOS, statErr == nil, strings.TrimSpace(string(out)) == "running",
			func(name string, args ...string) error { return exec.Command(name, args...).Run() }, startDetached)
		if err == nil {
			// The manager starts the new VM when this time has passed.
			sp.Set("off_in_s", int(offIn/time.Second))
			sp.Set("stays_off", stays)
			msg = fmt.Sprintf("this machine disables its network cards in %s; to go back: %s", offIn, back)
			if !stays {
				msg += ". THE CARDS COME BACK WHEN THIS MACHINE RESTARTS: do not restart it while the new VM is in use"
			}
			logf("%s", msg)
		}
	}
	sp.EndMsg(err, msg)
	return offIn, err
}
