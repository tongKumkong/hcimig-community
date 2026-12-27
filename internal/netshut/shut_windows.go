package netshut

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// The calls of Windows' filtering platform (fwpuclnt.dll; there since Windows
// Vista). Each returns 0 or a code. Looked up when they are used, so that a
// Windows without them says so.
var (
	fwpuclnt            = syscall.NewLazyDLL("fwpuclnt.dll")
	procEngineOpen      = fwpuclnt.NewProc("FwpmEngineOpen0")
	procEngineClose     = fwpuclnt.NewProc("FwpmEngineClose0")
	procBegin           = fwpuclnt.NewProc("FwpmTransactionBegin0")
	procCommit          = fwpuclnt.NewProc("FwpmTransactionCommit0")
	procSubLayerAdd     = fwpuclnt.NewProc("FwpmSubLayerAdd0")
	procSubLayerGet     = fwpuclnt.NewProc("FwpmSubLayerGetByKey0")
	procSubLayerDelete  = fwpuclnt.NewProc("FwpmSubLayerDeleteByKey0")
	procFilterAdd       = fwpuclnt.NewProc("FwpmFilterAdd0")
	procFilterDelete    = fwpuclnt.NewProc("FwpmFilterDeleteByKey0")
	procAppIDFromFile   = fwpuclnt.NewProc("FwpmGetAppIdFromFileName0")
	procFreeMemory      = fwpuclnt.NewProc("FwpmFreeMemory0")
	procsOfThePlatform  = []*syscall.LazyProc{procEngineOpen, procEngineClose, procBegin, procCommit, procSubLayerAdd, procSubLayerGet, procSubLayerDelete, procFilterAdd, procFilterDelete, procAppIDFromFile, procFreeMemory}
	errSubLayerNotFound = failure{"FwpmSubLayerGetByKey0", noSubLayer}
)

const (
	noFilter   = 0x80320003 // FWP_E_FILTER_NOT_FOUND
	noSubLayer = 0x80320007 // FWP_E_SUBLAYER_NOT_FOUND
	noObject   = 0x80320008 // FWP_E_NOT_FOUND
)

// notThere: what was to be deleted by its name does not exist.
func notThere(err error) bool {
	f, _ := err.(failure)
	return f.code == noFilter || f.code == noSubLayer || f.code == noObject
}

type failure struct {
	call string
	code uint32
}

func (f failure) Error() string {
	switch {
	case f.code == 1753 || f.code == 1722: // EPT_S_NOT_REGISTERED, RPC_S_SERVER_UNAVAILABLE
		return "Windows' service \"Base Filtering Engine\" does not run"
	case f.code < 0x10000:
		return fmt.Sprintf("%s: %v", f.call, syscall.Errno(f.code))
	}
	return fmt.Sprintf("%s: %#x", f.call, f.code)
}

func call(p *syscall.LazyProc, args ...uintptr) error {
	r, _, _ := p.Call(args...)
	if code := uint32(r); code != 0 { // a DWORD: the upper half of the register is anything
		return failure{p.Name, code}
	}
	return nil
}

// memory holds what Windows reads or writes during a call: on the heap,
// which does not move, and in use until the calls are over (KeepAlive).
type memory struct{ blocks [][]uint64 }

func (m *memory) block(size int) unsafe.Pointer {
	w := make([]uint64, size/8+1)
	m.blocks = append(m.blocks, w)
	return unsafe.Pointer(&w[0])
}

func (m *memory) put(b []byte) uint64 {
	p := m.block(len(b))
	copy(unsafe.Slice((*byte)(p), len(b)), b)
	return uint64(uintptr(p))
}

func (m *memory) encoder() encoder {
	return encoder{ptr: int(unsafe.Sizeof(uintptr(0))), put: m.put}
}

func newKey() (g guid, err error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return g, err
	}
	g.a, g.b, g.c = binary.LittleEndian.Uint32(b[:]), binary.LittleEndian.Uint16(b[4:]), binary.LittleEndian.Uint16(b[6:])
	copy(g.d[:], b[8:])
	return g, nil
}

func (m *memory) key(g guid) uintptr {
	s := &cstruct{ptr: 4}
	s.guid(g)
	return uintptr(m.put(s.bytes()))
}

func (m *memory) openEngine(dynamic bool) (uintptr, error) {
	const authnWinNT = 10 // RPC_C_AUTHN_WINNT
	out := (*uintptr)(m.block(8))
	err := call(procEngineOpen, 0, authnWinNT, 0, uintptr(m.put(m.encoder().session(dynamic))), uintptr(unsafe.Pointer(out)))
	return *out, err
}

func (m *memory) addSublayer(engine uintptr, key guid) error {
	return call(procSubLayerAdd, engine, uintptr(m.put(m.encoder().sublayer(key))), 0)
}

// findSublayer: nil when it is there.
func (m *memory) findSublayer(engine uintptr, key guid) error {
	out := m.block(8)
	err := call(procSubLayerGet, engine, m.key(key), uintptr(out))
	if err == nil {
		procFreeMemory.Call(uintptr(out))
	}
	return err
}

// leavesNothing shows on this very Windows that what a session of this kind
// adds is gone when it ends, with a sublayer, which does nothing by itself.
// The network is shut only after that: it must not be possible that it stays
// so.
func leavesNothing() error {
	m := &memory{}
	defer runtime.KeepAlive(m)
	key, err := newKey()
	if err != nil {
		return err
	}
	engine, err := m.openEngine(true)
	if err != nil {
		return err
	}
	if err = m.addSublayer(engine, key); err == nil {
		err = m.findSublayer(engine, key)
	}
	if cerr := call(procEngineClose, engine); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if engine, err = m.openEngine(true); err != nil {
		return err
	}
	defer call(procEngineClose, engine)
	switch err := m.findSublayer(engine, key); err {
	case errSubLayerNotFound:
		return nil
	case nil:
		call(procSubLayerDelete, engine, m.key(key))
		return errors.New("a trial showed that Windows would not take the block away by itself")
	default:
		return err
	}
}

// appID is what Windows' filters call the program of a file.
func (m *memory) appID(file string) ([]byte, error) {
	var name []byte
	for _, c := range append(utf16.Encode([]rune(file)), 0) {
		name = append(name, byte(c), byte(c>>8))
	}
	out := m.block(8)
	if err := call(procAppIDFromFile, uintptr(m.put(name)), uintptr(out)); err != nil {
		return nil, err
	}
	blob := *(**struct { // FWP_BYTE_BLOB, in memory of Windows'
		size uint32
		data *byte
	})(out)
	if blob == nil || blob.data == nil || blob.size == 0 || blob.size > 1<<16 {
		return nil, errors.New("Windows has no name for hcimig's program file")
	}
	id := append([]byte(nil), unsafe.Slice(blob.data, blob.size)...)
	procFreeMemory.Call(uintptr(out))
	return id, nil
}

func hasPlatform() error {
	for _, pr := range procsOfThePlatform {
		if err := pr.Find(); err != nil {
			return fmt.Errorf("this Windows has no filtering platform for it (%v)", err)
		}
	}
	return nil
}

// ready is what Prepare found.
var ready struct {
	program string
	id      []byte
}

// Prepare does everything of Shut that needs the disk, and shuts nothing: the
// platform's library is loaded, its service has answered, a trial has shown
// that a block goes away by itself, and the program has its name. An error:
// Shut would fail too.
func Prepare(program string) error {
	if err := hasPlatform(); err != nil {
		return err
	}
	if err := leavesNothing(); err != nil {
		return err
	}
	m := &memory{}
	defer runtime.KeepAlive(m)
	id, err := m.appID(program)
	if err == nil {
		ready.program, ready.id = program, id
	}
	return err
}

// Shut shuts the network of this machine for everything but the plan, all at
// once, until the block is opened or this process ends.
func Shut(p Plan) (Block, error) {
	if err := hasPlatform(); err != nil {
		return nil, err
	}
	if err := leavesNothing(); err != nil {
		return nil, err
	}
	m := &memory{}
	defer runtime.KeepAlive(m)
	program, err := ready.id, error(nil)
	if program == nil || ready.program != p.Program {
		if program, err = m.appID(p.Program); err != nil {
			return nil, err
		}
	}
	key, err := newKey()
	if err != nil {
		return nil, err
	}
	b := &block{rules: p.rules(program), layer: key}
	if b.engine, err = m.openEngine(true); err != nil {
		return nil, err
	}
	if err = m.shut(b.engine, b.rules, key, func(int) guid { return guid{} }); err != nil {
		call(procEngineClose, b.engine)
		return nil, err
	}
	return b, nil
}

// shut adds the rules in a sublayer of their own, all of them or none.
func (m *memory) shut(engine uintptr, rules []rule, sublayer guid, key func(i int) guid) error {
	err := call(procBegin, engine, 0) // undone with the end of the session when it is not brought to its end
	if err == nil {
		err = m.addSublayer(engine, sublayer)
	}
	for i, r := range rules {
		if err == nil {
			err = call(procFilterAdd, engine, uintptr(m.put(m.encoder().filter(r, key(i), sublayer))), 0, 0)
		}
	}
	if err == nil {
		err = call(procCommit, engine)
	}
	return err
}

// block is a network that is shut.
type block struct {
	engine uintptr // the dynamic session
	rules  []rule
	layer  guid // the sublayer they lie in
	stays  bool
}

// Holds: Windows deletes neither the sublayer nor the filters in it while the
// session lives, and its filtering service forgets both when it is started anew.
func (b *block) Holds() error {
	m := &memory{}
	defer runtime.KeepAlive(m)
	return m.findSublayer(b.engine, b.layer)
}

func (b *block) Stay() error {
	if _, err := Clear(); err != nil { // of a shutdown that did not come, long ago
		return err
	}
	m := &memory{}
	defer runtime.KeepAlive(m)
	engine, err := m.openEngine(false)
	if err != nil {
		return err
	}
	defer call(procEngineClose, engine)
	if err := m.shut(engine, b.rules, stayLayer, stayRule); err != nil {
		return err
	}
	b.stays = true
	return nil
}

func (b *block) Open() error {
	var err error
	if b.stays {
		if _, err = Clear(); err == nil {
			b.stays = false
		}
	}
	call(procEngineClose, b.engine)
	return err
}

// Clear takes away what Stay has left on this machine, whichever process did
// it. was: there was something.
func Clear() (was bool, err error) {
	if err := hasPlatform(); err != nil {
		return false, nil // nothing can be there
	}
	m := &memory{}
	defer runtime.KeepAlive(m)
	engine, err := m.openEngine(false)
	if err != nil {
		return false, err
	}
	defer call(procEngineClose, engine)
	for i := 0; ; i++ {
		err := call(procFilterDelete, engine, m.key(stayRule(i)))
		if notThere(err) {
			break
		}
		if err != nil {
			return was, err
		}
		was = true
	}
	err = call(procSubLayerDelete, engine, m.key(stayLayer))
	if notThere(err) {
		return was, nil
	}
	return true, err
}
