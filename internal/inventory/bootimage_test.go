package inventory

import (
	"bytes"
	"testing"
)

func TestIsBootImage(t *testing.T) {
	disk := func(label string, kind byte) *bytes.Reader {
		b := make([]byte, 40000)
		b[32768] = kind
		copy(b[32769:], "CD001")
		copy(b[32768+40:], label)
		return bytes.NewReader(b)
	}
	if !IsBootImage(disk("HCIMIG", 1)) {
		t.Error("the boot image is not recognized")
	}
	if !IsBootImage(disk("HCIMIG-SITE                     ", 1)) {
		t.Error("a prepared image (label starting with HCIMIG) is not recognized")
	}
	if IsBootImage(disk("Ubuntu-Server 24.04", 1)) {
		t.Error("another ISO written to a stick is taken for the boot image")
	}
	if IsBootImage(disk("HCIMIG", 2)) {
		t.Error("a descriptor that is not the primary one is taken")
	}
	if IsBootImage(bytes.NewReader(make([]byte, 40000))) || IsBootImage(bytes.NewReader(make([]byte, 512))) {
		t.Error("an empty or a tiny disk is taken for the boot image")
	}
}
