package dest

import (
	"fmt"
	"strings"
)

// The processors of a new VM.
//
// A VM with more cores than one processor of the node has must be shown as
// several processors: its system then keeps a program's memory near the cores
// that work with it. The platform's own form fills this in by itself, a VM
// made by its API gets what it is asked for.

// NodeCPU is the processors of a node, of a pool or cluster the least of its
// healthy nodes: how many there are, and the cores of each. 0: not known.
type NodeCPU struct {
	Sockets int `json:"node_sockets,omitempty"`
	Cores   int `json:"node_cores,omitempty"`
}

// Least takes in another node: a VM must fit on each of them.
func (n NodeCPU) Least(o NodeCPU) NodeCPU {
	if n == (NodeCPU{}) {
		return o
	}
	if o.Sockets < n.Sockets {
		n.Sockets = o.Sockets
	}
	if o.Cores < n.Cores {
		n.Cores = o.Cores
	}
	return n
}

// SocketsFor is the number of processors for a VM with this many cores: the
// smallest with which the cores of each fit into one of the node's, and the
// largest for a VM that is larger than the node. Never more than the node has or
// than the system can use, and only one that leaves each 1 core or an even number:
// HCI and SCP take no other (EvenCores says it of the whole VM; SCP refused two
// processors with 3 cores each, the lab, 2026-12-27). 1 when there is none, or when
// the node is not known.
func (n NodeCPU) SocketsFor(cores int, os string) int {
	most := 1
	if n.Cores < 1 || cores <= n.Cores {
		return most
	}
	for s := 2; s <= n.Sockets && s <= systemSockets(os); s++ {
		if each := cores / s; cores%s != 0 || EvenCores(each) != each {
			continue
		}
		if most = s; cores/s <= n.Cores {
			break
		}
	}
	return most
}

// systemSockets: with how many processors an edition of Windows works. The
// others stay unused, with all their cores.
func systemSockets(os string) int {
	o := strings.ToLower(os)
	has := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(o, w) {
				return true
			}
		}
		return false
	}
	switch {
	case !has("windows"):
	case has("home", "foundation"):
		return 1
	case !has("server") || has("essentials"):
		return 2
	}
	return 1 << 10
}

// CoresText says how a VM's cores are laid out ("12 cores, as 2 processors
// with 6 each").
func CoresText(cores, sockets int) string {
	if sockets < 2 {
		return fmt.Sprintf("%d cores", cores)
	}
	return fmt.Sprintf("%d cores, as %d processors with %d each", cores, sockets, cores/sockets)
}

// EvenCores is the number of cores Sangfor HCI and SCP take for a system that has
// n: 1 or an even number, so an odd one gets one more. They refuse the others, a
// VM to be made as well as one that is switched off ("The number of CPU cores can
// be set only to 1 or an even number"), and each such order runs for 42 s before it
// says so (the lab, HCI 6.12 and its SCP, 2026-12-27).
func EvenCores(n int) int {
	if n > 1 && n%2 != 0 {
		return n + 1
	}
	return n
}

// WithEvenCores is s with a number of cores that HCI and SCP take; s itself when it
// has one.
func WithEvenCores(s *VMSpec) *VMSpec {
	if s == nil || EvenCores(s.CPUs) == s.CPUs {
		return s
	}
	c := *s
	c.CPUs = EvenCores(s.CPUs)
	return &c
}

// copyWith: the cores a new VM copies with, when there is room for them.
// Unpacking, hashing and writing a disk keep more than one core busy: with
// one the copy ends below the speed of a 1 Gbit link.
const copyWith = 4

// MoreCopyCores is the number of cores for the time of the copy on a platform
// that has them to spare and takes them back in the edit of the switch: up to
// four, but never more cards times cores than gigabytes of memory, a size the
// vendor warns of, and never an odd number (EvenCores). Never less than CopyCores.
func MoreCopyCores(s *VMSpec) int {
	n, want, cards := CopyCores(s), copyWith, len(s.NICs)
	if cards == 0 {
		cards = 1
	}
	if gb := int(s.MemoryMB >> 10); gb/cards < want {
		want = gb / cards
	}
	if want > 1 {
		want -= want % 2
	}
	if want > n {
		return want
	}
	return n
}

// OtherCores: the VM was made with another number of cores than its system
// gets (CopyCores, MoreCopyCores): they are set at the switch to its disk.
func OtherCores(vm *VM, s *VMSpec) bool {
	if vm != nil && vm.Cores > 0 {
		return vm.AllCores() != s.CPUs
	}
	return CopyCores(s) != s.CPUs
}

// AllCores: the cores hcimig gave the VM, over all its processors.
func (vm *VM) AllCores() int {
	if vm.Sockets > 1 {
		return vm.Cores * vm.Sockets
	}
	return vm.Cores
}

// GaveCores: cores and sockets, as the platform shows them, are what hcimig
// gave the VM. Otherwise a person changed them there, and they stay.
func (vm *VM) GaveCores(cores, sockets int) bool {
	if vm.Cores == 0 { // made before this was kept
		return cores == MinCopyCoresUEFI && sockets <= 1
	}
	return cores*sockets == vm.AllCores()
}
