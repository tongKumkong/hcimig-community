package manager

// Housekeeping (docs/api-reference.md, "Housekeeping"): finished machines are archived after a
// while (out of state.json and the default lists, still searchable and in
// reports); the whole manager is backed up and restored as one file.

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// ---------------------------------------------------------------------------
// Who asks: the request's actor, and whether the handler audited it.

type reqInfo struct {
	actor   string
	account *Account // nil: the admin token or the console password
	setup   bool     // it has to set up its second factor before anything else (secondfactor.go)
	audited bool
	as      *auditNote // what the handler says its call is (auditnames.go)
}

type reqKey struct{}

func withReq(r *http.Request, ri *reqInfo) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), reqKey{}, ri))
}

func reqOf(r *http.Request) *reqInfo {
	if r == nil {
		return nil
	}
	ri, _ := r.Context().Value(reqKey{}).(*reqInfo)
	return ri
}

// ---------------------------------------------------------------------------
// The archive

// defaultArchiveDays: finished machines older than this are archived
// unless Options.ArchiveAfterDays says otherwise.
const defaultArchiveDays = 30

// ArchivedJob is a finished machine taken out of the state.
type ArchivedJob struct {
	ID          string         `json:"id"`
	Name        string         `json:"name"`
	Source      string         `json:"source"`
	SourceRef   string         `json:"source_ref,omitempty"`
	Origin      *Origin        `json:"origin,omitempty"`
	Destination string         `json:"destination"`
	Target      *Target        `json:"target,omitempty"`
	Wave        string         `json:"wave,omitempty"`
	State       string         `json:"state"`
	Detail      string         `json:"detail,omitempty"`
	Created     time.Time      `json:"created"`
	DoneAt      time.Time      `json:"done_at"`
	ArchivedAt  time.Time      `json:"archived_at"`
	Report      *reportMachine `json:"report,omitempty"`
	// Account: whose machine it was (scope of an agent source); absent on
	// one archived by an older build, which only admins are shown.
	Account string `json:"account,omitempty"`
}

// asJob: the archived machine as far as the scope of an account and the
// choice of a report look at it.
func (a *ArchivedJob) asJob() *Job {
	return &Job{ID: a.ID, Name: a.Name, State: "done", Account: a.Account, Origin: a.Origin, Destination: a.Destination, Target: a.Target, Wave: a.Wave}
}

func (m *Manager) archivePath() string { return filepath.Join(m.cfg.DataDir, "archive.json") }

func (m *Manager) loadArchive() {
	b, err := os.ReadFile(m.archivePath())
	if err != nil {
		return
	}
	if err := json.Unmarshal(b, &m.archive); err != nil {
		m.tr.Event(trace.Warn, "archive", "the archive of finished machines cannot be read: "+err.Error(), nil)
	}
}

// saveArchive writes the archive. m.mu held.
func (m *Manager) saveArchive() error {
	b, err := json.Marshal(m.archive)
	if err != nil {
		return err
	}
	return writeSynced(m.archivePath(), b)
}

// doneAt: when a job's cutover ended, as far as its passes say.
func doneAt(j *Job) time.Time {
	if n := len(j.Passes); n > 0 {
		p := j.Passes[n-1]
		return p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
	}
	return j.Created
}

// archiveTick archives machines that finished long enough ago. m.mu held.
func (m *Manager) archiveTick(now time.Time) int {
	if now.Sub(m.archivedAt) < time.Hour && !m.archiveNow {
		return 0
	}
	m.archivedAt, m.archiveNow = now, false
	days := m.Options.ArchiveAfterDays
	if days == 0 {
		days = defaultArchiveDays
	}
	n := 0
	for id, j := range m.Jobs {
		if j.State != "done" || (j.SCP != nil && j.SCP.State != "done") || j.busy != "" || now.Sub(doneAt(j)) < time.Duration(days)*24*time.Hour {
			continue
		}
		if j.Test != nil {
			continue // its test VM is still on the platform: the job stays where that is said
		}
		if j.nsOpen() {
			continue // its new VM has to get its own disk back first
		}
		a := &ArchivedJob{ID: j.ID, Account: j.Account, Name: j.Name, SourceRef: j.SourceRef, Origin: j.Origin, Destination: j.Destination, Target: j.Target, Wave: j.Wave,
			State: j.State, Detail: j.Detail, Created: j.Created, DoneAt: doneAt(j), ArchivedAt: now.UTC()}
		a.Report = m.reportOf(j) // one job: not a walk over all of them
		a.Source = a.Report.Source
		if src := m.Nodes[j.SourceNode]; src != nil {
			a.Source = src.Name
			if src.JobID == id && !src.online() {
				delete(m.Nodes, src.ID) // the finished source goes with it
			}
		}
		m.archive = append(m.archive, a)
		delete(m.Jobs, id)
		m.forgetLog(id)
		n++
	}
	if n > 0 {
		if err := m.saveArchive(); err != nil {
			m.tr.Event(trace.Warn, "archive", "the archive could not be written: "+err.Error(), nil)
		}
		m.tr.Event(trace.Info, "archive", fmt.Sprintf("%d finished machine(s) archived (finished over %d days ago)", n, days), trace.F{"archived": n})
		m.save()
	}
	return n
}

// hArchive: GET /api/archive?q=&wave=&offset=&limit= searches the archive;
// POST /api/archive/run archives now.
func (m *Manager) hArchive(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/run") {
		m.mu.Lock()
		m.archiveNow = true
		n := m.archiveTick(time.Now())
		m.mu.Unlock()
		m.audit(r, "archive.run", "", trace.F{"archived": n})
		writeJSON(w, 200, map[string]int{"archived": n})
		return
	}
	if r.Method != http.MethodGet {
		if strings.HasSuffix(r.URL.Path, "/run") {
			wrongMethod(w, "POST")
		} else {
			wrongMethod(w, "GET")
		}
		return
	}
	q := r.URL.Query()
	needle, wave := strings.ToLower(strings.TrimSpace(q.Get("q"))), q.Get("wave")
	off, _ := strconv.Atoi(q.Get("offset"))
	lim, _ := strconv.Atoi(q.Get("limit"))
	if lim <= 0 || lim > 1000 {
		lim = 100
	}
	m.mu.Lock()
	var hits []*ArchivedJob
	for _, a := range m.archive {
		if wave != "" && a.Wave != wave {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(a.Name+" "+a.Source+" "+a.ID+" "+a.Destination+" "+a.SourceRef), needle) {
			continue
		}
		hits = append(hits, a)
	}
	m.mu.Unlock()
	sort.Slice(hits, func(i, j int) bool { return hits[i].DoneAt.After(hits[j].DoneAt) })
	total := len(hits)
	if off > total {
		off = total
	}
	end := off + lim
	if end > total {
		end = total
	}
	items := []map[string]interface{}{}
	for _, a := range hits[off:end] {
		items = append(items, map[string]interface{}{"id": a.ID, "name": a.Name, "source": a.Source, "origin": a.Origin, "destination": a.Destination,
			"target": a.Target, "wave": a.Wave, "state": a.State, "detail": a.Detail, "created": a.Created, "done_at": a.DoneAt, "archived_at": a.ArchivedAt})
	}
	writeJSON(w, 200, map[string]interface{}{"total": total, "items": items})
}

// ---------------------------------------------------------------------------
// Backup and restore

const backupFormat = "hcimig-backup/1"

// Backup is the whole manager as one file.
type Backup struct {
	Format string `json:"format"`
	// Notice: what the file holds, for whoever finds it (the console
	// shows it before the download).
	Notice    string          `json:"notice,omitempty"`
	ManagerID string          `json:"manager_id"`
	Created   time.Time       `json:"created"`
	Version   string          `json:"version"`
	State     json.RawMessage `json:"state"`
	Archive   []*ArchivedJob  `json:"archive,omitempty"`
	// Signins: the kept sign-ins (and their key), only when the manager
	// keeps sign-ins (Settings): then this file holds passwords.
	Signins map[string][]byte `json:"signins,omitempty"`
	// SecondFactorKey opens the app keys of the accounts' second factors in the state
	// (secondfactor.go): without it nobody could sign in with a code on the manager that
	// this is restored on.
	SecondFactorKey []byte `json:"second_factor_key,omitempty"`
	// JobLogs: each job's whole log (round 6: the logs are no longer in
	// the state). A backup of an older build has them in the state.
	JobLogs map[string][]string `json:"job_logs,omitempty"`
	// Certificate: the manager's own certificate with its private key.
	// Every agent and boot image accepts this one only: without it they all
	// refuse a manager restored elsewhere. Not in a backup of an older
	// build. The console's own certificate (consolecert.go) is not in it.
	Certificate *BackupCert `json:"certificate,omitempty"`
}

// BackupCert is manager.crt and manager.key as PEM text.
type BackupCert struct {
	Cert string `json:"cert"`
	Key  string `json:"key"`
}

func (c *BackupCert) usable() error {
	if c == nil {
		return nil
	}
	if _, err := tls.X509KeyPair([]byte(c.Cert), []byte(c.Key)); err != nil {
		return fmt.Errorf("the backup's certificate cannot be used (%v): the file was changed or damaged and is refused as a whole", err)
	}
	return nil
}

// noBackupCert: what a restore says of a backup without the certificate.
const noBackupCert = "the backup is of an earlier release and does not hold the manager's certificate: this manager keeps its own, and agents and boot images of another manager refuse it. " +
	"If this is another computer, copy manager.crt and manager.key from the old manager's data folder into this one's and restart, or install the agents again"

const (
	backupNotice = "This file holds the manager's certificate with its private key and every job's token (with them a copy can stand in for this manager), the connections' names, addresses and users, " +
		"the accounts' password hashes, the keys of their second factors and the archive of finished machines. Keep it like a password; only an admin may download it."
	backupNoticeSignins = "It also holds the kept sign-ins (passwords of the connections) and the key that opens them."
)

func (m *Manager) restorePath() string { return filepath.Join(m.cfg.DataDir, "restore-pending.json") }

// hBackup: GET /api/backup.
func (m *Manager) hBackup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	m.Flush() // the log lines so far are in their files
	m.mu.Lock()
	ids := make([]string, 0, len(m.Jobs))
	pending := map[string][]string{}
	for id, j := range m.Jobs {
		ids = append(ids, id)
		if len(j.logNew) > 0 {
			pending[id] = append([]string(nil), j.logNew...)
		}
	}
	b := Backup{Format: backupFormat, Notice: backupNotice, ManagerID: m.ID, Created: time.Now().UTC(), Version: m.cfg.Version, State: m.encodeState(),
		Archive: append([]*ArchivedJob(nil), m.archive...)}
	keep := m.keepSignins()
	// The admin token is a password: it never leaves this manager, whatever
	// is kept of the sign-ins (a restore keeps the token of the manager it
	// is restored on).
	var st map[string]json.RawMessage
	if json.Unmarshal(b.State, &st) == nil {
		delete(st, "admin")
		b.State, _ = json.Marshal(st)
	}
	if keep {
		m.vaultSave()
		b.Signins = map[string][]byte{}
		kp, fp := m.vaultPaths()
		for _, p := range []string{kp, fp} {
			if c, err := os.ReadFile(p); err == nil {
				b.Signins[filepath.Base(p)] = c
			}
		}
	}
	m.mu.Unlock()
	b.SecondFactorKey, _ = os.ReadFile(m.factorKeyFile())
	cf, kf := proto.CertFiles(m.cfg.DataDir)
	cb, cerr := os.ReadFile(cf)
	kb, kerr := os.ReadFile(kf)
	if c := (&BackupCert{Cert: string(cb), Key: string(kb)}); cerr == nil && kerr == nil && c.usable() == nil {
		b.Certificate = c
	} else {
		m.tr.Event(trace.Warn, "manager.backup", "the backup does not hold the manager's certificate: manager.crt and manager.key could not be read from the data folder", nil)
	}
	b.JobLogs = m.allLogs(ids)
	for id, ls := range pending {
		b.JobLogs[id] = append(b.JobLogs[id], ls...)
	}
	if keep {
		b.Notice = backupNotice + " " + backupNoticeSignins
	}
	// Encoded outside the lock: at 20,000 jobs that is most of the time.
	out, err := json.Marshal(b)
	if err != nil {
		fail(w, 500, err)
		return
	}
	m.audit(r, "manager.backup", m.ID, trace.F{"signins": keep, "certificate": b.Certificate != nil, "bytes": len(out)})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", `attachment; filename="hcimig-backup-`+time.Now().Format("2006-01-02-1504")+`.json"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(out)
}

// hRestore: POST /api/restore with a backup file: checked now, put in
// place at the next start of the manager (a running manager is not swapped
// under its copies).
func (m *Manager) hRestore(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<30))
	if err != nil {
		fail(w, 400, err)
		return
	}
	var b Backup
	if err := json.Unmarshal(raw, &b); err != nil || b.Format != backupFormat || len(b.State) == 0 {
		fail(w, 400, errors.New("this is not an hcimig backup file"))
		return
	}
	var st struct {
		ID   string          `json:"manager_id"`
		Jobs map[string]*Job `json:"jobs"`
	}
	if err := json.Unmarshal(b.State, &st); err != nil || st.ID != b.ManagerID {
		fail(w, 400, errors.New("the backup's state does not belong to its manager id"))
		return
	}
	if err := backupIDsUsable(&b); err != nil {
		fail(w, 400, err)
		return
	}
	if err := b.Certificate.usable(); err != nil {
		fail(w, 400, err)
		return
	}
	if err := writeSynced(m.restorePath(), raw); err != nil {
		fail(w, 500, err)
		return
	}
	m.audit(r, "manager.restore", b.ManagerID, trace.F{"created": b.Created, "jobs": len(st.Jobs), "archived": len(b.Archive), "signins": len(b.Signins) > 0, "certificate": b.Certificate != nil})
	out := map[string]interface{}{"ok": true, "manager_id": b.ManagerID, "jobs": len(st.Jobs), "archived": len(b.Archive),
		"signins": len(b.Signins) > 0, "certificate": b.Certificate != nil, "applies": "at the next start of the manager: restart it now"}
	if b.Certificate == nil && b.ManagerID != m.ID {
		out["note"] = noBackupCert
	}
	writeJSON(w, 200, out)
}

// backupIDsUsable: every job and node a backup names, and every job log it
// carries, has an id that is a plain file name (validJobID) and is the id
// its record holds. The ids become file names under the data directory; a
// backup with any other is refused as a whole.
func backupIDsUsable(b *Backup) error {
	var st struct {
		Jobs  map[string]*Job  `json:"jobs"`
		Nodes map[string]*Node `json:"nodes"`
	}
	if err := json.Unmarshal(b.State, &st); err != nil {
		return fmt.Errorf("the backup's state cannot be read: %v", err)
	}
	for id, j := range st.Jobs {
		if !validJobID(id) || j == nil || j.ID != id {
			return fmt.Errorf("the backup names a job %q whose id is not usable (only letters, digits, - and _, as hcimig makes them): the file was changed or damaged and is refused as a whole", clip(id, 80))
		}
	}
	for id, n := range st.Nodes {
		if !validJobID(id) || n == nil || n.ID != id {
			return fmt.Errorf("the backup names a machine record %q whose id is not usable (only letters, digits, - and _, as hcimig makes them): the file was changed or damaged and is refused as a whole", clip(id, 80))
		}
	}
	for id := range b.JobLogs {
		if !validJobID(id) {
			return fmt.Errorf("the backup carries the log of a job %q whose id is not usable (only letters, digits, - and _, as hcimig makes them): the file was changed or damaged and is refused as a whole", clip(id, 80))
		}
	}
	return nil
}

// applyRestore puts a pending restore in place before the state is read
// (New). The replaced files are kept with a time stamp.
func applyRestore(dataDir string) error {
	p := filepath.Join(dataDir, "restore-pending.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var b Backup
	if err := json.Unmarshal(raw, &b); err != nil || b.Format != backupFormat {
		return fmt.Errorf("restore-pending.json is not a backup: %v", err)
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	err = backupIDsUsable(&b)
	if err == nil {
		err = b.Certificate.usable()
	}
	if err != nil {
		// Staged by a release that did not check this: nothing of it is
		// applied, and it is not tried again at every start.
		os.Rename(p, filepath.Join(dataDir, "restore-refused-"+stamp+".json"))
		return fmt.Errorf("%v; nothing of it was applied (the file is kept as restore-refused-%s.json)", err, stamp)
	}
	state := []byte(b.State)
	var st map[string]json.RawMessage
	if json.Unmarshal(state, &st) == nil {
		// The manager keeps its own admin token, also against an older
		// backup that carries one (a token that was copied with a backup
		// does not come back with it). Without one, the start makes one.
		delete(st, "admin")
		if a := stateAdmin(dataDir); a != nil {
			st["admin"] = a
		}
		state, _ = json.Marshal(st)
	}
	// The restored state is one document; the next start splits it
	// (statefiles.go). The files it replaces are kept.
	for _, n := range []string{"state.json", "archive.json", stateDir, splitBackup} {
		if _, err := os.Stat(filepath.Join(dataDir, n)); err == nil {
			os.Rename(filepath.Join(dataDir, n), filepath.Join(dataDir, n+".before-restore-"+stamp))
		}
	}
	if err := writeSynced(filepath.Join(dataDir, "state.json"), state); err != nil {
		return err
	}
	if len(b.Archive) > 0 {
		ab, _ := json.Marshal(b.Archive)
		if err := writeSynced(filepath.Join(dataDir, "archive.json"), ab); err != nil {
			return err
		}
	}
	if b.JobLogs != nil {
		dir := filepath.Join(dataDir, "joblogs")
		if _, err := os.Stat(dir); err == nil {
			os.Rename(dir, dir+".before-restore-"+stamp)
		}
		os.MkdirAll(dir, 0o700)
		for id, ls := range b.JobLogs {
			if !validJobID(id) {
				continue
			}
			var buf bytes.Buffer
			for _, l := range ls {
				lb, _ := json.Marshal(l)
				buf.Write(lb)
				buf.WriteByte('\n')
			}
			os.WriteFile(filepath.Join(dir, id+".jsonl"), buf.Bytes(), 0o600)
		}
	}
	for name, c := range b.Signins {
		if name != "signins.key" && name != "signins.json" {
			continue
		}
		os.WriteFile(filepath.Join(dataDir, name), c, 0o600)
	}
	if len(b.SecondFactorKey) > 0 {
		os.WriteFile(factorKeyFile(dataDir), b.SecondFactorKey, 0o600)
	}
	if c := b.Certificate; c != nil {
		cf, kf := proto.CertFiles(dataDir)
		for p, text := range map[string]string{cf: c.Cert, kf: c.Key} {
			if old, err := os.ReadFile(p); err == nil && string(old) == text {
				continue
			} else if err == nil {
				os.Rename(p, p+".before-restore-"+stamp)
			}
			if err := writeSynced(p, []byte(text)); err != nil {
				return err
			}
		}
	}
	return os.Rename(p, filepath.Join(dataDir, "restore-applied-"+stamp+".json"))
}
