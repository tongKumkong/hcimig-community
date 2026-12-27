package platform

import "regexp"

// NoVM is the error of a question for a VM that its platform itself says it does
// not have: deleted, or moved to another host. A platform that gives no answer, or
// no such one, is another error: that one may be over in a moment.
type NoVM string

func (e NoVM) Error() string { return string(e) }

var uuidRE = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsUUID reports whether s looks like the id that Nutanix, SCP and Hyper-V give a VM.
// No VM is looked for by its name with such a word.
func IsUUID(s string) bool { return uuidRE.MatchString(s) }
