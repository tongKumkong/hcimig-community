package source

import (
	"os"
	"path/filepath"

	"hcimig/internal/inventory"
	"hcimig/internal/sockets"
	"hcimig/internal/websites"
)

// localWebSites: the web sites that this machine serves, by the settings of its web
// server. They are read; nothing is started or asked.
func localWebSites(listens []inventory.Listen) []inventory.WebSite {
	return webSites.take(webSitesWait, func() []inventory.WebSite { return linuxWebSites("/proc", listens) })
}

func linuxWebSites(proc string, listens []inventory.Listen) []inventory.WebSite {
	serves := false
	for _, l := range listens {
		serves = serves || websites.Known(l.By)
	}
	if !serves {
		return nil
	}
	var all []inventory.WebSite
	seen := map[string]bool{}
	pids, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, p := range pids {
		name := sockets.Comm(p)
		if !websites.Known(name) {
			continue
		}
		cmdline := readSmall(filepath.Join(p, "cmdline"))
		program, _ := os.Readlink(filepath.Join(p, "exe"))
		files, _ := os.Readlink(filepath.Join(p, "ns/mnt")) // a container has its own
		key := files + "\n" + program + "\n" + cmdline
		if seen[key] {
			continue // a web server runs as many processes
		}
		seen[key] = true
		root := filepath.Join(p, "root")
		sites := websites.Of(name, cmdline, program, func(f string) string { return InRoot(root, f, false) })
		all = append(all, websites.Served(sites, openTo(listens, name))...)
	}
	return websites.Served(all, func(int) bool { return true })
}
