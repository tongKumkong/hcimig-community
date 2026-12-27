package inventory

import (
	"encoding/binary"
	"sort"
	"strings"
)

// ISCSI is a target on iSCSI storage that a machine is signed in to. Its disks
// look like any other: a copy of one is a plain disk of the new VM. The
// copied system would sign in again at its first start, by the entries it
// keeps for that, and have the disk twice with one UUID.
type ISCSI struct {
	// Target: its name; "": the iSCSI disks of a Windows whose initiator did not
	// say where they are from (and all those of one with an older agent).
	Target string `json:"target,omitempty"`
	// LUNs: the names of each LUN's disks here, one for each path to it.
	LUNs [][]string `json:"luns"`
	// Auto: the system signs in to it by itself at every start.
	Auto bool `json:"auto,omitempty"`
}

// Split: the target's LUNs that are among the disks copied, and those that
// are not, each by its first path.
func (t ISCSI) Split(copied func(disk string) bool) (in, out []string) {
	for _, paths := range t.LUNs {
		name := ""
		for _, p := range paths {
			if copied(p) {
				name = p
				break
			}
		}
		if name != "" {
			in = append(in, name)
		} else if len(paths) > 0 {
			out = append(out, paths[0])
		}
	}
	return in, out
}

// ISCSIFavourites: the targets that a Windows signs in to again when its iSCSI service
// starts, by their names; starts: that service starts with Windows, as it does only where
// somebody set up such storage. Windows keeps a key for each, called as the target and
// the session ("iqn.2020-01.test:files#0x8D3FA02B0195DD01"), below each adapter.
func ISCSIFavourites(r Registry) (targets []string, starts bool) {
	const adapters = winCtl + `\Class\{4D36E97B-E325-11CE-BFC1-08002BE10318}`
	seen := map[string]bool{}
	for _, a := range r.Keys(adapters) {
		for _, k := range r.Keys(adapters + `\` + a + `\PersistentTargets`) {
			if i := strings.LastIndexByte(k, '#'); i > 0 {
				k = k[:i]
			}
			if k = strings.ToLower(k); !seen[k] {
				seen[k], targets = true, append(targets, k)
			}
		}
	}
	sort.Strings(targets)
	start := r.Value(winSvc+`\MSiSCSI`, "Start")
	return targets, len(start) >= 4 && binary.LittleEndian.Uint32(start) == 2
}
