package inventory

import "strings"

// Whether a Windows is activated, and what that hangs on.
//
// Windows compares the machine that it runs on with the one on which it was activated,
// and the new VM is another one. It runs on without activation, so nobody notices it on
// the night of the move. Two kinds are known before the cutover, by the kind of the
// product key: a server that activates Windows and Office for other PCs (KMS), whose
// clients go on for half a year after it has stopped, and a guest that its Hyper-V host
// activated (AVMA). All others say it themselves after their first start
// (internal/activation).

// Activation is what a running Windows says of its licence.
type Activation struct {
	State string `json:"state"`
	// Why: Windows' own reason when it is not activated ("0xC004F00F").
	Why string `json:"why,omitempty"`
	// Key: the kind of its product key (KeyKind); never the key.
	Key string `json:"key,omitempty"`
}

// Activation.State.
const (
	Activated       = "activated"
	NotActivated    = "not-activated"
	ActivationAsked = "asked" // its licence service has not answered yet
)

// The kinds of product key that decide something here.
const (
	KeyKMSClient = "Volume:GVLK"  // asks an activation server of the site, or its domain
	KeyKMSHost   = "Volume:CSVLK" // makes this machine that server
	KeyFromHost  = "VT:IA"        // good only on an activated Hyper-V host
)

// OtherHardware: does Windows say that its licence is bound to another machine? The second
// one is the same while it still gives some days.
func (a Activation) OtherHardware() bool {
	return a.Why == "0xC004F00F" || a.Why == "0x4004F00D"
}

// CleanActivation keeps what is known of one that came from another machine; nil: nothing.
func CleanActivation(a *Activation) *Activation {
	if a == nil || a.State != Activated && a.State != NotActivated && a.State != ActivationAsked {
		return nil
	}
	c := Activation{State: a.State, Key: keyWord(a.Key)}
	if len(a.Why) == 10 && strings.HasPrefix(a.Why, "0x") && strings.Trim(a.Why[2:], "0123456789ABCDEF") == "" {
		c.Why = a.Why
	}
	return &c
}

const winNT = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`

// KeyKind: which kind of product key a Windows since Vista has, in its own words
// ("Volume:GVLK", "Retail", "OEM:SLP"), which "slmgr /dlv" shows as "Product Key
// Channel"; "": not known.
func KeyKind(r Registry) string { return KeyKindIn(r.Value(winNT, "DigitalProductId4")) }

// KeyKindIn takes it out of the value it stands in. The same value holds the key, which is
// not looked at.
func KeyKindIn(v []byte) string {
	const at, size = 1016, 128
	if len(v) < at+size {
		return ""
	}
	return keyWord(regText(v[at : at+size]))
}

func keyWord(s string) string {
	if len(s) > 32 || strings.Trim(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789:_-") != "" {
		return ""
	}
	return s
}

// activatesOthers: is this Windows an activation server (KMS)? Its key says it. And where
// the host key was put in with slmgr there is a note for programs that look for such
// servers, which Microsoft documents (under SL before Windows 7).
func activatesOthers(r Registry) bool {
	return KeyKind(r) == KeyKMSHost ||
		r.Value(winNT+`\SoftwareProtectionPlatform`, "KeyManagementServiceVersion") != nil ||
		r.Value(winNT+`\SL`, "KeyManagementServiceVersion") != nil
}

// KMSProgram: is this the program with which Windows itself serves activations? Only an
// activation server has a port open with it. (Windows' own firewall rule for that port
// names it: sppextcomobj.exe since Windows 8, sppsvc.exe in 7, slsvc.exe in Vista.)
func KMSProgram(name string) bool {
	switch strings.ToLower(name) {
	case "sppextcomobj", "sppsvc", "slsvc":
		return true
	}
	return false
}
