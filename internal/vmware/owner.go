package vmware

import (
	"fmt"
	"regexp"
	"strings"
)

// Snapshots carry the id of the manager whose reader took them:
//
//	hcimig-m<manager id>-<UTC time>
//
// A reader removes only leftovers of its own manager (and of managers it
// was told to take over from). A snapshot with another manager's id means
// that manager is copying the VM now (or crashed while it did): the pass
// stops and nothing is removed.
//
// Names without an id (hcimig-<UTC time>, hcimig-tracking-..., written
// before managers had ids, and the connection check's hcimig-check-...)
// are still treated as leftovers that any reader removes, so an upgrade
// does not leave them behind.

var ownerRe = regexp.MustCompile(`^hcimig-m([0-9a-f]{8})-`)

// SnapshotOwner is the manager id in a snapshot name ("" for a name
// without one).
func SnapshotOwner(name string) string {
	if m := ownerRe.FindStringSubmatch(name); m != nil {
		return m[1]
	}
	return ""
}

// ValidOwner says whether id can be a manager id (8 lowercase hex).
func ValidOwner(id string) bool { return len(id) == 8 && strings.Trim(id, "0123456789abcdef") == "" }

// OtherManagerError: the VM has a snapshot of another manager.
type OtherManagerError struct {
	VM, Snapshot, Owner, OwnerName string
}

func (e *OtherManagerError) Error() string {
	who := "manager " + e.Owner
	if e.OwnerName != "" {
		who = fmt.Sprintf("manager %q (%s)", e.OwnerName, e.Owner)
	}
	return fmt.Sprintf("%s is copying this VM: VM %q has its snapshot %q. Nothing was removed. If that manager is gone for good, take this machine over from it (Take over, or: hcimig ctl takeover <job> %s)",
		who, e.VM, e.Snapshot, e.Owner)
}

// ownerTag is put in the snapshot description so another manager can name
// this one.
func ownerTag(id, name string) string {
	return fmt.Sprintf(" [hcimig manager %s %q]", id, name)
}

var ownerTagRe = regexp.MustCompile(`\[hcimig manager [0-9a-f]{8} "((?:[^"\\]|\\.)*)"\]`)

func ownerNameIn(desc string) string {
	if m := ownerTagRe.FindStringSubmatch(desc); m != nil {
		return strings.ReplaceAll(m[1], `\"`, `"`)
	}
	return ""
}
