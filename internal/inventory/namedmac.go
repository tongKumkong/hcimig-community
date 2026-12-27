package inventory

import (
	"net"
	"regexp"
	"strings"
)

// NamedMAC is a MAC address that stands in the settings of a system that hcimig does
// not know. A router often knows its ports by the addresses of its cards: with others
// they come up without their settings.
type NamedMAC struct {
	MAC  string `json:"mac"`
	File string `json:"file"` // its name, without the folders
}

const maxNamedMACs = 64

// CleanNamedMACs drops what is none. Also for lists that come from another machine (a
// copied disk).
func CleanNamedMACs(l []NamedMAC) []NamedMAC {
	var out []NamedMAC
	had := map[string]bool{}
	for _, n := range l {
		n.MAC, n.File = cardMAC(n.MAC), cleanName(n.File)
		if n.MAC == "" || n.File == "" || had[n.MAC] || len(out) == maxNamedMACs {
			continue
		}
		had[n.MAC], out = true, append(out, n)
	}
	return out
}

var macShape = regexp.MustCompile(`(?i)[0-9a-f]{2}(?::[0-9a-f]{2}){5}|[0-9a-f]{2}(?:-[0-9a-f]{2}){5}|[0-9a-f]{4}\.[0-9a-f]{4}\.[0-9a-f]{4}`)

// MACsIn: the MAC addresses of network cards in a text, as inventories write them. A
// part of something longer (a fingerprint, a DHCP client's id) is none.
func MACsIn(text string) []string {
	var out []string
	for _, at := range macShape.FindAllStringIndex(text, -1) {
		one := text[at[0]:at[1]]
		sep := strings.TrimLeft(one, "0123456789abcdefABCDEF")[0]
		if goesOn(text, at[0]-1, -1, sep) || goesOn(text, at[1], 1, sep) {
			continue
		}
		if mac := cardMAC(one); mac != "" {
			out = append(out, mac)
		}
	}
	return out
}

// goesOn: what stands at i in text, seen in the direction of step, is more of the same.
func goesOn(text string, i, step int, sep byte) bool {
	at := func(i int) byte {
		if i < 0 || i >= len(text) {
			return ' '
		}
		return text[i]
	}
	letter := func(c byte) bool { return c >= '0' && c <= '9' || c|32 >= 'a' && c|32 <= 'z' }
	return letter(at(i)) || at(i) == sep && letter(at(i+step))
}

// cardMAC is a MAC address as inventories write it, "" when it is not that of one card
// (empty, all zeros, a group's).
func cardMAC(s string) string {
	hw, err := net.ParseMAC(strings.TrimSpace(s))
	if err != nil || len(hw) != 6 || hw[0]&1 != 0 || strings.Trim(hw.String(), "0:") == "" {
		return ""
	}
	return hw.String()
}
