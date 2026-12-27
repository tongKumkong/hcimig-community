package main

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

type receiverFlags struct {
	listen, job, token, relay string
	disks, usbDisks           multi
	allDisks                  bool
	finalizeCmd, afterFinal   string
	lookCmd                   string
	manager, enroll, name     string
	configFile                string
	log                       logOptions
}

func receiverMain(args []string) {
	var r receiverFlags
	fs := newFlags("receiver")
	fs.StringVar(&r.listen, "listen", ":7443", "address to accept senders on")
	fs.StringVar(&r.relay, "relay", "", "also wait for senders at this relay host:port (the manager)")
	fs.StringVar(&r.job, "job", "default", "job name, must match the sender")
	fs.StringVar(&r.token, "token", envOr("HCIMIG_TOKEN", ""), "job token (or env HCIMIG_TOKEN; generated and printed if empty)")
	fs.Var(&r.disks, "disk", "destination disk or image file, repeatable, in source disk order")
	fs.BoolVar(&r.allDisks, "all-disks", false, "use every fixed disk of this machine as a destination, except those on USB (boot image only: ALL DATA ON THEM IS OVERWRITTEN)")
	fs.Var(&r.usbDisks, "usb-disk", "with --all-disks: use this disk on USB as well (sdb, or the disk's own path under /sys/devices), repeatable")
	fs.StringVar(&r.finalizeCmd, "finalize-cmd", "", "program that adapts the guest after the final pass (boot image: /usr/lib/hcimig/finalize.sh)")
	fs.StringVar(&r.lookCmd, "look-cmd", "", "program that reads, without writing, what the copied system is used for when the manager asks (boot image: /usr/lib/hcimig/probe-guest)")
	fs.StringVar(&r.afterFinal, "after-final", "", "what to do after a successful final pass: poweroff | reboot | nothing")
	fs.StringVar(&r.manager, "manager", envOr("HCIMIG_MANAGER", ""), "manager URL (managed mode)")
	fs.StringVar(&r.enroll, "enroll", envOr("HCIMIG_ENROLL", ""), "enrollment secret of the manager")
	fs.StringVar(&r.name, "name", "", "name shown in the manager")
	proxy := proxyFlag(fs)
	fs.StringVar(&r.configFile, "config", "", "JSON file with manager/enroll/token/job settings (the boot image reads it from the CD)")
	// No disk spool here: in the boot image the disks belong to the guest.
	// Events stay in memory until the manager has them.
	r.log.flags(fs, false)
	fs.Parse(args)
	setProxy(*proxy)
	startTrace("receiver", nodeName(r.name), &r.log, "")
	r.loadConfig()
	trace.Secret(r.token, r.enroll)

	rc := &transfer.Receiver{Logf: logf}
	paths := []string(r.disks)
	whole := len(paths) == 0 // the machine is the destination, not the disks or files that were named
	if whole {
		if !r.allDisks {
			fatal("receiver needs --disk (repeatable) or --all-disks")
		}
		var err error
		if paths, rc.OnUSB, err = receiver.ListAllDisks(r.usbDisks); err != nil {
			fatal("%v", err)
		}
		if len(rc.OnUSB) > 0 {
			logf("%s", transfer.NotOnUSB(rc.OnUSB))
		}
		if len(paths) == 0 {
			fatal("no destination disks found on this machine")
		}
	}
	sp := tl().Step("disk.open", trace.F{"paths": paths, "all_disks": r.allDisks})
	var opened []string
	for _, p := range paths {
		t, err := receiver.OpenTarget(p)
		if err != nil {
			sp.End(fmt.Errorf("opening %s: %v", p, err))
			tl().SyncFiles(2 * time.Second)
			fatal("%v", err)
		}
		logf("destination disk %d: %s (%s)", len(rc.Disks), t.Name(), transfer.Human(t.Size()))
		opened = append(opened, fmt.Sprintf("%d:%s(%s)", len(rc.Disks), t.Name(), transfer.Human(t.Size())))
		rc.Disks = append(rc.Disks, t)
	}
	sp.Set("disks", opened)
	if len(rc.OnUSB) > 0 {
		sp.Set("on_usb", rc.OnUSB)
	}
	sp.EndMsg(nil, fmt.Sprintf("%d destination disk(s) ready", len(rc.Disks)))
	if r.finalizeCmd != "" {
		// With the look whether the source's addresses answer on this
		// machine's network, made after an adaptation when the job asks
		// (internal/receiver/addrlook.go).
		rc.FinalizeT = receiver.WithAddrLook(func(said func(string)) receiver.FinalizeT {
			return receiver.FinalizeCommandT(r.finalizeCmd, logf, said)
		}, addrlook.System(), receiver.OwnIPs)
	}
	if r.lookCmd != "" {
		rc.Look = receiver.LookCommand(r.lookCmd, logf)
	}
	if whole {
		hideFirst(rc, receiver.HideUSB)
	}

	if r.manager != "" {
		managedReceiver(&r, rc)
		return
	}
	if r.token == "" {
		r.token = proto.NewToken()[:16]
		logf("no token given; generated one for this session")
		// This one line goes to the console as it is, not through the trail:
		// the token is a pairing code for this session only, and reading it
		// here is the only way the operator gets it in stand-alone use. The
		// trail (which masks tokens) never carries it.
		fmt.Fprintf(os.Stderr, "%s   on the source run:  hcimig agent --target <this-ip>%s --job %s --token %s\n",
			time.Now().Format("15:04:05"), r.listen, r.job, r.token)
	}
	srv := &receiver.Server{R: rc, Job: r.job, Token: r.token, Logf: logf, Trace: tl(), OnFinalized: func() { afterFinal(r.afterFinal) }}
	if r.relay != "" {
		go srv.Relay(r.relay)
	}
	if err := srv.Listen(r.listen); err != nil {
		fatal("%v", err)
	}
}

// hideFirst puts hide before the adaptation and before the look at the copied
// system: both go over every disk that the machine shows.
func hideFirst(rc *transfer.Receiver, hide func(*trace.Logger, []transfer.TargetInfo) error) {
	if adapt := rc.FinalizeT; adapt != nil {
		rc.FinalizeT = func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
			if err := hide(tl, targets); err != nil {
				return "", err
			}
			return adapt(tl, m, targets, opts)
		}
	}
	if look := rc.Look; look != nil {
		rc.Look = func(tl *trace.Logger, targets []transfer.TargetInfo) (*inventory.GuestLook, error) {
			if err := hide(tl, targets); err != nil {
				return nil, err
			}
			return look(tl, targets)
		}
	}
}

func afterFinal(action string) {
	switch action {
	case "poweroff", "reboot":
		logf("final copy done: %s in 5 seconds", action)
		time.Sleep(5 * time.Second)
		exec.Command("sync").Run()
		if err := exec.Command("systemctl", action).Run(); err != nil {
			exec.Command(action, "-f").Run()
		}
	default:
		logf("final copy done. Take the boot image out of the CD drive, set the VM to boot from its disk and restart it.")
	}
	_ = os.Stdout
}
