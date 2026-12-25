package manager

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// A final pass refused on unreadable source ranges: the job says so (step
// source.unreadable, job.unreadable, cutover-check), it is not retried by
// itself, and the operator's choice to go on is recorded and sent with the
// next final pass; the report carries both.
func TestUnreadableSourceRefusesTheCutoverUntilChosen(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "src", "files-1", &Origin{Site: "local", Connection: "vc"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d"})
	if err != nil {
		t.Fatal(err)
	}
	refusal := (&transfer.UnreadableError{Bytes: 3 << 20, Where: []string{"disk 0 at 4096"}}).Error()
	m.mu.Lock()
	j.State = "syncing"
	j.Passes = append(j.Passes, Pass{Start: time.Now(), Final: true})
	m.passDone(j, nil, refusal)
	u, step, retry := j.Unreadable, j.FailedStep, j.RetryAt
	m.mu.Unlock()
	if u == nil || !u.Final || u.Accepted || step != "source.unreadable" || retry != nil {
		t.Fatalf("after the refusal: %+v step %q retry %v", u, step, retry)
	}
	if !strings.Contains(u.Detail, "3.0 MiB of the source could not be read") {
		t.Fatalf("detail %q", u.Detail)
	}
	// An ordinary copy that met some: the next one reads these places again
	// when the copy could name them, else the whole source; one without any
	// takes the note away.
	for _, c := range []struct {
		memo *transfer.PassMemo
		errs int64
		want string
	}{
		{&transfer.PassMemo{SealUnread: "s", Unread: [][]transfer.Extent{{{Offset: 0, Length: 1 << 20}}}}, 2, " wrote zeros there on the new VM"},
		{&transfer.PassMemo{SealUnread: "s", Unread: [][]transfer.Extent{{{Offset: 0, Length: 1 << 20}}}}, 2, "The next copy reads these places again"},
		{nil, 2, "The next copy reads the whole source again"},
		{&transfer.PassMemo{Seal: "s"}, 0, ""},
	} {
		m.mu.Lock()
		j.State = "syncing"
		j.Passes = append(j.Passes, Pass{Start: time.Now()})
		m.passDone(j, &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 1 << 30, ReadErrors: c.errs}}, Memo: c.memo}, "")
		now := j.Unreadable
		m.mu.Unlock()
		if (now == nil) != (c.want == "") || now != nil && (now.Bytes != c.errs*4096 || !strings.Contains(now.Detail, c.want)) {
			t.Fatalf("after a copy with %d unreadable pieces: %+v, want %q", c.errs, now, c.want)
		}
	}
	m.mu.Lock()
	j.State, j.Unreadable = "syncing", nil
	j.Passes = append(j.Passes, Pass{Start: time.Now(), Final: true})
	m.passDone(j, nil, refusal)
	m.mu.Unlock()
	if err := m.Action(j.ID, "accept-unreadable", "yes"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	c := m.cutoverCheckOf(j)
	rm := m.reportOf(j)
	m.mu.Unlock()
	if c.Unreadable == nil || !c.Unreadable.Accepted {
		t.Fatalf("cutover-check %+v", c.Unreadable)
	}
	out, _ := renderReportCSV([]*reportMachine{rm})
	if !strings.Contains(string(out), ","+strconv.Itoa(3<<20)+",true") {
		t.Fatalf("report: %s", out)
	}
}
