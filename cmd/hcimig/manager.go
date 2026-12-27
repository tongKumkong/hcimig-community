package main

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "hcimig/internal/dest/hci" // registers the Sangfor HCI destination
	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

func managerMain(args []string) {
	fs := newFlags("manager")
	data := fs.String("data", "hcimig-data", "directory for state, certificate and tokens")
	adv := fs.String("advertise", "", "IP or host name that sources and destination VMs use to reach this manager (default: this machine's current address)")
	port := fs.Int("port", 8443, "HTTPS port of the web console and node API")
	relay := fs.Int("relay-port", 7443, "port of the data relay")
	dist := fs.String("dist", "dist", "directory with agent binaries and hcimig-boot.iso to hand out")
	iso := fs.String("write-iso", "", "write the boot image configured for this manager to this file and exit")
	pubListen := fs.String("public-listen", envOr("HCIMIG_PUBLIC_LISTEN", ""), "also listen here for machines at other sites (e.g. :8444); serves only what remote nodes need (default with --public-address: :8444)")
	pubAddr := fs.String("public-address", envOr("HCIMIG_PUBLIC_ADDRESS", ""), "host:port remote machines use to reach the public listener (the address and port the firewall forwards, e.g. mgr.example.com:443); switches it on")
	pubAllow := fs.String("public-allow", envOr("HCIMIG_PUBLIC_ALLOW", ""), "comma-separated addresses or networks allowed on the public listener (default: any)")
	logCap := fs.Int("log-cap-mb", int(envInt("HCIMIG_LOG_CAP_MB", 500)), "total size of <data>/logs without the audit record; the oldest logs of finished jobs go first")
	reset := fs.Bool("reset-password", false, "forgot the console password, or lost its second factor: clear both (on this machine only) and show a new setup code, then exit")
	next := fs.String("next-address", "", "this machine is about to get this IP address: the running manager with this --data tells its machines while the present one still works, then this command exits (the boot image's screen does it by itself)")
	fs.Parse(args)
	if *next != "" {
		tellNext(*data, *next)
		return
	}
	if *reset {
		resetPassword(*data, *port)
		return
	}
	if *adv == "" {
		*adv = "auto" // follow this machine's current address
	}
	m, err := manager.New(manager.Config{DataDir: *data, Advertise: *adv, HTTPPort: *port, RelayPort: *relay, DistDir: *dist, Version: Version, LogCapMB: *logCap,
		PublicListen: *pubListen, PublicAddress: *pubAddr, PublicAllow: splitList(*pubAllow),
		DataInMemory: os.Getenv("HCIMIG_DATA_IN_MEMORY") == "1"})
	if err != nil {
		fatal("%v", err)
	}
	trace.SetDefault(m.Trace())
	// The admin token (for hcimig ctl and scripts) is written to a file
	// readable only by the owner instead of being printed, so it does not end
	// up in terminal scrollback or log collectors.
	tf := filepath.Join(*data, "admin-token")
	os.WriteFile(tf, []byte(m.AdminToken()+"\n"), 0o600)
	logf("admin token for scripts and hcimig ctl is in %s", tf)
	logf("the browser warns about the certificate the first time: choose Advanced, then Continue (or install your own certificate under Settings > Secure address)")
	// The setup code of a manager without a password goes to this terminal
	// only: never to the log, the trail or a bundle.
	console := fmt.Sprintf("https://%s:%d", consoleHost(*adv), *port)
	showCode := func(code string) {
		if isTerminal(os.Stdout) {
			fmt.Printf("\n  To set up: open %s and enter setup code %s\n\n", console, manager.FormatSetupCode(code))
		} else {
			logf("to set up the console, read the setup code on this machine in %s (or start the manager in a terminal)", manager.SetupFile(*data))
		}
	}
	m.OnSetupCode = showCode
	if c := m.SetupCode(); c != "" {
		showCode(c)
	}
	if *iso != "" {
		if err := m.Prepare(); err != nil {
			fatal("%v", err)
		}
		b, until, err := m.SourceISO()
		if err != nil {
			fatal("%v", err)
		}
		if err := os.WriteFile(*iso, b, 0o600); err != nil {
			fatal("%v", err)
		}
		fmt.Println("wrote", *iso, "- the image for powered-off SOURCE machines; it adds sources until", until.Local().Format("2006-01-02 15:04"))
		return
	}
	onSignal(m.Close) // what is not on disk yet is written first
	onSignal(manager.StopChildren)
	if err := m.Run(); err != nil {
		fatal("%v", err)
	}
}

// isTerminal: f is a terminal (not a file, a pipe or the journal).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// consoleHost is the address a person types for the console.
func consoleHost(adv string) string {
	if adv != "" && adv != "auto" {
		return adv
	}
	if ips := localIPs(); len(ips) > 0 {
		return ips[0]
	}
	return "this-machine"
}

// resetPassword asks the manager with this data directory to clear the
// console password. Only someone who can write the data directory (the
// manager's own machine) can do it. A running manager applies it within a
// second or two; otherwise the next start does.
func resetPassword(data string, port int) {
	if _, err := os.Stat(data); err != nil {
		fatal("no manager data folder at %s (use --data)", data)
	}
	rf := manager.ResetFile(data)
	if err := os.WriteFile(rf, []byte("reset asked "+time.Now().UTC().Format(time.RFC3339)+"\n"), 0o600); err != nil {
		fatal("cannot ask for the reset: %v", err)
	}
	for i := 0; i < 40; i++ {
		time.Sleep(200 * time.Millisecond)
		if _, err := os.Stat(rf); os.IsNotExist(err) {
			break
		}
	}
	if _, err := os.Stat(rf); err == nil {
		fmt.Printf("The manager does not seem to run. The console password and its second\nfactor are cleared when it starts next (with --data %s); it then shows a new setup code.\n", data)
		return
	}
	var code string
	for i := 0; i < 25 && code == ""; i++ {
		b, _ := os.ReadFile(manager.SetupFile(data))
		code = strings.TrimSpace(string(b))
		if code == "" {
			time.Sleep(200 * time.Millisecond)
		}
	}
	fmt.Println("The console password and its second factor are cleared and every browser is signed out.")
	if code != "" {
		fmt.Printf("To set up: open https://%s:%d and enter setup code %s\n", consoleHost(""), port, manager.FormatSetupCode(code))
	}
}

// tellNext has the manager with this data directory tell its machines the address
// that this machine will have next, and waits until it did.
func tellNext(data, ip string) {
	if net.ParseIP(ip) == nil {
		fatal("--next-address: an IP address, not %q", ip)
	}
	f := manager.NextFile(data)
	if err := os.WriteFile(f, []byte(ip+"\n"), 0o600); err != nil {
		fatal("the machines cannot be told: %v", err)
	}
	for i := 0; i < 40; i++ {
		time.Sleep(200 * time.Millisecond)
		if _, err := os.Stat(f); os.IsNotExist(err) {
			fmt.Printf("The machines that report to this manager were told its new address %s.\n", ip)
			return
		}
	}
	os.Remove(f)
	fatal("the manager does not seem to run: no machine was told")
}

// isoMain writes settings into the config slot of a boot image:
//
//	hcimig iso --base dist/hcimig-boot.iso --out hcimig-manager.iso mode=manager ip=10.0.0.5/24 gw=10.0.0.1
//
// A value "@file" is read from that file, so secrets stay off the command line.
func isoMain(args []string) {
	fs := newFlags("iso")
	base := fs.String("base", "dist/hcimig-boot.iso", "boot image to start from")
	out := fs.String("out", "", "file to write")
	fs.Parse(args)
	if *out == "" || fs.NArg() == 0 {
		fatal("usage: hcimig iso --base hcimig-boot.iso --out FILE key=value ...   (keys: mode, ip, gw, dns, nic, vlan, bond, bond_mode, manager, manager_public, enroll, advertise, admin_token)")
	}
	cfg := map[string]string{}
	for _, kv := range fs.Args() {
		i := strings.Index(kv, "=")
		if i <= 0 {
			fatal("not key=value: %s", kv)
		}
		v := kv[i+1:]
		if strings.HasPrefix(v, "@") {
			b, err := os.ReadFile(v[1:])
			if err != nil {
				fatal("%v", err)
			}
			v = strings.TrimSpace(string(b))
		}
		cfg[kv[:i]] = v
	}
	b, err := os.ReadFile(*base)
	if err != nil {
		fatal("%v", err)
	}
	if b, err = manager.WriteSlot(b, cfg); err != nil {
		fatal("%v", err)
	}
	if err := os.WriteFile(*out, b, 0o600); err != nil {
		fatal("%v", err)
	}
	fmt.Println("wrote", *out)
}
