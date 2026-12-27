//go:build windows && (amd64 || arm64)

package wintrack

// The ETW session and the probe file. Every structure layout and constant
// here is taken from Microsoft's documentation (evntrace.h, evntcons.h,
// winioctl.h) for 64-bit Windows; none of it has yet been run on a real
// Windows. The self-test at start is what proves it on each machine.

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"hcimig/internal/ownthread"
	"hcimig/internal/statedir"
	"hcimig/internal/transfer"
)

var (
	advapi32           = syscall.NewLazyDLL("advapi32.dll")
	procStartTraceW    = advapi32.NewProc("StartTraceW")
	procControlTraceW  = advapi32.NewProc("ControlTraceW")
	procOpenTraceW     = advapi32.NewProc("OpenTraceW")
	procProcessTrace   = advapi32.NewProc("ProcessTrace")
	procCloseTrace     = advapi32.NewProc("CloseTrace")
	procEnableTraceEx2 = advapi32.NewProc("EnableTraceEx2") // Windows 7 and later
	// Not in Microsoft's documentation; perfdisk.dll, the performance monitor's own
	// part for disks, is built on them (etw.count).
	procWmiOpenBlock     = advapi32.NewProc("WmiOpenBlock")
	procWmiQueryAllDataW = advapi32.NewProc("WmiQueryAllDataW")
	procWmiCloseBlock    = advapi32.NewProc("WmiCloseBlock")

	kernel32                              = syscall.NewLazyDLL("kernel32.dll")
	procQueryPerformanceCounter           = kernel32.NewProc("QueryPerformanceCounter")
	procQueryPerformanceFrequency         = kernel32.NewProc("QueryPerformanceFrequency")
	procRtlGetVersion                     = syscall.NewLazyDLL("ntdll.dll").NewProc("RtlGetVersion")
	procGetVolumePathNameW                = kernel32.NewProc("GetVolumePathNameW")
	procGetTickCount64                    = kernel32.NewProc("GetTickCount64")
	procGetVolumeNameForVolumeMountPointW = kernel32.NewProc("GetVolumeNameForVolumeMountPointW")
	procGetDiskFreeSpaceW                 = kernel32.NewProc("GetDiskFreeSpaceW")
	procGetVolumeInformationW             = kernel32.NewProc("GetVolumeInformationW")
	procGlobalMemoryStatusEx              = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetCurrentThread                  = kernel32.NewProc("GetCurrentThread")
	procSetThreadPriority                 = kernel32.NewProc("SetThreadPriority")
)

const (
	eventTraceRealTimeMode     = 0x00000100
	eventTraceSystemLoggerMode = 0x02000000 // Windows 8 and later
	eventTraceFlagDiskIO       = 0x00000100
	wnodeFlagTracedGUID        = 0x00020000
	clientContextQPC           = 1

	processTraceModeRealTime     = 0x00000100
	processTraceModeRawTimestamp = 0x00001000
	processTraceModeEventRecord  = 0x10000000

	enableProvider    = 1 // EVENT_CONTROL_CODE_ENABLE_PROVIDER
	traceLevelVerbose = 5
	enableWaitMS      = 10000

	controlQuery = 0
	controlStop  = 1
	controlFlush = 3

	errAccessDenied       = 5
	errSharingViolation   = 32
	errInsufficientBuffer = 122
	errAlreadyExists      = 183
	errMoreData           = 234

	// sizeof(EVENT_TRACE_PROPERTIES) on 64-bit Windows; the session name
	// follows it.
	propsSize = 120

	kernelLoggerName = "NT Kernel Logger"
	privateName      = "hcimig write tracking"

	// In the state folder: hcimig started the NT Kernel Logger; the self-test's file.
	markerFile = "kernel-logger-started"
	testFile   = "write-tracking-test.bin"

	ioctlVolumeGetDiskExtents = 0x00560000
	// IOCTL_VOLUME_LOGICAL_TO_PHYSICAL: where a byte of a volume lies on
	// its disks (every copy of it, for a mirrored volume).
	ioctlVolumeLogicalToPhysical = 0x00560020
	ioctlDiskPerformance         = 0x00070020
	fsctlGetRetrievalPointers    = 0x00090073

	fileFlagNoBuffering  = 0x20000000
	fileFlagWriteThrough = 0x80000000

	probeSize  = 1 << 20 // the self-test writes the whole file
	markerSize = 4096    // a cut writes only its start
)

// eventRecord is EVENT_RECORD (evntcons.h), 112 bytes on 64-bit Windows.
type eventRecord struct {
	Size              uint16
	HeaderType        uint16
	Flags             uint16
	EventProperty     uint16
	ThreadID          uint32
	ProcessID         uint32
	TimeStamp         int64
	ProviderID        GUID
	ID                uint16
	Version           uint8
	Channel           uint8
	Level             uint8
	Opcode            uint8
	Task              uint16
	Keyword           uint64
	ProcessorTime     uint64
	ActivityID        GUID
	BufferContext     uint32
	ExtendedDataCount uint16
	UserDataLength    uint16
	ExtendedData      uintptr
	UserData          *byte
	UserContext       uintptr
}

// eventTraceLogfile is EVENT_TRACE_LOGFILEW (evntrace.h), 448 bytes on
// 64-bit Windows. The parts this program does not use are kept as bytes.
type eventTraceLogfile struct {
	LogFileName         *uint16
	LoggerName          *uint16
	CurrentTime         int64
	BuffersRead         uint32
	ProcessTraceMode    uint32
	CurrentEvent        [88]byte  // EVENT_TRACE
	LogfileHeader       [280]byte // TRACE_LOGFILE_HEADER
	BufferCallback      uintptr
	BufferSize          uint32
	Filled              uint32
	EventsLost          uint32
	_                   uint32
	EventRecordCallback uintptr
	IsKernelTrace       uint32
	_                   uint32
	Context             uintptr
}

// The sizes above must be those of the documentation.
var (
	_ [unsafe.Sizeof(eventRecord{}) - 112]byte
	_ [112 - unsafe.Sizeof(eventRecord{})]byte
	_ [unsafe.Sizeof(eventTraceLogfile{}) - 448]byte
	_ [448 - unsafe.Sizeof(eventTraceLogfile{})]byte
)

// sink is the tracker the session's events go to (one per process).
var sink atomic.Pointer[Tracker]

var eventCallback = syscall.NewCallback(func(r *eventRecord) uintptr {
	t := sink.Load()
	if t == nil || r == nil {
		return 0
	}
	var data []byte
	if r.UserData != nil && r.UserDataLength > 0 {
		data = unsafe.Slice(r.UserData, int(r.UserDataLength))
	}
	t.Record(Record{Provider: r.ProviderID, ID: r.ID, Opcode: r.Opcode, Version: r.Version, Time: r.TimeStamp, Data: data})
	return 0
})

// Start starts the ETW session, its reader and the self-test. An error
// means tracking is not in use in this run, and says why.
func Start(cfg Config) (*Tracker, error) {
	var m [8]uint64 // MEMORYSTATUSEX: its size and the load, then the memory
	m[0] = uint64(unsafe.Sizeof(m))
	if r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&m[0]))); r != 0 {
		cfg.Memory = m[1]
	}
	t := newTracker(cfg)
	s, err := openETW(t)
	if err != nil {
		return nil, err
	}
	if err := t.begin(s); err != nil {
		return nil, err
	}
	return t, nil
}

type etw struct {
	t        *Tracker
	name     string
	handle   uint64 // the session (controller side)
	consumer uint64 // the reader's handle
	logfile  *eventTraceLogfile
	namePtr  *uint16
	freq     int64
	owned    string  // marker file saying this program started the NT Kernel Logger
	ordinary error   // set: not one of the kernel's sessions, and why (startOrdinarySession)
	demand   uintptr // what has Windows count the disks' requests (count)
	pf       *probeFile
	done     chan struct{}
	once     sync.Once
	gone     atomic.Bool // the session ended without this program stopping it
}

// stateDir is hcimig's state folder, made safe first (only SYSTEM and
// Administrators can write there): the marker that this program started
// the NT Kernel Logger and the write-tracking test file are kept in it.
func stateDir() (string, error) { return statedir.Ensure() }

func dirExists(p string) bool {
	st, err := os.Lstat(p)
	return err == nil && st.IsDir()
}

// StopLeftover stops a trace session that an hcimig left running on
// this machine when it was ended without stopping it (a session outlives
// the process that started it), and deletes the tracker's two files. The
// NT Kernel Logger is only stopped when the marker file says hcimig started
// it. For the removal of hcimig, and for the start of an agent when none that
// runs has a session (Held): nothing keeps tracing the disks for nobody. Not
// for a process whose own tracker still runs (Tracker.Close first). was: there
// was one.
func StopLeftover() (was bool) {
	was = stopLeft()
	// The marker is believed only in a folder that is safe; nothing is
	// made when the folder is not there.
	dir := statedir.Path()
	if dir == "" || !dirExists(dir) {
		return was
	}
	if _, err := statedir.Ensure(); err != nil {
		return was
	}
	owned := filepath.Join(dir, markerFile)
	dropOld(owned)
	if _, err := os.Stat(owned); err == nil {
		_, err = control(0, kernelLoggerName, controlStop)
		was = was || err == nil
		os.Remove(owned)
	}
	os.Remove(filepath.Join(dir, testFile))
	return was
}

// Held: an hcimig that runs on this machine keeps a record of writes now. It holds
// the test file open for as long, and lets nobody else open it to write.
func Held() bool {
	p, err := syscall.UTF16PtrFromString(filepath.Join(statedir.Path(), testFile))
	if err != nil {
		return false
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return err == syscall.Errno(errSharingViolation)
	}
	syscall.CloseHandle(h)
	return false
}

// dropOld deletes the marker when it is from before this Windows started. No session
// outlives a restart: who holds the NT Kernel Logger since then is another program.
func dropOld(marker string) {
	up, _, _ := procGetTickCount64.Call()
	if st, err := os.Stat(marker); err == nil && !sinceStart(st.ModTime(), time.Now(), time.Duration(up)*time.Millisecond) {
		os.Remove(marker)
	}
}

func newProps(name string, guid GUID, mode uint32) []byte {
	u := utf16.Encode([]rune(name + "\x00"))
	b := make([]byte, propsSize+2*len(u)+1024)
	le := binary.LittleEndian
	le.PutUint32(b[0:], uint32(len(b))) // Wnode.BufferSize
	copy(b[24:40], guid[:])             // Wnode.Guid
	le.PutUint32(b[40:], clientContextQPC)
	le.PutUint32(b[44:], wnodeFlagTracedGUID)
	least, most := traceBuffers(runtime.NumCPU())
	le.PutUint32(b[48:], bufferKB)      // BufferSize
	le.PutUint32(b[52:], uint32(least)) // MinimumBuffers
	le.PutUint32(b[56:], uint32(most))  // MaximumBuffers
	le.PutUint32(b[64:], mode)          // LogFileMode
	le.PutUint32(b[68:], 1)             // FlushTimer, seconds
	if guid == SystemTraceControlGUID || mode&eventTraceSystemLoggerMode != 0 {
		le.PutUint32(b[72:], eventTraceFlagDiskIO) // EnableFlags: a kernel session's
	}
	le.PutUint32(b[116:], propsSize) // LoggerNameOffset
	for i, c := range u {
		le.PutUint16(b[propsSize+2*i:], c)
	}
	return b
}

// controlProps is the structure a query, flush or stop of a session takes:
// zeroed but for its size and where Windows may write the two names, as
// the documentation of ControlTrace asks, and with the kernel logger's own
// id when that session is meant. It used to be the structure a session is
// started with (buffers, mode, the disk I/O flag, no id). Seen on the lab
// (Windows 7 SP1): after an agent had stopped its sessions that way, the
// system's own "Circular Kernel Context Logger" session was gone until the
// next restart, while "logman stop" of the same session left it running.
func controlProps(name string) []byte {
	u := utf16.Encode([]rune(name + "\x00"))
	b := make([]byte, propsSize+2*len(u)+1024)
	le := binary.LittleEndian
	le.PutUint32(b[0:], uint32(len(b))) // Wnode.BufferSize
	if name == kernelLoggerName {
		copy(b[24:40], SystemTraceControlGUID[:]) // Wnode.Guid
	}
	le.PutUint32(b[44:], wnodeFlagTracedGUID)
	le.PutUint32(b[112:], uint32(propsSize+2*len(u))) // LogFileNameOffset
	le.PutUint32(b[116:], propsSize)                  // LoggerNameOffset
	return b
}

func control(h uint64, name string, code uint32) ([]byte, error) {
	p := controlProps(name)
	var np *uint16
	if h == 0 {
		np, _ = syscall.UTF16PtrFromString(name)
	}
	r, _, _ := procControlTraceW.Call(uintptr(h), uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(&p[0])), uintptr(code))
	if r != 0 {
		return nil, syscall.Errno(r)
	}
	return p, nil
}

// stopLeft stops a session of hcimig's own name that an earlier run left. Before
// Windows 8 there is seldom one (startOrdinarySession), and it is stopped only
// when Windows says that it runs: the lab's Windows 7 lost a session of its own
// (controlProps) when stopping one by this name was tried and there was none.
// was: there was one.
func stopLeft() (was bool) {
	if !privatePossible(windowsVersion()) && !runs(privateName) {
		return false
	}
	_, err := control(0, privateName, controlStop)
	return err == nil
}

// runs: there is a session of this name. The answer names the session it is
// about, and only the very same name counts.
func runs(name string) bool {
	p, err := control(0, name, controlQuery)
	if err != nil {
		return false
	}
	for i, c := range utf16.Encode([]rune(name + "\x00")) {
		if binary.LittleEndian.Uint16(p[propsSize+2*i:]) != c {
			return false
		}
	}
	return true
}

func startTrace(name string, guid GUID, mode uint32) (uint64, syscall.Errno) {
	p := newProps(name, guid, mode)
	np, _ := syscall.UTF16PtrFromString(name)
	var h uint64
	r, _, _ := procStartTraceW.Call(uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(np)), uintptr(unsafe.Pointer(&p[0])))
	return h, syscall.Errno(r)
}

// windowsVersion is the real version of this Windows (RtlGetVersion does not
// depend on the program's manifest); 0, 0 when it cannot be asked.
func windowsVersion() (major, minor uint32) {
	var v struct {
		Size, Major, Minor, Build, Platform uint32
		CSD                                 [128]uint16
	}
	v.Size = uint32(unsafe.Sizeof(v))
	if r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&v))); r != 0 {
		return 0, 0
	}
	return v.Major, v.Minor
}

var errNoRights = errors.New("starting a kernel trace session needs Administrator rights")

// startSession starts one of the kernel's own trace sessions or, where none is
// to be had, an ordinary one with the same events.
func (e *etw) startSession() error {
	err := e.startKernelSession()
	if err == nil || err == errNoRights {
		return err
	}
	if oerr := e.startOrdinarySession(); oerr != nil {
		return fmt.Errorf("%v; nor did an ordinary trace session start: %v", err, oerr)
	}
	e.ordinary = err
	return nil
}

// startOrdinarySession: before Windows 8 a machine has one kernel session, and
// any tool may hold it (Process Monitor, xperf, powercfg, tasks of Windows
// itself). Any number of ordinary sessions can listen to
// Microsoft-Windows-Kernel-Disk beside it, and nobody else ends this one. What
// it is worth is found out on each machine (session.strict).
func (e *etw) startOrdinarySession() error {
	if err := procEnableTraceEx2.Find(); err != nil {
		return err
	}
	var g GUID
	rand.Read(g[:])
	h, r := startTrace(privateName, g, eventTraceRealTimeMode)
	if r == errAlreadyExists {
		// Left by an earlier run of this program that did not stop it.
		control(0, privateName, controlStop)
		h, r = startTrace(privateName, g, eventTraceRealTimeMode)
	}
	if r != 0 {
		return r
	}
	provider := KernelDiskGUID
	// Every level and every keyword: the ids tell the events apart (decode).
	// It waits until the provider is switched on, for the self-test's sake.
	ret, _, _ := procEnableTraceEx2.Call(uintptr(h), uintptr(unsafe.Pointer(&provider)), enableProvider, traceLevelVerbose, ^uintptr(0), 0, enableWaitMS, 0)
	if ret != 0 {
		control(h, privateName, controlStop)
		return fmt.Errorf("its provider Microsoft-Windows-Kernel-Disk: %v", syscall.Errno(ret))
	}
	e.handle, e.name = h, privateName
	return nil
}

// startKernelSession starts a private kernel session (Windows 8 and later), or
// the NT Kernel Logger when that is not possible and the logger is free.
func (e *etw) startKernelSession() error {
	var g GUID
	rand.Read(g[:])
	// A private kernel session (EVENT_TRACE_SYSTEM_LOGGER_MODE) exists from
	// Windows 8 / Server 2012 on. An older Windows does not refuse the
	// flag: it starts a session that carries no kernel event at all (lab,
	// Windows 7 SP1, 2026-12-05: started without an error, and the
	// self-test saw no write). So the version decides, not the answer.
	private := syscall.Errno(0)
	major, minor := windowsVersion()
	if privatePossible(major, minor) {
		h, r := startTrace(privateName, g, eventTraceRealTimeMode|eventTraceSystemLoggerMode)
		if r == errAlreadyExists {
			// Left by an earlier run of this program that did not stop it.
			control(0, privateName, controlStop)
			h, r = startTrace(privateName, g, eventTraceRealTimeMode|eventTraceSystemLoggerMode)
		}
		if r == 0 {
			e.handle, e.name = h, privateName
			return nil
		}
		if r == errAccessDenied {
			return errNoRights
		}
		private = r
	}
	// Windows 7 / 2008 R2: only the one NT Kernel Logger session exists.
	dir, err := stateDir()
	if err != nil {
		return fmt.Errorf("the NT Kernel Logger session is not used: %v", err)
	}
	e.owned = filepath.Join(dir, markerFile)
	dropOld(e.owned)
	stopLeft()
	h, r := startTrace(kernelLoggerName, SystemTraceControlGUID, eventTraceRealTimeMode)
	if r == errAccessDenied {
		return errNoRights
	}
	if r == errAlreadyExists {
		if _, err := os.Stat(e.owned); err != nil {
			if private == 0 {
				return fmt.Errorf("this Windows (%d.%d) has only the one NT Kernel Logger session, and another program is using it", major, minor)
			}
			return fmt.Errorf("a private kernel session could not be started (%v) and the NT Kernel Logger session is in use by another program", private)
		}
		control(0, kernelLoggerName, controlStop)
		h, r = startTrace(kernelLoggerName, SystemTraceControlGUID, eventTraceRealTimeMode)
	}
	if r != 0 && private == 0 {
		return fmt.Errorf("the NT Kernel Logger session could not be started (%v)", r)
	}
	if r != 0 {
		return fmt.Errorf("neither a private kernel session (%v) nor the NT Kernel Logger (%v) could be started", private, r)
	}
	statedir.CreateNew(e.owned, []byte("started by hcimig; it stops the session when it ends\n"))
	e.handle, e.name = h, kernelLoggerName
	return nil
}

func openETW(t *Tracker) (*etw, error) {
	if !sink.CompareAndSwap(nil, t) {
		return nil, errors.New("write tracking is already running in this process")
	}
	e := &etw{t: t, done: make(chan struct{})}
	if r, _, _ := procQueryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&e.freq))); r == 0 || e.freq <= 0 {
		sink.Store(nil)
		return nil, errors.New("the performance counter clock is not available")
	}
	pf, err := openProbe()
	if err != nil {
		sink.Store(nil)
		return nil, fmt.Errorf("the test file for the self-test could not be set up: %v", err)
	}
	e.pf = pf
	if err := e.startSession(); err != nil {
		pf.close()
		sink.Store(nil)
		return nil, err
	}
	e.namePtr, _ = syscall.UTF16PtrFromString(e.name)
	e.logfile = &eventTraceLogfile{
		LoggerName:          e.namePtr,
		ProcessTraceMode:    processTraceModeRealTime | processTraceModeEventRecord | processTraceModeRawTimestamp,
		EventRecordCallback: eventCallback,
	}
	r, _, cerr := procOpenTraceW.Call(uintptr(unsafe.Pointer(e.logfile)))
	if uint64(r) == ^uint64(0) {
		control(e.handle, e.name, controlStop)
		e.dropOwned()
		pf.close()
		sink.Store(nil)
		return nil, fmt.Errorf("cannot read the kernel trace session: %v", cerr)
	}
	e.consumer = uint64(r)
	// Windows hands the events over on the thread that asks for them. The rest
	// of the agent runs below the machine's programs (cmd/hcimig/prio.go); on a
	// server whose CPUs are all busy this thread got its turn too late with it,
	// and the buffers ran over. The highest priority in a program of the class
	// "below normal" is 8, what a thread of any normal program has.
	ownthread.Go(func() {
		defer close(e.done)
		const threadPriorityHighest = 2
		this, _, _ := procGetCurrentThread.Call()
		procSetThreadPriority.Call(this, threadPriorityHighest)
		r, _, _ := procProcessTrace.Call(uintptr(unsafe.Pointer(&e.consumer)), 1, 0, 0)
		var err error
		if r != 0 {
			err = syscall.Errno(r)
		}
		if t.Stopped(err) {
			// The session is no longer this program's: its marker must not
			// say so, or a session another program starts under that name
			// would be taken for a leftover and stopped.
			e.gone.Store(true)
			e.dropOwned()
		}
	})
	return e, nil
}

func (e *etw) dropOwned() {
	if e.owned != "" && e.name == kernelLoggerName {
		os.Remove(e.owned)
	}
}

func (e *etw) now() int64 {
	var v int64
	procQueryPerformanceCounter.Call(uintptr(unsafe.Pointer(&v)))
	return v
}

// slack: 1 ms of the counter.
func (e *etw) slack() int64 { return e.freq / 1000 }

func (e *etw) flush() error {
	_, err := control(e.handle, e.name, controlFlush)
	return err
}

func (e *etw) lost() (uint64, error) {
	p, err := control(e.handle, e.name, controlQuery)
	if err != nil {
		return 0, err
	}
	le := binary.LittleEndian
	// EventsLost, LogBuffersLost, RealTimeBuffersLost.
	return uint64(le.Uint32(p[88:])) + uint64(le.Uint32(p[96:])) + uint64(le.Uint32(p[100:])), nil
}

// diskPerfGUID names the block of data in which Windows' partition manager keeps what
// it counts of each disk.
var diskPerfGUID = mustGUID("bdd865d1-d7c1-11d0-a501-00a0c9062910")

// count asks for the disks' performance data and holds on to it. Windows counts "on
// demand", as its own diskperf says: until some program has asked for these data,
// IOCTL_DISK_PERFORMANCE answers "Incorrect function" (lab, 2026-12-26, Server 2008 R2
// and 2025 as they were installed), although its documentation has it switch the
// counters on. Once they are asked for it answers for every disk. It is asked here the
// way the performance monitor asks, but not through the performance monitor
// (HKEY_PERFORMANCE_DATA): that would load other programs' libraries into this one.
func (e *etw) count() error {
	for _, p := range []*syscall.LazyProc{procWmiOpenBlock, procWmiQueryAllDataW, procWmiCloseBlock} {
		if err := p.Find(); err != nil {
			return err
		}
	}
	if r, _, _ := procWmiOpenBlock.Call(uintptr(unsafe.Pointer(&diskPerfGUID)), syscall.GENERIC_READ, uintptr(unsafe.Pointer(&e.demand))); r != 0 {
		e.demand = 0
		return syscall.Errno(r)
	}
	for size := uint32(64 << 10); ; { // some 400 bytes for each disk and each volume
		b := make([]byte, size)
		r, _, _ := procWmiQueryAllDataW.Call(e.demand, uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&b[0])))
		switch {
		case r == 0:
			return nil
		case r != errInsufficientBuffer || int(size) <= len(b) || size > 64<<20:
			return syscall.Errno(r)
		}
	}
}

// counters is what Windows counts of a disk (IOCTL_DISK_PERFORMANCE; count): a
// DISK_PERFORMANCE, with BytesWritten at 8 and QueueDepth at 48.
func counters(disk uint32) ([]byte, error) {
	h, err := openPath(drivePath(disk), 0)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(h)
	out := make([]byte, 88)
	_, err = ioctl(h, ioctlDiskPerformance, nil, out)
	return out, err
}

func drivePath(disk uint32) string { return fmt.Sprintf(`\\.\PhysicalDrive%d`, disk) }

func (e *etw) written(disk uint32) (uint64, error) {
	c, err := counters(disk)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(c[8:]), nil
}

// underWay: what the performance monitor shows as "Current Disk Queue Length",
// "the number of requests outstanding on the disk", those in service included.
func (e *etw) underWay(disk uint32) (uint32, error) {
	c, err := counters(disk)
	if err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint32(c[48:]), nil
}

func (e *etw) readMark(disk uint32, off uint64) error {
	p, err := syscall.UTF16PtrFromString(drivePath(disk))
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, fileFlagNoBuffering, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	var n uint32
	o := syscall.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
	if err := syscall.ReadFile(h, transfer.AlignedBuf(markSize), &n, &o); err != nil {
		return err
	}
	if n != markSize {
		return fmt.Errorf("%d of %d bytes", n, markSize)
	}
	return nil
}

// arrival: PhysicalDriveN stands for a device \Device\HarddiskN\DRm, and
// Windows' disk driver counts m up with every disk that arrives, until the
// machine starts again (DiskGenerateDeviceName in its source).
func (e *etw) arrival(disk uint32) string {
	dev := DosDevice(fmt.Sprintf("PhysicalDrive%d", disk))
	return dev[strings.LastIndexByte(dev, '\\')+1:]
}

func (e *etw) probeAreas(whole bool) ([]Area, error) { return e.pf.areas(whole) }
func (e *etw) probeWrite(whole bool) error           { return e.pf.write(whole) }

func (e *etw) close() error {
	var err error
	e.once.Do(func() {
		// A session that has ended by itself is not stopped: on an old
		// Windows the handle and the name are the same for whoever holds
		// the NT Kernel Logger now.
		if !e.gone.Load() {
			_, err = control(e.handle, e.name, controlStop)
		}
		procCloseTrace.Call(uintptr(e.consumer))
		select {
		case <-e.done:
		case <-time.After(2 * time.Second):
		}
		if e.demand != 0 {
			procWmiCloseBlock.Call(e.demand)
		}
		e.dropOwned()
		e.pf.close()
		sink.CompareAndSwap(e.t, nil)
	})
	return err
}

func (e *etw) strict() bool { return e.ordinary != nil }

func (e *etw) describe() string {
	s := fmt.Sprintf("kernel trace session %q, disk write events", e.name)
	if e.ordinary != nil {
		s = fmt.Sprintf("trace session %q, write events of Microsoft-Windows-Kernel-Disk, as %v", e.name, e.ordinary)
	}
	return fmt.Sprintf("%s; test file %s on PhysicalDrive%d", s, e.pf.path, e.pf.disk)
}

// ---------------------------------------------------------------------------
// The probe file

func openPath(path string, access uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	return syscall.CreateFile(p, access, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, 0, 0)
}

func ioctl(h syscall.Handle, code uint32, in, out []byte) (uint32, error) {
	var n uint32
	var ip, op *byte
	if len(in) > 0 {
		ip = &in[0]
	}
	if len(out) > 0 {
		op = &out[0]
	}
	err := syscall.DeviceIoControl(h, code, ip, uint32(len(in)), op, uint32(len(out)), &n, nil)
	return n, err
}

// probeFile is a file of this program on an NTFS volume, written without
// the cache and through to the disk, whose place on the disk is asked from
// the filesystem: what the trace must show when it is written.
type probeFile struct {
	path     string
	h        syscall.Handle
	disk     uint32
	volStart uint64
	cluster  uint64
	buf      []byte
	// vol: the volume itself, kept open when it is made of several pieces
	// of disk (a mirrored system volume of Windows' disk management):
	// Windows is then asked where each part of the file lies (toDisk).
	vol syscall.Handle
}

func openProbe() (*probeFile, error) {
	dir, err := stateDir()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, testFile)
	pp, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(pp, syscall.GENERIC_READ|syscall.GENERIC_WRITE, syscall.FILE_SHARE_READ, nil,
		syscall.CREATE_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL|fileFlagNoBuffering|fileFlagWriteThrough, 0)
	if err != nil {
		return nil, err
	}
	f := &probeFile{path: path, h: h, buf: transfer.AlignedBuf(probeSize), vol: syscall.InvalidHandle}
	if err := statedir.Own(path); err != nil {
		f.close()
		return nil, err
	}
	fail := func(err error) (*probeFile, error) {
		f.close()
		return nil, err
	}
	// The first write allocates the file's clusters; later writes go to
	// the same place (NTFS overwrites in place).
	if err := f.write(true); err != nil {
		return fail(err)
	}
	root := make([]uint16, 300)
	if r, _, err := procGetVolumePathNameW.Call(uintptr(unsafe.Pointer(pp)), uintptr(unsafe.Pointer(&root[0])), uintptr(len(root))); r == 0 {
		return fail(fmt.Errorf("volume of %s: %v", path, err))
	}
	fsName := make([]uint16, 64)
	if r, _, err := procGetVolumeInformationW.Call(uintptr(unsafe.Pointer(&root[0])), 0, 0, 0, 0, 0, uintptr(unsafe.Pointer(&fsName[0])), uintptr(len(fsName))); r == 0 {
		return fail(fmt.Errorf("filesystem of %s: %v", syscall.UTF16ToString(root), err))
	} else if fs := syscall.UTF16ToString(fsName); fs != "NTFS" {
		return fail(fmt.Errorf("%s is %s; the test file needs NTFS", syscall.UTF16ToString(root), fs))
	}
	var spc, bps, free, totalc uint32
	if r, _, err := procGetDiskFreeSpaceW.Call(uintptr(unsafe.Pointer(&root[0])), uintptr(unsafe.Pointer(&spc)), uintptr(unsafe.Pointer(&bps)),
		uintptr(unsafe.Pointer(&free)), uintptr(unsafe.Pointer(&totalc))); r == 0 || spc == 0 || bps == 0 {
		return fail(fmt.Errorf("cluster size of %s: %v", syscall.UTF16ToString(root), err))
	}
	f.cluster = uint64(spc) * uint64(bps)
	vol := make([]uint16, 64)
	if r, _, err := procGetVolumeNameForVolumeMountPointW.Call(uintptr(unsafe.Pointer(&root[0])), uintptr(unsafe.Pointer(&vol[0])), uintptr(len(vol))); r == 0 {
		return fail(fmt.Errorf("volume name of %s: %v", syscall.UTF16ToString(root), err))
	}
	vname := syscall.UTF16ToString(vol)
	if len(vname) > 0 && vname[len(vname)-1] == '\\' {
		vname = vname[:len(vname)-1]
	}
	vh, err := openPath(vname, 0)
	if err != nil {
		return fail(fmt.Errorf("open %s: %v", vname, err))
	}
	out := make([]byte, 8+24*16)
	_, err = ioctl(vh, ioctlVolumeGetDiskExtents, nil, out)
	if err != nil {
		syscall.CloseHandle(vh)
		return fail(fmt.Errorf("disk extents of %s: %v", vname, err))
	}
	if n := binary.LittleEndian.Uint32(out); n != 1 {
		// A volume of several pieces (the lab's mirrored C:, 2026-12-06:
		// tracking was off for the whole machine because of it). Where the
		// file lies is asked from Windows, piece by piece; a file that
		// Windows cannot place in one straight run is refused as before.
		f.vol = vh
		a, err := f.areas(true)
		if err != nil {
			return fail(fmt.Errorf("the volume of the test file is made of %d pieces of disk, and %v", n, err))
		}
		f.disk = a[0].Disk
		return f, nil
	}
	syscall.CloseHandle(vh)
	f.disk = binary.LittleEndian.Uint32(out[8:])
	f.volStart = binary.LittleEndian.Uint64(out[16:])
	return f, nil
}

// toDisk turns areas of the volume (offsets from its start) into areas of
// a disk by asking Windows where the first and the last sector of each lie.
// On a mirrored volume Windows names every copy; the first is taken (a
// write goes to all of them, and the trace is per disk).
func (f *probeFile) toDisk(vol []Area) ([]Area, error) {
	ask := func(v uint64) (uint32, uint64, error) {
		in := make([]byte, 8)
		binary.LittleEndian.PutUint64(in, v)
		out := make([]byte, 8+16*8)
		n, err := ioctl(f.vol, ioctlVolumeLogicalToPhysical, in, out)
		if err != nil {
			return 0, 0, fmt.Errorf("Windows does not say where byte %d of the volume lies: %v", v, err)
		}
		return firstPhysical(out[:n])
	}
	var res []Area
	for _, a := range vol {
		d0, o0, err := ask(a.Offset)
		if err != nil {
			return nil, err
		}
		d1, o1, err := ask(a.Offset + a.Length - sectorSize)
		if err != nil {
			return nil, err
		}
		got, err := straightArea(a, d0, o0, d1, o1)
		if err != nil {
			return nil, err
		}
		res = append(res, got)
	}
	return res, nil
}

// areas asks NTFS where the file's first bytes are on the disk, every time:
// a defragmenter may move the file.
func (f *probeFile) areas(whole bool) ([]Area, error) {
	in := make([]byte, 8) // STARTING_VCN_INPUT_BUFFER: VCN 0
	out := make([]byte, 16+16*512)
	if _, err := ioctl(f.h, fsctlGetRetrievalPointers, in, out); err != nil {
		if err == syscall.Errno(errMoreData) {
			return nil, errors.New("the test file is in too many pieces")
		}
		return nil, fmt.Errorf("FSCTL_GET_RETRIEVAL_POINTERS: %v", err)
	}
	want := uint64(markerSize)
	if whole {
		want = probeSize
	}
	if f.vol != syscall.InvalidHandle {
		a, err := areasOf(out, f.cluster, 0, want, 0)
		if err != nil {
			return nil, err
		}
		return f.toDisk(a)
	}
	return areasOf(out, f.cluster, f.volStart, want, f.disk)
}

// write writes new random bytes to the start of the file (all of it, or
// the marker) through to the disk.
func (f *probeFile) write(whole bool) error {
	n := markerSize
	if whole {
		n = probeSize
	}
	b := f.buf[:n]
	rand.Read(b)
	var done uint32
	o := syscall.Overlapped{}
	if err := syscall.WriteFile(f.h, b, &done, &o); err != nil {
		return err
	}
	if int(done) != n {
		return fmt.Errorf("short write: %d of %d bytes", done, n)
	}
	return syscall.FlushFileBuffers(f.h)
}

func (f *probeFile) close() {
	if f.vol != syscall.InvalidHandle {
		syscall.CloseHandle(f.vol)
		f.vol = syscall.InvalidHandle
	}
	if f.h != syscall.InvalidHandle {
		syscall.CloseHandle(f.h)
		f.h = syscall.InvalidHandle
	}
	os.Remove(f.path)
}
