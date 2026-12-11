package vmware

// What people wrote about a VM on the source platform: its notes
// (annotation), its custom attributes and its tags. The VM listing reads
// them so that they can go with the machine: into the hand-off record of
// the migration, into mapping rules ("tag tier=db goes to that datastore")
// and, where the destination can hold them, onto the new VM. All of it is
// read-only, and none of it is needed for a migration: whatever cannot be
// read stays empty and is said once, never a failure of the listing.
//
// Notes and custom attributes come with the properties the listing asks
// for anyway (config.annotation, customValue) and one more read of the
// attribute names. Tags are not in that interface at all: they are read
// through vCenter's own REST interface with a session of its own, with one
// question for up to tagBatch VMs and one per tag and category that is in
// use (tags.go). A standalone ESXi host has no tags.

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"
)

// NotesMax: how much of a VM's notes is kept (in characters). Longer notes
// are cut there and end with "…".
const NotesMax = 2000

// attrMax: how many custom attributes of one VM are kept, and how long a
// name or value may be.
const (
	attrMax    = 64
	attrLenMax = 300
)

// Tag is one vSphere tag on a VM, with the category it belongs to.
type Tag struct {
	Category string
	Name     string
}

// String is the tag as hcimig writes it everywhere: "category=name".
func (t Tag) String() string {
	if t.Category == "" {
		return t.Name
	}
	return t.Category + "=" + t.Name
}

// clipText keeps at most n characters of s.
func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// fieldNames reads the names of the custom attributes (key -> name). Empty
// when the server has none or does not let this account read them.
func (c *Client) fieldNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if c.sc.CustomFields.Value == "" {
		return out
	}
	p, err := c.props(ctx, c.sc.CustomFields, "field")
	if err != nil {
		c.logf("vmware: reading the names of the custom attributes: %v (left out)", err)
		return out
	}
	if f := p["field"]; f != nil {
		for _, d := range f.Kids {
			if k, n := d.str("key"), d.str("name"); k != "" && n != "" {
				out[k] = n
			}
		}
	}
	return out
}

// customValues turns a VM's customValue property into name -> value. An
// attribute whose name is not known (it was removed meanwhile) and one with
// an empty value are left out.
func customValues(v *node, names map[string]string) map[string]string {
	if v == nil || len(names) == 0 {
		return nil
	}
	var out map[string]string
	for _, cv := range v.Kids {
		name, val := names[cv.str("key")], cv.str("value")
		if name == "" || val == "" {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		if len(out) >= attrMax {
			break
		}
		out[clipText(name, attrLenMax)] = clipText(val, attrLenMax)
	}
	return out
}

// TagStrings is the tags as "category=name", sorted.
func TagStrings(tags []Tag) []string {
	if len(tags) == 0 {
		return nil
	}
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		out = append(out, t.String())
	}
	sort.Strings(out)
	return out
}

// TagsNote says how the last listing's reading of the tags went: "" (not
// asked: a standalone host has none), "read: …" or "not read: …". One line
// for the record of the listing.
func (c *Client) TagsNote() string {
	c.cmu.RLock()
	defer c.cmu.RUnlock()
	return c.tagsNote
}

func (c *Client) setTagsNote(s string) {
	c.cmu.Lock()
	c.tagsNote = s
	c.cmu.Unlock()
}
