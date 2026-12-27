package source

import (
	"encoding/binary"
	"regexp"
	"unicode/utf16"
)

// busySerial reads what the drivers of a Windows say of their serial ports
// (MSSerial_CommInfo in wmidata.h) and returns the devices whose port a program has
// open, by their instance ("ACPI\PNP0501\1"). To ask that way opens no port: to
// open one would move its lines, which a device at the other end can see.
func busySerial(b []byte) (busy []string) {
	const (
		head      = 60   // WNODE_ALL_DATA up to the sizes of the records
		sameSize  = 0x10 // WNODE_FLAG_FIXED_INSTANCE_SIZE
		isBusy    = 60   // SERIAL_WMI_COMM_DATA.IsBusy
		mostNodes = 64
	)
	u32 := func(at int) int {
		if at < 0 || at+4 > len(b) {
			return 0
		}
		return int(int32(binary.LittleEndian.Uint32(b[at:])))
	}
	// One node for each driver, each with a record for each of its ports.
	for at, n := 0, 0; at >= 0 && at+head+4 <= len(b) && n < mostNodes; n++ {
		names := at + u32(at+56)
		for i := 0; i < u32(at+52) && i < 1024; i++ {
			data, size := at+u32(at+head+8*i), u32(at+head+4+8*i)
			if u32(at+44)&sameSize != 0 {
				size = u32(at + head)
				data = at + u32(at+48) + i*((size+7)&^7)
			}
			if size <= isBusy || data < 0 || data+isBusy >= len(b) || b[data+isBusy] == 0 {
				continue
			}
			if name := countedText(b, at+u32(names+4*i)); name != "" {
				busy = append(busy, nodeNumber.ReplaceAllString(name, ""))
			}
		}
		next := u32(at + 12) // WNODE_HEADER.Linkage
		if next <= 0 {
			break
		}
		at += next
	}
	return busy
}

// nodeNumber: Windows puts it behind the instance of the device.
var nodeNumber = regexp.MustCompile(`_[0-9]+$`)

// countedText: a text of Windows with its length in bytes before it.
func countedText(b []byte, at int) string {
	if at < 0 || at+2 > len(b) {
		return ""
	}
	n := int(binary.LittleEndian.Uint16(b[at:]))
	if at+2+n > len(b) {
		return ""
	}
	u := make([]uint16, n/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[at+2+2*i:])
	}
	return string(utf16.Decode(u))
}
