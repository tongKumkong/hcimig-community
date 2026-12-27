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
	"time"
)

// BackupSupport is what SCP says about reading a VM this way.
type BackupSupport struct {
	Transports []string // "nbd", "nbd_ssl"
	Versions   []string // kit versions the platform speaks, e.g. "6.10.0", "6.12.0"
}

// ErrClearOnly: the disks are to be read encrypted only, and this SCP cannot.
var ErrClearOnly = errors.New("this SCP offers its VMs' disks only without encryption, and this connection is read encrypted only. Install hcimig's agent inside the VMs, which always encrypts, or switch off \"Read disks encrypted only\" at the connection")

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
// VM (PUT .../cbt/status) and waits for SCP's task, or until SCP shows it on
// for the VM and for each of disks: on 6.12 the task stood at 20 % for a
// quarter of an hour and then failed without a reason, with tracking on all the
// while (2026-12-25). It works on a running VM. It is never used to reset or
// switch off: tracking that something else relies on must not lose its history.
func (c *Client) EnableTracking(ctx context.Context, serverID string, disks ...string) error {
	_, err := c.runShown(ctx, http.MethodPut, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/cbt/status", map[string]string{"action": "enable"},
		&proof{still: c.settled(), look: func(ctx context.Context) (bool, string, error) {
			t, err := c.Tracking(ctx, serverID)
			on := t.Enabled
			for _, d := range disks {
				on = on && t.Disks[d]
			}
			if !on {
				return false, "SCP does not show it on for every disk", err
			}
			return true, "SCP shows it on for every disk", err
		}})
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
	Status     str  `json:"status"`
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
// (POST /janus/20210725/servers/{id}/snapshots), or when SCP shows the
// snapshot whole. tracked: its record must name its state, too
// (SnapshotInfo.Checkpoint).
func (c *Client) CreateSnapshot(ctx context.Context, serverID, name string, tracked bool) (string, error) {
	var r struct {
		TaskID str `json:"task_id"`
		ID     str `json:"resource_id"`
		UUID   str `json:"uuid"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20210725/servers/"+url.PathEscape(serverID)+"/snapshots", nil, map[string]string{"name": name}, &r); err != nil {
		if !Unanswered(err) {
			return "", err
		}
		// SCP may be at work on it: the VM's list of snapshots says so.
		sn, _ := c.snapshotNamed(ctx, serverID, []string{name}, c.settled())
		if sn.ID != "" && c.watch(ctx, c.snapshotWhole(serverID, sn.ID, tracked), c.taskUnread(), err) {
			return sn.ID, nil
		}
		return "", err
	}
	id := string(r.ID)
	if id == "" {
		id = string(r.UUID)
	}
	if r.TaskID != "" {
		var there *proof
		if id != "" {
			there = c.snapshotWhole(serverID, id, tracked)
		}
		if _, err := c.follow(ctx, string(r.TaskID), there); err != nil {
			// The snapshot may exist all the same: the id goes back so
			// that the caller can remove it.
			return id, err
		}
	}
	if id == "" {
		return "", &NoAnswerError{Msg: "SCP took the snapshot and did not say its id"}
	}
	return id, nil
}

// snapshotNamed is the VM's snapshot with one of these names, looked for until d
// has passed; without an id: none is there, or SCP did not say.
func (c *Client) snapshotNamed(ctx context.Context, serverID string, names []string, d time.Duration) (SnapshotInfo, error) {
	for began := time.Now(); ; {
		snaps, err := c.Snapshots(singly(ctx), serverID)
		for _, sn := range snaps {
			if nameIn(names, sn.Name) {
				return sn, nil
			}
		}
		if time.Since(began) >= d || sleep(ctx, 2*c.pollEvery) != nil {
			return SnapshotInfo{}, err
		}
	}
}

// snapshotWhole is the proof of a snapshot: its record names the VM's disks
// with their sizes and, of a tracked VM, its state, and does not say that SCP
// is still making it.
func (c *Client) snapshotWhole(serverID, id string, tracked bool) *proof {
	return &proof{still: c.settled(), look: func(ctx context.Context) (bool, string, error) {
		r, err := c.snapshotRow(ctx, serverID, id)
		if IsNotFound(err) {
			return false, "SCP does not show the snapshot", nil
		}
		in, status := r.info(), strings.ToLower(string(r.Status))
		whole := len(in.Machine.Disks) > 0 && (!tracked || in.Checkpoint != "") && !strings.HasSuffix(status, "ing") && !strings.Contains(status, "fail") && !strings.Contains(status, "err")
		for _, d := range in.Machine.Disks {
			whole = whole && d.Bytes > 0
		}
		if !whole {
			return false, "SCP does not show the snapshot whole", err
		}
		return true, "SCP shows the snapshot with its disks", err
	}}
}

// Snapshot reads one snapshot (GET /janus/20180725/servers/{id}/snapshots/{snap}).
func (c *Client) Snapshot(ctx context.Context, serverID, snapID string) (SnapshotInfo, error) {
	r, err := c.snapshotRow(ctx, serverID, snapID)
	if err != nil {
		return SnapshotInfo{}, err
	}
	return r.info(), nil
}

func (c *Client) snapshotRow(ctx context.Context, serverID, snapID string) (r snapRow, err error) {
	err = c.call(ctx, http.MethodGet, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/snapshots/"+url.PathEscape(snapID), nil, nil, &r)
	if r.ID == "" {
		r.ID = str(snapID)
	}
	return r, err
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

// noSnapshot: SCP does not have the snapshot that it was asked for by its id: 404,
// or as 6.12 says it of a VM without any, HTTP 400 "Failed to obtain the snapshot
// information because the VM has no snapshot." (2026-12-25).
func noSnapshot(err error) bool {
	var e *Error
	return errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusBadRequest && !busy(e.Message))
}

// DeleteSnapshot removes a snapshot and waits for SCP's task, or until SCP does
// not show the snapshot any more, neither in the VM's list nor by its id: an
// overloaded 6.12 left one out of its list for a while and did not remove it
// (2026-12-25). SCP refuses while the VM is locked for backup: unlock first. An
// order without an answer may be under way: the VM is looked at for a while, and
// no second one is given here.
func (c *Client) DeleteSnapshot(ctx context.Context, serverID, snapID string) error {
	_, err := c.deleteSnapshot(ctx, serverID, snapID)
	return err
}

// deleteSnapshot is DeleteSnapshot. seen: that it is gone was only seen, and SCP's
// task did not say so.
func (c *Client) deleteSnapshot(ctx context.Context, serverID, snapID string) (seen bool, err error) {
	gone := &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
		snaps, err := c.Snapshots(ctx, serverID)
		if err != nil {
			return false, "", err
		}
		for _, sn := range snaps {
			if sn.ID == snapID {
				return false, "SCP still lists the snapshot", nil
			}
		}
		if _, err := c.snapshotRow(ctx, serverID, snapID); !noSnapshot(err) {
			return false, "SCP still shows the snapshot", err
		}
		return true, "SCP does not have the snapshot any more", nil
	}}
	_, err = c.runShown(ctx, http.MethodDelete, "/janus/20180725/servers/"+url.PathEscape(serverID)+"/snapshots/"+url.PathEscape(snapID), nil, gone)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil && !errors.As(err, new(*TaskLostError)) {
		var d time.Duration // SCP's no: perhaps because it is gone already
		if Unanswered(err) {
			d = 60 * c.pollEvery
		}
		if c.watch(ctx, gone, d, err) {
			err = nil
		}
	}
	return err == nil && gone.held, err
}

// remove gives an order to end something of SCP's backup interface; what is not
// there has ended. gone looks whether it has.
func (c *Client) remove(ctx context.Context, path string, gone func(context.Context) (bool, string, error)) error {
	_, err := c.runShown(ctx, http.MethodDelete, path, nil, &proof{still: c.soon(), look: gone})
	if notThere(err) {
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
		// "length" is how far this answer covers from start_offset. Of what is
		// behind an answer that does not say it, nothing is known: that part is
		// read.
		if r.Length <= 0 {
			if off < diskBytes {
				out = fromOn(out, off, diskBytes)
			}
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

// fromOn is the list with everything from off to the end of the disk in it.
func fromOn(l []Area, off, end int64) []Area {
	for len(l) > 0 && l[len(l)-1].Start+l[len(l)-1].Length >= off {
		if s := l[len(l)-1].Start; s < off {
			off = s
		}
		l = l[:len(l)-1]
	}
	return append(l, Area{Start: off, Length: end - off})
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
		if _, err := c.follow(ctx, string(r.TaskID), c.lockHolds(string(r.ID), seconds/2)); err != nil {
			return string(r.ID), err
		}
	}
	if r.ID == "" {
		return "", &NoAnswerError{Msg: "SCP locked the VM for backup and did not say the lock's id"}
	}
	return string(r.ID), nil
}

// BackupLock is the state of a lock. Not Present: it has ended.
type BackupLock struct {
	Status  string
	Remain  int    // seconds left
	CACert  string // PEM: signs the certificates of this VM's disk ports
	Present bool
}

// lockHolds is the proof of a lock, and of its extension: it has more than
// this many seconds left.
func (c *Client) lockHolds(id string, seconds int) *proof {
	if id == "" {
		return nil
	}
	return &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
		l, err := c.BackupLock(ctx, id)
		return l.Present && l.Remain > seconds, fmt.Sprintf("SCP shows the VM's backup lock with %d s left", l.Remain), err
	}}
}

// BackupLock reads a lock (GET /janus/20180725/backup-resources/{id}).
func (c *Client) BackupLock(ctx context.Context, id string) (BackupLock, error) {
	var r struct {
		Status str `json:"status"`
		Remain num `json:"remain_time"`
		CA     str `json:"ca_cert"`
	}
	if err := c.call(ctx, http.MethodGet, "/janus/20180725/backup-resources/"+url.PathEscape(id), nil, nil, &r); err != nil {
		if notThere(err) {
			return BackupLock{}, nil
		}
		return BackupLock{}, err
	}
	switch strings.ToLower(string(r.Status)) {
	case "released", "expired":
		// 6.12 keeps the record of a lock that has ended, and goes on counting
		// the seconds of one that was given back (2026-12-25).
		return BackupLock{Status: string(r.Status), CACert: string(r.CA)}, nil
	}
	return BackupLock{Status: string(r.Status), Remain: r.Remain.Int(), CACert: string(r.CA), Present: true}, nil
}

// ExtendBackupLock sets the lock's remaining time to seconds
// (PUT /janus/20180725/backup-resources/{id}).
func (c *Client) ExtendBackupLock(ctx context.Context, id string, seconds int) error {
	// It is asked for when a third of the time has passed.
	_, err := c.runShown(ctx, http.MethodPut, "/janus/20180725/backup-resources/"+url.PathEscape(id), map[string]int{"lock_time": seconds}, c.lockHolds(id, seconds*3/4))
	return err
}

// UnlockBackup ends a lock and waits for SCP's task.
func (c *Client) UnlockBackup(ctx context.Context, id string) error {
	return c.remove(ctx, "/janus/20180725/backup-resources/"+url.PathEscape(id), func(ctx context.Context) (bool, string, error) {
		l, err := c.BackupLock(ctx, id)
		if err != nil || l.Present {
			return false, "SCP still shows the VM as locked for backup", err
		}
		return true, "SCP shows that the VM's backup lock has ended", nil
	})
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
	where := func(ctx context.Context) error {
		var d struct {
			IP    str             `json:"ip"`
			Port  num             `json:"port"`
			Token json.RawMessage `json:"token"`
		}
		if err := c.call(ctx, http.MethodGet, "/janus/20180725/backup-resources/disk-resources/"+url.PathEscape(p.ID), nil, nil, &d); err != nil {
			return err
		}
		p.Host, p.Port, p.Token = string(d.IP), d.Port.Int(), ""
		if len(d.Token) > 0 && json.Unmarshal(d.Token, &p.Token) != nil {
			p.Token = strings.Trim(string(d.Token), `"`)
		}
		return nil
	}
	if r.TaskID != "" {
		var there *proof
		if p.ID != "" {
			there = &proof{still: c.soon(), look: func(ctx context.Context) (bool, string, error) {
				err := where(ctx)
				if IsNotFound(err) {
					err = nil
				}
				return p.Host != "" && p.Port > 0 && p.Token != "", "SCP says where to read the disk", err
			}}
		}
		if _, err := c.follow(ctx, string(r.TaskID), there); err != nil {
			return p, err
		}
	}
	if p.ID == "" {
		return p, errors.New("SCP opened the disk and did not say the port's id")
	}
	if err := where(ctx); err != nil {
		return p, err
	}
	if p.Host == "" || p.Port <= 0 {
		return p, errors.New("SCP opened the disk and did not say where to read it")
	}
	return p, nil
}

// CloseDisk gives a disk port back and waits for SCP's task.
func (c *Client) CloseDisk(ctx context.Context, id string) error {
	path := "/janus/20180725/backup-resources/disk-resources/" + url.PathEscape(id)
	return c.remove(ctx, path, func(ctx context.Context) (bool, string, error) {
		err := c.call(ctx, http.MethodGet, path, nil, nil, nil)
		if notThere(err) {
			return true, "SCP does not have the disk's port any more", nil
		}
		return false, "SCP still shows the disk's port", err
	})
}
