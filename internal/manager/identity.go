package manager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// More than one manager on the same platforms.
//
// Every manager has an id (8 hex digits, made at its first start and kept
// in state.json, so a backup restored elsewhere is the same manager) and a
// display name. Readers name their snapshots with the id of the manager
// they work for (vmware/owner.go, nutanix) and remove only that manager's
// leftovers; a snapshot of another manager stops the pass with "manager
// <name> (<id>) is copying this VM", and nothing is removed. When the other
// manager is gone for good, "take over" (POST /api/jobs/<id>/takeover)
// lets this manager's reader remove that manager's snapshots of that one
// machine.
//
// Hyper-V checkpoints are named after the job (hcimig-<job id>-...) and
// job ids are random per manager: a reader never removed another manager's
// checkpoints, so nothing changes there.
//
// New VMs on HCI: the driver's create form has no description or remark
// field (none in the driver or its fixtures), so the VM itself does not
// say which manager made it; the job (destination and VM id) is the
// record.
//
// Boot images: their names carry a hash of this manager's address and
// enrolment secret (bootimage.go), so two managers never share one. The
// images this manager uploaded are recorded per datastore (Images); the
// HCI driver has no call to delete an image, so older ones are listed as
// removable (GET /api/manager) and not deleted.

// UploadedImage is a boot image this manager uploaded to a datastore.
type UploadedImage struct {
	Name        string    `json:"name"`
	Datastore   string    `json:"datastore"`
	Destination string    `json:"destination"`
	At          time.Time `json:"at"`
}

func newManagerID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// displayName: the name set in Settings, else the host name. m.mu held.
func (m *Manager) displayName() string {
	if m.Name != "" {
		return m.Name
	}
	h, _ := os.Hostname()
	return h
}

// ownCommand puts this manager's id and name, and the managers this job
// takes over from, into a copy order. m.mu held.
func (m *Manager) ownCommand(c *Command, j *Job) {
	c.Owner, c.OwnerName, c.Adopt = m.ID, m.displayName(), j.Adopt
}

// noteImage records an image this manager uploaded. m.mu held.
func (m *Manager) noteImage(dst, name, datastore string) {
	for _, im := range m.Images {
		if im.Name == name && im.Datastore == datastore {
			return
		}
	}
	m.Images = append(m.Images, UploadedImage{Name: name, Datastore: datastore, Destination: dst, At: time.Now().UTC()})
	m.save()
}

// imagesBooting: the boot images new VMs of unfinished jobs were created
// with (a new VM that restarts boots from it again). m.mu held.
func (m *Manager) imagesBooting() map[string]bool {
	out := map[string]bool{}
	for _, j := range m.Jobs {
		if j.BootImage != "" && j.VM != nil && j.State != "done" && j.State != "cutover" {
			out[j.BootImage] = true
		}
	}
	return out
}

// managerView: id, name and images. m.mu held.
func (m *Manager) managerView() map[string]interface{} {
	current := map[string]bool{}
	if img, err := m.siteImageWith(m.receiverKey().Key); err == nil { // m.mu held
		current[img.Name] = true
		for _, d := range m.Dests {
			current[img.For(d.Params).Name] = true
		}
	}
	inUse := map[string]bool{} // datastore names of destinations
	for _, d := range m.Dests {
		if d.Image != nil && d.Image.Name != "" {
			inUse[d.Image.Datastore+"/"+d.Image.Name] = true
		}
	}
	booting := m.imagesBooting()
	type imgView struct {
		UploadedImage
		Current bool `json:"current"`
		// Removable: an older image of this manager that no destination
		// uses now and no unfinished job's new VM boots from. Not deleted
		// yet: HCI's call to delete an ISO is not known (round 11, H).
		Removable bool `json:"removable"`
	}
	imgs := []imgView{}
	for _, im := range m.Images {
		cur := current[im.Name] || inUse[im.Datastore+"/"+im.Name] || booting[im.Name]
		imgs = append(imgs, imgView{UploadedImage: im, Current: cur, Removable: !cur})
	}
	sort.Slice(imgs, func(a, b int) bool { return imgs[a].At.Before(imgs[b].At) })
	out := map[string]interface{}{"id": m.ID, "name": m.Name, "display_name": m.displayName(), "version": m.cfg.Version,
		"images": imgs, "image_delete": "not supported by the HCI driver: removable images are listed, not deleted"}
	// The new VMs' key: which generation, since when and until when. Never
	// the key itself.
	if k := m.receiverKey(); k != nil {
		out["new_vm_key"] = map[string]interface{}{"gen": k.Gen, "created": k.Created.UTC(), "renews": k.Created.Add(receiverKeyLife).UTC(), "why": k.Why}
	}
	if len(m.unreadable) > 0 {
		out["unreadable"] = m.unreadable
		out["unreadable_note"] = m.unreadableNote()
	}
	return out
}

// hManager: GET the manager's id, name and uploaded images; POST
// {"name": "..."} sets the display name.
func (m *Manager) hManager(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		var in struct {
			Name *string `json:"name"`
			// RotateAdminToken: a new admin token; the old one stops at once.
			RotateAdminToken bool `json:"rotate_admin_token"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<12)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		if in.RotateAdminToken {
			// The caller's own sign-in ends with the old token when it is
			// that token, or a browser session opened with it; a session
			// opened with the console password, or a named account, goes on.
			own := m.tokenSession(sessionOf(r)) || (acctOf(r) == nil && !m.validSession(sessionOf(r)))
			where, err := m.rotateAdminToken()
			if err != nil {
				fail(w, statusOf(err, 500), err)
				return
			}
			m.audit(r, "manager.change", "", trace.F{"admin_token": "rotated"})
			writeJSON(w, 200, map[string]interface{}{"ok": true, "admin_token_file": where, "signed_out": own,
				"note": "the old admin token no longer works and the console sign-ins made with it have ended; the new token is only in this file on the manager machine"})
			return
		}
		if in.Name != nil {
			n := strings.TrimSpace(*in.Name)
			if len(n) > 64 || strings.ContainsAny(n, "\"\\\n\r") {
				fail(w, 400, errors.New("name: at most 64 characters, without quotes, backslashes or line breaks"))
				return
			}
			m.mu.Lock()
			m.Name = n
			m.save()
			m.mu.Unlock()
			m.audit(r, "manager.rename", "", trace.F{"name": n})
		}
	default:
		wrongMethod(w, "GET or POST")
		return
	}
	m.mu.Lock()
	b := lockedJSON(m.managerView())
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Write(b)
}

// adminToken: the admin token in force. Read without m.mu (every request
// asks); a rotation sets it.
func (m *Manager) adminToken() string {
	if v, ok := m.adminTok.Load().(string); ok && v != "" {
		return v
	}
	return m.Admin
}

// rotateAdminToken replaces the admin token: the old one stops at once
// (copies of it, in a script or an old backup, included), console sign-ins
// end, and the new token is written only to <data>/admin-token (mode 600),
// where hcimig ctl on the manager machine reads it. It returns that path.
// A token preset by HCIMIG_ADMIN_TOKEN is changed where it is set.
func (m *Manager) rotateAdminToken() (string, error) {
	if len(os.Getenv("HCIMIG_ADMIN_TOKEN")) >= 20 {
		return "", existsErr{errors.New("this manager's admin token is set by HCIMIG_ADMIN_TOKEN when it starts (on the boot image: admin_token in its configuration): change it there and restart the manager")}
	}
	tok := proto.NewToken()
	trace.Secret(tok)
	p := filepath.Join(m.cfg.DataDir, "admin-token")
	// The file first: a token that cannot be written down is not put in force.
	if err := writeSynced(p, []byte(tok+"\n")); err != nil {
		return "", fmt.Errorf("the new admin token could not be written to %s (the old one stays in force): %v", p, err)
	}
	m.mu.Lock()
	m.Admin = tok
	m.adminTok.Store(tok)
	m.save()
	m.mu.Unlock()
	m.Flush() // in the state before the answer: a restart keeps the new token
	// The browser sessions opened with the old token end with it; those
	// opened with the console password go on.
	m.authMu.Lock()
	n := len(m.tokenSess)
	for k := range m.tokenSess {
		delete(m.sessions, k)
	}
	m.tokenSess = nil
	m.authMu.Unlock()
	m.tr.Event(trace.Info, "api", "the admin token was replaced; the old one no longer works and the console sign-ins made with it have ended", trace.F{"file": p, "ended_sessions": n})
	return p, nil
}

// takeOver lets this manager's reader remove manager from's snapshots of
// job j's source. m.mu held.
func (m *Manager) takeOver(j *Job, from string) error {
	from = strings.ToLower(strings.TrimSpace(from))
	if !vmware.ValidOwner(from) {
		return fmt.Errorf("a manager id is 8 hex digits, as the message names it (got %q)", from)
	}
	if from == m.ID {
		return errors.New("that is this manager's own id")
	}
	// Only the VMware and Nutanix readers remove another manager's
	// snapshots: for any other source it would have no effect.
	kind := ""
	if j.Origin != nil && m.Conns[j.Origin.Connection] != nil {
		kind = m.Conns[j.Origin.Connection].Kind
	}
	if kind != "vsphere" && kind != "nutanix" {
		return errors.New("taking a machine over removes another manager's snapshots of a VM read through VMware vSphere or Nutanix AHV; this machine is not read that way, so there is nothing to take over")
	}
	for _, a := range j.Adopt {
		if a == from {
			return nil
		}
	}
	j.Adopt = append(j.Adopt, from)
	j.logStep(trace.Warn, "job.option", trace.PhOK, fmt.Sprintf("this manager takes over machine %s from manager %s: its next copy removes that manager's snapshots of this machine. Make sure that manager is gone (or no longer copies this machine)", j.Name, from), trace.F{"from": from})
	m.save()
	return nil
}
