package nutanix

import (
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// schedID starts Left.ID of a domain's snapshot whose own id was never
// learned: the id of the schedule it was asked with follows.
const schedID = "schedule:"

// left: o as a person finds it in Prism, and as RemoveLeft deletes it.
func (o *object) left() inventory.Left {
	l := inventory.Left{Kind: o.kind, Name: o.name, ID: o.uuid, In: o.pd}
	if l.ID == "" && o.sched != "" {
		l.ID = schedID + o.sched
	}
	return l
}

// RemoveLeft tries once more to delete what an earlier session of this VM
// could not: snapshots, images and volume groups of hcimig, each by the uuid
// it was made with. What is not there any more is done. It returns what
// stays.
func (c *Client) RemoveLeft(left []inventory.Left, logf func(string, ...interface{})) ([]inventory.Left, error) {
	return inventory.TidyEach(left, func(l inventory.Left) error {
		o := &object{kind: l.Kind, name: l.Name, uuid: l.ID, pd: l.In, sent: true}
		if s := strings.TrimPrefix(l.ID, schedID); s != l.ID {
			o.uuid, o.sched = "", s
		}
		return c.removeObject(o, 30*time.Minute, logf)
	})
}
