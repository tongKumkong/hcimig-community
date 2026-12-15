package statedir

import (
	"fmt"
	"strings"
)

// The rights the folder and its entries are given, in Windows' own
// notation (SDDL): owner Administrators (O:BA); the list protected from
// what %ProgramData% hands down (D:P); SYSTEM (SY) and Administrators (BA)
// full control (FA), handed down to files (OI) and folders (CI) in it.
const (
	folderSDDL     = "O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	folderDACLOnly = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"
	fileSDDL       = "O:BAD:P(A;;FA;;;SY)(A;;FA;;;BA)"
)

// sdInfo is an owner and access list as Windows writes them in SDDL
// ("O:BAD:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)").
type sdInfo struct {
	owner     string
	protected bool
	aces      []aceInfo
}

type aceInfo struct{ typ, flags, rights, sid string }

// parseSDDL reads the owner and the access list of an SDDL text; the
// group and the audit list are not asked for and are skipped.
func parseSDDL(s string) sdInfo {
	var i sdInfo
	for len(s) >= 2 && s[1] == ':' {
		tag := s[0]
		rest := s[2:]
		end := len(rest)
		for _, t := range []string{"O:", "G:", "D:", "S:"} {
			if k := strings.Index(rest, t); k >= 0 && k < end && !insideParens(rest, k) {
				end = k
			}
		}
		part := rest[:end]
		s = rest[end:]
		switch tag {
		case 'O':
			i.owner = part
		case 'D':
			flags := part
			if k := strings.IndexByte(part, '('); k >= 0 {
				flags = part[:k]
				part = part[k:]
			} else {
				part = ""
			}
			i.protected = strings.Contains(flags, "P")
			for part != "" {
				k := strings.IndexByte(part, ')')
				if part[0] != '(' || k < 0 {
					break
				}
				f := strings.Split(part[1:k], ";")
				part = part[k+1:]
				if len(f) >= 6 {
					i.aces = append(i.aces, aceInfo{typ: f[0], flags: f[1], rights: f[2], sid: f[5]})
				}
			}
		}
	}
	return i
}

// insideParens: position k of s lies inside an ACE "(...)".
func insideParens(s string, k int) bool {
	return strings.Count(s[:k], "(") > strings.Count(s[:k], ")")
}

// sidKey is the short name of SYSTEM and Administrators, whichever way
// they are written; other SIDs as they are.
func sidKey(sid string) string {
	switch strings.ToUpper(sid) {
	case "SY", "S-1-5-18":
		return "SY"
	case "BA", "S-1-5-32-544":
		return "BA"
	}
	return sid
}

func trustedSID(sid string) bool {
	k := sidKey(sid)
	return k == "SY" || k == "BA"
}

// ownerTrusted: SYSTEM or Administrators own it.
func (i sdInfo) ownerTrusted() bool { return trustedSID(i.owner) }

// onlyTrusted: every entry of the access list allows, and allows SYSTEM
// or Administrators only.
func (i sdInfo) onlyTrusted() bool {
	for _, a := range i.aces {
		if a.typ != "A" || !trustedSID(a.sid) {
			return false
		}
	}
	return true
}

// fullDown: sid has full control of the folder and of what is in it.
func (i sdInfo) fullDown(sid string) bool {
	for _, a := range i.aces {
		if a.typ == "A" && sidKey(a.sid) == sid && (a.rights == "FA" || strings.EqualFold(a.rights, "0x1f01ff")) &&
			strings.Contains(a.flags, "OI") && strings.Contains(a.flags, "CI") && !strings.Contains(a.flags, "IO") {
			return true
		}
	}
	return false
}

// folderLocked: the state folder is as it must be.
func (i sdInfo) folderLocked() bool {
	return i.ownerTrusted() && i.protected && i.onlyTrusted() && i.fullDown("SY") && i.fullDown("BA")
}

func sidName(sid string) string {
	switch sidKey(sid) {
	case "SY":
		return "SYSTEM (S-1-5-18)"
	case "BA":
		return "Administrators (S-1-5-32-544)"
	}
	// Not named: the log goes to the manager, and the SID of a person's
	// account is not for it.
	return "another account"
}

// identityFiles are the node files (the agent's and the Hyper-V host
// service's). Earlier builds wrote them from the elevated install command
// and then gave them SYSTEM and Administrators only, without setting the
// owner; on Windows client editions the owner of what an administrator
// makes is the administrator's own account. Such a file is kept (the agent
// keeps its identity after an update) when its rights were already
// SYSTEM and Administrators only: then no other account could have changed
// what is in it.
var identityFiles = map[string]bool{"node.json": true, "hyperv-host.json": true}

// keptByRights: an entry whose owner is not SYSTEM or Administrators that
// is kept all the same (identityFiles), given its name, its owner and
// rights before the repair, and the number of names the file has.
func keptByRights(name string, i sdInfo, isDir bool, links uint32) bool {
	return identityFiles[strings.ToLower(name)] && !isDir && links == 1 && i.protected && len(i.aces) > 0 && i.onlyTrusted()
}

// summary is the self-check's words for an owner and access list.
func (i sdInfo) summary() string {
	var who []string
	for _, a := range i.aces {
		w := sidName(a.sid)
		if a.typ != "A" {
			w += " (not an allow entry)"
		}
		who = append(who, w)
	}
	p := "no"
	if i.protected {
		p = "yes"
	}
	ok := "no"
	if i.folderLocked() {
		ok = "yes"
	}
	return fmt.Sprintf("owner %s, %d access entries (%s), protected %s, as it must be %s", sidName(i.owner), len(i.aces), strings.Join(who, ", "), p, ok)
}
