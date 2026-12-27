package manager

// When the manager cannot write down what it does.
//
// The data disk is full, was set read-only, or is gone. Until 2026-12-24 a
// failed write was logged and counted as written: the order to shut a source
// down went out, and a manager that was started again (as a person does who
// makes room) came back with the state from before the cutover, with a source
// that was off and a new VM it knew nothing of. Now:
//
//   - what is not on disk does not count as written (saver.saved);
//   - orders that change a machine for good wait in their queue, with what
//     was ordered after them (lasting, ordersOnDisk), and a new VM is not
//     started (orderStart): copies and everything else go on;
//   - every page says it (notices), the notifications tell it once, and once
//     that it is over;
//   - the write is tried again every saveRetry, and what waited then goes out
//     by itself.
//
// So that it does not come to that, the free room of the data disk is looked
// at once a minute and said when it gets low.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"hcimig/internal/trace"
)

// Tests shorten these.
var (
	// flushLimit: how long somebody waits for one write. Under the time after
	// which a node gives its poll up (60 s, of which the poll itself takes 20).
	flushLimit = 30 * time.Second
	// saveRetry: a write that failed is tried again after this.
	saveRetry = 3 * time.Second
	// startWait: how long the start of a new VM waits for the disk before it
	// fails, with the source off already.
	startWait = 10 * time.Minute
	// roomFloor: less than this free on the data disk is said, on a small disk
	// less than a fifth of it (roomWanted); a notice goes away at half as much
	// again.
	roomFloor int64 = 1 << 30
	roomEvery       = time.Minute
	// freeRoom: the bytes free for the manager on the disk of a folder, and how
	// many that disk has in all.
	freeRoom = freeRoomOf
)

var (
	errStateClosed = errors.New("the manager is ending")
	errStateSlow   = errors.New("the data disk did not answer for " + (30 * time.Second).String())
)

// errStateWrite: the state is not on the data disk.
type errStateWrite struct{ err error }

func (e errStateWrite) Error() string {
	return "the manager cannot write its state to its data disk (" + e.err.Error() + ")"
}
func (e errStateWrite) Unwrap() error { return e.err }

// stateNotWritten: a write failed (first: the one before it did not).
// Without m.mu.
func (m *Manager) stateNotWritten(err error, first bool) {
	time.AfterFunc(saveRetry, func() {
		select {
		case m.sv.kick <- struct{}{}:
		default:
		}
	})
	if !first {
		return
	}
	m.tr.Event(trace.Error, "state.write", "the state could not be written to the data disk: "+err.Error()+". It is tried again every "+saveRetry.String()+"; until it works, orders that change a machine for good (the final copy of a cutover, shutting a source down, starting a new VM) wait", trace.F{"folder": filepath.Join(m.cfg.DataDir, stateDir)})
	m.notify("problem", "manager.state-not-written", nil, "The manager cannot write to its data disk ("+err.Error()+"). Cutovers and other orders that change a machine wait until it can; copies go on. Free some room on that disk, or repair it: the manager then goes on by itself")
}

// stateWrittenAgain: a write went well after some that failed (since: when
// that began). What waited goes out. Without m.mu.
func (m *Manager) stateWrittenAgain(since time.Time) {
	took := time.Since(since).Round(time.Second)
	m.tr.Event(trace.Info, "state.write", fmt.Sprintf("the state is on the data disk again (it could not be written for %s); the orders that waited go out now", took), nil)
	m.notify("problem", "manager.state-written", nil, fmt.Sprintf("The manager writes to its data disk again (it could not for %s). What waited goes on by itself", took))
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.Nodes {
		if len(n.queue) > 0 || len(n.given) > 0 {
			select {
			case n.wake <- struct{}{}:
			default:
			}
		}
	}
}

// ordersOnDisk: up to which order of n (by its number) all may go out. An
// order that changes a machine for good leaves only once the state that gave
// it is on disk; when that cannot be written it stays in its queue, with what
// was ordered after it. m.mu held; let go while the disk is waited for.
func (m *Manager) ordersOnDisk(n *Node) int64 {
	all := m.orderNo
	if !n.lastingWaits() || m.onDisk() {
		return all
	}
	gen := m.gen
	m.mu.Unlock()
	err := m.flushWait(gen)
	m.mu.Lock()
	if err != nil {
		return 0
	}
	return all
}

// lastingWaits: n has such an order that did not go out yet. m.mu held.
func (n *Node) lastingWaits() bool {
	for i := range n.queue {
		if lasting(n.queue[i]) {
			return true
		}
	}
	return false
}

// startOnDisk waits until the state of generation gen is on disk, for as long
// as the start of a new VM can wait. Not under m.mu.
func (m *Manager) startOnDisk(gen uint64) error {
	for end := time.Now().Add(startWait); ; {
		err := m.flushWait(gen)
		if err == nil || !time.Now().Before(end) {
			return err
		}
		time.Sleep(saveRetry)
	}
}

// roomWanted: how much of a disk of this size (0: not known) is to stay free.
func roomWanted(size int64) int64 {
	if n := size / 5; n > 0 && n < roomFloor {
		return n
	}
	return roomFloor
}

// largerDisk: the size in GB that a data disk of size bytes should be given.
func largerDisk(size int64) int64 {
	if n := 2 * ((size + 1<<30 - 1) >> 30); n > 5 {
		return n
	}
	return 5
}

// inOwnVM: this manager runs in a VM started from the hcimig image. Not to be
// asked with m.mu held: a change of the network holds the settings for seconds
// (roomTick keeps the answer in ownVM).
func (m *Manager) inOwnVM() bool {
	_, err := os.Stat(m.netEnv().modeFile)
	return err == nil
}

// growDataDisk takes a data disk that was made larger on the platform into use
// to its end, while the manager runs (bootimg, data-disk).
func growDataDisk() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	exec.CommandContext(ctx, "/usr/lib/hcimig/data-disk", "grow").Run()
}

// roomTick looks at the free room of the data disk, in its own goroutine: a
// disk that is gone may not answer. When it is short of room the manager first
// does what it can by itself: a disk that was made larger is used to its end,
// and the oldest logs go (logStore.limit). m.mu held.
func (m *Manager) roomTick(now time.Time) {
	if now.Sub(m.roomAt) < roomEvery || !m.roomAsking.CompareAndSwap(false, true) {
		return
	}
	m.roomAt = now
	look := freeRoom
	go func() {
		defer m.roomAsking.Store(false)
		own := m.inOwnVM()
		free, size, err := look(m.cfg.DataDir)
		if err == nil && free < roomWanted(size) {
			before := size
			if own && !m.cfg.DataInMemory {
				growDataDisk()
			}
			m.store.enforce()
			free, size, err = look(m.cfg.DataDir)
			if err == nil && size > before {
				m.tr.Event(trace.Info, "state.room", "the data disk was made larger on its platform and is used to its end now: "+humanBytes(free)+" of "+humanBytes(size)+" are free", trace.F{"free": free, "size": size, "size_before": before, "folder": m.cfg.DataDir})
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.ownVM = own
		if err != nil {
			return // not known: nothing is said
		}
		was := m.roomLow
		want := roomWanted(size)
		if m.roomLow, m.roomSize = 0, size; free < want || was > 0 && free < want*3/2 {
			m.roomLow = free + 1 // 0: enough
		}
		if m.roomLow > 0 && was == 0 {
			m.tr.Event(trace.Warn, "state.room", "the data disk has only "+humanBytes(free)+" of "+humanBytes(size)+" left, with the oldest logs gone already: when it is full, cutovers wait", trace.F{"free": free, "size": size, "folder": m.cfg.DataDir})
			said, _ := m.roomSaid()
			m.notify("problem", "manager.data-disk-low", nil, said)
		}
	}()
}

// stateNotices: what the pages say of the data disk. m.mu held.
func (m *Manager) stateNotices() (out []Notice) {
	m.sv.mu.Lock()
	err, since := m.sv.err, m.sv.since
	m.sv.mu.Unlock()
	if err != nil && !errors.Is(err, errStateClosed) {
		at := clockAt(since)
		do, doTH := "Free some room on that disk, or repair it", "ให้เพิ่มที่ว่างบนดิสก์นั้นหรือแก้ดิสก์"
		if m.ownVM { // nobody can delete a file there
			do, doTH = "If that disk is full, make it larger on the platform; if it has a fault, repair it", "ถ้าดิสก์เต็ม ให้ขยายดิสก์บนแพลตฟอร์ม ถ้าดิสก์มีปัญหา ให้แก้ไข"
		}
		out = append(out, Notice{ID: "state-not-written",
			Text:   "The manager cannot write to its data disk since " + at + " (" + err.Error() + "). Copies go on; cutovers and other orders that change a machine wait. " + do + ": the manager then goes on by itself. Do not restart the manager before that: it would come back with what it knew at " + at + ".",
			TextTH: "manager เขียนลงดิสก์ข้อมูลของตัวเองไม่ได้ตั้งแต่ " + at + " (" + err.Error() + ") การคัดลอกยังทำต่อ แต่ Cutover และคำสั่งอื่นที่เปลี่ยนเครื่องจะรอ " + doTH + " แล้ว manager จะทำต่อเอง อย่าเพิ่งรีสตาร์ต manager ไม่อย่างนั้นจะกลับมาพร้อมข้อมูล ณ เวลา " + at})
	} else if m.roomLow > 0 {
		text, th := m.roomSaid()
		out = append(out, Notice{ID: "data-disk-low", Text: text, TextTH: th})
	}
	return out
}

// roomSaid: what is said of a data disk that is short of room, and what to do
// about it, in English and Thai. m.mu held.
func (m *Manager) roomSaid() (en, th string) {
	free, size := humanBytes(m.roomLow-1), humanBytes(m.roomSize)
	gb := fmt.Sprint(largerDisk(m.roomSize))
	switch {
	case !m.ownVM:
		return "The disk with the manager's data (" + m.cfg.DataDir + ") has only " + free + " of " + size + " left. When it is full, cutovers wait. Delete files on that disk that nobody needs any more.",
			"ดิสก์ที่เก็บข้อมูลของ manager (" + m.cfg.DataDir + ") เหลือเพียง " + free + " จาก " + size + " ถ้าเต็ม Cutover จะรอ ให้ลบไฟล์ที่ไม่ใช้แล้วบนดิสก์นั้น"
	case m.cfg.DataInMemory:
		return "This manager has no data disk, and the memory that holds its data has only " + free + " of " + size + " left. When it is full, cutovers wait. Finish the machines under way first. Then add an empty disk of 5 GB to this VM and restart it: the manager starts anew, and from then on keeps its data.",
			"manager นี้ไม่มีดิสก์ข้อมูล และหน่วยความจำที่เก็บข้อมูลเหลือเพียง " + free + " จาก " + size + " ถ้าเต็ม Cutover จะรอ ให้ย้ายเครื่องที่ค้างอยู่ให้เสร็จก่อน แล้วเพิ่มดิสก์เปล่า 5 GB ให้ VM นี้และรีสตาร์ต manager จะเริ่มใหม่จากศูนย์ และเก็บข้อมูลไว้ตั้งแต่นั้น"
	}
	return "The manager's data disk has only " + free + " of " + size + " left. When it is full, cutovers wait. To make it larger: when no cutover runs, shut this manager's VM down, set its data disk to " + gb + " GB or more on the platform, and start it again. The manager then uses the new size. Nothing is lost.",
		"ดิสก์ข้อมูลของ manager เหลือเพียง " + free + " จาก " + size + " ถ้าเต็ม Cutover จะรอ วิธีขยาย: ช่วงที่ไม่มี Cutover ให้ปิด VM ของ manager ตั้งขนาดดิสก์ข้อมูลบนแพลตฟอร์มเป็น " + gb + " GB ขึ้นไป แล้วเปิด VM อีกครั้ง manager จะใช้ขนาดใหม่เอง ข้อมูลเดิมอยู่ครบ"
}
