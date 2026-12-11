package transfer

import (
	"errors"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// The look at the copied disks: only after a pass that is not final, ended
// well, and asked for it; after the pass was answered (the sender has its
// result, memo included); its result is in the status; a look that fails
// changes nothing of the pass and keeps the last result.
func TestLookAfterAPassThatAskedForIt(t *testing.T) {
	dir := t.TempDir()
	src := mkImage(t, dir, "s.img", 2<<20, 7)
	tg, err := OpenImageTarget(filepath.Join(dir, "t.img"), 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer tg.Close()
	looks := 0
	var gotTargets []TargetInfo
	var lookErr error
	answer := &inventory.GuestLook{Platform: "windows", Facts: &inventory.GuestFacts{ProductType: "LanmanNT", Services: []string{"NTDS"}}}
	r := &Receiver{Disks: []TargetDisk{tg}}
	r.Look = func(_ *trace.Logger, targets []TargetInfo) (*inventory.GuestLook, error) {
		looks++
		gotTargets = targets
		return answer, lookErr
	}
	r.FinalizeT = func(*trace.Logger, *inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		return "", nil
	}

	// Not asked: no look.
	res, _ := runPass(t, r, []string{src}, SendOptions{BlockSize: 64 << 10})
	if looks != 0 || r.Status().Guest != nil {
		t.Fatalf("a pass that did not ask was looked at (%d)", looks)
	}
	if res.Memo == nil {
		t.Fatal("the pass leaves a memo")
	}

	// Asked: one look, the pass's result as without it, the answer in the status.
	res, _ = runPass(t, r, []string{src}, SendOptions{BlockSize: 64 << 10, FinalizeOptions: map[string]string{LookOption: "1"}})
	st := r.Status()
	if looks != 1 || st.Guest != answer || st.GuestAt == nil || len(gotTargets) != 1 {
		t.Fatalf("looks %d, status guest %+v at %v, targets %+v", looks, st.Guest, st.GuestAt, gotTargets)
	}
	if res.Memo == nil || st.Phase != "idle" {
		t.Fatalf("the pass must end as without a look: memo %v, phase %q", res.Memo, st.Phase)
	}
	first := *st.GuestAt

	// A look that fails: the pass is fine, the earlier answer stays.
	lookErr = errors.New("the disks could not be looked at")
	res, _ = runPass(t, r, []string{src}, SendOptions{BlockSize: 64 << 10, Last: res.Memo, FinalizeOptions: map[string]string{LookOption: "1"}})
	st = r.Status()
	if looks != 2 || st.Guest != answer || !st.GuestAt.Equal(first) || res.Memo == nil {
		t.Fatalf("after a failed look: looks %d, guest %+v at %v, memo %v", looks, st.Guest, st.GuestAt, res.Memo)
	}
	lookErr = nil

	// A final pass never looks, whatever its options say: the adaptation
	// follows, and the new VM is switched to its disk.
	_, fin := runPass(t, r, []string{src}, SendOptions{BlockSize: 64 << 10, Final: true, FinalizeOptions: map[string]string{LookOption: "1"}})
	if !fin || looks != 2 {
		t.Fatalf("final %v, looks %d", fin, looks)
	}

	// A receiver without a look (an older image, a stand-alone run) ignores the option.
	r2tg, _ := OpenImageTarget(filepath.Join(dir, "t2.img"), 2<<20)
	defer r2tg.Close()
	r2 := &Receiver{Disks: []TargetDisk{r2tg}}
	if res, _ := runPass(t, r2, []string{src}, SendOptions{BlockSize: 64 << 10, FinalizeOptions: map[string]string{LookOption: "1"}}); res.Memo == nil || r2.Status().Guest != nil {
		t.Fatal("a receiver without a look must take the pass as usual")
	}
}
