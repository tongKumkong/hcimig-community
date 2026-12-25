package source

import (
	"strings"

	"hcimig/internal/transfer"
)

// Writers that write into the shadow copy after it was made.
//
// A writer says so itself in the description of what it keeps: a component
// with this flag gets write access to the shadow copy, so that its database
// can finish its recovery there (vswriter.h; Active Directory and every AD LDS
// instance have it: Microsoft, "In-Box VSS Writers"). The files of those
// components are read at every copy, as writerareas.go says. Until 2026-12-24
// hcimig went by four services it knew by name: the database of any other such
// writer (AD LDS under an old vCenter Server or a Horizon connection server)
// could reach the new VM with parts of two shadow copies, and nothing looked
// for it once a Windows machine's record was trusted without a compare of the
// whole disk.
const vssBackupRecovery = 0x1 // VSS_CF_BACKUP_RECOVERY

// recoversInside says whether a component with these flags is written to inside
// hcimig's shadow copies. The databases of SQL Server have another flag
// (VSS_CF_APP_ROLLBACK_RECOVERY, 0x2): its writer recovers them only in a shadow
// copy that is made to go back to, which hcimig does not ask for ("SQL Server
// VSS writer backup guide", auto-recovered snapshots). Read again at every copy,
// they would cost their whole size each time for nothing.
func recoversInside(flags uint32) bool { return flags&vssBackupRecovery != 0 }

// recovering is one such writer with the files of those components.
type recovering struct {
	Writer   string
	Instance string // this run of it (VSSWriter.Instance)
	Files    []writerFile
}

type writerFile struct {
	Path string // the folder, as the writer names it
	Spec string // the files' names; * and ? stand for others
	Deep bool   // in the folders below it too
}

// recoverStores: where those files are, for rewrittenPaths.
func recoverStores(rec []recovering, getenv func(string) string) []appStore {
	var out []appStore
	for _, r := range rec {
		for _, f := range r.Files {
			out = append(out, appStore{Path: expandWinEnv(f.Path, getenv), Dir: true, Spec: f.Spec, Deep: f.Deep, What: writerOwner(r.Writer)})
		}
	}
	return out
}

// writerOwner: whose data a writer keeps, by the name used for the stores that
// the registry names; any other writer by its own.
func writerOwner(writer string) string {
	const pre, post = "ADAM (", ") Writer"
	switch {
	case strings.EqualFold(writer, "NTDS"):
		return "Active Directory"
	case strings.EqualFold(writer, "Dhcp Jet Writer"):
		return "DHCP server"
	case strings.EqualFold(writer, "Certificate Authority"):
		return "Certificate Services"
	case strings.EqualFold(writer, "DFS Replication service writer"):
		return "DFS Replication"
	case len(writer) > len(pre)+len(post) && strings.EqualFold(writer[:len(pre)], pre) && strings.EqualFold(writer[len(writer)-len(post):], post):
		return adLDS(writer[len(pre) : len(writer)-len(post)])
	}
	return writer
}

func adLDS(instance string) string { return "AD LDS (" + instance + ")" }

// storeValues: the registry values that name the stores of a machine with
// these services. Each instance of AD LDS is a service of its own (ADAM_ and
// its name) with the values Active Directory has.
func storeValues(services []string) []storeValue {
	const pre = "ADAM_"
	out := append([]storeValue(nil), appStoreValues...)
	for _, s := range services {
		if len(s) <= len(pre) || !strings.EqualFold(s[:len(pre)], pre) {
			continue
		}
		for _, v := range appStoreValues {
			if v.Key == ntdsParameters {
				v.Key, v.What = s+`\Parameters`, adLDS(s[len(pre):])
				out = append(out, v)
			}
		}
	}
	return out
}

// placeStores gives each store the path by which its volume is known whatever
// the letters and folders it is mounted under: final is what Windows says of a
// path of the running machine (\\?\Volume{...}\folder\file, links and mount
// folders followed; "" when it cannot be opened, and the path stays as it is).
func placeStores(stores []appStore, final func(p string) string) []appStore {
	out := append([]appStore(nil), stores...)
	for i, s := range out {
		if p := final(s.Path); p != "" {
			out[i].Path = p
		}
	}
	return out
}

// storeOn turns a store's path into one from the root of the volume vol
// (\\?\Volume{...}\) that people know as label ("" for the root itself).
func storeOn(p, vol, label string) (string, bool) {
	p = strings.TrimSpace(p)
	if strings.Contains(p, `\..`) {
		return "", false
	}
	p = strings.TrimRight(p, `\`) + `\`
	for _, root := range []string{vol, label, `\\?\` + label} {
		root = strings.TrimRight(root, `\`) + `\`
		if len(root) > 2 && len(p) >= len(root) && strings.EqualFold(p[:len(root)], root) {
			return strings.TrimRight(p[len(root)-1:], `\`), true
		}
	}
	return "", false
}

// specMatch: spec, as Windows reads it, means a file of this name.
func specMatch(spec, name string) bool {
	if spec == "*.*" {
		return true
	}
	s, n := []rune(strings.ToLower(spec)), []rune(strings.ToLower(name))
	i, star, mark := 0, -1, 0
	for j := 0; j < len(n); {
		switch {
		case i < len(s) && s[i] == '*':
			star, mark = i, j
			i++
		case i < len(s) && (s[i] == '?' || s[i] == n[j]):
			i++
			j++
		case star >= 0: // the last * takes one character more
			mark++
			i, j = star+1, mark
		default:
			return false
		}
	}
	return strings.Trim(string(s[i:]), "*") == ""
}

// wholeWhen: the whole volume (length bytes from start), when it has to be read
// at this copy and the next: where Windows or an application wrote inside the
// shadow copy is not known for some of it (unplaced), or was not looked for to
// the end (cut). The record of writes sees none of those writes, so they can
// lie anywhere. nil: every place is known.
func wholeWhen(cut string, unplaced []string, start, length int64) []transfer.Extent {
	if cut == "" && len(unplaced) == 0 {
		return nil
	}
	return []transfer.Extent{{Offset: start, Length: length}}
}

// unplacedLine is the record's line for what could not be placed on a volume's
// shadow copy ("" when everything was). whole: the volume's size.
func unplacedLine(label string, failed []string, whole int64) string {
	if len(failed) == 0 {
		return ""
	}
	return label + " where these lie in the shadow copy is not known: " + strings.Join(failed, "; ") +
		". Windows or an application writes there inside the shadow copy, which the record of writes does not see: the whole volume (" + transfer.Human(whole) +
		", its free space still not read) is read and compared at this copy and the next whatever the record says"
}
