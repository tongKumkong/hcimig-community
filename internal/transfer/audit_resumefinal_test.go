package transfer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// Audit (data path): a resumed final pass is answered with the result of an
// EARLIER final pass.
//
// The real situation: final pass A copies everything and adapts the guest
// (OK). Switching the new VM to its own disk then fails; the manager says
// "Nothing was done to the source: it still runs", and the receiver keeps
// running with A's answer (lastFinal). The source goes on writing. A person
// chooses Cut over again: final pass B (a new pass number). B's first
// attempt does not reach the receiver (the connection is refused or drops
// before hello; cmd/hcimig/agent.go then sets ResumeFinal for every further
// attempt of the pass). B's second attempt says ResumeFinal, and the receiver
// answers AlreadyFinal with A's result: nothing of what the source wrote
// since A is copied, and the pass reports a finished, adapted guest.
//
// Not fixed: matching the pass number is wrong, because the manager's own
// automatic retry of a lost final pass (Command.Resume) runs under a new
// pass number and must get the earlier answer (TestWANRehearsal).
func TestAuditResumedFinalGetsAnEarlierPassResult(t *testing.T) {
	// Fixed (round 10): one id per final pass (Msg.FinalID), made by the
	// manager and kept for its retries; the receiver answers AlreadyFinal
	// only for the same id.
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 41)
	dst := filepath.Join(dir, "t.img")
	td, err := OpenImageTarget(dst, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	adapted := 0
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		adapted++
		return "adapted", nil
	}}
	o := SendOptions{BlockSize: bs, Workers: 2, Final: true, Pass: 7, FinalID: "final-a"}
	if res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); !res.FinalizeOK {
		t.Fatal("pass A: the adaptation must work")
	}
	// The source still runs and writes.
	f, _ := os.OpenFile(src, os.O_RDWR, 0)
	f.WriteAt([]byte("written after final pass A"), 2*bs+5)
	f.Close()
	// Final pass B, second attempt.
	o.Pass, o.ResumeFinal, o.FinalID = 8, true, "final-b"
	res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o)
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dst)
	if res.FinalizeOK && string(a) != string(b[:size]) {
		t.Fatalf("final pass B reports an adapted guest, but the destination lacks what the source wrote after pass A (%d disks copied in B)", len(res.Disks))
	}
	if adapted != 2 {
		t.Fatalf("adapted %d times, want 2 (A and B)", adapted)
	}
	// The manager's retry of B (a new pass number, the same id): B's
	// answer, not a second adaptation.
	o.Pass = 9
	if res, _ := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); !res.FinalizeOK || adapted != 2 {
		t.Fatalf("retry of the same final pass: ok %v, adapted %d times", res.FinalizeOK, adapted)
	}
	// A session without an id never gets an earlier answer.
	o.Pass, o.FinalID = 10, ""
	if passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o); adapted != 3 {
		t.Fatalf("a final pass without an id got an earlier answer (adapted %d times)", adapted)
	}
}

// A new VM without a manager starts from its own disks by itself when its final
// copy is over (receiver --after-final). Nobody else tells it to, so it has to do
// that as well when the answer was lost on the way and the next try fetched it.
func TestAFetchedAnswerEndsTheFinalCopyToo(t *testing.T) {
	dir := t.TempDir()
	const size = 1 << 20
	src := mkImage(t, dir, "s.img", size, 5)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	good := true
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		if !good {
			return "", errors.New("no boot loader found")
		}
		return "adapted", nil
	}}
	over := func(o SendOptions) bool {
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		out := make(chan bool, 1)
		go func() {
			defer rcv.Close()
			finalized, _ := r.Serve(rcv)
			out <- finalized
		}()
		_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{mustOpen(t, src)}, o)
		snd.Close()
		if err != nil {
			t.Fatal(err)
		}
		return <-out
	}
	for _, good = range []bool{true, false} {
		o := SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, FinalID: fmt.Sprint("final-", good)}
		if got := over(o); got != good {
			t.Errorf("adapted %v: the final copy is over for the new VM: %v", good, got)
		}
		o.ResumeFinal = true
		if got := over(o); got != good {
			t.Errorf("adapted %v, and the answer fetched: the final copy is over for the new VM: %v", good, got)
		}
	}
}
