package inventory

import "time"

// Versions: the earlier states of its files that a Windows keeps for its users (the
// "Previous Versions" of a file or a folder): how many, and when the oldest was made. They
// are shadow copies, which do not come along with a copy that is read through a shadow
// copy: they stay on the old machine. States 0: it was looked for, and there are none.
type Versions struct {
	States int       `json:"states"`
	Since  time.Time `json:"since"`
}
