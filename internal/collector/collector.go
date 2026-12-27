// Package collector is the supervisor of a collector: a small VM at a
// VMware site, on a Nutanix AHV cluster or in a Sangfor SCP resource pool
// that runs the agentless readers ("hcimig agent --vsphere ...",
// "--nutanix ..." or "--scp ...") next to the platform, so that only
// changed, compressed blocks cross a slow link to the HCI site.
//
// The manager sends "attach" (with the vSphere login) and "detach"; the
// supervisor starts one child per VM, restarts it with a growing pause when
// it ends by itself, stops it on detach and reports what runs. The password
// is kept in this process's memory and handed to each child on its standard
// input: never on a command line, in an environment variable, in a file or
// in a log.
package collector

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// Attach is the manager's instruction to read one VM. URL and Thumbprint
// are the connection exactly as the manager holds it. Kind selects the
// reader: "" or "vsphere" (a collector at a VMware site, login needed),
// "nutanix" (a collector on a Nutanix AHV cluster: the Prism Element
// address and login; an empty Thumbprint accepts the certificate as the
// manager does), "scp" (a collector on a Sangfor SCP resource pool: the
// SCP address, its keys or user and password, reading running VMs through
// the platform's backup interface), "hyperv" (a Hyper-V host reading its
// own VMs: no login).
type Attach struct {
	Kind       string `json:"kind,omitempty"`
	Connection string `json:"connection"`
	URL        string `json:"url"`
	Thumbprint string `json:"thumbprint,omitempty"`
	User       string `json:"user"`
	Password   string `json:"password"`
	// ServerName and Auth: for an SCP reader ("scp"), the name SCP's
	// certificate is checked against and whether User and Password are an
	// access key and secret key ("keys") or a user name and password.
	ServerName string `json:"server_name,omitempty"`
	Auth       string `json:"auth,omitempty"`
	VM         string `json:"vm"`             // VM reference (or name)
	Name       string `json:"name,omitempty"` // name the source is shown under
	EnableCBT  bool   `json:"enable_cbt,omitempty"`
	SkipUnused bool   `json:"skip_unused,omitempty"`
	NoCBT      bool   `json:"no_cbt,omitempty"`
	// SignedIn: a person signed in to the connection again just now, also
	// with the same password (an account that was unlocked): a refusal of
	// before no longer holds its readers back.
	SignedIn bool `json:"signed_in,omitempty"`
	// Ran: the VM had a reader before (this collector was started again, or the
	// reader ended with its migration and is needed after all): it does not
	// wait for memory as a VM that is added does. Its source may be off.
	Ran bool `json:"ran,omitempty"`
}

// VMStatus is one reader as reported to the manager.
type VMStatus struct {
	VM         string    `json:"vm"`
	Connection string    `json:"connection"`
	Name       string    `json:"name,omitempty"`
	Running    bool      `json:"running"`
	Error      string    `json:"error,omitempty"`      // why it is not running now
	LastError  string    `json:"last_error,omitempty"` // why it last ended, also once it runs again
	Restarts   int       `json:"restarts"`
	Since      time.Time `json:"since"`
	// SignInRefused: the platform refused this reader's user name and
	// password; the readers of its connection wait (Supervisor.RefusedHold).
	SignInRefused bool `json:"sign_in_refused,omitempty"`
}

// RefusedMark is in the last line of a reader that ended because its
// platform refused the user name and password (wrong, changed, locked,
// disabled, expired): the platform's own, unmistakable answer, never a
// server that did not answer or a certificate. The collector then stops
// trying that sign-in for a while: trying it again and again is what locks
// an account out.
const RefusedMark = "SIGN-IN REFUSED"

// GoneMark is in the last line of a reader that ended because its platform says
// that it does not have the VM (platform.NoVM). It is started again like any other,
// for the VM may come back, but the pauses grow to GonePause: until 2026-12-27 a VM
// that had been deleted was asked for every 5 minutes for ever.
const (
	GoneMark  = "VM NOT FOUND"
	GonePause = time.Hour
)

// Status is what a collector (or a Hyper-V host) sends with each poll.
type Status struct {
	Collector bool       `json:"collector"`
	VMs       []VMStatus `json:"vms"`
	// Host is set by a Hyper-V host: the VMs it can see.
	Host *HostInfo `json:"host,omitempty"`
	// Reach: what a collector found when the manager asked it whether it
	// can reach a vSphere server (the connection's check).
	Reach []Reach `json:"reach,omitempty"`
}

// Reach is the answer of a collector to "can you reach this vSphere
// server" (no login: only the address, the certificate and the answer).
type Reach struct {
	URL   string       `json:"url"`
	At    time.Time    `json:"at"`
	Check compat.Check `json:"check"`
}

// HostInfo is what a Hyper-V host reports about itself and its VMs.
type HostInfo struct {
	Name      string    `json:"name"`
	OS        string    `json:"os,omitempty"`
	ListedAt  time.Time `json:"listed_at"`
	ListError string    `json:"list_error,omitempty"`
	VMs       []HostVM  `json:"vms"`
	// Check is the host agent's last self-check (when it enrolled or when
	// the manager asked for one).
	Check *compat.Report `json:"check,omitempty"`
}

// HostVM is one VM of a Hyper-V host.
type HostVM struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	State       string   `json:"state"`
	Generation  int      `json:"generation"`
	System      string   `json:"system,omitempty"` // as its guest names it; "" when it does not
	CPUs        int      `json:"cpus"`
	MemoryMB    int64    `json:"memory_mb"`
	Disks       int      `json:"disks"`
	DiskBytes   int64    `json:"disk_bytes"`
	Checkpoints int      `json:"checkpoints"`
	ReplicaMode string   `json:"replica_mode,omitempty"` // "Primary", or a word for the copy that Hyper-V Replica keeps on another host under the same id
	Notes       []string `json:"notes,omitempty"`
	// Dynamic: MemoryMB is what the VM needs, not a fixed size of it.
	Dynamic *inventory.DynamicMemory `json:"dynamic_memory,omitempty"`
	// Networks of its cards and what each hands to its card, as in Origin; none from a
	// host agent before 2026-12-26.
	Networks []string             `json:"networks,omitempty"`
	Carries  []*inventory.Carries `json:"carries,omitempty"`
}

// ChildSpec is one process to start. Stdin carries the login.
type ChildSpec struct {
	Path  string
	Args  []string
	Env   []string
	Stdin []byte
	Label string // prefix for its output lines
	// StopViaStdin: the child is stopped by writing "stop" to its standard
	// input (it runs its cleanups, e.g. removes its checkpoint), which also
	// works on Windows where there is no interrupt signal for a child.
	StopViaStdin bool
}

// Proc is a started child.
type Proc interface {
	Wait() error      // until it ends
	Stop()            // ask it to end (it cleans up its snapshot first)
	LastLine() string // last line it printed, for the error report
	Tail() []string   // its last lines (tailLines, tailBytes at most), for the host's record when it ends unexpectedly
}

// Starter starts a child; tests replace it.
type Starter func(ChildSpec) (Proc, error)

// Supervisor runs the readers of one collector.
type Supervisor struct {
	Exe     string // this hcimig binary
	Manager string // manager URL handed to the children
	at      string // the one at which it is reached now, when that is another one (ManagerAt)
	Enroll  string // enrollment secret handed to the children (environment, as the manager does)
	Self    string // this collector's name: children report it to the manager
	// EnrollFor, when set, gives each reader its own one-time enrolment
	// code (a collector at another site enrolled with a join code that
	// cannot be used again); Enroll is then not handed on.
	EnrollFor func(a Attach) (string, error)
	Start     Starter
	Trace     *trace.Logger
	// Restart pauses: BackoffMin doubling up to BackoffMax; a child that ran
	// longer than StableAfter starts again from BackoffMin. GoneMax is for one
	// whose VM the platform does not have (GoneMark).
	BackoffMin, BackoffMax, StableAfter, GoneMax time.Duration
	// RefusedHold: after a platform refused a connection's sign-in, none of
	// that connection's readers is started with the same sign-in before this
	// time has passed, and then only one of them tries. Account lockout
	// rules count failures within minutes: one try in 15 minutes stays
	// under the usual ones (the manager's own rule, signInRetry). A reader
	// that then stays up longer than RefusedProbe ends the hold. HoldPoll:
	// how often a waiting reader looks whether it may go on.
	RefusedHold, RefusedProbe, HoldPoll time.Duration
	// RefusedSoon: Prism also refuses a sign-in when the directory (AD)
	// behind it did not answer in time. One that worked until then is tried
	// again after these waits before it is held and a person is asked.
	RefusedSoon []time.Duration
	// StartGap: between the starts of two readers of a Hyper-V host (turn).
	StartGap time.Duration
	// Memory: how much memory is free, and all there is (room.go; nil: the
	// system is asked).
	Memory func() (free, total int64, ok bool)
	// Output receives the children's own output lines (nil: stderr). Their
	// events reach the manager by themselves; these lines are for the
	// collector's console only.
	Output io.Writer

	mu      sync.Mutex
	vms     map[string]*entry
	running int // last count announced
	ending  int // readers told to stop (Detach) whose process has not ended yet
	seen    []Attach
	signIns map[string]*signIn // by connection
	starts  []time.Time        // of the readers started within RoomSettles
	// nextStart: when the next reader of this Hyper-V host may start (turn).
	nextStart time.Time
	shortAt   time.Time // when it was last said that there is no memory for more
}

// signIn is what the collector knows of one connection's sign-in. Readers
// of one connection share a user name and password, so they are not all
// started with a sign-in nobody has seen work: one reader goes first, the
// others follow once it stayed up (the platform took the sign-in). When the
// platform refuses it, nobody tries it again before until, and then again
// only one. (Before: every reader started again and again by itself, 5 s
// doubling to 5 min, each start a failed sign-in: 50 readers after a
// password rotation were about 600 failures an hour on that account.)
type signIn struct {
	cred   [32]byte  // which sign-in (a new one starts afresh)
	proven bool      // a reader stayed up with it
	at     time.Time // the first refusal
	until  time.Time // refused: not tried again before
	n      int       // refusals in a row
	soon   bool      // it is tried again shortly (Supervisor.RefusedSoon): nobody is asked yet
	trying *entry    // the one reader that tries it now
}

// credOf tells one sign-in from another without keeping it.
func credOf(a Attach) [32]byte {
	return sha256.Sum256([]byte(a.Kind + "\x00" + a.URL + "\x00" + a.Auth + "\x00" + a.User + "\x00" + a.Password))
}

// holdKey: the readers that share a sign-in.
func holdKey(a Attach) string {
	if a.Connection != "" {
		return a.Connection
	}
	return a.Kind + " " + a.URL + " " + a.User
}

// held reports whether e must wait before its reader is started, and, when
// that is because the platform refused the sign-in, until when. s.mu held.
func (s *Supervisor) held(e *entry) (wait bool, refusedUntil time.Time) {
	if e.spec.Kind == "hyperv" {
		return false, time.Time{} // no sign-in: the host's own service
	}
	if s.signIns == nil {
		s.signIns = map[string]*signIn{}
	}
	k, cred := holdKey(e.spec), credOf(e.spec)
	st := s.signIns[k]
	if st == nil || st.cred != cred {
		// Never tried, or a person signed in again: tried at once, by one.
		s.signIns[k] = &signIn{cred: cred, trying: e}
		return false, time.Time{}
	}
	switch {
	case st.proven:
		return false, time.Time{}
	case time.Now().Before(st.until):
		return true, st.until
	case st.trying != nil && st.trying != e:
		return true, time.Time{}
	}
	st.trying = e
	return false, time.Time{}
}

// signInRefused notes a refusal for e's connection. s.mu held.
func (s *Supervisor) signInRefused(e *entry) time.Time {
	if s.signIns == nil {
		s.signIns = map[string]*signIn{}
	}
	k, now := holdKey(e.spec), time.Now()
	st := s.signIns[k]
	if st == nil || st.cred != credOf(e.spec) {
		st = &signIn{cred: credOf(e.spec)}
		s.signIns[k] = st
	}
	if st.n == 0 {
		st.at = now
	}
	st.n++
	hold := s.RefusedHold
	if st.soon = (st.soon || st.proven && e.spec.Kind == "nutanix") && st.n <= len(s.RefusedSoon); st.soon {
		hold = s.RefusedSoon[st.n-1]
	}
	st.proven, st.until, st.trying = false, now.Add(hold), nil
	return st.until
}

// refusedSoon: the sign-in e waits for is tried again shortly. s.mu held.
func (s *Supervisor) refusedSoon(e *entry) bool {
	st := s.signIns[holdKey(e.spec)]
	return st != nil && st.soon
}

// signInTaken: a reader of e's connection stayed up, so the platform took
// the sign-in; the others go on. s.mu held.
func (s *Supervisor) signInTaken(e *entry) {
	st := s.signIns[holdKey(e.spec)]
	if st == nil || st.cred != credOf(e.spec) || st.proven {
		return
	}
	was := st.n
	st.proven, st.trying, st.n, st.until, st.soon = true, nil, 0, time.Time{}, false
	for _, o := range s.vms {
		if o.refused && holdKey(o.spec) == holdKey(e.spec) {
			o.refused, o.err = false, ""
		}
	}
	if was > 0 {
		s.Trace.Event(trace.Info, "collector.attach", fmt.Sprintf("the platform takes the sign-in of connection %s again; its readers go on", e.spec.Connection), trace.F{"connection": e.spec.Connection, "refused": was})
	}
}

// refusedText is what a reader that waits says of itself.
func refusedText(conn string, until time.Time, soon bool) string {
	if soon {
		return fmt.Sprintf("the platform refused the sign-in of connection %s, which it took before: tried again at %s", conn, until.UTC().Format("15:04:05 UTC"))
	}
	return fmt.Sprintf("the platform refused the sign-in of connection %s: this VM is not read, and the sign-in is not tried again before %s so that the account is not locked out. Sign in again on the connection in hcimig",
		conn, until.UTC().Format("15:04 UTC"))
}

// signInFree: e no longer tries its connection's sign-in (its reader ended
// for another reason, or it was detached); the next one may. s.mu held.
func (s *Supervisor) signInFree(e *entry) {
	if st := s.signIns[holdKey(e.spec)]; st != nil && st.trying == e {
		st.trying = nil
	}
}

type entry struct {
	spec     Attach
	running  bool
	ending   bool // counted in Supervisor.ending
	err      string
	restarts int
	since    time.Time
	proc     Proc
	stop     chan struct{}
	stopped  bool
	refused  bool          // waits because the platform refused its connection's sign-in
	short    bool          // waits because there is no memory for its reader
	wake     chan struct{} // while it waits out its pause: closed, it starts now (Attach)
	turn     time.Time     // its place in the row of a Hyper-V host's readers (Supervisor.turn)
}

func key(conn, vm string) string { return conn + "/" + vm }

func (s *Supervisor) defaults() {
	if s.vms == nil {
		s.vms = map[string]*entry{}
	}
	if s.BackoffMin <= 0 {
		s.BackoffMin = 5 * time.Second
	}
	if s.BackoffMax <= 0 {
		s.BackoffMax = 5 * time.Minute
	}
	if s.GoneMax <= 0 {
		s.GoneMax = GonePause
	}
	if s.StableAfter <= 0 {
		s.StableAfter = 10 * time.Minute
	}
	if s.RefusedHold <= 0 {
		s.RefusedHold = 15 * time.Minute
	}
	if s.RefusedSoon == nil {
		s.RefusedSoon = []time.Duration{30 * time.Second, 2 * time.Minute}
	}
	if s.RefusedProbe <= 0 {
		s.RefusedProbe = 20 * time.Second
	}
	if s.HoldPoll <= 0 {
		s.HoldPoll = 5 * time.Second
	}
	if s.StartGap <= 0 {
		s.StartGap = 500 * time.Millisecond
	}
	if s.Start == nil {
		s.Start = ExecStarter(s.Output)
	}
	if s.Memory == nil {
		s.Memory = memory
	}
}

// full: why no further reader is started now ("": it can be). The first one
// always is: there is nothing it could take the memory from. s.mu held.
func (s *Supervisor) full() string {
	now, n := time.Now(), 0
	for _, t := range s.starts {
		if now.Sub(t) < RoomSettles {
			s.starts[n] = t
			n++
		}
	}
	s.starts = s.starts[:n]
	for _, e := range s.vms {
		if e.running {
			return noRoom(s.Memory, n, "the collector "+s.Self)
		}
	}
	return ""
}

// turn: how long e's reader still waits before it starts; 0: it starts now. When
// hcimig or a Hyper-V host starts, all of the host's readers do, and each begins
// with its questions to Hyper-V, in a PowerShell of 90 MiB. They take turns, so
// that a host with a hundred of them has a few at a time. s.mu held.
func (s *Supervisor) turn(e *entry) time.Duration {
	if e.spec.Kind != "hyperv" {
		return 0
	}
	now := time.Now()
	if e.turn.IsZero() {
		if e.turn = s.nextStart; e.turn.Before(now) {
			e.turn = now
		}
		s.nextStart = e.turn.Add(s.StartGap)
	}
	if wait := e.turn.Sub(now); wait > 0 {
		return wait
	}
	e.turn = time.Time{}
	return 0
}

// Attach starts reading a VM. Attaching a VM that is already being read
// only takes the (possibly new) login for later restarts; one whose reader
// waits out its pause is started now: somebody wants it.
func (s *Supervisor) Attach(a Attach) error {
	trace.Secret(a.Password)
	switch a.Kind {
	case "", "vsphere":
		if a.VM == "" || a.URL == "" || a.User == "" || a.Password == "" {
			return errors.New("attach needs the vSphere address, user, password and VM")
		}
	case "nutanix":
		if a.VM == "" || a.URL == "" || a.User == "" || a.Password == "" {
			return errors.New("attach needs the Prism address, user, password and VM")
		}
	case "scp":
		if a.VM == "" || a.URL == "" || a.User == "" || a.Password == "" {
			return errors.New("attach needs the SCP address, keys (or user and password) and VM")
		}
		if a.Auth != "" && a.Auth != "keys" && a.Auth != "password" {
			return fmt.Errorf("attach: unknown SCP sign-in %q", a.Auth)
		}
	case "hyperv":
		if a.VM == "" {
			return errors.New("attach needs the VM")
		}
	default:
		return fmt.Errorf("attach: unknown kind %q", a.Kind)
	}
	s.mu.Lock()
	s.defaults()
	if a.SignedIn {
		a.SignedIn = false
		delete(s.signIns, holdKey(a))
		for _, e := range s.vms {
			if e.refused && holdKey(e.spec) == holdKey(a) {
				e.refused, e.err = false, ""
			}
		}
	}
	k := key(a.Connection, a.VM)
	if e := s.vms[k]; e != nil {
		e.spec = a
		said := "is already being read"
		if e.wake != nil {
			close(e.wake)
			e.wake, said = nil, "is wanted now: its reader does not wait any longer"
		}
		s.mu.Unlock()
		s.Trace.Event(trace.Debug, "collector.attach", fmt.Sprintf("VM %s %s", a.VM, said), trace.F{"vm": a.VM, "connection": a.Connection})
		return nil
	}
	e := &entry{spec: a, stop: make(chan struct{}), since: time.Now()}
	s.vms[k] = e
	s.seen = append(s.seen, Attach{Kind: a.Kind, Connection: a.Connection, VM: a.VM, Name: a.Name})
	s.mu.Unlock()
	go s.run(e)
	return nil
}

// Detach stops the reader of a VM ("" = every VM).
func (s *Supervisor) Detach(conn, vm string) {
	s.mu.Lock()
	s.defaults()
	var list []*entry
	for k, e := range s.vms {
		if vm == "" || k == key(conn, vm) || (conn == "" && e.spec.VM == vm) {
			list = append(list, e)
			delete(s.vms, k)
		}
	}
	for _, e := range list {
		e.stopped = true
		close(e.stop)
		if e.running && !e.ending {
			// Told to stop is not stopped: a reader first gives back what
			// it holds on the source (a Hyper-V checkpoint with its merge,
			// a snapshot). It counts as running until its process ended.
			e.ending = true
			s.ending++
		}
		if e.proc != nil {
			e.proc.Stop()
		}
	}
	s.mu.Unlock()
	for _, e := range list {
		s.Trace.Done("collector.detach", fmt.Sprintf("stopped reading VM %s", e.spec.VM), trace.F{"vm": e.spec.VM, "connection": e.spec.Connection})
	}
	s.announce()
}

// Seen lists every VM a reader was started for since this process began
// (without logins), so a host agent that removes itself can find the log
// spools of its readers.
func (s *Supervisor) Seen() []Attach {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Attach(nil), s.seen...)
}

// Running is the number of reader processes running now, those told to
// stop that have not ended yet included: who waits for it to reach 0 before
// ending the program or deleting the readers' files waits for the readers
// themselves. (It counted only the VMs still attached, so it was 0 the
// moment after Detach, and a host agent that removed itself did not wait
// for its readers at all; the lab, 2026-12-07: a removal ended "partial"
// over a log folder a stopping reader was still writing.)
func (s *Supervisor) Running() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.ending
	for _, e := range s.vms {
		if e.running {
			n++
		}
	}
	return n
}

// Status reports every reader.
func (s *Supervisor) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Status{Collector: true, VMs: []VMStatus{}}
	for _, e := range s.vms {
		v := VMStatus{VM: e.spec.VM, Connection: e.spec.Connection, Name: e.spec.Name, Running: e.running,
			LastError: e.err, Restarts: e.restarts, Since: e.since, SignInRefused: e.refused && !s.refusedSoon(e)}
		if !e.running {
			v.Error = e.err
		}
		st.VMs = append(st.VMs, v)
	}
	sort.Slice(st.VMs, func(i, j int) bool { return st.VMs[i].VM < st.VMs[j].VM })
	return st
}

// announce logs the number of VMs read when it changes. The boot console
// shows it ("Reading N VMs").
func (s *Supervisor) announce() {
	s.mu.Lock()
	n := 0
	for _, e := range s.vms {
		if e.running {
			n++
		}
	}
	changed := n != s.running
	s.running = n
	s.mu.Unlock()
	if changed {
		s.Trace.Event(trace.Info, "collector.attach", fmt.Sprintf("collector: reading %d VM(s)", n), trace.F{"vms": n})
	}
}

// Args is the child's command line: the same agentless source the manager
// starts when it reads a VM itself. No secret is on it.
func (s *Supervisor) Args(a Attach) []string {
	if a.Kind == "hyperv" {
		// A Hyper-V host has a disk of its own: the child keeps its log spool.
		args := []string{"agent", "--hyperv", "--vm", a.VM, "--manager", s.Manager, "--stop-on-stdin"}
		if a.Name != "" {
			args = append(args, "--name", a.Name)
		}
		if s.Self != "" {
			args = append(args, "--via-collector", s.Self)
		}
		return args
	}
	if a.Kind == "scp" {
		// The same reader the manager starts for an SCP VM
		// (scpKind.agentArgs), run next to the resource pool.
		args := []string{"agent", "--scp", a.URL, "--vm", a.VM, "--scp-cred-stdin", "--manager", s.Manager, "--no-log-spool"}
		if a.Thumbprint != "" {
			args = append(args, "--scp-fingerprint", a.Thumbprint)
		}
		if a.ServerName != "" {
			args = append(args, "--scp-server-name", a.ServerName)
		}
		if a.Name != "" {
			args = append(args, "--name", a.Name)
		}
		if s.Self != "" {
			args = append(args, "--via-collector", s.Self)
		}
		if a.EnableCBT {
			args = append(args, "--enable-cbt")
		}
		return args
	}
	if a.Kind == "nutanix" {
		// The same reader the manager starts for a Nutanix VM
		// (nutanixKind.agentArgs), run next to the cluster.
		args := []string{"agent", "--nutanix", a.URL, "--vm", a.VM, "--nutanix-cred-stdin", "--manager", s.Manager, "--no-log-spool"}
		if a.Thumbprint != "" {
			args = append(args, "--nutanix-thumbprint", a.Thumbprint)
		}
		if a.Name != "" {
			args = append(args, "--name", a.Name)
		}
		if s.Self != "" {
			args = append(args, "--via-collector", s.Self)
		}
		return args
	}
	args := []string{"agent", "--vsphere", a.URL, "--vm", a.VM, "--vsphere-cred-stdin", "--manager", s.Manager, "--no-log-spool"}
	if a.Thumbprint != "" {
		args = append(args, "--vsphere-thumbprint", a.Thumbprint)
	}
	if a.Name != "" {
		args = append(args, "--name", a.Name)
	}
	if s.Self != "" {
		args = append(args, "--via-collector", s.Self)
	}
	if a.EnableCBT {
		args = append(args, "--enable-cbt")
	}
	if a.SkipUnused {
		args = append(args, "--skip-unused")
	}
	if a.NoCBT {
		args = append(args, "--no-cbt")
	}
	return args
}

// childEnv is this process's environment without any platform login, plus
// the enrollment secret the child needs to join the manager.
func (s *Supervisor) childEnv(enroll string) []string {
	var env []string
	for _, kv := range os.Environ() {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		switch strings.ToUpper(k) {
		case "VSPHERE_USER", "VSPHERE_PASS", "HCIMIG_VSPHERE_USER", "HCIMIG_VSPHERE_PASS",
			"NUTANIX_USER", "NUTANIX_PASS", "HCIMIG_NUTANIX_USER", "HCIMIG_NUTANIX_PASS",
			"SCP_ACCESS_KEY", "SCP_SECRET_KEY", "SCP_USER", "SCP_PASS", "HCIMIG_ENROLL", "HCIMIG_TOKEN", "HCIMIG_ADMIN_TOKEN", "HCIMIG_MANAGER_AT":
			continue
		}
		env = append(env, kv)
	}
	if enroll != "" {
		env = append(env, "HCIMIG_ENROLL="+enroll)
	}
	if s.at != "" {
		env = append(env, "HCIMIG_MANAGER_AT="+s.at)
	}
	return env
}

// ManagerAt: this collector or host reaches the manager at u now. The readers that it
// starts from now on begin there; those that run find it by themselves.
func (s *Supervisor) ManagerAt(u string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.at = u; u == s.Manager {
		s.at = ""
	}
}

func (s *Supervisor) run(e *entry) {
	backoff := s.BackoffMin
	defer func() {
		s.mu.Lock()
		s.signInFree(e)
		s.mu.Unlock()
	}()
	for attempt := 0; ; attempt++ {
		s.mu.Lock()
		if e.stopped {
			s.mu.Unlock()
			return
		}
		if wait, until := s.held(e); wait {
			// Its connection's sign-in was refused (not tried again until
			// the hold is over or a new sign-in arrives), or another
			// reader is trying it first.
			if !until.IsZero() && !e.refused {
				e.refused = true
				e.err = refusedText(e.spec.Connection, until, s.refusedSoon(e))
			}
			s.mu.Unlock()
			select {
			case <-e.stop:
				return
			case <-time.After(s.HoldPoll):
			}
			attempt--
			continue
		}
		if wait := s.turn(e); wait > 0 {
			s.mu.Unlock()
			select {
			case <-e.stop:
				return
			case <-time.After(wait):
			}
			attempt--
			continue
		}
		// Only a VM's first reader waits: one that ended by itself in the
		// middle of a cutover is needed now, and it had its memory before.
		if why := s.full(); why != "" && !e.spec.Ran && e.restarts == 0 {
			first := time.Since(s.shortAt) >= time.Hour // once for all that wait
			if first {
				s.shortAt = time.Now()
			}
			e.short, e.err = true, why
			s.signInFree(e)
			s.mu.Unlock()
			if first {
				s.Trace.Event(trace.Warn, "collector.attach", "VMs wait to be read: "+why, trace.F{"vm": e.spec.VM, "connection": e.spec.Connection, "error": why})
			}
			select {
			case <-e.stop:
				return
			case <-time.After(s.HoldPoll):
			}
			attempt--
			continue
		}
		if e.short {
			e.short, e.err = false, ""
		}
		s.starts = append(s.starts, time.Now())
		e.refused = false
		a := e.spec
		label := a.Name
		if label == "" {
			label = a.VM
		}
		enroll := s.Enroll
		var enrollErr error
		if s.EnrollFor != nil {
			s.mu.Unlock() // asks the manager: do not hold the lock
			enroll, enrollErr = s.EnrollFor(a)
			s.mu.Lock()
			if e.stopped {
				s.mu.Unlock()
				return
			}
		}
		spec := ChildSpec{Path: s.Exe, Args: s.Args(a), Env: s.childEnv(enroll), Stdin: []byte(a.User + "\n" + a.Password + "\n"), Label: "[" + label + "] "}
		f := trace.F{"vm": a.VM, "connection": a.Connection, "name": a.Name, "vsphere": a.URL, "attempt": attempt + 1}
		from := a.URL
		if a.Kind == "nutanix" {
			f = trace.F{"vm": a.VM, "connection": a.Connection, "name": a.Name, "kind": "nutanix", "prism": a.URL, "attempt": attempt + 1}
		}
		if a.Kind == "scp" {
			// Three lines, as scpKind.agentArgs gives them.
			auth := a.Auth
			if auth == "" {
				auth = "keys"
			}
			spec.Stdin = []byte(auth + "\n" + a.User + "\n" + a.Password + "\n")
			f = trace.F{"vm": a.VM, "connection": a.Connection, "name": a.Name, "kind": "scp", "scp": a.URL, "attempt": attempt + 1}
		}
		if a.Kind == "hyperv" {
			spec.Stdin, spec.StopViaStdin = nil, true
			f = trace.F{"vm": a.VM, "connection": a.Connection, "name": a.Name, "kind": "hyperv", "attempt": attempt + 1}
			from = "this Hyper-V host"
		}
		if s.EnrollFor != nil {
			f["enroll"] = "reader code"
		}
		sp := s.Trace.Step("collector.attach", f)
		var p Proc
		var err error
		if enrollErr != nil {
			err = fmt.Errorf("could not get a one-time enrolment code for the reader from the manager: %v", enrollErr)
		} else {
			p, err = s.Start(spec)
		}
		start := time.Now()
		var tail []string
		most := s.BackoffMax
		if err == nil {
			e.proc, e.running, e.since = p, true, start
		} else {
			e.err = "could not start the reader: " + err.Error()
			s.signInFree(e)
		}
		s.mu.Unlock()
		if err == nil {
			sp.EndMsg(nil, fmt.Sprintf("reading VM %s (%s) from %s", label, a.VM, from))
			s.announce()
			// A reader signs in first: one that is still up after
			// RefusedProbe was taken by the platform.
			up := time.AfterFunc(s.RefusedProbe, func() {
				s.mu.Lock()
				if e.running && e.proc == p {
					s.signInTaken(e)
				}
				s.mu.Unlock()
			})
			err = p.Wait()
			up.Stop()
			msg := EndWords(err, p.LastLine())
			tail = p.Tail()
			s.mu.Lock()
			e.running, e.proc = false, nil
			if e.ending {
				e.ending = false
				s.ending--
			}
			stopped := e.stopped
			if !stopped {
				e.err = trace.Redact(msg)
				e.restarts++
			}
			refusedUntil, soon := time.Time{}, false
			if !stopped && strings.Contains(msg, RefusedMark) {
				refusedUntil = s.signInRefused(e)
				soon = s.refusedSoon(e)
				e.refused = true
				e.err = refusedText(e.spec.Connection, refusedUntil, soon) + " (" + trace.Redact(msg) + ")"
			} else {
				s.signInFree(e)
			}
			s.mu.Unlock()
			s.announce()
			if stopped {
				return
			}
			if soon {
				s.Trace.Event(trace.Warn, "collector.attach", fmt.Sprintf("the platform refused the sign-in of connection %s (reader of VM %s), which it took before: one of its readers tries it again at %s",
					a.Connection, label, refusedUntil.UTC().Format("15:04:05 UTC")),
					trace.F{"vm": a.VM, "connection": a.Connection, "error": trace.Redact(msg), "retry_at": refusedUntil.UTC().Format(time.RFC3339)})
				backoff = s.BackoffMin
				continue
			}
			if !refusedUntil.IsZero() {
				// No restart loop with a sign-in the platform refuses.
				s.Trace.Event(trace.Error, "collector.attach", fmt.Sprintf("the platform refused the sign-in of connection %s (reader of VM %s): none of its readers tries it again before %s. Sign in again on the connection in hcimig",
					a.Connection, label, refusedUntil.UTC().Format("15:04 UTC")),
					trace.F{"vm": a.VM, "connection": a.Connection, "error": trace.Redact(msg), "retry_at": refusedUntil.UTC().Format(time.RFC3339)})
				backoff = s.BackoffMin
				continue
			}
			if time.Since(start) > s.StableAfter {
				backoff = s.BackoffMin
			}
			if strings.Contains(msg, GoneMark) {
				most = s.GoneMax
			}
		} else {
			sp.End(err)
		}
		if backoff > most {
			backoff = most
		}
		wake := make(chan struct{})
		s.mu.Lock()
		errText := e.err
		e.wake = wake
		s.mu.Unlock()
		said := ""
		if len(tail) > 1 {
			// What it wrote last, in the line itself, so that the cause (a
			// panic and its stack) can be read in the host's own log and
			// from the bundle (tailLines).
			said = fmt.Sprintf(". Its last %d lines of output:\n%s", len(tail), strings.Join(tail, "\n"))
		}
		s.Trace.Event(trace.Warn, "collector.attach", fmt.Sprintf("reader for VM %s stopped; starting it again in %s%s", label, backoff.Round(time.Second), said),
			trace.F{"vm": a.VM, "connection": a.Connection, "error": errText, "retry_in_s": int64(backoff.Seconds()), "last_lines": len(tail)})
		select {
		case <-e.stop:
			return
		case <-wake:
		case <-time.After(backoff):
		}
		s.mu.Lock()
		e.wake = nil
		s.mu.Unlock()
		backoff *= 2
	}
}

// ---------------------------------------------------------------------------
// Real children

type execProc struct {
	cmd   *exec.Cmd
	out   *lineWriter
	done  chan struct{}
	stdin io.WriteCloser // StopViaStdin
	once  sync.Once
}

func (p *execProc) Wait() error {
	err := p.cmd.Wait()
	close(p.done)
	return err
}

func (p *execProc) Stop() {
	if p.cmd.Process == nil {
		return
	}
	if p.stdin != nil {
		p.once.Do(func() {
			io.WriteString(p.stdin, "stop\n")
			p.stdin.Close()
		})
		go func() {
			select {
			case <-p.done:
			case <-time.After(45 * time.Minute): // a checkpoint merge can take long
				p.cmd.Process.Kill()
			}
		}()
		return
	}
	if runtime.GOOS == "windows" {
		p.cmd.Process.Kill()
		return
	}
	p.cmd.Process.Signal(os.Interrupt) // the child removes its snapshot first
	go func() {
		select {
		case <-p.done:
		case <-time.After(2 * time.Minute):
			p.cmd.Process.Kill()
		}
	}()
}

func (p *execProc) LastLine() string { return p.out.last() }
func (p *execProc) Tail() []string   { return p.out.lastLines() }

// ExecStarter starts real processes; their output lines go to out (nil:
// stderr) with the child's label in front.
func ExecStarter(out io.Writer) Starter {
	if out == nil {
		out = os.Stderr
	}
	return func(c ChildSpec) (Proc, error) {
		cmd := exec.Command(c.Path, c.Args...)
		cmd.Env = c.Env
		var stdin io.WriteCloser
		if c.StopViaStdin {
			var err error
			if stdin, err = cmd.StdinPipe(); err != nil {
				return nil, err
			}
		} else {
			cmd.Stdin = bytes.NewReader(c.Stdin)
		}
		lw := &lineWriter{prefix: c.Label, out: out}
		cmd.Stdout, cmd.Stderr = lw, lw
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &execProc{cmd: cmd, out: lw, done: make(chan struct{}), stdin: stdin}, nil
	}
}

type lineWriter struct {
	mu     sync.Mutex
	prefix string
	out    io.Writer
	buf    []byte
	lastL  string
	tail   []string
	tailN  int // bytes in tail
}

// tailLines, tailBytes: how much of a reader's last output is kept for the
// record of a reader that ended unexpectedly. The lab, release 144: a
// reader of the Hyper-V host service ended with a Go panic, and the host
// kept only its last line ("exit status 2: hcimig/cmd/hcimig/managed.go:621
// +0x9a5"); the panic message and the stack above it were kept nowhere
// (the service's standard error goes nowhere).
const (
	tailLines = 40
	tailBytes = 4 << 10
)

func (l *lineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(string(l.buf[:i]), "\r")
		l.buf = l.buf[i+1:]
		if line != "" {
			line = trace.Redact(line)
			l.lastL = line
			l.tail = append(l.tail, line)
			l.tailN += len(line) + 1
			for len(l.tail) > 1 && (len(l.tail) > tailLines || l.tailN > tailBytes) {
				l.tailN -= len(l.tail[0]) + 1
				l.tail = l.tail[1:]
			}
			fmt.Fprintf(l.out, "%s%s\n", l.prefix, line)
		}
	}
	if len(l.buf) > 64<<10 {
		l.buf = l.buf[:0]
	}
	return len(p), nil
}

func (l *lineWriter) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastL
}

func (l *lineWriter) lastLines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.tail...)
}
