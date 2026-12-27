package manager

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
)

// programsMost: how many programs without advice are named.
const programsMost = 8

// programsLine names the programs that serve other machines from this one and
// that hcimig says nothing about ("" when there are none). Its list of names
// (inventory/roles.go) is never complete, and silence would read as "nothing
// to do".
func programsLine(mach *inventory.Machine) string {
	var l []string
	more := 0
	for _, p := range inventory.Programs(mach.Listens) {
		switch {
		case inventory.OwnProgram(p.By, mach.Roles):
		case len(l) == programsMost:
			more++
		case p.Unit != "" && !strings.HasPrefix(p.Unit, "session-"):
			l = append(l, p.Unit+" ("+p.Named()+")")
		default:
			l = append(l, p.Named())
		}
	}
	if len(l) == 0 {
		return ""
	}
	if more > 0 {
		l = append(l, fmt.Sprintf("%d more", more))
	}
	return "hcimig has no advice of its own for these programs, which other machines use: " + strings.Join(l, "; ") +
		". After the cutover it checks that their ports answer again. Ask their owners before it whether a licence is bound to this machine's hardware, or to its IP address if the new VM gets another one"
}
