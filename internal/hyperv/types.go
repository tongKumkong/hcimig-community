package hyperv

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// What the scripts print. PowerShell versions differ (2012 R2 has PS 4,
// some properties do not exist there) and ConvertTo-Json writes a one-item
// list as an object and an empty one as null, so every field may be missing
// and every list is decoded with list[T].

type list[T any] []T

func (l *list[T]) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "null" || s == "" {
		*l = nil
		return nil
	}
	if strings.HasPrefix(s, "[") {
		var v []T
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		*l = v
		return nil
	}
	var one T
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*l = list[T]{one}
	return nil
}

// num decodes a number that may arrive as a number, a string or null.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		*n = num(f)
		return nil
	}
	*n = 0
	return nil
}

// optNum is a number that may be absent (null): pass-through disk numbers.
type optNum struct {
	Set bool
	V   int64
}

func (o *optNum) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*o = optNum{}
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*o = optNum{}
		return nil
	}
	*o = optNum{Set: true, V: int64(f)}
	return nil
}

// flag decodes a boolean that may arrive as true/false, "True"/"False" or null.
type flag bool

func (f *flag) UnmarshalJSON(b []byte) error {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(string(b)), `"`))
	*f = s == "true" || s == "1"
	return nil
}

type psDrive struct {
	CT       string `json:"ct"` // IDE | SCSI
	CN       num    `json:"cn"`
	CL       num    `json:"cl"`
	Path     string `json:"path"`
	DiskNum  optNum `json:"disknum"`
	Shared   flag   `json:"shared"`
	Exists   *flag  `json:"exists"`
	Size     num    `json:"size"`
	Format   string `json:"format"`
	Type     string `json:"type"`
	Parent   string `json:"parent"`
	LSS      num    `json:"lss"`
	VHDError string `json:"vhd_error"`
	MaxIOPS  num    `json:"iops_max"`
	MinIOPS  num    `json:"iops_min"`
	// Base, BaseID: the file at the root of the disk's chain of
	// differencing files and its disk identifier (VHDX; "" for a VHD or
	// where Get-VHD did not say). The disk's identity (ident).
	Base   string `json:"base"`
	BaseID string `json:"base_id"`
}

// ident is the disk's identity across copies (inventory.Disk.Ident): the
// disk identifier of the chain's base VHDX, which moves with the file
// (storage migration) and is another for another disk; else the base
// file's path. "" when the chain could not be followed: then nothing is
// held to but the slot and the number of disks.
func (d psDrive) ident() string {
	id := strings.Trim(strings.TrimSpace(d.BaseID), "{}")
	if id != "" && strings.Trim(id, "0-") != "" {
		return "disk id " + strings.ToLower(id)
	}
	if d.Base != "" {
		return "file " + strings.ToLower(d.Base)
	}
	return ""
}

func (d psDrive) slot() string {
	return fmt.Sprintf("%s %d:%d", strings.ToUpper(d.CT), int64(d.CN), int64(d.CL))
}

func (d psDrive) passthrough() bool { return d.DiskNum.Set }
func (d psDrive) shared() bool {
	return bool(d.Shared) || strings.HasSuffix(strings.ToLower(d.Path), ".vhds")
}

// away: the disk's file is not there for this host.
func (d psDrive) away() bool { return d.Exists != nil && !bool(*d.Exists) }

// fileAway: the file of a disk of v that is not there for this host; "": none.
func (v *psVMInfo) fileAway() string {
	for _, d := range v.Disks {
		if !d.passthrough() && !d.shared() && d.Path != "" && d.away() {
			return d.Path
		}
	}
	return ""
}

type psCheckpoint struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Type    string        `json:"type"`
	Created string        `json:"created"`
	Drives  list[psDrive] `json:"drives"`
}

type psNIC struct {
	Name     string       `json:"name"`
	MAC      string       `json:"mac"`
	Switch   string       `json:"switch"`
	SwType   string       `json:"switch_type"` // External | Internal | Private
	VLANMode string       `json:"vlan_mode"`
	VLAN     num          `json:"vlan"`
	Native   num          `json:"vlan_native"` // of a trunk
	List     string       `json:"vlan_list"`
	Spoofing string       `json:"spoofing"` // On: other MAC addresses pass
	Legacy   flag         `json:"legacy"`
	Bus      string       `json:"bus"` // its id on the bus of the machine inside ("{...}")
	IPs      list[string] `json:"ips"`
	MaxBits  num          `json:"bps_max"` // in a second
	MinBits  num          `json:"bps_min"`
}

// network: how the card's network is called: the switch, and what the card itself has of it.
func (n psNIC) network() string {
	name := n.Switch
	if name == "" {
		name = "not connected"
	}
	if strings.EqualFold(n.VLANMode, "Access") && n.VLAN > 0 {
		return name + fmt.Sprintf(" (VLAN %d)", int64(n.VLAN))
	} else if strings.EqualFold(n.VLANMode, "Trunk") {
		return name + " (trunk)"
	}
	return name
}

// carries: what its port on the virtual switch hands to the card.
func (n psNIC) carries() *inventory.Carries {
	k := &inventory.Carries{OtherMACs: strings.EqualFold(n.Spoofing, "On"), Inside: strings.EqualFold(n.SwType, "Internal") || strings.EqualFold(n.SwType, "Private")}
	switch strings.ToLower(n.VLANMode) {
	case "untagged":
	case "access":
		k.VLAN = int(n.VLAN)
	case "trunk":
		k.VLAN, k.Tagged = int(n.Native), inventory.SomeVLANs
		if l, ok := inventory.ParseVLANs(n.List); ok {
			k.Tagged = inventory.VLANRanges(l)
		}
	default: // not told, or a private VLAN, which no other platform has under its number
		return nil
	}
	return k
}

type psBoot struct {
	Type string `json:"type"`
	CT   string `json:"ct"`
	CN   num    `json:"cn"`
	CL   num    `json:"cl"`
	Path string `json:"path"`
}

type psFirmware struct {
	SecureBoot string       `json:"secure_boot"`
	Boot       list[psBoot] `json:"boot"`
}

type psVMInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	State         string `json:"state"`
	Generation    num    `json:"generation"`
	CPUs          num    `json:"cpus"`
	CPUMax        num    `json:"cpu_max"`    // percent of its processors; 100: no limit
	CPUMin        num    `json:"cpu_min"`    // percent, kept for it
	CPUWeight     num    `json:"cpu_weight"` // 100 is the usual one
	Memory        num    `json:"memory"`
	DynamicMemory flag   `json:"dynamic_memory"`
	Clustered     flag   `json:"clustered"`
	AutoStart     string `json:"auto_start"` // AutomaticStartAction: Nothing, StartIfRunning, Start
	// ShutdownService: of a VM that runs, how it stands with the integration
	// service that asks its guest to shut down: "off", or Hyper-V's word for its
	// state ("Ok", "NoContact"); "" when the host did not say.
	ShutdownService string `json:"shutdown_service"`
	// ClusterRestarts: its cluster takes a shutdown for a failure and starts
	// it again (the resource's ShutdownAction is 1).
	ClusterRestarts flag          `json:"cluster_restarts"`
	Replication     string        `json:"replication"`
	ReplicaMode     string        `json:"replica_mode"` // as in the list
	CheckpointType  string        `json:"checkpoint_type"`
	SnapshotPath    string        `json:"snapshot_path"`   // the folder for its checkpoints' files
	Assigned        num           `json:"memory_assigned"` // now, with dynamic memory
	Version         string        `json:"version"`         // configuration version ("9.0")
	Path            string        `json:"path"`
	Host            string        `json:"host"`
	HostOS          string        `json:"host_os"`
	Disks           list[psDrive] `json:"disks"`
	FC              flag          `json:"fc"` // it has a virtual Fibre Channel adapter
	NICs            list[psNIC]   `json:"nics"`
	Firmware        *psFirmware   `json:"firmware"`
	// Demand: what the guest asks for now; most: the most the VM was seen
	// with, in MB (memory.go).
	Demand  num `json:"memory_demand"`
	Maximum num `json:"memory_maximum"`
	most    int64
	// TPM: whether the VM has a virtual TPM (Get-VMSecurity), "on" or
	// "off"; "" when the host could not say (a generation 1 VM has none).
	TPM string `json:"tpm"`
	// BIOSGUID: its hardware id as its Windows shows it ("{...}"); "" when the
	// host did not say.
	BIOSGUID string `json:"bios_guid"`
	// HostDevices: what the VM has of its host (attached.go).
	HostDevices list[psHostDevice] `json:"host_devices"`
	Checkpoints list[psCheckpoint] `json:"checkpoints"`
	// Ops: what Hyper-V is doing with the VM right now (busy.go).
	Ops list[string] `json:"ops"`
	// Guests: what its guest says of its system (guest.go); sys: what is
	// known of it, now or from earlier.
	Guests list[psGuest] `json:"guests"`
	sys    guestOS
	// silent: its guest is a Linux in which Hyper-V's daemons do not run
	// (psGuest.silentLinux).
	silent bool
}

type psListVM struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	State       string       `json:"state"`
	Generation  num          `json:"generation"`
	CPUs        num          `json:"cpus"`
	Memory      num          `json:"memory"`
	Disks       num          `json:"disks"`
	DiskBytes   num          `json:"disk_bytes"`
	Checkpoints num          `json:"checkpoints"`
	Clustered   flag         `json:"clustered"`
	Replication string       `json:"replication"`
	ReplicaMode string       `json:"replica_mode"` // None | Primary | Replica | ExtendedReplica | TestReplica
	Notes       list[string] `json:"notes"`
	NICs        list[psNIC]  `json:"nics"` // their ports alone (netsPS)
	// Memory is the startup memory; these three say what a VM with dynamic
	// memory makes of it (memory.go).
	DynamicMemory flag `json:"dynamic_memory"`
	Assigned      num  `json:"memory_assigned"`
	Demand        num  `json:"memory_demand"`
	Maximum       num  `json:"memory_maximum"`
}

type psList struct {
	Host   string         `json:"host"`
	OS     string         `json:"os"`
	VMs    list[psListVM] `json:"vms"`
	Guests list[psGuest]  `json:"guests"`
}

type psOwner struct {
	Owner string `json:"owner"`
}

type psCheckpointResult struct {
	CheckpointID   string `json:"checkpoint_id"`
	CheckpointType string `json:"checkpoint_type"`
	// Consistency of a recovery checkpoint: "application" (taken with the
	// guest's help) or "crash" (Hyper-V refused that, Refused says why).
	Consistency string `json:"consistency"`
	// GuestBackupType: "copy" when the guest's backup service was asked
	// for a copy-type backup; empty when the host has no such setting or
	// refused it (CopyRefused says why).
	GuestBackupType string             `json:"guest_backup"`
	CopyRefused     string             `json:"copy_refused"`
	Refused         string             `json:"refused"`
	Warnings        list[string]       `json:"warnings"`
	Found           list[psCheckpoint] `json:"found"`
	Drives          list[psDrive]      `json:"drives"`
	// Unsure: the new checkpoints when Hyper-V did not say which of several
	// is the one asked for. None of them was touched.
	Unsure list[string] `json:"unsure"`
}

type psRemoveResult struct {
	Removed flag `json:"removed"`
	Missing flag `json:"missing"`
}

type psStatus struct {
	State  string `json:"state"`
	Status string `json:"status"`
	// Ops: what Hyper-V is doing with the VM right now (busy.go).
	Ops         list[string]       `json:"ops"`
	Drives      list[psDrive]      `json:"drives"`
	Checkpoints list[psCheckpoint] `json:"checkpoints"`
}

// decode reads the JSON a script printed. Anything before the first { (a
// stray warning line) is skipped.
func decode(op string, out []byte, v interface{}) error {
	s := strings.TrimSpace(string(out))
	if i := strings.IndexByte(s, '{'); i > 0 {
		s = s[i:]
	}
	if s == "" {
		return fmt.Errorf("hyperv: %s: PowerShell printed nothing", op)
	}
	if err := json.Unmarshal([]byte(s), v); err != nil {
		return fmt.Errorf("hyperv: %s: unexpected answer from PowerShell (%v)", op, err)
	}
	return nil
}
