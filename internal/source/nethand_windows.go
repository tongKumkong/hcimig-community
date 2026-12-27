package source

import (
	"context"
	"encoding/binary"
	"net"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/inventory"
)

var (
	iphlpapi                = syscall.NewLazyDLL("iphlpapi.dll")
	procGetIpForwardTable2  = iphlpapi.NewProc("GetIpForwardTable2")
	procFreeMibTable        = iphlpapi.NewProc("FreeMibTable")
	procInterfaceLuidToGuid = iphlpapi.NewProc("ConvertInterfaceLuidToGuid")
)

// MIB_IPFORWARD_ROW2, the same on every Windows.
const (
	routeRow     = 104
	routeBits    = 40 // the network's length; its address is at 16, the router's at 48
	routeProto   = 88
	routeOrigin  = 100
	routeNetMgmt = 3 // MIB_IPPROTO_NETMGMT: a person, a program
	routeManual  = 0 // NlroManual: not a DHCP server
)

// localNetByHand: "route add" without -p. A cluster sets routes of its own.
func localNetByHand(nics []inventory.NIC) []inventory.ByHand {
	cards := map[string]bool{}
	for _, n := range nics {
		if n.GUID != "" && n.Left == "" && n.DHCP == "" { // (a DHCP server may have sent the route)
			cards[strings.ToLower(n.GUID)] = true
		}
	}
	if len(cards) == 0 || clusterNode() {
		return nil
	}
	return routesByHand(activeRoutes(), cards, theRouter(nics), func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "netsh.exe", "interface", "ipv4", "show", "route", "store=persistent")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		b, err := cmd.Output()
		return string(b), err == nil
	})
}

// activeRoutes: the IPv4 routes in effect that came from "route", "netsh", PowerShell or a
// program, not from the network itself.
func activeRoutes() (out []winRoute) {
	var table unsafe.Pointer // MIB_IPFORWARD_TABLE2: how many, then the rows at 8
	if procGetIpForwardTable2.Find() != nil {
		return nil // older than Vista
	}
	if r, _, _ := procGetIpForwardTable2.Call(syscall.AF_INET, uintptr(unsafe.Pointer(&table))); r != 0 || table == nil {
		return nil
	}
	defer procFreeMibTable.Call(uintptr(table))
	n := int(*(*uint32)(table))
	for i := 0; i < n && i < 100000; i++ {
		b := (*[routeRow]byte)(unsafe.Add(table, 8+i*routeRow))[:]
		if binary.LittleEndian.Uint32(b[routeProto:]) != routeNetMgmt || binary.LittleEndian.Uint32(b[routeOrigin:]) != routeManual || b[routeBits] > 32 {
			continue
		}
		var guid syscall.GUID
		if r, _, _ := procInterfaceLuidToGuid.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(unsafe.Pointer(&guid))); r != 0 {
			continue
		}
		out = append(out, winRoute{to: net.IPNet{IP: net.IPv4(b[16], b[17], b[18], b[19]).To4(), Mask: net.CIDRMask(int(b[routeBits]), 32)},
			via: net.IPv4(b[48], b[49], b[50], b[51]).To4(), card: guidString(guid)})
	}
	return out
}
