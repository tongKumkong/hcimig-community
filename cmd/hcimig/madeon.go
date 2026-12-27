package main

import "hcimig/internal/source"

// Which machine something in hcimig's state folder was made on. That folder is
// on the disks a copy reads, so the new VM and a test VM start with it: with the
// source's node file, and with the record of the services stopped for the final
// copy, which is read before that copy ends.

// madeOn is what tells a machine from another one with a copy of its disks.
type madeOn struct {
	UUID string   `json:"uuid,omitempty"` // the hardware's
	MACs []string `json:"macs,omitempty"`
}

// machineHere is this machine (replaced in tests).
var machineHere = func() *madeOn {
	uuid, macs := source.ThisMachine()
	return &madeOn{uuid, macs}
}

// boardUUID is this machine's hardware UUID ("": none that tells machines apart): what
// one that runs from memory still has after a restart (RegisterReq.Board).
func boardUUID() string { return machineHere().UUID }

// elsewhere: it was surely made on another machine. The hardware UUID is not
// this one's (or there is none to compare), and none of its network cards is
// here. A repair changes one of the two; a new VM that was given the source's
// network addresses or its hardware id has these in common, and is not told from it
// here: its manager tells them apart. nil: it
// does not say, an older version of hcimig made it.
func (m *madeOn) elsewhere() bool {
	if m == nil {
		return false
	}
	here := machineHere()
	if m.UUID != "" && m.UUID == here.UUID || len(m.MACs) == 0 || len(here.MACs) == 0 {
		return false
	}
	for _, c := range m.MACs {
		if hasName(here.MACs, c) {
			return false
		}
	}
	return true
}
