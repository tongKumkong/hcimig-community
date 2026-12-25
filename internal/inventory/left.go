package inventory

import "strings"

// Left is one thing of hcimig's that a copy could not take off its source VM
// again, as the platform names it: enough for a person to find it, and for a
// reader to take exactly that away later.
type Left struct {
	// Kind: "snapshot", "checkpoint", "disks" (VMware: the snapshot is gone,
	// but the VM still runs on files that were not merged), and Nutanix's
	// "image", "volume group", "pd snapshot".
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	ID   string `json:"id,omitempty"`
	In   string `json:"in,omitempty"` // a "pd snapshot": its protection domain
}

func (l Left) String() string {
	switch {
	case l.Kind == "disks":
		return "disk files that were not merged"
	case l.Name != "":
		return l.Kind + " " + l.Name
	}
	return l.Kind + " " + l.ID
}

// LeftNames: them in one line.
func LeftNames(left []Left) string {
	s := make([]string, len(left))
	for i, l := range left {
		s[i] = l.String()
	}
	return strings.Join(s, ", ")
}

// LeftError: a session ended and something of hcimig's stays on the VM.
type LeftError struct {
	Left []Left
	Err  error
}

func (e *LeftError) Error() string { return e.Err.Error() }
func (e *LeftError) Unwrap() error { return e.Err }

// TidyEach takes away, one after the other, what is left: drop says for one
// thing whether that worked (nil also when it is gone already). It returns
// what stays, with the last reason.
func TidyEach(left []Left, drop func(Left) error) (stay []Left, err error) {
	for _, l := range left {
		if e := drop(l); e != nil {
			stay, err = append(stay, l), e
		}
	}
	return stay, err
}
