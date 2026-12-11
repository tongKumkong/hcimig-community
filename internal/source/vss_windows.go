//go:build windows

package source

// The requester: this program's side of Windows' Volume Shadow Copy
// Service, through the COM interface IVssBackupComponents (vsbackup.h),
// called by its table of functions with the syscall package alone (no cgo,
// no other module: the same file builds for the legacy agent on Windows 7
// and Server 2008 R2, 32 and 64 bit).
//
// Nothing here decides anything: shadowset.go says which calls are made, in
// which order, and what is done when one fails. Each method is one call of
// the interface (two where the interface answers through an IVssAsync), so
// that the part no test of this program can run stays as small as it can.
//
// COM wants its calls on a thread that joined an apartment. A goroutine
// moves between threads, so a session keeps one thread of its own for its
// whole life (run) and every method is carried out there.

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	ole32                    = syscall.NewLazyDLL("ole32.dll")
	oleaut32                 = syscall.NewLazyDLL("oleaut32.dll")
	vssapi                   = syscall.NewLazyDLL("vssapi.dll")
	procCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	procCoInitializeSecurity = ole32.NewProc("CoInitializeSecurity")
	procCoUninitialize       = ole32.NewProc("CoUninitialize")
	procSysFreeString        = oleaut32.NewProc("SysFreeString")
	// The names vssapi.dll exports since Windows Vista / Server 2008 for
	// what the header calls CreateVssBackupComponents and
	// VssFreeSnapshotProperties.
	procCreateVssBackupComponents = vssapi.NewProc("CreateVssBackupComponentsInternal")
	procVssFreeSnapshotProperties = vssapi.NewProc("VssFreeSnapshotPropertiesInternal")
	procIsWow64Process            = kernel32.NewProc("IsWow64Process")
)

// The functions of IVssBackupComponents, by their place in its table (after
// IUnknown's three), and of IVssAsync.
const (
	vtRelease = 2

	vssInitializeForBackup    = 5
	vssSetBackupState         = 6
	vssGatherWriterMetadata   = 9
	vssGetWriterMetadataCount = 10
	vssGetWriterMetadata      = 11
	vssFreeWriterMetadata     = 12
	vssPrepareForBackup       = 14
	vssAbortBackup            = 15
	vssGatherWriterStatus     = 16
	vssGetWriterStatusCount   = 17
	vssFreeWriterStatus       = 18
	vssGetWriterStatus        = 19
	vssBackupComplete         = 27 // not called: the writers are told the copy is over with AbortBackup (End)
	vssSetContext             = 35
	vssStartSnapshotSet       = 36
	vssAddToSnapshotSet       = 37
	vssDoSnapshotSet          = 38
	vssDeleteSnapshots        = 39
	vssGetSnapshotProperties  = 42
	vssDisableWriterClasses   = 45

	asyncCancel      = 3
	asyncWait        = 4
	asyncQueryStatus = 5
)

const (
	coinitMultithreaded = 0x0
	rpcAuthnPktPrivacy  = 6
	rpcImpImpersonate   = 3
	eoacDynamicCloaking = 0x40

	vssCtxBackup          = 0x00 // with writers; the set lives as long as the session
	vssCtxFileShareBackup = 0x10 // the same without writers
	vssBackupTypeCopy     = 5    // VSS_BT_COPY
	vssObjectSnapshotSet  = 2    // VSS_OBJECT_SNAPSHOT_SET

	hrFalse            = 0x00000001
	hrRPCTooLate       = 0x80010119
	hrAsyncPending     = 0x00042309
	hrAsyncFinished    = 0x0004230A
	hrAsyncCancelled   = 0x0004230B
	hrVSSObjectMissing = 0x80042308
)

// How long each step may take. The freeze itself is limited by Windows (a
// writer is thawed after 60 s at the latest); gathering and preparing have
// no limit of their own there, and a machine with many databases takes its
// time. First values, to be checked on real systems.
var (
	vssGatherLimit  = 10 * time.Minute
	vssPrepareLimit = 15 * time.Minute
	vssDoLimit      = 15 * time.Minute
	// The writers asked again after the snapshot (WritersNow): gathering
	// them took 1 to 3 s on the lab's domain controller (2026-12-11). Since
	// release 143 at most 15 s (was 1 min): the shadow copy step grew from
	// 14-17 s to 23-39 s with release 142; past the limit the copy goes on
	// and the record says the writers could not be confirmed.
	vssFreshLimit = 15 * time.Second
	// Their state at the end (End), at most 15 s since release 143 (was 30).
	vssEndLimit = 15 * time.Second
)

var vssErrors = map[uint32]string{
	0x80070005: "access denied (hcimig must run as an administrator or as the system)",
	0x80070057: "an argument was not accepted",
	0x8007000E: "out of memory",
	0x80040154: "the shadow copy service's interface is not registered on this Windows",
	0x80042301: "the shadow copy service was not in the state for this step",
	0x80042302: "the shadow copy service reported an unexpected error (see the Application event log, sources VSS and VolSnap)",
	0x80042304: "the shadow copy provider is not registered",
	0x80042306: "the shadow copy provider refused (see the Application event log, sources VSS and VolSnap)",
	0x80042308: "the object was not found",
	0x8004230C: "shadow copies are not supported for this volume",
	0x8004230D: "the volume is already in the set",
	0x8004230E: "no shadow copy provider supports this volume",
	0x8004230F: "the shadow copy provider reported an unexpected error (see the Application event log)",
	0x80042312: "the set holds as many volumes as Windows takes into one (64)",
	0x80042313: "the volumes could not be flushed in time (the machine's disks are too busy)",
	0x80042314: "the writes could not be held in time (the machine's disks are too busy)",
	0x80042315: "a writer reported an unexpected error",
	0x80042316: "another shadow copy is being made right now",
	0x80042317: "the volume already has as many shadow copies as Windows keeps",
	0x80042318: "the writers' infrastructure does not work (the services COM+ Event System and Volume Shadow Copy must be able to run)",
	0x80042319: "a writer did not answer",
	0x8004231F: "not enough free space on a volume for its shadow copy storage",
	0x80042320: "no shadow copies could be imported",
	0x80042325: "a shadow copy could not be reverted",
	0x80042327: "Windows must be restarted before a shadow copy can be made",
	0x800423F0: "the shadow copy set holds only a part of what the writer needs",
	0x800423F1: "the writer ran out of memory or another resource",
	0x800423F2: "the writer did not finish between freeze and thaw in time",
	0x800423F3: "the writer failed for now and may do better at another try",
	0x800423F4: "the writer failed for good (see the Application event log)",
}

func hrFailed(hr uint32) bool { return hr&0x80000000 != 0 }

func hrError(what string, hr uint32) error {
	if w := vssErrors[hr]; w != "" {
		return fmt.Errorf("%s: %s (0x%08X)", what, w, hr)
	}
	return fmt.Errorf("%s: Windows answered 0x%08X", what, hr)
}

// comCall calls function n of the COM object obj. The object's first word
// points to its table of functions.
func comCall(obj unsafe.Pointer, n int, args ...uintptr) uint32 {
	vt := *(*unsafe.Pointer)(obj)
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(n)*unsafe.Sizeof(uintptr(0))))
	a := make([]uintptr, 0, len(args)+1)
	a = append(a, uintptr(obj))
	a = append(a, args...)
	r, _, _ := syscall.SyscallN(fn, a...)
	return uint32(r)
}

// guidArg is a GUID passed by value: by the address of a copy where a
// machine word has 64 bits, as four words on the stack where it has 32.
func guidArg(g *syscall.GUID) []uintptr {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return []uintptr{uintptr(unsafe.Pointer(g))}
	}
	w := (*[4]uint32)(unsafe.Pointer(g))
	return []uintptr{uintptr(w[0]), uintptr(w[1]), uintptr(w[2]), uintptr(w[3])}
}

func guidString(g syscall.GUID) string {
	return fmt.Sprintf("{%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X}", g.Data1, g.Data2, g.Data3,
		g.Data4[0], g.Data4[1], g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7])
}

func parseGUID(s string) (g syscall.GUID, ok bool) {
	s = strings.Trim(strings.TrimSpace(s), "{}")
	var d [8]byte
	n, err := fmt.Sscanf(s, "%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X", &g.Data1, &g.Data2, &g.Data3, &d[0], &d[1], &d[2], &d[3], &d[4], &d[5], &d[6], &d[7])
	g.Data4 = d
	return g, err == nil && n == 11
}

// wideString reads a NUL-ended UTF-16 string Windows handed out.
func wideString(p unsafe.Pointer) string {
	if p == nil {
		return ""
	}
	var u []uint16
	for i := 0; i < 1<<15; i++ {
		c := *(*uint16)(unsafe.Add(p, uintptr(i)*2))
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return string(utf16.Decode(u))
}

// vssSnapshotProp is VSS_SNAPSHOT_PROP (vss.h). The last field is room for
// the padding the C compiler adds at its end on a 32-bit Windows.
type vssSnapshotProp struct {
	SnapshotID, SnapshotSetID syscall.GUID
	SnapshotsCount            int32
	DeviceObject              unsafe.Pointer
	OriginalVolumeName        unsafe.Pointer
	OriginatingMachine        unsafe.Pointer
	ServiceMachine            unsafe.Pointer
	ExposedName               unsafe.Pointer
	ExposedPath               unsafe.Pointer
	ProviderID                syscall.GUID
	SnapshotAttributes        int32
	CreationTimestamp         int64
	Status                    int32
	_                         [12]byte
}

// isWow64: this is a 32-bit program on a 64-bit Windows. The shadow copy
// service takes a requester only from a program of Windows' own kind.
func isWow64() bool {
	if unsafe.Sizeof(uintptr(0)) == 8 || procIsWow64Process.Find() != nil {
		return false
	}
	h, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	var is int32
	r, _, _ := procIsWow64Process.Call(uintptr(h), uintptr(unsafe.Pointer(&is)))
	return r != 0 && is != 0
}

// hyperVWriter is the class of "Microsoft Hyper-V VSS Writer":
// {66841CD4-6DED-4F4B-8F17-FD23F8DDC3DE}.
var hyperVWriter = syscall.GUID{Data1: 0x66841CD4, Data2: 0x6DED, Data3: 0x4F4B, Data4: [8]byte{0x8F, 0x17, 0xFD, 0x23, 0xF8, 0xDD, 0xC3, 0xDE}}

// vssCOM is one session (vssSession).
type vssCOM struct {
	calls   chan func()
	done    chan struct{}  // closed when the session's thread has let everything go
	bc      unsafe.Pointer // IVssBackupComponents
	writers bool
	setID   syscall.GUID
	started bool // a set was started
	made    bool // DoSnapshotSet succeeded
	ended   bool // the writers were told the copy is over (End)
	deleted bool
	closed  bool
}

// openVSS opens a backup session with the shadow copy service.
func openVSS(writers bool) (vssSession, error) {
	// Only these two are "never possible" (errNoSession: no wait, no second
	// try). Whatever Windows answers once a session is being opened (COM,
	// InitializeForBackup, the context, the backup state) may be a matter of
	// a moment, and is tried again like any other step: right after
	// services were stopped for a final copy InitializeForBackup answered
	// 0x80042301 and, taken for "never possible", the final copy got no set
	// at all (the lab, 2026-12-11).
	if isWow64() {
		return nil, &errNoSession{errors.New("this is the 32-bit hcimig on a 64-bit Windows, and Windows makes a shadow copy set only for a program of its own kind: install the 64-bit hcimig on this machine")}
	}
	for _, p := range []*syscall.LazyProc{procCoInitializeEx, procCoInitializeSecurity, procCoUninitialize, procSysFreeString, procCreateVssBackupComponents, procVssFreeSnapshotProperties} {
		if err := p.Find(); err != nil {
			return nil, &errNoSession{fmt.Errorf("this Windows does not offer what a shadow copy set needs (%v)", err)}
		}
	}
	v := &vssCOM{calls: make(chan func()), done: make(chan struct{}), writers: writers}
	ready := make(chan error, 1)
	go v.run(ready)
	if err := <-ready; err != nil {
		return nil, err
	}
	return v, nil
}

// run is the session's own thread: it joins COM, makes the interface, and
// then carries out what the methods hand it until Close.
func (v *vssCOM) run(ready chan<- error) {
	defer close(v.done)
	runtime.LockOSThread() // never unlocked: the thread ends with this function
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if hrFailed(uint32(hr)) {
		ready <- hrError("COM could not be started for this program", uint32(hr))
		return
	}
	defer procCoUninitialize.Call()
	// Once per process, so that the writers (which run as the system and as
	// network service) can answer this program, as Microsoft's own sample
	// requester does. A second call is told "too late": it is set already.
	hr, _, _ = procCoInitializeSecurity.Call(0, ^uintptr(0), 0, 0, rpcAuthnPktPrivacy, rpcImpImpersonate, 0, eoacDynamicCloaking, 0)
	if hrFailed(uint32(hr)) && uint32(hr) != hrRPCTooLate {
		ready <- hrError("COM security could not be set for this program", uint32(hr))
		return
	}
	hr, _, _ = procCreateVssBackupComponents.Call(uintptr(unsafe.Pointer(&v.bc)))
	if hrFailed(uint32(hr)) || v.bc == nil {
		ready <- hrError("the shadow copy service did not hand out its backup interface", uint32(hr))
		return
	}
	defer comCall(v.bc, vtRelease)
	err := v.begin()
	ready <- err
	if err != nil {
		return
	}
	for f := range v.calls {
		f()
	}
}

func (v *vssCOM) begin() error {
	if hr := comCall(v.bc, vssInitializeForBackup, 0); hrFailed(hr) {
		return hrError("the shadow copy service did not start a backup session", hr)
	}
	ctx := uintptr(vssCtxBackup)
	if !v.writers {
		ctx = vssCtxFileShareBackup
	}
	if hr := comCall(v.bc, vssSetContext, ctx); hrFailed(hr) {
		return hrError("the kind of shadow copy was not accepted", hr)
	}
	// No choice of components (every writer takes part with all it has),
	// backup type "copy": the applications' logs and differential bases
	// stay as they are (SQL Server still notes a copy-only row in its
	// history). Said for a session without writers too, as Microsoft's
	// sample requester does; nothing there depends on it.
	//
	// Not "a backup of the bootable system state" (the second argument):
	// until release 142 it said it was, and on a domain controller ESENT
	// still announced "This will be a Full shadow copy" (event 2005) with
	// the type "copy" (the lab, 2026-12-11). A migration copy is no system
	// state backup; every writer still takes part, as no component is
	// chosen. Whether this alone changes ESENT's word is not known: the lab
	// will see.
	if hr := comCall(v.bc, vssSetBackupState, 0, 0, vssBackupTypeCopy, 0); hrFailed(hr) && v.writers {
		return hrError("the kind of backup was not accepted", hr)
	}
	if v.writers {
		// The writer of Hyper-V is left out: on a machine that is a Hyper-V
		// host it would make every running VM take a snapshot inside itself
		// for each copy of the host's own disks. Those VMs are not what
		// this copy is about (they are read through the host service).
		hyperv := hyperVWriter
		if hr := comCall(v.bc, vssDisableWriterClasses, uintptr(unsafe.Pointer(&hyperv)), 1); hrFailed(hr) {
			return hrError("the Hyper-V writer could not be left out of the session", hr)
		}
	}
	return nil
}

// do carries f out on the session's thread.
func (v *vssCOM) do(f func() error) error {
	if v.closed {
		return errors.New("the shadow copy session is closed")
	}
	ch := make(chan error, 1)
	v.calls <- func() { ch <- f() }
	return <-ch
}

// await waits for an IVssAsync to end and releases it.
func await(what string, async unsafe.Pointer, limit time.Duration) error {
	if async == nil {
		return fmt.Errorf("%s: Windows handed out nothing to wait for", what)
	}
	defer comCall(async, vtRelease)
	deadline := time.Now().Add(limit)
	for {
		if hr := comCall(async, asyncWait, 1000); hrFailed(hr) {
			return hrError(what, hr)
		}
		var res uint32
		if hr := comCall(async, asyncQueryStatus, uintptr(unsafe.Pointer(&res)), 0); hrFailed(hr) {
			return hrError(what, hr)
		}
		switch {
		case res == hrAsyncFinished:
			return nil
		case res == hrAsyncCancelled:
			return fmt.Errorf("%s: cancelled", what)
		case res == hrAsyncPending:
			if time.Now().After(deadline) {
				comCall(async, asyncCancel)
				return fmt.Errorf("%s: not finished after %s; given up", what, limit)
			}
		case hrFailed(res):
			return hrError(what, res)
		default:
			return nil // another success code
		}
	}
}

func (v *vssCOM) GatherWriters() error {
	return v.do(func() error {
		var async unsafe.Pointer
		if hr := comCall(v.bc, vssGatherWriterMetadata, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("asking the writers to identify themselves", hr)
		}
		return await("the writers identifying themselves", async, vssGatherLimit)
	})
}

func (v *vssCOM) Start() error {
	return v.do(func() error {
		if hr := comCall(v.bc, vssStartSnapshotSet, uintptr(unsafe.Pointer(&v.setID))); hrFailed(hr) {
			return hrError("starting a shadow copy set", hr)
		}
		v.started = true
		return nil
	})
}

func (v *vssCOM) Add(volume string) (string, error) {
	var id syscall.GUID
	err := v.do(func() error {
		name, err := syscall.UTF16PtrFromString(volume)
		if err != nil {
			return err
		}
		var provider syscall.GUID // none named: Windows chooses
		args := []uintptr{uintptr(unsafe.Pointer(name))}
		args = append(args, guidArg(&provider)...)
		args = append(args, uintptr(unsafe.Pointer(&id)))
		hr := comCall(v.bc, vssAddToSnapshotSet, args...)
		runtime.KeepAlive(name)
		runtime.KeepAlive(&provider)
		if hrFailed(hr) {
			return hrError("adding the volume to the set", hr)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return guidString(id), nil
}

func (v *vssCOM) Prepare() error {
	return v.do(func() error {
		var async unsafe.Pointer
		if hr := comCall(v.bc, vssPrepareForBackup, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("asking the writers to prepare", hr)
		}
		return await("the writers preparing", async, vssPrepareLimit)
	})
}

func (v *vssCOM) WriterStatus() ([]VSSWriter, error) {
	var out []VSSWriter
	err := v.do(func() error {
		var err error
		out, err = v.status(vssGatherLimit)
		return err
	})
	return out, err
}

// status: GatherWriterStatus, waited for at most limit, each writer's
// state, then FreeWriterStatus. On the session's thread.
func (v *vssCOM) status(limit time.Duration) ([]VSSWriter, error) {
	var out []VSSWriter
	err := func() error {
		var async unsafe.Pointer
		if hr := comCall(v.bc, vssGatherWriterStatus, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("asking the writers for their state", hr)
		}
		if err := await("the writers saying their state", async, limit); err != nil {
			return err
		}
		defer comCall(v.bc, vssFreeWriterStatus)
		var n uint32
		if hr := comCall(v.bc, vssGetWriterStatusCount, uintptr(unsafe.Pointer(&n))); hrFailed(hr) {
			return hrError("counting the writers", hr)
		}
		for i := uint32(0); i < n && i < 1024; i++ {
			var inst, writer syscall.GUID
			var name unsafe.Pointer // BSTR
			var state int32
			var failure uint32
			hr := comCall(v.bc, vssGetWriterStatus, uintptr(i), uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&writer)),
				uintptr(unsafe.Pointer(&name)), uintptr(unsafe.Pointer(&state)), uintptr(unsafe.Pointer(&failure)))
			if hrFailed(hr) {
				return hrError(fmt.Sprintf("reading the state of writer %d", i+1), hr)
			}
			w := VSSWriter{Name: wideString(name), Instance: guidString(inst), State: int(state)}
			if name != nil {
				procSysFreeString.Call(uintptr(name))
			}
			if w.Name == "" {
				w.Name = guidString(writer)
			}
			if hrFailed(failure) {
				if words := vssErrors[failure]; words != "" {
					w.Failed = fmt.Sprintf("%s, 0x%08X", words, failure)
				} else {
					w.Failed = fmt.Sprintf("0x%08X", failure)
				}
			}
			out = append(out, w)
		}
		return nil
	}()
	return out, err
}

// WritersNow asks, in a backup session of its own (a second
// IVssBackupComponents on this thread: InitializeForBackup, SetBackupState,
// GatherWriterMetadata, no set, no snapshot), which writer runs answer now:
// GetWriterMetadata gives each one's instance id. Bounded by vssFreshLimit;
// the interface is released at the end.
func (v *vssCOM) WritersNow() ([]string, error) {
	var ids []string
	err := v.do(func() error {
		var bc unsafe.Pointer
		hr, _, _ := procCreateVssBackupComponents.Call(uintptr(unsafe.Pointer(&bc)))
		if hrFailed(uint32(hr)) || bc == nil {
			return hrError("a second session to ask the writers", uint32(hr))
		}
		defer comCall(bc, vtRelease)
		if hr := comCall(bc, vssInitializeForBackup, 0); hrFailed(hr) {
			return hrError("a second session to ask the writers", hr)
		}
		comCall(bc, vssSetBackupState, 0, 0, vssBackupTypeCopy, 0)
		var async unsafe.Pointer
		if hr := comCall(bc, vssGatherWriterMetadata, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("asking the writers to identify themselves again", hr)
		}
		if err := await("the writers identifying themselves again", async, vssFreshLimit); err != nil {
			return err
		}
		defer comCall(bc, vssFreeWriterMetadata)
		var n uint32
		if hr := comCall(bc, vssGetWriterMetadataCount, uintptr(unsafe.Pointer(&n))); hrFailed(hr) {
			return hrError("counting the writers", hr)
		}
		for i := uint32(0); i < n && i < 1024; i++ {
			var inst syscall.GUID
			var meta unsafe.Pointer // IVssExamineWriterMetadata: not read
			if hr := comCall(bc, vssGetWriterMetadata, uintptr(i), uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&meta))); hrFailed(hr) {
				return hrError(fmt.Sprintf("reading writer %d", i+1), hr)
			}
			if meta != nil {
				comCall(meta, vtRelease)
			}
			ids = append(ids, guidString(inst))
		}
		return nil
	})
	return ids, err
}

func (v *vssCOM) Do() error {
	return v.do(func() error {
		var async unsafe.Pointer
		if hr := comCall(v.bc, vssDoSnapshotSet, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("making the shadow copy set", hr)
		}
		if err := await("making the shadow copy set", async, vssDoLimit); err != nil {
			return err
		}
		v.made = true
		return nil
	})
}

func (v *vssCOM) Device(id string) (string, error) {
	dev := ""
	err := v.do(func() error {
		g, ok := parseGUID(id)
		if !ok {
			return fmt.Errorf("%q is not the id of a shadow copy", id)
		}
		var prop vssSnapshotProp
		args := append(guidArg(&g), uintptr(unsafe.Pointer(&prop)))
		hr := comCall(v.bc, vssGetSnapshotProperties, args...)
		runtime.KeepAlive(&g)
		if hrFailed(hr) {
			return hrError("reading the shadow copy's properties", hr)
		}
		dev = wideString(prop.DeviceObject)
		procVssFreeSnapshotProperties.Call(uintptr(unsafe.Pointer(&prop)))
		if !shadowDevice.MatchString(dev) {
			return fmt.Errorf("Windows named %q as the shadow copy's device, which is not one", clip(dev, 120))
		}
		return nil
	})
	return dev, err
}

// End tells the writers that the copy is over and that it was no backup of
// theirs: AbortBackup, not BackupComplete (shadowset.go says why). The
// freeze and the snapshot are over by now; a writer only leaves out what it
// does after a completed backup of itself. Then, as a requester does after
// the end of a backup, the writers are asked their state
// (GatherWriterStatus, at most vssEndLimit, then FreeWriterStatus) before
// the set is deleted and the interface released: what they say is for the
// record. Whether that question moves a writer out of "waiting for the end
// of the backup" after an abort is not known (the lab will see); it is
// asked in any case, and its failure is only said.
func (v *vssCOM) End() ([]VSSWriter, error) {
	var ws []VSSWriter
	err := v.do(func() error {
		if !v.writers || !v.made || v.ended {
			return nil
		}
		v.ended = true
		if hr := comCall(v.bc, vssAbortBackup); hrFailed(hr) {
			return hrError("telling the writers that the copy is over", hr)
		}
		var err error
		if ws, err = v.status(vssEndLimit); err != nil {
			return fmt.Errorf("asking the writers their state at the end: %v", err)
		}
		return nil
	})
	return ws, err
}

func (v *vssCOM) Delete() error {
	return v.do(func() error {
		if !v.made || v.deleted {
			return nil
		}
		var deleted int32
		var notDeleted syscall.GUID
		args := append(guidArg(&v.setID), vssObjectSnapshotSet, 1, uintptr(unsafe.Pointer(&deleted)), uintptr(unsafe.Pointer(&notDeleted)))
		hr := comCall(v.bc, vssDeleteSnapshots, args...)
		if hrFailed(hr) && hr != hrVSSObjectMissing {
			return hrError("deleting the shadow copy set", hr)
		}
		v.deleted = true
		return nil
	})
}

// Close ends the session. A set that was started and never made is given
// up (the writers are let go); one that was made and not deleted goes when
// the interface is released: it lives only as long as the session.
func (v *vssCOM) Close() {
	if v.closed {
		return
	}
	v.do(func() error {
		if v.started && !v.made {
			comCall(v.bc, vssAbortBackup)
		}
		return nil
	})
	v.closed = true
	close(v.calls)
	<-v.done
}
