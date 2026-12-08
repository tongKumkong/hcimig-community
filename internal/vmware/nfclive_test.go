package vmware

import (
	"bytes"
	"crypto/sha256"
	"os"
	"testing"
)

// A real ESXi or vCenter, read only: the NFC path of this package (ticket,
// encrypted NFC stream, read-only open, reads by offset, close) on a disk of
// a running VM that has a snapshot (taken by hand: a free licence refuses
// one through the API). Runs only with HCIMIG_VSPHERE_LIVE=1:
//
//	VSPHERE_URL, VSPHERE_USER, VSPHERE_PASS, VSPHERE_THUMBPRINT (SHA-256),
//	VSPHERE_VM (managed object id), VSPHERE_DISK ("[ds] dir/name.vmdk", the
//	base descriptor)
func TestLiveNFCRead(t *testing.T) {
	if os.Getenv("HCIMIG_VSPHERE_LIVE") != "1" {
		t.Skip("set HCIMIG_VSPHERE_LIVE=1 and VSPHERE_* to run against a real server")
	}
	c, err := Connect(Config{URL: os.Getenv("VSPHERE_URL"), User: os.Getenv("VSPHERE_USER"), Password: os.Getenv("VSPHERE_PASS"),
		Thumbprint: os.Getenv("VSPHERE_THUMBPRINT"), Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Logf("server: %s (%s)", c.About().FullName, c.About().APIType)
	vm, path := vmRef(os.Getenv("VSPHERE_VM")), os.Getenv("VSPHERE_DISK")
	n, err := openNFCDisk(c, vm, path)
	if err != nil {
		t.Fatalf("open over NFC (%s): %v", n.where, err)
	}
	defer n.close()
	a := make([]byte, 512)
	if err := n.read(0, a); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 4<<20)
	if err := n.read(1<<30, b); err != nil {
		t.Fatal(err)
	}
	// The same area again, in pieces and unaligned: the same bytes.
	b2 := make([]byte, len(b))
	for off := 0; off < len(b2); off += 1<<20 + 100 {
		end := off + 1<<20 + 100
		if end > len(b2) {
			end = len(b2)
		}
		if err := n.read(1<<30+int64(off), b2[off:end]); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(b, b2) {
		t.Fatal("two reads of the same area differ")
	}
	t.Logf("read over NFC (%s): 512 bytes at 0 sha256 %x; 4 MiB at 1 GiB sha256 %x, read twice, equal", n.where, sha256.Sum256(a), sha256.Sum256(b))
}
