package scp

// The ports a pass reads the VM's disks through.
//
// Opening one is a task on the platform that took 25 to 49 seconds on the lab
// (SCP 6.12.0), and the platform serves only so many disks at once: by default
// 10 of one datastore and 16 on one node, for every reader there is, other
// copies and the customer's backup among them. So a pass asks for the ports of
// the disks it reads and of no others, has a disk's port while it reads the
// disk, opens the next one's when a disk before it is nearly done, and gives
// a port back with the disk's last block. A pass that reads little of each
// disk, as a final copy does, opens several at once and does not wait for one
// after the other.
//
// The platform holds each disk to a rate of its own. A long copy therefore reads
// several at once where that brings more (transfer.OpenAhead): the port of one
// more is opened while the others are read. A disk that stands still meanwhile
// keeps its port for some minutes, unless another disk needs one.
//
// A refusal does not end the pass. It may be the limit, used up for the
// moment: it is told once, the platform is asked again, and the disks that have
// their port are read meanwhile. As long as no read waits for the port, it is
// asked less and less often: what it refuses is a failed task in its list.
//
// Until 2026-12-24 a pass opened the ports of all disks of the VM before it
// read the first byte, those of the disks that the job leaves out as well, and
// one refusal ended it: a cluster node with a shared disk, which the platform
// hands to nobody, could not be copied at all.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nbd"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	// portsAtOnce: the most ports a pass has at one time.
	portsAtOnce = 4
	// portPauseMost: the longest pause before the platform is asked again;
	// aheadPauseMost: for a port that no read waits for.
	portPauseMost  = time.Minute
	aheadPauseMost = 15 * time.Minute
	// dialTries: a port that takes no connection this often is given back; a
	// disk that never had one ends its pass then.
	dialTries = 3
)

// SourceDisk is one disk of the snapshot, read through its port.
type SourceDisk struct {
	s          *SourceSession
	id         string
	checkpoint string
	recorded   int64 // its size in the platform's record
	noHints    bool  // which areas hold data is not asked
	// newRecord: its writes are recorded only since this copy. An earlier
	// checkpoint is one of the VM, and what the platform answers from it says
	// nothing of a disk that came later, in the slot of another (same id).
	newRecord bool

	allocMu   sync.Mutex
	alloc     []transfer.Extent
	allocOK   bool
	allocSize int64 // the size of the disk that alloc was asked for

	// Under s.mu. port belongs to whoever works on it (busy).
	at      int // its place among those the pass reads; -1: the job leaves it out
	info    inventory.Disk
	looked  bool // what lies on it is known
	port    DiskPort
	conn    DiskConn
	busy    chan struct{} // closed when the work on its port is over; nil: there is none
	err     error         // why it gets no port
	resized error         // for the next read: the new VM was told another size
	had     bool          // it had a port in this pass
	told    bool          // that the platform refused it one is in the record
	since   time.Time     // a read waits for its port since then
	broke   int           // links that broke in a row, without a read between them
	deaf    int           // connections in a row that its port did not take
	known   bool          // the platform said what was written since the last copy
	asks    int64         // that many bytes
	read    int64         // the bytes read so far
	from    time.Time     // it is read since then; zero: not now
	ran     time.Duration // and was so long before
	rests   bool          // the copy of it stands still (Rests)
	used    time.Time     // when its port was opened, asked for or read through
	done    bool          // the new VM has it whole (EndRead)
}

// PortService names the switch without which a cluster hands out no disk. The
// vendor's guide for backup products lists it as a step to do; what a cluster
// answers while it is off is not known.
const PortService = "on that HCI, System > Port Management, \"Agentless backup data transfer service\" must be enabled"

// linkError: the platform gave a port, and it cannot be connected to.
type linkError struct {
	addr string
	err  error
}

func (e *linkError) Error() string {
	return fmt.Sprintf("the disk's port %s on the cluster node: %v (the reader must reach the cluster's nodes on the ports the platform hands out; %s)", e.addr, e.err, PortService)
}
func (e *linkError) Unwrap() error { return e.err }

// ready returns the connection to the disk's port, once there is one.
func (d *SourceDisk) ready(ctx context.Context) (DiskConn, error) {
	s := d.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		switch {
		case s.closed:
			return nil, errors.New("scp: the disk is closed")
		case d.resized != nil:
			err := d.resized
			d.resized = nil
			return nil, err
		case d.conn != nil:
			return d.conn, nil
		case d.busy == nil && d.err != nil:
			return nil, d.err
		case d.busy == nil:
			d.work(d.open)
		}
		if d.since.IsZero() {
			d.since = time.Now()
		}
		over := d.busy
		s.mu.Unlock()
		select {
		case <-over:
		case <-ctx.Done():
		}
		s.mu.Lock()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
}

// work does something with the disk's port beside the reads, one thing at a
// time. s.mu held, and the session not closed.
func (d *SourceDisk) work(do func()) {
	over := make(chan struct{})
	d.busy = over
	d.s.works.Add(1)
	go func() {
		defer d.s.works.Done()
		do()
		d.s.mu.Lock()
		d.busy = nil
		d.s.mu.Unlock()
		close(over)
	}()
}

// open gets the disk a port and a connection to it. As long as no read waits
// for the disk, or others are read meanwhile, the platform is asked again and
// again; from then on for PortWait.
func (d *SourceDisk) open() {
	s, pause, links := d.s, d.s.o.PortEvery, 0
	for {
		err := d.try()
		if err == nil {
			return
		}
		var le *linkError
		link := errors.As(err, &le)
		if link {
			links++
		}
		s.mu.Lock()
		closed, since, had := s.closed, d.since, d.had
		if !since.IsZero() && !link && !silent(err) {
			s.makeRoom(time.Now())
		}
		if since.Before(s.read) && !since.IsZero() {
			since = s.read
		}
		s.mu.Unlock()
		if closed {
			return
		}
		if waited := time.Since(since); !since.IsZero() && (waited >= s.o.PortWait || links >= dialTries && !had) {
			if !link {
				if err = d.refused(err, waited); err == nil {
					return
				}
			}
			s.mu.Lock()
			d.err = transfer.Final(fmt.Errorf("VM %s, disk %s: %w", s.Server.Name, d.id, err))
			s.mu.Unlock()
			return
		}
		d.tell(err)
		if !s.pause(pause) {
			return
		}
		if pause *= 2; pause > portPauseMost {
			pause = portPauseMost
		}
	}
}

// tell writes into the record that the disk has no port yet, once.
func (d *SourceDisk) tell(err error) {
	s := d.s
	s.mu.Lock()
	told := d.told || s.closed
	d.told = true
	s.mu.Unlock()
	var le *linkError
	switch {
	case told:
	case errors.As(err, &le) || silent(err):
		s.logf("disk %s: %v; trying again", d.id, err)
	default:
		s.logf("the platform gave no port for disk %s (%v). It serves only so many disks at once: it is asked again, and the disks that have their port are read meanwhile", d.id, err)
	}
}

// ahead: one try for a port that the copy has use for and does not wait for.
func (d *SourceDisk) ahead() {
	s := d.s
	err := d.try()
	if err == nil {
		return
	}
	if d.port.ID != "" { // nobody reads through it: the next try may get one that takes a connection
		s.back(openPort{d.id, d.port.ID})
		d.port = DiskPort{}
	}
	d.tell(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.askPause *= 2; {
	case s.askPause == 0:
		s.askPause = s.o.PortEvery
	case s.askPause > aheadPauseMost:
		s.askPause = aheadPauseMost
	}
	s.askAt, s.no = time.Now().Add(s.askPause), d
}

// asks opens a port for d beside the reads, if the pass may have one more and
// the platform can be asked. s.mu held.
func (s *SourceSession) asks(d *SourceDisk, now time.Time) bool {
	switch {
	case !d.idle() || s.has() >= portsAtOnce || now.Before(s.askAt):
		return false
	case s.no == d: // it may be this disk that the platform never hands out: another one first
		s.no = nil
		return false
	}
	d.used = now
	d.work(d.ahead)
	return true
}

// try: a port, where the disk has none, a connection to it, and with the first
// one a look at the disk.
func (d *SourceDisk) try() error {
	s := d.s
	// Not ended by Close: a port whose number is not known here could not be
	// given back.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	t0 := time.Now()
	if d.port.ID == "" {
		port, err := s.c.OpenDisk(ctx, s.vm, d.id, s.snap, s.kit, s.tls != nil)
		if err != nil {
			s.count("ports_refused")
			if port.ID != "" {
				s.back(openPort{d.id, port.ID}) // a task that failed may have left one
			}
			return err
		}
		trace.Secret(port.Token)
		d.port, d.deaf = port, 0
	}
	conn, err := s.o.DialDisk(ctx, d.port.Addr(), nbd.Options{Token: d.port.Token, TLS: s.tls, SkipZero: true})
	if err != nil {
		err = &linkError{d.port.Addr(), err}
		if d.deaf++; d.deaf >= dialTries {
			// The node behind it may be gone. The next try asks for a new one.
			s.back(openPort{d.id, d.port.ID})
			d.port = DiskPort{}
		}
		return err
	}
	took := time.Since(t0)
	s.took("open_ports", t0)
	if err := d.look(conn); err != nil {
		conn.Close()
		return &linkError{d.port.Addr(), err}
	}
	s.mu.Lock()
	told := d.told
	d.conn, d.had, d.deaf, d.since, d.told, d.used = conn, true, 0, time.Time{}, false, time.Now()
	s.askAt, s.askPause, s.no = time.Time{}, 0, nil
	if all := ", " + strings.Join(s.nodes, ", ") + ", "; !strings.Contains(all, ", "+d.port.Host+", ") {
		s.nodes = append(s.nodes, d.port.Host)
	}
	if took > s.slowest {
		s.slowest = took
	}
	s.mu.Unlock()
	if told {
		s.logf("disk %s has its port now", d.id)
	}
	return nil
}

// watched notices a link that breaks under the look at a disk: what could not
// be read then is not known, and not "nothing".
type watched struct {
	DiskConn
	broke error
}

func (w *watched) ReadAt(p []byte, off int64) (int, error) {
	n, err := w.DiskConn.ReadAt(p, off)
	if err != nil && !answered(w.DiskConn, n, off, err) {
		w.broke = err
	}
	return n, err
}

// answered: err is the server's answer, or the end of the disk, and not a link
// that broke.
func answered(c DiskConn, n int, off int64, err error) bool {
	var ne *nbd.Error
	return err == io.EOF && off+int64(n) >= c.Size() || errors.As(err, &ne)
}

// look: how large the disk is and what lies on it, from its first connection.
func (d *SourceDisk) look(conn DiskConn) error {
	s := d.s
	s.mu.Lock()
	looked := d.looked
	s.mu.Unlock()
	if looked {
		return nil
	}
	size := conn.Size()
	if size <= 0 {
		return errors.New("it reports no size")
	}
	t0 := time.Now()
	w := &watched{DiskConn: conn}
	table, esp, bootable, biosBoot := inventory.ProbeDisk(w, 512)
	enc := inventory.ProbeEncrypted(w, 512)
	if w.broke != nil {
		return w.broke
	}
	s.took("probe", t0)
	s.mu.Lock()
	d.looked = true
	d.info.Table, d.info.HasESP, d.info.Bootable, d.info.BIOSBoot, d.info.Encrypted = table, esp, bootable, biosBoot, enc
	if size != d.info.Size {
		// The port is the truth about what can be read. The next pass knows.
		s.c.portSizes.Store(s.vm+"/"+d.id, portSize{d.recorded, size})
		if s.opened {
			d.resized = fmt.Errorf("disk %s has %d bytes where it is read, and the platform's record said %d: the copy begins again with the right size", d.id, size, d.info.Size)
		}
		d.info.Size = size
	}
	info := d.info
	s.mu.Unlock()
	if s.o.Found != nil {
		s.o.Found(info)
	}
	return nil
}

// portSize: a disk whose port says another size than the platform's record.
type portSize struct{ record, port int64 }

// refused says why the disk has no port, for whoever has to act on it. What
// the platform answers for a disk that it never hands out, and what when its
// limit is used up, is not documented; another disk of the VM tells the two
// apart, when it gets a port and this one is refused once more after that. nil:
// it has one now.
func (d *SourceDisk) refused(err error, waited time.Duration) error {
	if silent(err) {
		return err // no refusal; the manager tries again as after a lost connection
	}
	s := d.s
	var other *SourceDisk
	s.mu.Lock()
	for _, o := range s.order {
		if o != d && o.had && !d.had && (other == nil || other.conn != nil || other.busy != nil && o.busy == nil) {
			other = o
		}
	}
	if other != nil && other.busy != nil { // its port is being given back, most often
		over := other.busy
		s.mu.Unlock()
		select {
		case <-over:
		case <-s.ctx.Done():
		case <-time.After(s.o.PortWait + time.Minute):
		}
		s.mu.Lock()
		if other.busy != nil {
			other = nil
		}
	}
	var over chan struct{}
	if other != nil && other.conn != nil && !s.closed {
		other.giveBack() // the pass ends here: nobody reads it any more
		over = other.busy
	}
	s.mu.Unlock()
	if over != nil {
		<-over
	}
	if other != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		port, oerr := s.c.OpenDisk(ctx, s.vm, other.id, s.snap, s.kit, s.tls != nil)
		if port.ID != "" {
			s.back(openPort{other.id, port.ID})
		}
		if oerr == nil {
			var le *linkError
			if err = d.try(); err == nil || silent(err) || errors.As(err, &le) {
				return err
			}
			return fmt.Errorf("the platform gives no port to read this disk (%w), and gave one for disk %s right after: it is this disk. A disk that is shared with other VMs, a physical disk or a USB disk is never handed to a reader from outside. Leave it out (\"Disks to copy\") and copy again", err, other.id)
		}
	}
	return fmt.Errorf("%s: the platform gave no port to read this disk within %s (%w). It serves only so many disks at once, for every reader there is, and a backup or other copies may have them all. If nothing else reads there: %s; or this is a disk that is never handed to a reader (shared with other VMs, physical, USB), to be left out (\"Disks to copy\")", transfer.HeldText, waited.Round(time.Second), err, PortService)
}

// silent: SCP did not answer at all: its services restart, or the line to it is
// down.
func silent(err error) bool {
	var na *NoAnswerError
	return errors.As(err, &na)
}

// back gives a port back to the platform; one that it does not take now is
// tried once more at Close.
func (s *SourceSession) back(p openPort) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	t0 := time.Now()
	err := s.c.CloseDisk(ctx, p.id)
	s.took("close_ports", t0)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.unclosed = append(s.unclosed, p)
		return
	}
	s.askAt = time.Time{} // the platform has one more to give
}

// giveBack closes the port of a disk that is connected. s.mu held, no work on
// it under way, and the session not closed.
func (d *SourceDisk) giveBack() {
	conn, id := d.conn, d.port.ID
	d.conn, d.port = nil, DiskPort{}
	d.work(func() {
		conn.Close()
		d.s.back(openPort{d.id, id})
	})
}

// lost: the link to the port broke under a read. The port and its token last as
// long as the pass, so it is connected to again.
func (d *SourceDisk) lost(conn DiskConn, err error) {
	s := d.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || d.conn != conn {
		return // another read saw it first
	}
	d.conn = nil
	if d.broke < 20 {
		d.broke++
	}
	wait := time.Duration(d.broke) * s.o.PortEvery / 10
	d.work(func() {
		conn.Close()
		s.logf("disk %s: the connection to its port broke (%v); connecting again in %s", d.id, err, wait)
		if s.pause(wait) {
			d.open()
		}
	})
}

// did: a read of n bytes that began at t came through.
func (d *SourceDisk) did(n int, t time.Time) {
	s, now := d.s, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	d.broke, d.done, d.used, s.read = 0, false, now, now
	d.read += int64(n)
	if d.rests {
		return // it was asked for before
	}
	if d.from.IsZero() {
		d.from = t
	}
	if d.readFor(now) >= time.Second && now.Sub(s.arranged) >= time.Second {
		s.arrange(d, now)
	}
}

// readFor: how long the disk was read so far, without the times at which it stood
// still. s.mu held.
func (d *SourceDisk) readFor(now time.Time) time.Duration {
	if d.from.IsZero() {
		return d.ran
	}
	return d.ran + now.Sub(d.from)
}

// SharedStorage: a port answers several reads at once, out of storage that the
// cluster's other VMs use too. How many is found while the copy runs
// (transfer.SharedStorage).
func (d *SourceDisk) SharedStorage() {}

// ComesAs: the copy comes to the disks in this order (transfer.OpenAhead).
func (d *SourceDisk) ComesAs(place int) {
	s := d.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if d.at < 0 {
		return
	}
	d.at = place
	sort.SliceStable(s.order, func(a, b int) bool { return s.order[a].at < s.order[b].at })
}

// Ready: the disk has its port, or gets one beside the reads of the others
// (transfer.OpenAhead).
func (d *SourceDisk) Ready(ask bool) (yes, soon bool) {
	s, now := d.s, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return false, false
	case d.conn != nil || d.err != nil || d.resized != nil: // what is wrong, the next read says
		return true, true
	case d.busy != nil:
		return false, true
	case !ask:
		return false, false
	case s.has() >= portsAtOnce:
		return false, d.idle() && s.makeRoom(now)
	}
	return false, s.asks(d, now)
}

// makeRoom gives back the port that was of no use for the longest time, for
// another disk. s.mu held.
func (s *SourceSession) makeRoom(now time.Time) bool {
	var out *SourceDisk
	for _, o := range s.order {
		// The last blocks of a disk that has just come to a stop are still read.
		if o.conn != nil && o.busy == nil && o.from.IsZero() && now.Sub(o.used) > s.slowest && (out == nil || o.used.Before(out.used)) {
			out = o
		}
	}
	if out == nil || s.closed {
		return false
	}
	out.giveBack()
	return true
}

// Rests: the copy of this disk stands still, or goes on (transfer.OpenAhead).
func (d *SourceDisk) Rests(yes bool) {
	s, now := d.s, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	d.rests, d.used = yes, now
	if yes {
		d.ran, d.from = d.readFor(now), time.Time{}
	}
}

// What the platform gives a reader of one disk, unless it was set otherwise:
// 800 Mbit/s (the vendor's guide; 8 to 2400).
const usualLimit = 100e6

// EndRead: the new VM has the disk whole (transfer.ReadEnder).
func (d *SourceDisk) EndRead() {
	s, now := d.s, time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	d.done, d.ran, d.from = true, d.readFor(now), time.Time{}
	if secs := d.ran.Seconds(); d.read >= 8<<30 && !s.toldLimit {
		if r := float64(d.read) / secs; r > 0.92*usualLimit && r < 1.05*usualLimit {
			s.toldLimit = true
			s.logf("disk %s was read at %s MB/s. That is what the platform gives a reader of one disk unless it was set otherwise (800 Mbit/s): on HCI, System > Port Management, \"Agentless backup data transfer service\"", d.id, trace.Num(r/1e6, 0))
		}
	}
	s.arrange(d, now)
}

// left: the bytes that this pass still reads of the disk, as far as is known.
func (d *SourceDisk) left() float64 {
	n := d.info.Size
	if d.known {
		n = d.asks
	}
	if n -= d.read; n < 0 || d.done {
		n = 0
	}
	return float64(n)
}

// arrange opens the ports of the disks that the copy comes to soon, and gives
// those back that it is through with or does not come to for long. cur was read
// just now. s.mu held.
func (s *SourceSession) arrange(cur *SourceDisk, now time.Time) {
	if s.closed || cur.at < 0 {
		return
	}
	s.arranged = now
	if secs := cur.readFor(now).Seconds(); cur.read > 0 && secs > 0 {
		s.rate = float64(cur.read) / secs
	}
	var reads []float64 // what is left of each disk that is read: another one comes after it
	for _, d := range s.order {
		if d.done && d.conn != nil && d.busy == nil {
			d.giveBack()
		}
		if d == cur || !d.from.IsZero() {
			reads = append(reads, d.left())
		}
	}
	soon := 2 * s.slowest.Seconds() * s.rate // bytes
	idle := 5*s.slowest + 3*s.o.PortEvery    // a port that is asked for and not read through yet
	for _, d := range s.order {
		if d == cur || d.done || !d.from.IsZero() {
			continue
		}
		sort.Float64s(reads)
		switch before := reads[0]; { // what is read there before the copy comes to d
		case before <= soon:
			s.asks(d, now)
		case before > 5*soon && soon > 0 && d.conn != nil && d.busy == nil && now.Sub(d.used) > idle:
			d.giveBack()
		}
		reads[0] += d.left()
	}
}

// idle: the disk has no port and none is being opened for it, and it may have
// one. s.mu held.
func (d *SourceDisk) idle() bool {
	return d.conn == nil && d.busy == nil && d.err == nil && !d.done
}

// has: how many ports the pass has, those being opened or closed among them.
// s.mu held.
func (s *SourceSession) has() (n int) {
	for _, d := range s.order {
		if d.conn != nil || d.busy != nil {
			n++
		}
	}
	return n
}

// openNow opens the ports of these disks, as far as they have none.
func (s *SourceSession) openNow(disks []*SourceDisk) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range disks {
		if d.idle() && s.has() < portsAtOnce {
			d.work(d.open)
		}
	}
}

// letGo gives the ports of these disks back and waits until that is done.
func (s *SourceSession) letGo(disks []*SourceDisk) {
	var over []chan struct{}
	s.mu.Lock()
	for _, d := range disks {
		if d.conn != nil && d.busy == nil && !s.closed {
			d.giveBack()
		}
		if d.busy != nil {
			over = append(over, d.busy)
		}
	}
	s.mu.Unlock()
	for _, c := range over {
		<-c
	}
}

// findBoot says which of the disks that the pass reads starts the system: the
// first one of the VM's configuration, unless only another one looks bootable.
// So most VMs need one port before the first byte is read.
func (s *SourceSession) findBoot(ctx context.Context) (int, error) {
	if len(s.order) == 0 {
		return 0, nil
	}
	if s.o.Short {
		s.openNow(s.order)
	}
	if _, err := s.order[0].ready(ctx); err != nil || s.order[0].Info().Bootable {
		return 0, err
	}
	for i := 1; i < len(s.order); i += portsAtOnce - 1 {
		some := s.order[i:]
		if len(some) > portsAtOnce-1 {
			some = some[:portsAtOnce-1]
		}
		s.openNow(some)
		for j, d := range some {
			if _, err := d.ready(ctx); err != nil {
				return 0, err
			}
			if d.Info().Bootable {
				return i + j, nil
			}
		}
		if len(s.order) > portsAtOnce {
			s.letGo(some)
		}
	}
	return 0, nil
}

// setOrder puts the disk that starts the system first, and tells m the disks.
func (s *SourceSession) setOrder(m *inventory.Machine, boot int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) > 0 {
		s.order[boot].info.Boot = true
	}
	byID := map[string]*SourceDisk{}
	for _, d := range s.disks {
		byID[d.id] = d
		m.Disks = append(m.Disks, d.info)
	}
	m.Disks = inventory.OrderBootFirst(m.Disks)
	s.order = nil
	for _, di := range m.Disks {
		d := byID[di.Path]
		d.info = di
		s.Disks = append(s.Disks, d)
		if d.at >= 0 {
			d.at = len(s.order)
			s.order = append(s.order, d)
		}
	}
	s.opened = true
}

// pause waits; false: the session was closed meanwhile.
func (s *SourceSession) pause(d time.Duration) bool { return sleep(s.ctx, d) == nil }

// took adds to the time that a part of the pass took on the platform, count to
// how often something happened.
func (s *SourceSession) took(part string, since time.Time) {
	s.mu.Lock()
	s.timings[part] += time.Since(since).Milliseconds()
	s.mu.Unlock()
}

func (s *SourceSession) count(what string) {
	s.mu.Lock()
	s.timings[what]++
	s.mu.Unlock()
}

// Timings: how long each part of the pass took on the platform so far, in
// milliseconds, added up where several ran at once (for the step record: this
// is time that a cutover spends beside reading).
func (s *SourceSession) Timings() map[string]int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]int64, len(s.timings))
	for k, v := range s.timings {
		out[k] = v
	}
	return out
}

// keptBack: disks of a VM that the platform hands to no reader from outside
// (its manual for agentless backup), by id, and what they are.
type keptBack []struct{ id, what string }

func (s Server) keptDisks() (out keptBack) {
	for _, d := range s.Disks {
		what := ""
		switch d.Kind {
		case "share_disk":
			what = "a disk shared with other VMs"
		case "physical_disk", "rdm_disk":
			what = "a physical disk given to the VM"
		default:
			continue
		}
		out = append(out, struct{ id, what string }{d.ID, what + ", which the platform hands to no reader from outside"})
	}
	return out
}

func (k keptBack) what(id string) string {
	for _, d := range k {
		if strings.EqualFold(d.id, id) {
			return d.what
		}
	}
	return ""
}

func (k keptBack) notes() (out []string) {
	for _, d := range k {
		out = append(out, fmt.Sprintf("disk %s is not copied: it is %s", d.id, d.what))
	}
	return out
}

func nameIn(l []string, name string) bool {
	for _, x := range l {
		if strings.EqualFold(x, name) {
			return true
		}
	}
	return false
}
