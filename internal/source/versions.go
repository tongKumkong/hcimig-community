package source

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// keptShadow is a shadow copy that Windows holds, whoever made it.
type keptShadow struct {
	volume string // \\?\Volume{...}\
	attr   int32  // of VSS_VOLUME_SNAPSHOT_ATTRIBUTES
	at     time.Time
}

const (
	vssClientAccessible = 0x04
	vssNoWriters        = 0x10
)

// versionsOf counts those that were made for the users: open to other computers, and made
// without the applications' writers, as "Shadow Copies of Shared Folders" and "vssadmin
// create shadow" make them. System Restore's are made with the writers, and a backup
// program's are not open to other computers. read: the volumes that count. Those of several
// volumes are mostly made together: the volume with the most says how many states there are.
func versionsOf(kept []keptShadow, read func(volume string) bool) (v inventory.Versions) {
	of := map[string]int{}
	for _, k := range kept {
		if k.attr&vssClientAccessible == 0 || k.attr&vssNoWriters == 0 || !read(k.volume) {
			continue
		}
		name := strings.ToLower(k.volume)
		of[name]++
		if of[name] > v.States {
			v.States = of[name]
		}
		if v.Since.IsZero() || k.at.Before(v.Since) {
			v.Since = k.at
		}
	}
	return v
}

// versions: what this Windows keeps so on the volumes of the set; nil: it was not asked,
// or did not say. stores: how many stores of shadow copies lie on them, with the one of
// each shadow copy of the set itself. Without another one Windows is not asked.
func (s *shadowSet) versions(stores int) (*inventory.Versions, error) {
	if s == nil || s.session == nil || len(s.by) == 0 {
		return nil, nil
	}
	if stores <= len(s.by) {
		return &inventory.Versions{}, nil
	}
	kept, err := s.session.Kept()
	if err != nil {
		return nil, err
	}
	v := versionsOf(kept, func(name string) bool { _, in := s.of(name); return in })
	return &v, nil
}

// versionsLine is that for the pass's record ("" when there are none).
func versionsLine(v *inventory.Versions) string {
	if v == nil || v.States == 0 {
		return ""
	}
	n := "one earlier state"
	if v.States > 1 {
		n = fmt.Sprintf("%d earlier states", v.States)
	}
	return "Windows keeps " + n + " of its files for its users (Previous Versions), back to " + v.Since.UTC().Format("2006-01-02 15:04 MST") + ": they stay on this machine"
}
