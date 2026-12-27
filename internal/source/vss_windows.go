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
// whole life (run) and every method is carried out there, with a limit on its
// time (shadowcall.go).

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
	vssQuery                  = 43
	vssDisableWriterClasses   = 45

	// IVssExamineWriterMetadata
	wmGetIdentity   = 3
	wmGetFileCounts = 4
	wmGetComponent  = 7
	// IVssWMComponent
	wmGetComponentInfo   = 3
	wmFreeComponentInfo  = 4
	wmGetFile            = 5
	wmGetDatabaseFile    = 6
	wmGetDatabaseLogFile = 7
	// IVssWMFiledesc
	wmGetPath      = 3
	wmGetFilespec  = 4
	wmGetRecursive = 5

	enumNext = 3 // IVssEnumObject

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
	// vssNoAutoRecovery (VSS_VOLSNAP_ATTR_NO_AUTORECOVERY, from Windows Vista
	// on) beside a context asks for shadow copies that are read-only from the
	// moment they are made, and is among the attributes of one that is.
	vssNoAutoRecovery    = 0x2
	vssBackupTypeCopy    = 5          // VSS_BT_COPY
	vssObjectSnapshotSet = 2          // VSS_OBJECT_SNAPSHOT_SET
	vssObjectNone        = 1          // VSS_OBJECT_NONE
	vssObjectSnapshot    = 3          // VSS_OBJECT_SNAPSHOT
	vssCtxAll            = 0xffffffff // to list the shadow copies of every kind, not to make one

	hrFalse            = 0x00000001
	hrRPCTooLate       = 0x80010119
	hrAsyncPending     = 0x00042309
	hrAsyncFinished    = 0x0004230A
	hrAsyncCancelled   = 0x0004230B
	hrVSSObjectMissing = 0x80042308
)

// How long the writers may take in each step. The freeze itself is limited by
// Windows (a writer is thawed after 60 s at the latest); gathering and preparing
// have no limit of their own there, and a machine with many databases takes its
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

func hrFailed(hr uint32) bool { return hr&0x80000000 != 0 }

// comCall calls function n of the COM object obj. The object's first word
// points to its table of functions.
//
// A variable whose address goes into a call as a number has to lie on the
// heap: a goroutine's stack moves when it grows, the number does not follow,
// and Windows would write its answer to where the variable was. The directive
// sees to it for every address taken in the call itself; one that is put into
// a list of arguments before the call comes from onHeap.
//
//go:uintptrescapes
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
//
// g lies on the heap (onHeap, or a field of the session).
func guidArg(g *syscall.GUID) []uintptr {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return []uintptr{uintptr(unsafe.Pointer(g))}
	}
	w := (*[4]uint32)(unsafe.Pointer(g))
	return []uintptr{uintptr(w[0]), uintptr(w[1]), uintptr(w[2]), uintptr(w[3])}
}

// onHeap is a new T on the heap: what a function that is not inlined hands
// back does not lie on the stack of its caller.
//
//go:noinline
func onHeap[T any]() *T { return new(T) }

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

// vssObjectProp is VSS_OBJECT_PROP with a shadow copy in it, the larger of the two
// things that its union can hold. The C compiler lays the union at a multiple of 8.
type vssObjectProp struct {
	Type, _ int32
	Snap    vssSnapshotProp
}

// vssTime reads a VSS_TIMESTAMP: like a FILETIME, 100 ns steps since 1601 in UTC.
func vssTime(t int64) time.Time {
	if t <= 0 {
		return time.Time{}
	}
	ft := syscall.Filetime{LowDateTime: uint32(t), HighDateTime: uint32(t >> 32)}
	return time.Unix(0, ft.Nanoseconds())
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
// {66841CD4-6DED-4F4B-8F17-FD23F8DDC3DE}. It is left out of every session: on
// a machine that is a Hyper-V host it would make every running VM take a
// snapshot inside itself for each copy of the host's own disks. Those VMs are
// not what this copy is about (they are read through the host service).
var hyperVWriter = syscall.GUID{Data1: 0x66841CD4, Data2: 0x6DED, Data3: 0x4F4B, Data4: [8]byte{0x8F, 0x17, 0xFD, 0x23, 0xF8, 0xDD, 0xC3, 0xDE}}

// deletingWriter is the class of optimizationWriter:
// {4DC3BDD4-AB48-4D07-ADB0-3BEE2926FD7F}. It is left out of every session too:
// what it deletes inside a shadow copy would be missing on the new VM
// (fnts.go).
var deletingWriter = syscall.GUID{Data1: 0x4DC3BDD4, Data2: 0xAB48, Data3: 0x4D07, Data4: [8]byte{0xAD, 0xB0, 0x3B, 0xEE, 0x29, 0x26, 0xFD, 0x7F}}

// vssCOM is one session (vssSession).
type vssCOM struct {
	shadowThread
	bc      unsafe.Pointer // IVssBackupComponents
	writers bool
	without []syscall.GUID // the classes of the writers left out
	// readOnly: shadow copies that nobody writes into are asked for (readOnlySet).
	readOnly bool
	setID    syscall.GUID
	started  bool // a set was started
	made     bool // DoSnapshotSet succeeded
	ended    bool // the writers were told the copy is over (End)
	deleted  bool
}

// openVSS opens a backup session with the shadow copy service.
func openVSS(writers bool) (vssSession, error) { return openSession(writers, false) }

// openReadOnlyVSS: a session that asks for shadow copies that nobody writes
// into (readOnlySet).
func openReadOnlyVSS(writers bool) (vssSession, error) { return openSession(writers, true) }

func openSession(writers, readOnly bool) (vssSession, error) {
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
	if err := shadowAnswers(); err != nil {
		return nil, err
	}
	v := &vssCOM{shadowThread: newShadowThread(), writers: writers, readOnly: readOnly, without: []syscall.GUID{hyperVWriter, deletingWriter}}
	ready := make(chan error, 1)
	go v.run(ready)
	if err := v.opened(ready, shadowCallMost); err != nil {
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
	defer v.release()
	err := v.begin()
	ready <- err
	if err != nil {
		return
	}
	v.serve()
	// A set that was begun and never made is given up (the writers are let
	// go); one that was made and not deleted goes with the interface: it lives
	// only as long as the session.
	if v.started && !v.made {
		comCall(v.bc, vssAbortBackup)
	}
}

// release lets the interface go, if there is one.
func (v *vssCOM) release() {
	if v.bc != nil {
		comCall(v.bc, vtRelease)
		v.bc = nil
	}
}

func (v *vssCOM) begin() error {
	hr, _, _ := procCreateVssBackupComponents.Call(uintptr(unsafe.Pointer(&v.bc)))
	if hrFailed(uint32(hr)) || v.bc == nil {
		return hrError("the shadow copy service did not hand out its backup interface", uint32(hr))
	}
	if hr := comCall(v.bc, vssInitializeForBackup, 0); hrFailed(hr) {
		return hrError("the shadow copy service did not start a backup session", hr)
	}
	ctx := uintptr(vssCtxBackup)
	if !v.writers {
		ctx = vssCtxFileShareBackup
	}
	if v.readOnly {
		ctx |= vssNoAutoRecovery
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
		if hr := comCall(v.bc, vssDisableWriterClasses, uintptr(unsafe.Pointer(&v.without[0])), uintptr(len(v.without))); hrFailed(hr) {
			return hrError("the writers that must have no part in a copy could not be left out of the session", hr)
		}
	}
	return nil
}

// do carries f out on the session's thread (onThread).
func (v *vssCOM) do(most time.Duration, f func() error) error {
	_, err := onThread(&v.shadowThread, most, func() (struct{}, error) { return struct{}{}, f() })
	return err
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

func (v *vssCOM) GatherWriters() ([]string, error) {
	return onThread(&v.shadowThread, 2*vssGatherLimit+shadowCallMost, func() ([]string, error) {
		if err := v.gather(); err != nil {
			return nil, err
		}
		names, classes := v.toLeaveOut()
		if len(names) == 0 {
			return nil, nil
		}
		// Which writers stay out is said before the first of them is asked:
		// once more from the beginning. So far they only said who they are.
		comCall(v.bc, vssFreeWriterMetadata)
		v.release()
		v.without = append(v.without, classes...)
		if err := v.begin(); err != nil {
			return nil, err
		}
		if err := v.gather(); err != nil {
			return nil, err
		}
		if still, _ := v.toLeaveOut(); len(still) > 0 {
			return nil, nil
		}
		return names, nil
	})
}

// gather: on the session's thread.
func (v *vssCOM) gather() error {
	var async unsafe.Pointer
	if hr := comCall(v.bc, vssGatherWriterMetadata, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
		return hrError("asking the writers to identify themselves", hr)
	}
	return await("the writers identifying themselves", async, vssGatherLimit)
}

// toLeaveOut: which of the gathered writers are to be left out (leaveOut),
// and their classes. One that cannot be read is said by Recovering.
func (v *vssCOM) toLeaveOut() (names []string, classes []syscall.GUID) {
	var n uint32
	if hr := comCall(v.bc, vssGetWriterMetadataCount, uintptr(unsafe.Pointer(&n))); hrFailed(hr) {
		return nil, nil
	}
	for i := uint32(0); i < n && i < 1024; i++ {
		var inst syscall.GUID
		var meta unsafe.Pointer // IVssExamineWriterMetadata
		if hr := comCall(v.bc, vssGetWriterMetadata, uintptr(i), uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&meta))); hrFailed(hr) || meta == nil {
			continue
		}
		name, class, hr := writerIdentity(meta)
		comCall(meta, vtRelease)
		if hrFailed(hr) || !leaveOut(name, guidString(class)) {
			continue
		}
		names = append(names, name)
		known := false // Oracle has a writer for each database, all of one class
		for _, c := range classes {
			known = known || c == class
		}
		if !known {
			classes = append(classes, class)
		}
	}
	return names, classes
}

// writerIdentity: a writer's name (its class, when it has none) and class.
func writerIdentity(meta unsafe.Pointer) (name string, class syscall.GUID, hr uint32) {
	var inst syscall.GUID
	var words unsafe.Pointer // BSTR
	var usage, source int32
	if hr = comCall(meta, wmGetIdentity, uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&class)), uintptr(unsafe.Pointer(&words)),
		uintptr(unsafe.Pointer(&usage)), uintptr(unsafe.Pointer(&source))); hrFailed(hr) {
		return "", class, hr
	}
	if name = takeBSTR(words); name == "" {
		name = guidString(class)
	}
	return name, class, hr
}

// Recovering reads the writers' descriptions that GatherWriters left with the
// session: of each component that is recovered inside the shadow copy, the
// files. A writer that cannot be read does not keep the others from it.
func (v *vssCOM) Recovering() ([]recovering, error) {
	return onThread(&v.shadowThread, shadowCallMost, func() (out []recovering, first error) {
		var n uint32
		if hr := comCall(v.bc, vssGetWriterMetadataCount, uintptr(unsafe.Pointer(&n))); hrFailed(hr) {
			return nil, hrError("counting the writers", hr)
		}
		for i := uint32(0); i < n && i < 1024; i++ {
			var inst syscall.GUID
			var meta unsafe.Pointer // IVssExamineWriterMetadata
			hr := comCall(v.bc, vssGetWriterMetadata, uintptr(i), uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&meta)))
			if hrFailed(hr) || meta == nil {
				if first == nil {
					first = hrError(fmt.Sprintf("reading writer %d", i+1), hr)
				}
				continue
			}
			r, err := recoveringOf(meta)
			comCall(meta, vtRelease)
			if err != nil && first == nil {
				first = err
			}
			if len(r.Files) > 0 {
				r.Instance = guidString(inst)
				out = append(out, r)
			}
		}
		return out, first
	})
}

// vssComponentInfo is VSS_COMPONENTINFO (vsbackup.h); its four flags are of one
// byte each.
type vssComponentInfo struct {
	Type                                                     int32
	LogicalPath, Name, Caption, Icon                         unsafe.Pointer
	IconLen                                                  uint32
	Restore, NotifyComplete, Selectable, SelectableToRestore uint8
	Flags                                                    uint32
	Files, Databases, Logs, Dependencies                     uint32
}

// recoveringOf reads one writer's description.
func recoveringOf(meta unsafe.Pointer) (r recovering, err error) {
	var hr uint32
	if r.Writer, _, hr = writerIdentity(meta); hrFailed(hr) {
		return r, hrError("reading a writer's name", hr)
	}
	var include, exclude, components uint32
	if hr := comCall(meta, wmGetFileCounts, uintptr(unsafe.Pointer(&include)), uintptr(unsafe.Pointer(&exclude)), uintptr(unsafe.Pointer(&components))); hrFailed(hr) {
		return r, hrError("counting the components of "+r.Writer, hr)
	}
	for i := uint32(0); i < components; i++ {
		var c unsafe.Pointer // IVssWMComponent
		if hr := comCall(meta, wmGetComponent, uintptr(i), uintptr(unsafe.Pointer(&c))); hrFailed(hr) || c == nil {
			return r, hrError(fmt.Sprintf("reading component %d of %s", i+1, r.Writer), hr)
		}
		files, err := recoveringFiles(c)
		comCall(c, vtRelease)
		r.Files = append(r.Files, files...)
		if err != nil {
			return r, fmt.Errorf("component %d of %s: %w", i+1, r.Writer, err)
		}
	}
	return r, nil
}

// recoveringFiles: the files of one component, none when it is not recovered
// inside the shadow copy.
func recoveringFiles(c unsafe.Pointer) (out []writerFile, err error) {
	var info *vssComponentInfo
	if hr := comCall(c, wmGetComponentInfo, uintptr(unsafe.Pointer(&info))); hrFailed(hr) || info == nil {
		return nil, hrError("reading what it is", hr)
	}
	flags := info.Flags
	kinds := []struct {
		fn int
		n  uint32
	}{{wmGetFile, info.Files}, {wmGetDatabaseFile, info.Databases}, {wmGetDatabaseLogFile, info.Logs}}
	comCall(c, wmFreeComponentInfo, uintptr(unsafe.Pointer(info)))
	if !recoversInside(flags) {
		return nil, nil
	}
	for _, k := range kinds {
		for i := uint32(0); i < k.n; i++ {
			var d unsafe.Pointer // IVssWMFiledesc
			if hr := comCall(c, k.fn, uintptr(i), uintptr(unsafe.Pointer(&d))); hrFailed(hr) || d == nil {
				return out, hrError("reading its files", hr)
			}
			var path, spec unsafe.Pointer // BSTR
			var deep uint8
			hr := comCall(d, wmGetPath, uintptr(unsafe.Pointer(&path)))
			if !hrFailed(hr) {
				hr = comCall(d, wmGetFilespec, uintptr(unsafe.Pointer(&spec)))
			}
			if !hrFailed(hr) {
				hr = comCall(d, wmGetRecursive, uintptr(unsafe.Pointer(&deep)))
			}
			comCall(d, vtRelease)
			f := writerFile{Path: takeBSTR(path), Spec: takeBSTR(spec), Deep: deep != 0}
			if hrFailed(hr) {
				return out, hrError("reading where its files are", hr)
			}
			out = append(out, f)
		}
	}
	return out, nil
}

// takeBSTR is a string Windows handed out, which is given back.
func takeBSTR(p unsafe.Pointer) string {
	s := wideString(p)
	if p != nil {
		procSysFreeString.Call(uintptr(p))
	}
	return s
}

func (v *vssCOM) Start() error {
	return v.do(shadowCallMost, func() error {
		if hr := comCall(v.bc, vssStartSnapshotSet, uintptr(unsafe.Pointer(&v.setID))); hrFailed(hr) {
			return hrError("starting a shadow copy set", hr)
		}
		v.started = true
		return nil
	})
}

func (v *vssCOM) Add(volume, provider string) (string, error) {
	return onThread(&v.shadowThread, shadowCallMost, func() (string, error) {
		name, err := syscall.UTF16PtrFromString(volume)
		if err != nil {
			return "", err
		}
		prov, ok := onHeap[syscall.GUID](), true // all zeros: none named
		if provider != "" {
			if *prov, ok = parseGUID(provider); !ok {
				return "", fmt.Errorf("%q is not the id of a shadow copy provider", provider)
			}
		}
		id := onHeap[syscall.GUID]()
		args := []uintptr{uintptr(unsafe.Pointer(name))}
		args = append(args, guidArg(prov)...)
		args = append(args, uintptr(unsafe.Pointer(id)))
		hr := comCall(v.bc, vssAddToSnapshotSet, args...)
		runtime.KeepAlive(name)
		runtime.KeepAlive(prov)
		runtime.KeepAlive(id)
		if hrFailed(hr) {
			return "", hrError("adding the volume to the set", hr)
		}
		return guidString(*id), nil
	})
}

func (v *vssCOM) Prepare() error {
	return v.do(vssPrepareLimit+shadowCallMost, func() error {
		var async unsafe.Pointer
		if hr := comCall(v.bc, vssPrepareForBackup, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return hrError("asking the writers to prepare", hr)
		}
		return await("the writers preparing", async, vssPrepareLimit)
	})
}

func (v *vssCOM) WriterStatus() ([]VSSWriter, error) {
	return onThread(&v.shadowThread, vssGatherLimit+shadowCallMost, func() ([]VSSWriter, error) { return v.status(vssGatherLimit) })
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
			w := VSSWriter{Name: takeBSTR(name), Instance: guidString(inst), State: int(state)}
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
	return onThread(&v.shadowThread, vssFreshLimit+shadowCallMost, func() (ids []string, err error) {
		var bc unsafe.Pointer
		hr, _, _ := procCreateVssBackupComponents.Call(uintptr(unsafe.Pointer(&bc)))
		if hrFailed(uint32(hr)) || bc == nil {
			return nil, hrError("a second session to ask the writers", uint32(hr))
		}
		defer comCall(bc, vtRelease)
		if hr := comCall(bc, vssInitializeForBackup, 0); hrFailed(hr) {
			return nil, hrError("a second session to ask the writers", hr)
		}
		comCall(bc, vssSetBackupState, 0, 0, vssBackupTypeCopy, 0)
		var async unsafe.Pointer
		if hr := comCall(bc, vssGatherWriterMetadata, uintptr(unsafe.Pointer(&async))); hrFailed(hr) {
			return nil, hrError("asking the writers to identify themselves again", hr)
		}
		if err := await("the writers identifying themselves again", async, vssFreshLimit); err != nil {
			return nil, err
		}
		defer comCall(bc, vssFreeWriterMetadata)
		var n uint32
		if hr := comCall(bc, vssGetWriterMetadataCount, uintptr(unsafe.Pointer(&n))); hrFailed(hr) {
			return nil, hrError("counting the writers", hr)
		}
		for i := uint32(0); i < n && i < 1024; i++ {
			var inst syscall.GUID
			var meta unsafe.Pointer // IVssExamineWriterMetadata: not read
			if hr := comCall(bc, vssGetWriterMetadata, uintptr(i), uintptr(unsafe.Pointer(&inst)), uintptr(unsafe.Pointer(&meta))); hrFailed(hr) {
				return nil, hrError(fmt.Sprintf("reading writer %d", i+1), hr)
			}
			if meta != nil {
				comCall(meta, vtRelease)
			}
			ids = append(ids, guidString(inst))
		}
		return ids, nil
	})
}

// Kept lists the shadow copies in a backup session of its own (a second
// IVssBackupComponents on this thread) that makes none and asks no writer.
func (v *vssCOM) Kept() ([]keptShadow, error) {
	return onThread(&v.shadowThread, shadowCallMost, func() (kept []keptShadow, err error) {
		var bc unsafe.Pointer
		hr, _, _ := procCreateVssBackupComponents.Call(uintptr(unsafe.Pointer(&bc)))
		if hrFailed(uint32(hr)) || bc == nil {
			return nil, hrError("a second session to list the shadow copies", uint32(hr))
		}
		defer comCall(bc, vtRelease)
		if hr := comCall(bc, vssInitializeForBackup, 0); hrFailed(hr) {
			return nil, hrError("a second session to list the shadow copies", hr)
		}
		if hr := comCall(bc, vssSetContext, vssCtxAll); hrFailed(hr) {
			return nil, hrError("listing the shadow copies of every kind", hr)
		}
		none, list := onHeap[syscall.GUID](), onHeap[unsafe.Pointer]() // (list: IVssEnumObject)
		asked := comCall(bc, vssQuery, append(guidArg(none), vssObjectNone, vssObjectSnapshot, uintptr(unsafe.Pointer(list)))...)
		runtime.KeepAlive(none)
		if hrFailed(asked) {
			return nil, hrError("listing the shadow copies", asked)
		}
		if *list == nil {
			return nil, nil // there is none
		}
		defer comCall(*list, vtRelease)
		for len(kept) < 4096 {
			prop, got := onHeap[vssObjectProp](), onHeap[uint32]()
			hr := comCall(*list, enumNext, 1, uintptr(unsafe.Pointer(prop)), uintptr(unsafe.Pointer(got)))
			if hrFailed(hr) {
				return nil, hrError("listing the shadow copies", hr)
			}
			if *got == 0 {
				break
			}
			if prop.Type == vssObjectSnapshot {
				kept = append(kept, keptShadow{volume: wideString(prop.Snap.OriginalVolumeName), attr: prop.Snap.SnapshotAttributes, at: vssTime(prop.Snap.CreationTimestamp)})
				procVssFreeSnapshotProperties.Call(uintptr(unsafe.Pointer(&prop.Snap)))
			}
			runtime.KeepAlive(prop)
		}
		return kept, nil
	})
}

func (v *vssCOM) Do() error {
	return v.do(vssDoLimit+shadowCallMost, func() error {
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

func (v *vssCOM) Device(id string) (shadowProps, error) {
	return onThread(&v.shadowThread, shadowCallMost, func() (m shadowProps, err error) {
		g, ok := onHeap[syscall.GUID](), false
		if *g, ok = parseGUID(id); !ok {
			return m, fmt.Errorf("%q is not the id of a shadow copy", id)
		}
		var prop vssSnapshotProp
		args := append(guidArg(g), uintptr(unsafe.Pointer(&prop)))
		hr := comCall(v.bc, vssGetSnapshotProperties, args...)
		runtime.KeepAlive(g)
		if hrFailed(hr) {
			return m, hrError("reading the shadow copy's properties", hr)
		}
		m = shadowProps{dev: wideString(prop.DeviceObject), provider: guidString(prop.ProviderID), readOnly: prop.SnapshotAttributes&vssNoAutoRecovery != 0, at: vssTime(prop.CreationTimestamp)}
		procVssFreeSnapshotProperties.Call(uintptr(unsafe.Pointer(&prop)))
		if !shadowDevice.MatchString(m.dev) {
			return m, fmt.Errorf("Windows named %q as the shadow copy's device, which is not one (made by the provider %s)", clip(m.dev, 120), m.provider)
		}
		return m, nil
	})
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
	return onThread(&v.shadowThread, vssEndLimit+shadowCallMost, func() ([]VSSWriter, error) {
		if !v.writers || !v.made || v.ended {
			return nil, nil
		}
		v.ended = true
		if hr := comCall(v.bc, vssAbortBackup); hrFailed(hr) {
			return nil, hrError("telling the writers that the copy is over", hr)
		}
		ws, err := v.status(vssEndLimit)
		if err != nil {
			return ws, fmt.Errorf("asking the writers their state at the end: %v", err)
		}
		return ws, nil
	})
}

func (v *vssCOM) Delete() error {
	return v.do(shadowWorkMost, func() error {
		if !v.made || v.deleted {
			return nil
		}
		deleted, notDeleted := onHeap[int32](), onHeap[syscall.GUID]()
		args := append(guidArg(&v.setID), vssObjectSnapshotSet, 1, uintptr(unsafe.Pointer(deleted)), uintptr(unsafe.Pointer(notDeleted)))
		hr := comCall(v.bc, vssDeleteSnapshots, args...)
		runtime.KeepAlive(deleted)
		runtime.KeepAlive(notDeleted)
		if hrFailed(hr) && hr != hrVSSObjectMissing {
			return hrError("deleting the shadow copy set", hr)
		}
		v.deleted = true
		if hr == hrVSSObjectMissing {
			return errShadowsGone
		}
		return nil
	})
}

// Close ends the session (run says what becomes of a set).
func (v *vssCOM) Close() { v.close(shadowWorkMost) }
