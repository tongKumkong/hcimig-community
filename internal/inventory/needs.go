package inventory

import (
	"regexp"
	"strings"
)

// What a Windows needs on which of its drives, by its registry: its page files,
// its own folders, the folders of its accounts, the programs of its services and
// those that were installed, and the databases. A drive with one of these cannot
// be new and empty on the new VM (newdisk.go). The same look goes over the
// registry of the running system (the agent) and over the copied one (the boot
// image, for a VM that is read through its platform).

// winDrive: a path on a drive in a command line or a setting: "D:\...", also
// "\??\D:\..." and "-dD:\...". A letter before that one is no drive.
var winDrive = regexp.MustCompile(`(?i)(?:^|[^a-z0-9]|[-/][a-z])([a-z]):[\\/]`)

// drivesIn: the drives that a text names, "D:".
func drivesIn(text string) (out []string) {
	for _, m := range winDrive.FindAllStringSubmatch(text, -1) {
		if d := strings.ToUpper(m[1]) + ":"; !contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// settingsFile: a file with the settings of a database server, in the command line of its
// service. dataFolder: a line in there that names a folder with its data.
var (
	settingsFile = regexp.MustCompile(`(?i)[a-z]:[\\/][^":*?<>|]*?\.(?:ini|cnf|cfg|conf)\b`)
	dataFolder   = regexp.MustCompile(`(?im)^[ \t]*(?:datadir|data_directory|dbpath|dir|innodb[-_](?:data|log_group)[-_]home[-_]dir|innodb[-_]undo[-_]directory)[ \t]*[=: \t].*$`)
)

// WindowsNeeds: one Need for each thing on each drive, with On and Dev. read gives the
// text of a file of this Windows ("": it is not there).
func WindowsNeeds(r Registry, read func(path string) string) []Need {
	const (
		winNT = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
		mssql = `SOFTWARE\Microsoft\Microsoft SQL Server`
	)
	var out []Need
	seen, own := map[Need]bool{}, ""
	add := func(why, who string, texts ...string) {
		for _, t := range texts {
			for _, d := range drivesIn(t) {
				if n := (Need{Why: why, On: d, Who: who}); d != own && !seen[n] {
					seen[n] = true
					out = append(out, n)
				}
			}
		}
	}
	add(NeedSystem, "", regText(r.Value(winNT, "PathName")), regText(r.Value(winNT, "SystemRoot")))
	if len(out) > 0 {
		own = out[0].On // that one is needed: nothing more is said of it
	}
	// Windows keeps the list of those in use; where it does not (before Vista),
	// the setting counts.
	memory := winCtl + `\Session Manager\Memory Management`
	files := regList(r.Value(memory, "ExistingPageFiles"))
	if len(files) == 0 {
		files = regList(r.Value(memory, "PagingFiles"))
	}
	add(NeedPaging, "", append(files, regText(r.Value(winCtl+`\CrashControl`, "DedicatedDumpFile")))...)
	add(NeedHomes, "", regText(r.Value(winNT+`\ProfileList`, "ProfilesDirectory")))
	for _, k := range r.Keys(winNT + `\ProfileList`) {
		add(NeedHomes, "", regText(r.Value(winNT+`\ProfileList\`+k, "ProfileImagePath")))
	}
	for _, n := range r.Keys(winSvc) {
		key := winSvc + `\` + n
		image, start := regText(r.Value(key, "ImagePath")), r.Value(key, "Start")
		if image == "" || !ServiceCounts(regNumber(start), len(start) >= 4) {
			continue
		}
		if EngineOf(ImageProgram(image)) != "" {
			// The command line names the folder of its data, or a file that does.
			add(NeedData, n, image)
			for _, f := range settingsFile.FindAllString(image, 4) {
				add(NeedData, n, dataFolder.FindAllString(read(f), 16)...)
			}
			continue
		}
		// Not what is said to a program: a recorder is told where to write.
		if i := strings.Index(strings.ToLower(image), ".exe"); i >= 0 {
			image = image[:i]
		}
		// A program that is no service runs behind a small one that is, or is loaded by one.
		add(NeedPrograms, n, image, regText(r.Value(key+`\Parameters`, "Application")), regText(r.Value(key+`\Parameters`, "ServiceDll")))
	}
	for _, view := range []string{`SOFTWARE\`, `SOFTWARE\WOW6432Node\`} {
		list := view + `Microsoft\Windows\CurrentVersion\Uninstall`
		for _, k := range r.Keys(list) {
			add(NeedPrograms, clipText(regText(r.Value(list+`\`+k, "DisplayName")), 80), regText(r.Value(list+`\`+k, "InstallLocation")))
		}
	}
	for _, name := range r.Names(mssql + `\Instance Names\SQL`) {
		at := mssql + `\` + regText(r.Value(mssql+`\Instance Names\SQL`, name))
		texts := []string{regText(r.Value(at+`\Setup`, "SQLDataRoot")), regText(r.Value(at+`\MSSQLServer`, "DefaultData")), regText(r.Value(at+`\MSSQLServer`, "DefaultLog"))}
		for _, arg := range r.Names(at + `\MSSQLServer\Parameters`) {
			texts = append(texts, regText(r.Value(at+`\MSSQLServer\Parameters`, arg))) // "-dD:\...\master.mdf"
		}
		add(NeedData, "SQL Server "+name, texts...)
	}
	for _, s := range []struct{ key, value, who string }{
		{`NTDS\Parameters`, "DSA Database file", "Active Directory"},
		{`NTDS\Parameters`, "Database log files path", "Active Directory"},
		{`Netlogon\Parameters`, "SysVol", "Active Directory"},
		{`DHCPServer\Parameters`, "DatabasePath", "DHCP"},
		{`CertSvc\Configuration`, "DBDirectory", "Certificate Services"},
		{`CertSvc\Configuration`, "DBLogDirectory", "Certificate Services"},
	} {
		add(NeedData, s.who, regText(r.Value(winSvc+`\`+s.key, s.value)))
	}
	for i, n := range out {
		out[i].Dev = WindowsPart(r.Value(`SYSTEM\MountedDevices`, `\DosDevices\`+n.On))
	}
	return out
}

// WindowsPart is the partition that Windows gave a letter, from its value in
// MountedDevices: "part <its id>" of a GPT disk, "disk <the disk's id> at <byte>"
// of an older table; "" for anything else (a DVD drive, a dynamic disk).
func WindowsPart(b []byte) string {
	switch {
	case len(b) == 24 && string(b[:8]) == "DMIO:ID:":
		return "part " + GUIDText(b[8:])
	case len(b) == 12:
		return MBRPart(regNumber(b), int64(regTime(b[4:])))
	}
	return ""
}

func clipText(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return string(r[:most])
	}
	return s
}
