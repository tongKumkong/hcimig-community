package inventory

import "testing"

// smbios builds a RawSMBIOSData block: the header with the version, a
// type 0 structure with a string, then type 1 with the UUID bytes as the
// firmware stores them, then the end.
func smbios(major, minor byte, uuid []byte) []byte {
	var t []byte
	t = append(t, 0, 0x12, 0, 0)
	t = append(t, make([]byte, 0x12-4)...)
	t = append(t, 'B', 'I', 'O', 'S', 0, 0)
	s1 := []byte{1, 0x1b, 1, 0, 1, 2, 3, 4}
	s1 = append(s1, uuid...)
	s1 = append(s1, 6, 0, 0)
	t = append(t, s1...)
	t = append(t, 'V', 'e', 'n', 'd', 'o', 'r', 0, 0)
	t = append(t, 127, 4, 2, 0, 0, 0)
	n := len(t)
	return append([]byte{0, major, minor, 0, byte(n), byte(n >> 8), 0, 0}, t...)
}

func TestSMBIOSUUID(t *testing.T) {
	raw := []byte{0x44, 0x45, 0x4c, 0x4c, 0x42, 0x00, 0x10, 0x35, 0x80, 0x50, 0xb4, 0xc0, 0x4f, 0x4d, 0x4a, 0x32}
	if got := SMBIOSUUID(smbios(2, 8, raw)); got != "4c4c4544-0042-3510-8050-b4c04f4d4a32" {
		t.Errorf("SMBIOS 2.8 (first fields little-endian): %q", got)
	}
	if got := SMBIOSUUID(smbios(2, 4, raw)); got != "44454c4c-4200-1035-8050-b4c04f4d4a32" {
		t.Errorf("SMBIOS 2.4 (as stored): %q", got)
	}
	ff := make([]byte, 16)
	for i := range ff {
		ff[i] = 0xff
	}
	placeholder := []byte{0x00, 0x02, 0x00, 0x03, 0x00, 0x04, 0x00, 0x05, 0x00, 0x06, 0x00, 0x07, 0x00, 0x08, 0x00, 0x09}
	for name, b := range map[string][]byte{"zeros": make([]byte, 16), "all F": ff, "placeholder": placeholder} {
		if got := SMBIOSUUID(smbios(3, 0, b)); got != "" {
			t.Errorf("%s: %q, want none", name, got)
		}
	}
	for name, b := range map[string][]byte{"empty": nil, "header only": {0, 3, 0, 0, 0, 0, 0, 0}, "cut": smbios(3, 0, raw)[:20], "bad length": {0, 3, 0, 0, 8, 0, 0, 0, 1, 2, 0, 0, 0, 0, 0, 0}} {
		if got := SMBIOSUUID(b); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestWindowsMachineID(t *testing.T) {
	const g = "6F1E8B2A-1B2C-4D3E-9F40-112233445566"
	for _, c := range []struct{ uuid, guid, want string }{
		{"4c4c4544-0042-3510-8050-b4c04f4d4a32", g, "dmi=4c4c4544-0042-3510-8050-b4c04f4d4a32;guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566"},
		{"", g, "guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566"},
		{"03000200-0400-0500-0006-000700080009", "{" + g + "}", "guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566"},
		{"ffffffff-ffff-ffff-ffff-ffffffffffff", g, "guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566"},
		{"4c4c4544-0042-3510-8050-b4c04f4d4a32", "", ""}, // a UUID alone is not an identity
		{"4c4c4544-0042-3510-8050-b4c04f4d4a32", "00000000-0000-0000-0000-000000000000", ""},
	} {
		if got := WindowsMachineID(c.uuid, c.guid); got != c.want {
			t.Errorf("%q %q: %q, want %q", c.uuid, c.guid, got, c.want)
		}
	}
	// What firmware says that has none to give: one byte sixteen times, or a
	// placeholder of some maker, read in either order of the first three fields.
	for _, u := range []string{"03000200-0400-0500-0006-000700080009", "00020003-0004-0005-0006-000700080009", "03020100-0504-0706-0809-0a0b0c0d0e0f",
		"10000000-0000-8000-0040-000000000000", "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff", "fefefefe-fefe-fefe-fefe-fefefefefefe",
		"", "4c4c4544-0042-3510-8050", "4c4c4544004235108050b4c04f4d4a320000"} {
		if UsableUUID(u) {
			t.Errorf("%q tells no machine from another", u)
		}
	}
	for _, u := range []string{"4c4c4544-0042-3510-8050-b4c04f4d4a32", "00000000-0000-0000-0000-ac1f6b000001", "03000200-0400-0500-0006-00070008000a"} {
		if !UsableUUID(u) {
			t.Errorf("%q is one machine's own", u)
		}
	}
}
