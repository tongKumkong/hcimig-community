package inventory

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// productID is a DigitalProductId4 with that kind of key. What stands where the key is
// must not come out of it.
func productID(kind string) []byte {
	b := make([]byte, 1272)
	b[0], b[1] = 0xF8, 0x04
	for i := 808; i < 823; i++ {
		b[i] = 'K'
	}
	for i, u := range utf16.Encode([]rune(kind)) {
		b[1016+2*i], b[1017+2*i] = byte(u), byte(u>>8)
	}
	return b
}

func TestTheKindOfAWindowsKey(t *testing.T) {
	for _, kind := range []string{"Volume:GVLK", "Retail", "Retail:TB:Eval", "OEM:SLP", "VT:IA"} {
		r := winReg{}
		r.set(winNT, "DigitalProductId4", productID(kind))
		if got := KeyKind(r); got != kind {
			t.Errorf("%q: read as %q", kind, got)
		}
	}
	for what, v := range map[string][]byte{"none": nil, "a short one": make([]byte, 164), "not a word": append(make([]byte, 1016), []byte(strings.Repeat("\x01\xd8", 128))...)} {
		if got := KeyKindIn(v); got != "" {
			t.Errorf("%s: read as %q", what, got)
		}
	}
}

// A Windows that activates others (KMS) is a licence service whose own activation the
// new VM has to renew. It is known by its key, by the note that Microsoft documents for
// programs that look for such servers, and by its own licence service serving a port.
func TestAWindowsThatActivatesOthers(t *testing.T) {
	kms := []Role{{Kind: RoleLicence, Name: "KMS", Evidence: "service sppsvc", Hosts: []LicenceHost{{Kind: LicenceActivation}}}}
	set := func(kind, noteUnder string) winReg {
		r := winReg{}
		r.set(winSvc+`\sppsvc`, "ImagePath", sz(`%SystemRoot%\system32\sppsvc.exe`))
		r.set(winSvc+`\sppsvc`, "Start", dword(2))
		r.set(winNT, "DigitalProductId4", productID(kind))
		if noteUnder != "" {
			r.set(winNT+`\`+noteUnder, "KeyManagementServiceVersion", sz("10.0.17763.1"))
		}
		return r
	}
	for _, c := range []struct {
		what string
		reg  winReg
		want []Role
	}{
		{"a client", set("Volume:GVLK", ""), nil},
		{"a boxed copy", set("Retail", ""), nil},
		{"a server with the host key", set("Volume:CSVLK", ""), kms},
		{"one with the note", set("Volume:MAK", "SoftwareProtectionPlatform"), kms},
		{"one of 2008", func() winReg {
			r := set("", "SL")
			r.set(winSvc+`\slsvc`, "ImagePath", sz(`%SystemRoot%\system32\SLsvc.exe`))
			return r
		}(), []Role{{Kind: RoleLicence, Name: "KMS", Evidence: "service slsvc", Hosts: kms[0].Hosts}}},
	} {
		l, _ := WindowsLicences(c.reg)
		if got := (GuestFacts{ProductType: "ServerNT", Licences: l}).Roles(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %+v", c.what, got)
		}
	}
	for by, want := range map[string]bool{"SppExtComObj": true, "sppsvc": true, "SLsvc": true, "svchost": false, "vlmcsd": false} {
		if KMSProgram(by) != want {
			t.Errorf("%s holds the port: %v", by, !want)
		}
	}
	if !OwnProgram("SppExtComObj", kms) || OwnProgram("SppExtComObj", nil) {
		t.Error("the program at the port is told by its role, and only by that")
	}
	// Another licence service beside it keeps its own line.
	two := (GuestFacts{Licences: map[string]string{"sppsvc": LicenceKMS, "Acme": "Acme License Server"}}).Roles()
	if len(two) != 2 || two[0].Name != "KMS" || two[1].Name != "Acme License Server" || two[1].Hosts != nil {
		t.Errorf("with another one: %+v", two)
	}
}

// A guest that its Hyper-V host activates has a key that is good on no other platform.
func TestAKeyForAHyperVHostIsNamed(t *testing.T) {
	for kind, want := range map[string]string{"VT:IA": NoteAVMA, "Volume:GVLK": "", "Retail": "", "": ""} {
		got := ""
		for _, n := range (GuestFacts{KeyKind: kind}).Notes() {
			got += n.Key
		}
		if got != want {
			t.Errorf("%q: %q", kind, got)
		}
	}
}
