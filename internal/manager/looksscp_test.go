package manager

import "testing"

// The certificate subject SCP 6.11.3 showed in the field, and others.
func TestLooksSCP(t *testing.T) {
	for s, want := range map[string]bool{
		"CN=SCP,OU=SCP,O=SANGFOR,ST=GD,C=CN,1.2.840.113549.1.9.1=scp@sangfor.com": true,
		"OU=SCP,O=SANGFOR":          true,
		"CN=HCI,O=SANGFOR":          false,
		"CN=scp-portal.example.com": false,
		"":                          false,
	} {
		if looksSCP(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}
