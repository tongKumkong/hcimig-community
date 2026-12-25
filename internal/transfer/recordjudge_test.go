package transfer

import (
	"strings"
	"testing"
	"time"
)

// judgeDisk: a source whose platform's record answers and may be doubted.
type judgeDisk struct {
	*goDisk
	doubt RecordDoubt
	was   []RecordPoint
}

func (d *judgeDisk) RecordID(token string) string { return recordOf(token) }

// recordOf: "a" of the change token "a/1".
func recordOf(token string) string { return strings.SplitN(token, "/", 2)[0] }

func (d *judgeDisk) JudgeRecord(was RecordPoint) (RecordDoubt, string) {
	d.was = append(d.was, was)
	return d.doubt, "word of " + d.change
}

// A record that answers and leaves a write out (VMware after a disk was
// resized or the VM set back to a snapshot): the copy that knows of the event
// does not ask it and compares the whole disk, and so does every later one
// until the doubt is gone. What the source keeps for that travels with the
// memo.
func TestARecordInDoubtIsNotAsked(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	var memo *PassMemo
	var words map[string]string
	pass := func(change string, doubt RecordDoubt, token string) (*judgeDisk, *SendResult) {
		t.Helper()
		d := &judgeDisk{goDisk: open(), doubt: doubt}
		d.change, d.token = change, token
		d.written = map[string][]Extent{"a/1": {}, "a/2": {}, "a/3": {}} // "nothing was written"
		res, _ := passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 1, Last: memo, Records: words})
		memo, words = res.Memo, res.Records
		if memo == nil || change != "" && (len(words) != 1 || words["a"] != "word of "+change) {
			t.Fatalf("the result does not carry what the source keeps: %+v %q", memo, words)
		}
		return d, res
	}
	pass("a/1", RecordDoubt{}, "")
	// The event: a write the record does not name. Far from every check
	// block that this pass happens to read, as a small gap mostly is.
	poke(t, src, 777*bs+10)
	d, res := pass("a/2", RecordDoubt{Kind: "reverted", Why: "set back to a snapshot"}, "")
	same(t, src, dst, size)
	if d.reads < blocks || res.Disks[0].NotRead != 0 {
		t.Fatalf("read %d of %d blocks on the word of a record in doubt", d.reads, blocks)
	}
	if w := d.was[0]; w.Token != "a/1" || w.Size != size || w.Kept != "word of a/1" {
		t.Fatalf("asked about %+v, not about the last good copy", w)
	}
	if st := res.Disks[0]; st.RecordDoubt != "reverted" || st.RecordDead != "set back to a snapshot" || st.RecordUnanswered != "" {
		t.Fatalf("the result does not say it: %+v", st)
	}
	if res.ReportWrong {
		t.Fatal("a record that was not asked cannot have been caught")
	}
	// Good again: only what was written is read.
	if d, res = pass("a/3", RecordDoubt{}, ""); d.reads >= blocks || res.Disks[0].RecordDoubt != "" {
		t.Fatalf("a trusted record: %d of %d blocks read, doubt %q", d.reads, blocks, res.Disks[0].RecordDoubt)
	}
	// A disk whose own state says that it stands still needs no record.
	pass("", RecordDoubt{Kind: "resized", Why: "resized"}, "off-A")
	if d, res = pass("", RecordDoubt{Kind: "resized", Why: "resized"}, "off-A"); d.reads >= blocks || !res.SourceUnchanged || res.Disks[0].RecordDead != "" || res.Disks[0].RecordDoubt != "resized" {
		t.Fatalf("a disk that stood still: %d reads, %+v", d.reads, res.Disks[0])
	}
}

// Nor does a copy go on from a stopped one on the word of a record in doubt.
func TestGoingOnDoesNotAskARecordInDoubt(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	src, dst, r, open := goOnWorld(t)
	o := SendOptions{BlockSize: bs, Workers: 1}
	d := open()
	d.change, d.cutAt = "a/1", size/bs*3/4
	u := brokenPass(t, r, d, o)
	u.records = map[string]string{"a": "word of a/1"} // as Unfinish keeps it of a judgeDisk
	poke(t, src, 4*bs+10)
	var lines []string
	o.Logf = func(f string, a ...interface{}) { lines = append(lines, f) }
	j := &judgeDisk{goDisk: open(), doubt: RecordDoubt{Kind: "resized", Why: "resized"}}
	j.change = "a/2"
	j.written = map[string][]Extent{"a/1": {}}
	o.Before, o.Seen = u, NewSeen()
	passDisks(t, r, []SourceDisk{j}, o)
	same(t, src, dst, size)
	if last := j.was[len(j.was)-1]; last.Token != "a/1" || last.Kept != "word of a/1" || last.Size != size {
		t.Fatalf("asked about %+v, not about the stopped copy", last)
	}
	if u = Unfinish(o.Seen, []SourceDisk{j}, time.Now()); u == nil || u.records["a"] != "word of a/2" {
		t.Fatalf("a stopped copy keeps %+v", u)
	}
	if !strings.Contains(strings.Join(lines, "\n"), "not trusted") {
		t.Fatalf("not said: %q", lines)
	}
}

// eventDisk judges as VMware's disks do: an event between two copies is seen
// by the first copy after it, against what the last copy left, and stands in
// the word from then on. A copy that is judged against its own point sees
// nothing: the event was before it.
type eventDisk struct {
	*goDisk
	events map[string]bool // a change token before the event
}

func (d *eventDisk) RecordID(token string) string { return recordOf(token) }

func (d *eventDisk) JudgeRecord(was RecordPoint) (RecordDoubt, string) {
	if d.change == "" {
		return RecordDoubt{}, was.Kept // powered off: it says nothing of itself
	}
	if d.events[strings.TrimPrefix(was.Kept, "good at ")] || strings.HasPrefix(was.Kept, "doubt") {
		return RecordDoubt{Kind: "resized", Why: "resized"}, "doubt since " + d.change
	}
	return RecordDoubt{}, "good at " + d.change
}

// A copy that compares the whole disk because the record is in doubt is
// stopped (it gave way to a cutover). What is written to the part it had
// compared may be missing in the record as before: the next copy, which may be
// the final one, does not ask it there either.
func TestGoingOnFromACopyThatDidNotTrustTheRecord(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	src, dst, r, open := goOnWorld(t)
	o := SendOptions{BlockSize: bs, Workers: 1}
	disk := func(change string) *eventDisk {
		d := &eventDisk{goDisk: open(), events: map[string]bool{"a/1": true}}
		d.change = change
		d.written = map[string][]Extent{"a/1": {}, "a/2": {}, "a/3": {}} // "nothing was written"
		return d
	}
	res, _ := passDisks(t, r, []SourceDisk{disk("a/1")}, o)
	o.Last, o.Records = res.Memo, res.Records
	// The disk is resized here. The copy after it compares everything and is
	// stopped at three quarters.
	d := disk("a/2")
	d.cutAt = size / bs * 3 / 4
	u := brokenDisk(t, r, d.goDisk, d, o)
	poke(t, src, 4*bs+10) // the record leaves it out
	d = disk("a/3")
	o.Before, o.Seen = u, NewSeen()
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dst, size)
	if res.Disks[0].RecordDoubt != "resized" || res.Records["a"] != "doubt since a/3" {
		t.Fatalf("the doubt is gone: %+v %q", res.Disks[0], res.Records)
	}
}

// The same where the event lies between two copies that were both stopped,
// before the first good one: only the stopped copy's own word knows of it.
func TestADoubtOutlivesStoppedCopies(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	src, dst, r, open := goOnWorld(t)
	o := SendOptions{BlockSize: bs, Workers: 1}
	var u *Unfinished
	disk := func(change string) *eventDisk {
		d := &eventDisk{goDisk: open(), events: map[string]bool{"a/1": true}}
		d.change = change
		d.written = map[string][]Extent{"a/1": {}, "a/2": {}, "a/3": {}, "a/4": {}}
		return d
	}
	for i, change := range []string{"a/1", "a/2"} {
		d := disk(change)
		d.cutAt = size / bs * 3 / 4
		o.Before = u
		u = brokenDisk(t, r, d.goDisk, d, o)
		poke(t, src, int64(4+i)*bs+10)
	}
	o.Before, o.Seen = u, NewSeen()
	res, _ := passDisks(t, r, []SourceDisk{disk("a/3")}, o)
	same(t, src, dst, size)
	poke(t, src, 777*bs+10)
	o.Before, o.Seen, o.Last, o.Records = nil, NewSeen(), res.Memo, res.Records
	passDisks(t, r, []SourceDisk{disk("a/4")}, o)
	same(t, src, dst, size)
}

// A copy without a memo (the new VM was started again, or a cutover was taken
// back) and one that is told not to use the record compare everything, and know
// what was known of the record; so does a copy of other disks, or of a machine
// that is off and says nothing. The copy after them does not trust it.
func TestADoubtOutlivesTheMemoAndTheDisks(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	src, dst, r, open := goOnWorld(t)
	var memo *PassMemo
	words := map[string]string{}
	disk := func(change string) *eventDisk {
		d := &eventDisk{goDisk: open(), events: map[string]bool{"a/1": true}}
		d.change = change
		d.written = map[string][]Extent{"a/1": {}, "a/2": {}, "a/3": {}, "a/4": {}}
		return d
	}
	pass := func(d *eventDisk, o SendOptions) *SendResult {
		t.Helper()
		o.BlockSize, o.Workers, o.Records = bs, 1, words
		res, _ := passDisks(t, r, []SourceDisk{d}, o)
		same(t, src, dst, size)
		memo, words = res.Memo, res.Records
		return res
	}
	pass(disk("a/1"), SendOptions{})
	for i, o := range []SendOptions{{}, {NoRecord: true}} {
		res := pass(disk("a/2"), o)
		// Told by the first copy that sees it, also by one that a person had
		// compare everything: the cutover after it is not short.
		if words["a"] != "doubt since a/2" || res.Disks[0].RecordDead != "resized" {
			t.Fatalf("copy %d: %q %+v", i, words, res.Disks[0])
		}
	}
	// Off, and with another disk in its place.
	pass(disk(""), SendOptions{})
	b := disk("b/7")
	pass(b, SendOptions{})
	if words["a"] != "doubt since a/2" || words["b"] != "good at b/7" {
		t.Fatalf("other disks: %q", words)
	}
	pass(disk("a/3"), SendOptions{})
	poke(t, src, 777*bs+10) // the record leaves it out
	pass(disk("a/4"), SendOptions{Last: memo})
}
