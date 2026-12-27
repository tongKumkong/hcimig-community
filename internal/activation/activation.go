// Package activation asks a running Windows whether it is activated. Nothing is activated
// or changed, and no key is read.
package activation

import (
	"fmt"

	"hcimig/internal/inventory"
)

// licence is SL_LICENSING_STATUS: how Windows has the licence of one of its editions.
type licence struct {
	edition [16]byte
	state   uint32
	grace   uint32 // minutes that are left
	days    uint32
	reason  uint32
	ends    uint64
}

// licence.state. An edition without a key is 0.
const (
	licensed = 1
	inGrace  = 2 // it still gives some days
	reminds  = 3 // it runs, and says that it has to be activated
)

// judge: Windows lists every edition that it could be, of which it is one.
func judge(all []licence, key string) inventory.Activation {
	a := inventory.Activation{State: inventory.NotActivated, Key: key}
	for _, l := range all {
		switch l.state {
		case licensed:
			return inventory.Activation{State: inventory.Activated, Key: key}
		case inGrace, reminds:
			a.Why = fmt.Sprintf("0x%08X", l.reason)
		}
	}
	return a
}
