package receiver

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func TestParseMarker(t *testing.T) {
	step, st, key, msg, ok := ParseMarker("##hcimig step=fstab status=fact key=change msg=/etc/fstab: /dev/sda1 / ext4 -> UUID=ab / ext4")
	if !ok || step != "fstab" || st != "fact" || key != "change" || msg != "/etc/fstab: /dev/sda1 / ext4 -> UUID=ab / ext4" {
		t.Errorf("got %q %q %q %q %v", step, st, key, msg, ok)
	}
	if _, _, _, _, ok := ParseMarker("[finalize] WARN: x"); ok {
		t.Error("ordinary line parsed as a marker")
	}
	if s, st, _, m, ok := ParseMarker("##hcimig step=cleanup status=start"); !ok || s != "cleanup" || st != "start" || m != "" {
		t.Error("marker without msg")
	}
}

// A program of the guest that draws its progress without ending the line. The
// reader of the output gave up at 1 MiB, and the script waited for it for ever.
func TestFinalizeOutputWithoutLineEnds(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fin.sh")
	os.WriteFile(script, []byte("#!/bin/sh\nhead -c 2500000 /dev/zero | tr '\\0' .\necho\necho '##hcimig step=end status=ok'\necho finished\n"), 0o700)
	var human string
	done := make(chan error, 1)
	go func() {
		var err error
		human, err = FinalizeCommand(script, nil)(&inventory.Machine{}, nil, nil)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil || !strings.HasSuffix(human, ".\nfinished\n") || strings.Count(human, ".") != 2500000 {
			t.Fatalf("%v, %d bytes of output", err, len(human))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the adaptation does not end")
	}
}

// The finalize output becomes finalize.<step> events with facts, warnings
// and failures, plus every raw line at debug level; the human log keeps
// only the ordinary lines.
func TestFinalizeCommandEvents(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "fin.sh")
	os.WriteFile(script, []byte(`#!/bin/sh
echo "[finalize] source: web01 / Debian 12 / bios, 1 disk(s)"
echo "##hcimig step=detect status=start"
echo "##hcimig step=mount status=start"
echo "##hcimig step=mount status=fact key=distro msg=CentOS Linux 7 (Core)"
echo "##hcimig step=mount status=ok msg=Linux root mounted"
echo "##hcimig step=initramfs status=start"
echo "[finalize] WARN: dracut failed for kernel 3.10.0"
echo "##hcimig step=initramfs status=warn msg=dracut failed for kernel 3.10.0"
echo "##hcimig step=initramfs status=fail msg=initramfs was NOT rebuilt (tool: dracut)"
echo "##hcimig step=uefi status=skip msg=no EFI system partition"
echo "##hcimig step=detect status=ok"
echo "##hcimig step=cleanup status=start"
echo "[finalize] finished with 1 warning(s)"
`), 0o700)
	l := trace.New(trace.Options{Stderr: io.Discard})
	f := FinalizeCommandT(script, nil, nil)
	human, err := f(l.With("j", 2), &inventory.Machine{}, []transfer.TargetInfo{{Disk: 0, Device: "/dev/sda", Size: 1 << 30}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(human, "##hcimig") || !strings.Contains(human, "WARN: dracut failed") || !strings.Contains(human, "finished with 1 warning") {
		t.Errorf("human log:\n%s", human)
	}
	ph := map[string]string{}
	raw, facts, warns := 0, 0, 0
	var initErr string
	for _, e := range l.Recent(200) {
		if e.Job != "j" || e.Pass != 2 {
			t.Errorf("event without job/pass: %+v", e)
		}
		switch {
		case e.Step == "finalize.output":
			raw++
		case e.Ph != "" && e.Ph != trace.PhStart:
			ph[e.Step] = e.Ph
			if e.Step == "finalize.initramfs" {
				initErr = e.Err
			}
			if e.Step == "finalize.mount" && e.F["distro"] != "CentOS Linux 7 (Core)" {
				t.Errorf("fact not on the step's end event: %+v", e)
			}
		case e.F["distro"] != nil:
			facts++
		case e.Level == trace.Warn:
			warns++
		}
	}
	if raw != 13 || facts != 1 || warns != 1 {
		t.Errorf("raw %d facts %d warns %d", raw, facts, warns)
	}
	want := map[string]string{"finalize.mount": "ok", "finalize.initramfs": "fail", "finalize.uefi": "skip", "finalize.detect": "ok", "finalize.cleanup": "fail"}
	for k, v := range want {
		if ph[k] != v {
			t.Errorf("%s: %q want %q", k, ph[k], v)
		}
	}
	if initErr != "initramfs was NOT rebuilt (tool: dracut)" {
		t.Errorf("initramfs error %q", initErr)
	}
}
