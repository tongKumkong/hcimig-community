package manager

import (
	"reflect"

	"hcimig/internal/dest"
)

// ownCopy is for a platform call that writes into the record of the VM it is given (BootDisk,
// Reimage: the hardware id it got, notes on its disks and cards). It runs without the manager's
// lock, while the records are saved and shown: a string that is read in the middle of its change
// ends the program. The call gets a copy, and said takes over what it changed there, also when it
// failed. m.mu held for both.
func ownCopy(vm *dest.VM) (own *dest.VM, said func()) {
	was := *vm
	was.MACs, was.DiskSerials = append([]string(nil), vm.MACs...), append([]string(nil), vm.DiskSerials...)
	now := was
	now.MACs, now.DiskSerials = append([]string(nil), was.MACs...), append([]string(nil), was.DiskSerials...)
	return &now, func() {
		a, b, to := reflect.ValueOf(was), reflect.ValueOf(now), reflect.ValueOf(vm).Elem()
		for i := 0; i < a.NumField(); i++ {
			if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
				to.Field(i).Set(b.Field(i))
			}
		}
	}
}
