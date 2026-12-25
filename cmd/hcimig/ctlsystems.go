package main

import (
	"fmt"
	"strings"
)

// systems are the cards of the console's "Add a machine" pages (sys.* in
// internal/manager/web/i18n.js, a test compares them): the command line too
// names the system above each command, so that nobody runs the first one they
// see on a machine it does not work on.
var systems = map[string][2]string{
	"linux":        {"Current Linux", "RHEL, Rocky, Alma, Oracle 8 and newer; Ubuntu 16.04 and newer; Debian 9 and newer; SLES 15 and newer"},
	"linux_old":    {"Older Linux", "RHEL, CentOS, Oracle 6 and 7; Ubuntu 10.04 to 15.10; Debian 6 to 8; SLES 11 and 12"},
	"linux_none":   {"Very old Linux", "RHEL, CentOS 5 and older; SLES 10 and older; Kernel older than 2.6.32"},
	"windows":      {"Current Windows", "Windows 10 and 11; Server 2016, 2019, 2022, 2025; 64-bit"},
	"windows_old":  {"Older Windows", "Windows 7, 8 and 8.1; Server 2008 R2, 2012, 2012 R2; Windows 10 in 32-bit"},
	"windows_none": {"Very old Windows", "Windows XP and Vista; Server 2003 and 2008"},
	"hyperv":       {"Current host", "Windows Server 2016, 2019, 2022, 2025"},
	"hyperv_old":   {"Older host", "Windows Server 2012 and 2012 R2"},
	"hyperv_none":  {"Very old host", "Windows Server 2008 and 2008 R2"},
}

// systemHead is one card in one line: "Older host (Windows Server 2012 and 2012 R2)".
func systemHead(key string) string { return systems[key][0] + " (" + systems[key][1] + ")" }

// systemCommands: each command of one kind under the systems it is for, then
// the systems that have none, with none, the way that works there.
func systemCommands(v map[string]interface{}, kind, none string) string {
	var b strings.Builder
	for _, k := range []string{kind, kind + "_old"} {
		if cmd := str(v, k); cmd != "" {
			fmt.Fprintf(&b, "%s:\n  %s\n\n", systemHead(k), cmd)
		}
	}
	if str(v, kind+"_old") != "" { // a manager before this split names no older systems
		fmt.Fprintf(&b, "%s:\n  %s\n\n", systemHead(kind+"_none"), none)
	}
	return b.String()
}

const noAgentThere = "no command. Add the VM through its platform, or start the machine from the boot image."
const noHostThere = "no command. Its VMs are added one by one, as Windows or Linux machines."
