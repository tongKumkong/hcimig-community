package hyperv

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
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
}

func (d psDrive) slot() string {
	return fmt.Sprintf("%s %d:%d", strings.ToUpper(d.CT), int64(d.CN), int64(d.CL))
}

func (d psDrive) passthrough() bool { return d.DiskNum.Set }
func (d psDrive) shared() bool {
	return bool(d.Shared) || strings.HasSuffix(strings.ToLower(d.Path), ".vhds")
}

type psCheckpoint struct {
	ID      string        `json:"id"`
	Name    string        `json:"name"`
	Type    string        `json:"type"`
	Created string        `json:"created"`
	Drives  list[psDrive] `json:"drives"`
}

type psNIC struct {
	Name     string `json:"name"`
	MAC      string `json:"mac"`
	Switch   string `json:"switch"`
	VLANMode string `json:"vlan_mode"`
	VLAN     num    `json:"vlan"`
	Legacy   flag   `json:"legacy"`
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
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	State          string             `json:"state"`
	Generation     num                `json:"generation"`
	CPUs           num                `json:"cpus"`
	Memory         num                `json:"memory"`
	DynamicMemory  flag               `json:"dynamic_memory"`
	Clustered      flag               `json:"clustered"`
	Replication    string             `json:"replication"`
	CheckpointType string             `json:"checkpoint_type"`
	Version        string             `json:"version"` // configuration version ("9.0")
	Path           string             `json:"path"`
	Host           string             `json:"host"`
	HostOS         string             `json:"host_os"`
	Disks          list[psDrive]      `json:"disks"`
	NICs           list[psNIC]        `json:"nics"`
	Firmware       *psFirmware        `json:"firmware"`
	Checkpoints    list[psCheckpoint] `json:"checkpoints"`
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
	Notes       list[string] `json:"notes"`
}

type psList struct {
	Host string         `json:"host"`
	OS   string         `json:"os"`
	VMs  list[psListVM] `json:"vms"`
}

type psCheckpointResult struct {
	CheckpointID   string `json:"checkpoint_id"`
	CheckpointType string `json:"checkpoint_type"`
	// Consistency of a recovery checkpoint: "application" (taken with the
	// guest's help) or "crash" (Hyper-V refused that, Refused says why).
	Consistency string             `json:"consistency"`
	Refused     string             `json:"refused"`
	Warnings    list[string]       `json:"warnings"`
	Found       list[psCheckpoint] `json:"found"`
	Drives      list[psDrive]      `json:"drives"`
}

type psRemoveResult struct {
	Removed flag `json:"removed"`
	Missing flag `json:"missing"`
}

type psStatus struct {
	State       string             `json:"state"`
	Status      string             `json:"status"`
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
