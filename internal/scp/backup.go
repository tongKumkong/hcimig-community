package scp

// Reading a VM's disks from outside while it runs: the calls SCP offers to
// backup software (SCP and HCI 6.11.3 and newer). The order of a pass:
//
//	Tracking / EnableTracking   the platform records which areas are written
//	CreateSnapshot              the state this pass reads
//	LockForBackup               the VM is marked "backing up" (and unlocked after)
//	Snapshot                    its configuration, disks and checkpoint
//	ChangedAreas                what holds data, or what was written since a checkpoint
//	OpenDisk                    a network port (NBD) that serves one disk of the snapshot
//	CloseDisk, UnlockBackup, DeleteSnapshot
//
// Seen on SCP 6.12.0 (2026-12-03, a running Linux VM): enabling tracking
// took 4 s and needed no restart; a snapshot 15 s; the list of areas one
// call of 1 s for a 20 GB disk; a second pass 90 s later named 512 KiB in
// 64 KiB areas. A checkpoint from before tracking was switched off and on
// again is refused ("The checkpoint_id value is invalid").

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// BackupSupport is what SCP says about reading a VM this way.
type BackupSupport struct {
	Transports []string // "nbd", "nbd_ssl"
	Versions   []string // kit versions the platform speaks, e.g. "6.10.0", "6.12.0"
}

// Encrypted reports whether the disk port can be opened with TLS.
func (b BackupSupport) Encrypted() bool {
	for _, t := range b.Transports {
		if t == "nbd_ssl" {
			return true
		}
	}
	return false
}

// Plain reports whether the disk port can be opened without TLS.
func (b BackupSupport) Plain() bool {
	for _, t := range b.Transports {
		if t == "nbd" {
			return true
		}
	}
	return false
}

// BackupSupport asks, read-only, whether and how a VM can be read
// (GET /janus/20180725/backup-resources/supports?server_id=). A platform
// that does not have these calls answers 404.
func (c *Client) BackupSupport(ctx context.Context, serverID string) (BackupSupport, error) {
	var r struct {
		Transports []string `json:"transport_modes"`
		Versions   []string `json:"versions"`
	}
	err := c.call(ctx, http.MethodGet, "/janus/20180725/backup-resources/supports", url.Values{"server_id": {serverID}}, nil, &r)
	return BackupSupport{Transports: r.Transports, Versions: r.Versions}, err
}

// Tracking is the state of changed-block tracking of a VM.
type Tracking struct {
	Enabled bool            // every disk is tracked
	Disks   map[string]bool // per disk id ("ide0", "scsi1")
}

// Tracking reads it (GET /janus/20180725/servers/{id}/cbt/status).
func (c *Client) Tracking(ctx context.Context, serverID string) (Tracking, error) {
	var r struct {
		Enabled bool `json:"is_enabled"`
		Disks   []struct {
			ID      str  `json:"id"`
			Enabled bool `json:"is_enabled"`
		} `json:"disks"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/cbt/status", nil, nil, &r); err != nil {
		return Tracking{}, err
	}
	t := Tracking{Enabled: r.Enabled, Disks: map[string]bool{}}
	for _, d := range r.Disks {
		t.Disks[string(d.ID)] = d.Enabled
	}
	return t, nil
}

// EnableTracking switches changed-block tracking on for every disk of the
// VM (PUT .../cbt/status) and waits for SCP's task. It works on a running
// VM. It is never used to reset or switch off: tracking that something
// else relies on must not lose its history.
func (c *Client) EnableTracking(ctx context.Context, serverID string) error {
	_, err := c.run(ctx, http.MethodPut, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/cbt/status", map[string]string{"action": "enable"})
	return err
}

// SnapshotInfo is one snapshot of a VM with the configuration it holds.
type SnapshotInfo struct {
	ID         string
	Name       string
	Checkpoint string // names this state for a later ChangedAreas; "" when the VM is not tracked
	Protected  bool
	Machine    SnapMachine
}

// SnapMachine is the part of a snapshot's VM configuration that a copy of
// the VM needs.
type SnapMachine struct {
	Name       string
	Cores      int // per socket
	Sockets    int
	MemoryMB   int64
	UEFI       bool
	OSKernel   string // "linux", "windows", ...
	OSName     string // distribution or edition as the platform names it
	HCIVersion string
	Disks      []SnapDisk
	Cards      []SnapCard
}

// SnapDisk is a virtual disk in a snapshot.
type SnapDisk struct {
	ID      string // device id: "ide0", "scsi0", "virtio1"
	Bytes   int64
	Adapter string // "IDE", "VIRTIO", "SCSI"
	Kind    string // "VIRTUAL_DISK", ...
}

// SnapCard is a network card in a snapshot.
type SnapCard struct {
	MAC       string
	Model     string
	Connected bool
}

type snapRow struct {
	ID         str  `json:"id"`
	Name       str  `json:"name"`
	Checkpoint num  `json:"checkpoint_id"`
	Protected  bool `json:"is_protected"`
	VM         struct {
		Name   str `json:"name"`
		Compat struct {
			HCI str `json:"src_hci_version"`
		} `json:"compatibility_version"`
		OS struct {
			Kernel str `json:"kernel_name"`
			Distro str `json:"distribution_name"`
		} `json:"os_option"`
		HW struct {
			CPU struct {
				Cores   num `json:"cores"`
				Sockets num `json:"sockets"`
			} `json:"cpu"`
			Memory struct {
				GB num `json:"size_gb"`
			} `json:"memory"`
			BIOS struct {
				Type str `json:"bios_type"`
				Path str `json:"path"`
			} `json:"bios"`
			Disks []struct {
				ID      str `json:"device_id"`
				GB      num `json:"size_gb"`
				Adapter str `json:"adapter_type"`
				Kind    str `json:"disk_type"`
			} `json:"disks"`
			Cards []struct {
				MAC       str  `json:"mac_address"`
				Model     str  `json:"type"`
				Connected bool `json:"connected"`
			} `json:"network_adapters"`
		} `json:"hardware_option"`
	} `json:"vmconf"`
}

func (r snapRow) info() SnapshotInfo {
	s := SnapshotInfo{ID: string(r.ID), Name: string(r.Name), Protected: r.Protected}
	if r.Checkpoint > 0 {
		s.Checkpoint = strconv.FormatInt(r.Checkpoint.Int64(), 10)
	}
	hw := r.VM.HW
	m := SnapMachine{Name: string(r.VM.Name), Cores: hw.CPU.Cores.Int(), Sockets: hw.CPU.Sockets.Int(),
		MemoryMB: int64(float64(hw.Memory.GB) * 1024), OSKernel: string(r.VM.OS.Kernel), OSName: string(r.VM.OS.Distro),
		HCIVersion: string(r.VM.Compat.HCI),
		UEFI:       strings.Contains(strings.ToUpper(string(hw.BIOS.Path)), "UEFI") || strings.Contains(strings.ToUpper(string(hw.BIOS.Type)), "UEFI")}
	for _, d := range hw.Disks {
		m.Disks = append(m.Disks, SnapDisk{ID: string(d.ID), Bytes: int64(float64(d.GB) * (1 << 30)), Adapter: string(d.Adapter), Kind: string(d.Kind)})
	}
	for _, n := range hw.Cards {
		m.Cards = append(m.Cards, SnapCard{MAC: string(n.MAC), Model: string(n.Model), Connected: n.Connected})
	}
	s.Machine = m
	return s
}

// CreateSnapshot takes a snapshot of the VM as it is now (running or not)
// and returns its id when SCP's task has finished
// (POST /janus/20210725/servers/{id}/snapshots).
func (c *Client) CreateSnapshot(ctx context.Context, serverID, name string) (string, error) {
	var r struct {
		TaskID str `json:"task_id"`
		ID     str `json:"resource_id"`
		UUID   str `json:"uuid"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20210725/servers/"+url.PathEscape(serverID)+"/snapshots", nil, map[string]string{"name": name}, &r); err != nil {
		return "", err
	}
	id := string(r.ID)
	if id == "" {
		id = string(r.UUID)
	}
	if r.TaskID != "" {
		if _, err := c.Wait(ctx, string(r.TaskID)); err != nil {
			// The snapshot may exist all the same: the id goes back so
			// that the caller can remove it.
			return id, err
		}
	}
	if id == "" {
		return "", errors.New("SCP took the snapshot and did not say its id")
	}
	return id, nil
}

// Snapshot reads one snapshot (GET /janus/20180725/servers/{id}/snapshots/{snap}).
func (c *Client) Snapshot(ctx context.Context, serverID, snapID string) (SnapshotInfo, error) {
	var r snapRow
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/snapshots/"+url.PathEscape(snapID), nil, nil, &r); err != nil {
		return SnapshotInfo{}, err
	}
	if r.ID == "" {
		r.ID = str(snapID)
	}
	return r.info(), nil
}

// Snapshots lists the snapshots of a VM, id and name only
// (GET /janus/20210725/servers/{id}/snapshots).
func (c *Client) Snapshots(ctx context.Context, serverID string) ([]SnapshotInfo, error) {
	var r struct {
		Data []struct {
			ID   str `json:"id"`
			Name str `json:"name"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20210725/servers/"+url.PathEscape(serverID)+"/snapshots", nil, nil, &r); err != nil {
		return nil, err
	}
	var out []SnapshotInfo
	for _, s := range r.Data {
		out = append(out, SnapshotInfo{ID: string(s.ID), Name: string(s.Name)})
	}
	return out, nil
}

// DeleteSnapshot removes a snapshot and waits for SCP's task. SCP refuses
// while the VM is locked for backup: unlock first.
func (c *Client) DeleteSnapshot(ctx context.Context, serverID, snapID string) error {
	_, err := c.run(ctx, http.MethodDelete, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/snapshots/"+url.PathEscape(snapID), nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// Area is a byte range of a disk.
type Area struct {
	Start, Length int64
}

// maxAreaCalls stops a list of areas that never ends.
const maxAreaCalls = 100000

// ChangedAreas returns the areas of a disk, in the state of snapshot
// snapID, that were written since checkpoint (a SnapshotInfo.Checkpoint of
// an earlier snapshot); checkpoint "" or "0" asks for every area that holds
// data. The areas are sorted and do not overlap
// (GET /janus/20180725/servers/{id}/cbt/changed-areas).
//
// SCP refuses a checkpoint it no longer knows (tracking was switched off
// and on again, or reset): that error means "not known", never "nothing
// changed".
func (c *Client) ChangedAreas(ctx context.Context, serverID, diskID, snapID, checkpoint string, diskBytes int64) ([]Area, error) {
	if checkpoint == "" {
		checkpoint = "0"
	}
	var out []Area
	var off int64
	for n := 0; ; n++ {
		if n >= maxAreaCalls {
			return nil, fmt.Errorf("SCP's list of written areas of disk %s did not end after %d calls", diskID, n)
		}
		var r struct {
			Length num `json:"length"`
			Areas  []struct {
				Start  num `json:"start"`
				Length num `json:"length"`
			} `json:"changed_area"`
		}
		q := url.Values{"disk_id": {diskID}, "snapshot_id": {snapID}, "checkpoint_id": {checkpoint}, "start_offset": {strconv.FormatInt(off, 10)}}
		if err := c.call(ctx, http.MethodGet, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/cbt/changed-areas", q, nil, &r); err != nil {
			return nil, err
		}
		for _, a := range r.Areas {
			s, l := a.Start.Int64(), a.Length.Int64()
			if l <= 0 {
				continue
			}
			if s < 0 || (diskBytes > 0 && s+l > diskBytes) {
				return nil, fmt.Errorf("SCP named an area outside disk %s (%d+%d of %d bytes)", diskID, s, l, diskBytes)
			}
			// Overlapping or touching the one before (an area that crosses
			// two answers comes in two pieces): one area.
			if k := len(out) - 1; k >= 0 && s <= out[k].Start+out[k].Length {
				if s < out[k].Start {
					return nil, fmt.Errorf("SCP's list of written areas of disk %s is not in order", diskID)
				}
				if end := s + l; end > out[k].Start+out[k].Length {
					out[k].Length = end - out[k].Start
				}
				continue
			}
			out = append(out, Area{Start: s, Length: l})
		}
		// "length" is how far this answer covers from start_offset.
		if r.Length <= 0 {
			break
		}
		off += r.Length.Int64()
		if diskBytes > 0 && off >= diskBytes {
			break
		}
		if diskBytes <= 0 && len(r.Areas) == 0 {
			break
		}
	}
	return out, nil
}

// LockForBackup marks the VM as being backed up for seconds
// (POST /janus/20180725/backup-resources) and returns the lock's id. While
// it holds, SCP shows the VM as "Backing up" and refuses, among other
// things, to delete its snapshots. It ends by itself when the time runs
// out: extend it with ExtendBackupLock while reading.
func (c *Client) LockForBackup(ctx context.Context, serverID string, seconds int) (string, error) {
	var r struct {
		TaskID str `json:"task_id"`
		ID     str `json:"resource_id"`
	}
	body := map[string]interface{}{"server_id": serverID, "lock_time": seconds, "resource_type": "backup"}
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/backup-resources", nil, body, &r); err != nil {
		return "", err
	}
	if r.TaskID != "" {
		if _, err := c.Wait(ctx, string(r.TaskID)); err != nil {
			return string(r.ID), err
		}
	}
	if r.ID == "" {
		return "", errors.New("SCP locked the VM for backup and did not say the lock's id")
	}
	return string(r.ID), nil
}

// BackupLock is the state of a lock.
type BackupLock struct {
	Status  string
	Remain  int    // seconds left
	CACert  string // PEM: signs the certificates of this VM's disk ports
	Present bool
}

// BackupLock reads a lock (GET /janus/20180725/backup-resources/{id}).
func (c *Client) BackupLock(ctx context.Context, id string) (BackupLock, error) {
	var r struct {
		Status str `json:"status"`
		Remain num `json:"remain_time"`
		CA     str `json:"ca_cert"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/backup-resources/"+url.PathEscape(id), nil, nil, &r); err != nil {
		if IsNotFound(err) {
			return BackupLock{}, nil
		}
		return BackupLock{}, err
	}
	return BackupLock{Status: string(r.Status), Remain: r.Remain.Int(), CACert: string(r.CA), Present: true}, nil
}

// ExtendBackupLock sets the lock's remaining time to seconds
// (PUT /janus/20180725/backup-resources/{id}).
func (c *Client) ExtendBackupLock(ctx context.Context, id string, seconds int) error {
	_, err := c.run(ctx, http.MethodPut, "/janus/20180725/backup-resources/"+url.PathEscape(id), map[string]int{"lock_time": seconds})
	return err
}

// UnlockBackup ends a lock and waits for SCP's task.
func (c *Client) UnlockBackup(ctx context.Context, id string) error {
	_, err := c.run(ctx, http.MethodDelete, "/janus/20180725/backup-resources/"+url.PathEscape(id), nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}

// DiskPort is where one disk of a snapshot can be read: an NBD server on
// one of the cluster's nodes that answers only to the token.
type DiskPort struct {
	ID    string
	Host  string
	Port  int
	Token string
	TLS   bool
}

// Addr is "host:port".
func (p DiskPort) Addr() string { return netJoin(p.Host, p.Port) }

func netJoin(host string, port int) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return host + ":" + strconv.Itoa(port)
}

// OpenDisk asks SCP for a read-only port for one disk of a snapshot
// (POST /janus/20180725/backup-resources/disk-resources). The VM must be
// locked for backup. kitVersion is one of BackupSupport.Versions.
func (c *Client) OpenDisk(ctx context.Context, serverID, diskID, snapID, kitVersion string, useTLS bool) (DiskPort, error) {
	var r struct {
		TaskID str `json:"task_id"`
		ID     str `json:"resource_id"`
	}
	body := map[string]interface{}{"server_id": serverID, "disk_id": diskID, "snapshot_id": snapID, "read_only": true,
		"sdk_version": kitVersion, "advanced_option": map[string]bool{"ssl_enabled": useTLS}}
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/backup-resources/disk-resources", nil, body, &r); err != nil {
		return DiskPort{}, err
	}
	p := DiskPort{ID: string(r.ID), TLS: useTLS}
	if r.TaskID != "" {
		if _, err := c.Wait(ctx, string(r.TaskID)); err != nil {
			return p, err
		}
	}
	if p.ID == "" {
		return p, errors.New("SCP opened the disk and did not say the port's id")
	}
	var d struct {
		IP    str             `json:"ip"`
		Port  num             `json:"port"`
		Token json.RawMessage `json:"token"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/backup-resources/disk-resources/"+url.PathEscape(p.ID), nil, nil, &d); err != nil {
		return p, err
	}
	p.Host, p.Port = string(d.IP), d.Port.Int()
	var tok string
	if json.Unmarshal(d.Token, &tok) != nil {
		tok = strings.Trim(string(d.Token), `"`)
	}
	p.Token = tok
	if p.Host == "" || p.Port <= 0 {
		return p, errors.New("SCP opened the disk and did not say where to read it")
	}
	return p, nil
}

// CloseDisk gives a disk port back and waits for SCP's task.
func (c *Client) CloseDisk(ctx context.Context, id string) error {
	_, err := c.run(ctx, http.MethodDelete, "/janus/20180725/backup-resources/disk-resources/"+url.PathEscape(id), nil)
	if IsNotFound(err) {
		return nil
	}
	return err
}
