package source

import (
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"hcimig/internal/inventory"
)

// What hangs on this Windows and does not come along (inventory/attached.go): by
// its registry and its list of devices. Nothing is opened or changed.

// localAttached: that of this machine.
func localAttached(m *inventory.Machine) []inventory.Attached {
	out := inventory.WindowsAttached(liveRegistry{}, deviceTree{})
	if localPhysical(m) {
		out = append(out, boardPorts()...)
	}
	return inventory.CleanAttached(out)
}

// localDesktop: Machine.Desktop.
func localDesktop() string { return inventory.DesktopOf(liveRegistry{}) }

// liveRegistry is the registry of the running system (inventory.Registry).
type liveRegistry struct{}

func openKey(key string) (h syscall.Handle, ok bool) {
	kp, err := syscall.UTF16PtrFromString(key)
	if err != nil {
		return 0, false
	}
	return h, syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, kp, 0, syscall.KEY_READ|0x0100 /* KEY_WOW64_64KEY */, &h) == nil
}

func (liveRegistry) Keys(key string) []string { return regSubKeys(key) }

func (liveRegistry) Names(key string) (out []string) {
	h, ok := openKey(key)
	if !ok {
		return nil
	}
	defer syscall.RegCloseKey(h)
	buf := make([]uint16, 16384) // a value's name is at most 16,383 characters
	for i := uint32(0); i < 4096; i++ {
		n := uint32(len(buf))
		if r, _, _ := procRegEnumValueW.Call(uintptr(h), uintptr(i), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)), 0, 0, 0, 0); r != 0 {
			break
		}
		out = append(out, syscall.UTF16ToString(buf[:n]))
	}
	return out
}

func (liveRegistry) Value(key, name string) []byte {
	h, ok := openKey(key)
	if !ok {
		return nil
	}
	defer syscall.RegCloseKey(h)
	np, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return nil
	}
	buf := make([]byte, 16<<10)
	n := uint32(len(buf))
	if syscall.RegQueryValueEx(h, np, nil, nil, &buf[0], &n) != nil {
		return nil
	}
	return buf[:n]
}

// deviceTree asks Windows which devices are there (inventory.Presence).
type deviceTree struct{}

var (
	cfgmgr32        = syscall.NewLazyDLL("cfgmgr32.dll")
	procLocateNode  = cfgmgr32.NewProc("CM_Locate_DevNodeW")
	procNodeParent  = cfgmgr32.NewProc("CM_Get_Parent")
	procNodeID      = cfgmgr32.NewProc("CM_Get_Device_IDW")
	procOpenBlock   = advapi32.NewProc("WmiOpenBlock")
	procQueryBlock  = advapi32.NewProc("WmiQueryAllDataW")
	procCloseBlock  = advapi32.NewProc("WmiCloseBlock")
	serialPortsGUID = syscall.GUID{Data1: 0xedb16a62, Data2: 0xb16c, Data3: 0x11d1, Data4: [8]byte{0xbd, 0x98, 0x00, 0xa0, 0xc9, 0x06, 0xbe, 0x2d}} // MSSerial_CommInfo
)

// node: a device that is there now, 0 for one that only the registry knows.
func node(inst string) (n uint32) {
	p, err := syscall.UTF16PtrFromString(inst)
	if err != nil || procLocateNode.Find() != nil {
		return 0
	}
	const normal = 0 // CM_LOCATE_DEVNODE_NORMAL: only what is in the tree now
	if r, _, _ := procLocateNode.Call(uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(p)), normal); r != 0 {
		return 0
	}
	return n
}

func (deviceTree) Present(inst string) bool { return node(inst) != 0 }

func (deviceTree) Parent(inst string) string {
	n := node(inst)
	if n == 0 || procNodeParent.Find() != nil || procNodeID.Find() != nil {
		return ""
	}
	var up uint32
	if r, _, _ := procNodeParent.Call(uintptr(unsafe.Pointer(&up)), uintptr(n), 0); r != 0 {
		return ""
	}
	buf := make([]uint16, 201) // MAX_DEVICE_ID_LEN and its end
	if r, _, _ := procNodeID.Call(uintptr(up), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0); r != 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

// portsUsed: the ports of the main board that a program had open since the agent
// started: one that is stopped for an hour still needs its line on the new VM.
var portsUsed = struct {
	sync.Mutex
	names map[string]bool
}{names: map[string]bool{}}

// boardPorts: the serial ports of the main board that a program has open. Which
// program that is, Windows says only to somebody who looks into every process.
func boardPorts() (out []inventory.Attached) {
	portsUsed.Lock()
	defer portsUsed.Unlock()
	for _, inst := range busySerial(serialPorts()) {
		switch bus, _, _ := strings.Cut(strings.ToUpper(inst), `\`); bus {
		case "ACPI", "ISAPNP", "ROOT": // a port on an adapter or a card is told in any case
			if name := regString(`SYSTEM\CurrentControlSet\Enum\`+inst+`\Device Parameters`, "PortName"); name != "" {
				portsUsed.names[name] = true
			}
		}
	}
	for n := range portsUsed.names {
		out = append(out, inventory.Attached{Kind: inventory.AttachedPort, Name: n})
	}
	return out
}

// serialPorts asks the drivers of all serial ports for what they know of them
// (busySerial); nil: they do not say.
func serialPorts() []byte {
	for _, p := range []*syscall.LazyProc{procOpenBlock, procQueryBlock, procCloseBlock} {
		if p.Find() != nil {
			return nil
		}
	}
	const query = 0x0001 // WMIGUID_QUERY
	var h uintptr
	if r, _, _ := procOpenBlock.Call(uintptr(unsafe.Pointer(&serialPortsGUID)), query, uintptr(unsafe.Pointer(&h))); r != 0 {
		return nil
	}
	defer procCloseBlock.Call(h)
	buf := make([]byte, 64<<10)
	n := uint32(len(buf))
	if r, _, _ := procQueryBlock.Call(h, uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&buf[0]))); r != 0 || int(n) > len(buf) {
		return nil
	}
	return buf[:n]
}
