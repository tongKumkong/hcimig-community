package source

import (
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
	"hcimig/internal/websites"
)

// localWebSites: the web sites that this Windows serves, by the settings of its web
// server. They are read; nothing is started or asked.
func localWebSites(listens []inventory.Listen) []inventory.WebSite {
	return webSites.take(webSitesWait, func() []inventory.WebSite { return windowsWebSites(listens) })
}

func windowsWebSites(listens []inventory.Listen) []inventory.WebSite {
	var all []inventory.WebSite
	if run, _ := serviceRunning("W3SVC"); run == 1 {
		// Windows itself holds the ports of an IIS.
		all = websites.Served(iisSites(os.Getenv("SystemRoot")), openTo(listens, "System"))
	}
	names := map[string]string{} // by the file it was started from
	for pid, p := range processes() {
		if websites.Known(p.name) {
			if f := programFile(pid); f != "" {
				names[f] = p.name
			}
		}
	}
	files := make([]string, 0, len(names))
	for f := range names {
		files = append(files, f)
	}
	sort.Strings(files)
	for _, f := range files {
		sites := websites.Of(names[f], "", f, func(p string) string { return p })
		all = append(all, websites.Served(sites, openTo(listens, names[f]))...)
	}
	return websites.Served(all, func(int) bool { return true })
}

// iisSites reads them from the settings of the IIS below systemRoot, where it works with
// those.
func iisSites(systemRoot string) []inventory.WebSite {
	for _, sys := range []string{"Sysnative", "System32"} { // the first is there for a 32-bit program on a 64-bit Windows alone
		dir := filepath.Join(systemRoot, sys, "inetsrv", "config")
		b, err := os.ReadFile(filepath.Join(dir, "applicationHost.config"))
		if err != nil {
			continue
		}
		if to, err := os.ReadFile(filepath.Join(dir, "redirection.config")); err == nil && websites.IISElsewhere(to) {
			return nil
		}
		return websites.IIS(b)
	}
	return nil
}

var procImageName = kernel32.NewProc("QueryFullProcessImageNameW") // from Windows Vista on

// programFile: the file from which a process was started, "" where Windows does not say it.
func programFile(pid uint32) string {
	const queryLimited = 0x1000 // PROCESS_QUERY_LIMITED_INFORMATION
	if procImageName.Find() != nil {
		return ""
	}
	h, err := syscall.OpenProcess(queryLimited, false, pid)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if r, _, _ := procImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}
