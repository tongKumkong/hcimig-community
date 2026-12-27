package source

import (
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hcimig/internal/signedin"
	"hcimig/internal/sockets"
)

// signsInByItself: Windows signs somebody in after each start. Only whether it does is
// read, never the password that stands beside it.
func signsInByItself() bool {
	const k = `SOFTWARE\Microsoft\Windows NT\CurrentVersion\Winlogon`
	on, _ := regDword(k, "AutoAdminLogon")
	return on == 1 || strings.TrimSpace(regString(k, "AutoAdminLogon")) == "1"
}

// deskHere: the programs that run in the sessions of people now, without those of Windows,
// of Microsoft and of the services.
func deskHere() (out []deskProgram) {
	who, _ := signedin.Now()
	if who.People == 0 {
		return nil
	}
	procs, services, up := processes(), servicePIDs(), UpFor()
	serviceOf := serviceFinder(procs, services, startedAt)
	folder := func(file string) string { return strings.ToLower(filepath.Dir(file)) }
	ofServices := map[string]bool{} // the folders of the programs that run as services
	for pid := range services {
		ofServices[folder(programFile(pid))] = true
	}
	windows := strings.ToLower(os.Getenv("SystemRoot")) + `\`
	var files []string // of the Startup folders
	at := map[uint32]int{}
	for pid, p := range procs {
		s := sessionOf(pid)
		since, person := who.Since[s]
		name := strings.ToLower(p.name)
		if !person || deskBrowsers[name] || strings.HasPrefix(name, "hcimig") {
			continue
		}
		file := programFile(pid)
		if file == "" || strings.HasPrefix(strings.ToLower(file), windows) || serviceOf(pid) != "" {
			continue
		}
		if _, maker := versionOf(file); strings.Contains(maker, "Microsoft") {
			continue
		}
		start, used, ok := timesOf(pid)
		if !ok {
			continue
		}
		if files == nil {
			files = append(startupFiles(), "")
		}
		at[pid] = len(out)
		out = append(out, deskProgram{name: p.name, pid: pid, start: start, age: time.Since(time.Unix(0, filetime(start).Nanoseconds())), cpu: used, session: s,
			first: since >= 0 && up > 0 && up-since <= deskEarly, startup: !ofServices[folder(file)] && startedFrom(files, p.name)})
	}
	if len(out) == 0 {
		return nil
	}
	open := map[uint16]bool{}
	for _, p := range sockets.Ports() {
		open[uint16(p.Port)] = open[uint16(p.Port)] || !p.UDP
	}
	site := ofSite(ownNetworks())
	sockets.Conns(func(c sockets.Conn) {
		i, ok := at[uint32(c.Owner)]
		switch a := c.Far.Addr(); {
		case !ok:
		case open[c.Own.Port()]:
			out[i].asked = true
		case !site(a):
			out[i].away = true
		case c.State == sockets.Up:
			out[i].to = append(out[i].to, a.Unmap().String())
		}
	})
	return out
}

func filetime(t int64) *syscall.Filetime {
	return &syscall.Filetime{LowDateTime: uint32(t), HighDateTime: uint32(t >> 32)}
}

func ownNetworks() (out []netip.Prefix) {
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && !p.Addr().IsLoopback() {
			out = append(out, p)
		}
	}
	return out
}

// startupFiles: what the files in the Startup folders say (startupText): that of
// everybody and those of the accounts here.
func startupFiles() (out []string) {
	const inProfile = `\Microsoft\Windows\Start Menu\Programs\Startup`
	dirs := []string{expandWinEnv(regString(`SOFTWARE\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders`, "Common Startup"), os.Getenv)}
	for _, p := range profileDirs() {
		dirs = append(dirs, p+`\AppData\Roaming`+inProfile)
	}
	for _, d := range dirs {
		entries, _ := os.ReadDir(d)
		for _, e := range entries {
			if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && !strings.EqualFold(e.Name(), "desktop.ini") {
				var b []byte
				if fi.Size() <= 64<<10 { // a program itself can lie there: its name says enough
					b, _ = os.ReadFile(filepath.Join(d, e.Name()))
				}
				out = append(out, startupText(e.Name(), b))
			}
		}
	}
	return out
}
