//go:build windows

package source

import (
	"os"
	"strings"
	"syscall"
	"unsafe"

	"hcimig/internal/wintrack"
)

// settleLive decides what becomes of the volumes that this pass reads while
// Windows writes to them (liveEnd.decide), and has the end of a final copy do it.
// An error: this copy must not be made.
func settleLive(o *Options, s *Session, end *liveEnd, said []liveSaid) error {
	if len(end.vols) == 0 {
		return nil
	}
	var tr *wintrack.Tracker
	for _, sd := range s.Disks {
		d := sd.(*winDisk)
		q := endDisk{num: int(d.num), name: d.info.Name, live: d.live, known: d.layoutKnown || d.plain, copies: d.canCopy}
		if d.tracker != nil && d.change != "" {
			tr, q.cut, q.drives = d.tracker, d.change, d.drives()
		}
		if pr, ok := d.raw.(*plainRaw); ok {
			q.pieces, q.volLen = d.pieces, pr.volLen
		}
		for _, ov := range d.overlays {
			if ov.live {
				q.sealed = append(q.sealed, ov.start)
			}
		}
		end.disks = append(end.disks, q)
	}
	if tr != nil {
		end.can, end.step = tr.CanStep, tr.Step
	}
	z, of, err := end.decide(o, s.Shadow, said, len(s.Volumes) > 0)
	if z == nil || err != nil {
		return err
	}
	f := &liveFlush{out: flushVolume, logf: o.logf}
	for _, v := range end.vols {
		if contains(s.Shadow.Settles, v.label) {
			f.vols = append(f.vols, v)
			if strings.EqualFold(v.label, os.Getenv("SystemDrive")) {
				f.registry = func() { o.flushRegistry(hivesBeforeEnd) }
			}
		}
	}
	z.flush, z.whole = f.within, f.all
	z.room = func() int64 { return roomFor(memoryFree()) }
	s.Settle, s.SettleOf = z, of
	return nil
}

// flushVolume has Windows write out what it holds in memory for one volume: its
// files, its file system's own tables, and what the disk keeps in its own memory.
// It is what the start of a shadow copy does, and an administrator's right. The
// volume is opened for writing because Windows takes the call from nobody else;
// nothing is written to it.
func flushVolume(name string) error {
	h, err := openHandle(strings.TrimRight(name, `\`), syscall.GENERIC_READ|syscall.GENERIC_WRITE)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	const writeProtected = syscall.Errno(19) // nothing waits to be written to such a volume
	if err = syscall.FlushFileBuffers(h); err == writeProtected {
		return nil
	}
	return err
}

// memoryFree: how much of the machine's memory is not in use.
func memoryFree() int64 {
	var ms [64]byte
	*(*uint32)(unsafe.Pointer(&ms[0])) = 64
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&ms[0]))); r == 0 {
		return 0
	}
	return le64(ms[16:])
}
