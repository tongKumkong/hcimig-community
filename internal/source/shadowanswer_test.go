package source

import "testing"

// Seen on the lab with Windows 7: PowerShell 2.0 cut one long answer line at
// 80 columns, the device arrived as "...HarddiskVolumeS", and the volume was
// read live. The answer is now short lines, and a cut-off device is no device.
func TestShadowAnswer(t *testing.T) {
	id, dev, code := parseShadowAnswer("ID|{0A1B2C3D-0000-1111-2222-333344445555}\r\nDEV|\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeShadowCopy12\r\n")
	if id != "{0A1B2C3D-0000-1111-2222-333344445555}" || dev != `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy12` || code != "" {
		t.Fatalf("a whole answer: id %q, device %q, code %q", id, dev, code)
	}
	id, dev, _ = parseShadowAnswer("ID|{0A1B2C3D-0000-1111-2222-333344445555}\nDEV|\\\\?\\GLOBALROOT\\Device\\HarddiskVolumeS\nhadowCopy1\n")
	if id == "" || dev != "" {
		t.Fatalf("a cut-off device name was taken as a device: id %q, device %q", id, dev)
	}
	if _, _, code = parseShadowAnswer("some warning\nERR|8\n"); code != "8" {
		t.Fatalf("Windows refused: code %q", code)
	}
	if id, dev, code = parseShadowAnswer("Access denied"); id != "" || dev != "" || code != "" {
		t.Fatalf("no answer at all: %q %q %q", id, dev, code)
	}
}
