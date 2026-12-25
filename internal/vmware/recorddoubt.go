package vmware

// Change tracking that answers and leaves writes out.
//
// VMware had defects after which QueryChangedDiskAreas names too little and
// gives no error. They follow events: a disk that was resized (ESX 4 and 5,
// and again ESXi 8.0 U2 before U2b, KB 313038), a VM that was set back to a
// snapshot (5.1 to 6.0), the removal of a snapshot on ESXi 6.0 before build
// 3247720 (KB 2136854). For the first two the event counts, on every release:
// a release list would only say what is known today. The third happens at the
// end of every copy and leaves no event, so there the host's build decides.
//
// Tracking that somebody switched on while the VM had a snapshot does the same
// on 6.5 and 6.7 and is not what VMware supports on any release.
//
// The defect lies in the tracking, not in one answer: a compare of the whole
// disks makes the new VM right and the record no better. It is not trusted
// until the tracking was started anew (its id is another one), which a person
// orders (Options.ResetCBT) or another program does.

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/transfer"
)

// The kinds of doubt (transfer.RecordDoubt.Kind).
const (
	doubtResized  = "resized"
	doubtReverted = "reverted"
	doubtHost     = "host"
	doubtHostWas  = "host-was" // the host is good now, the tracking is from before
	doubtBeside   = "beside"   // switched on while the VM had a snapshot
)

// recordWord is what JudgeRecord keeps of a disk (transfer.SendResult.Records):
// what the last copy that looked at its tracking saw. A copy may not look (the
// record is switched off, the VM is off and says nothing), so the word does not
// lean on the last copy's memo.
type recordWord struct {
	Track string `json:"track"`          // the tracking's id (trackOf)
	N     int64  `json:"n,omitempty"`    // and the number behind it
	Size  int64  `json:"size,omitempty"` // of the disk
	At    string `json:"at,omitempty"`   // the server's clock: a revert after it is not known of
	Kind  string `json:"kind,omitempty"`
	Why   string `json:"why,omitempty"`
}

// trackOf splits a change id, "<id of the tracking>/<number>". The number
// grows with every snapshot; -1: there is none to compare.
func trackOf(changeID string) (track string, n int64) {
	i := strings.LastIndex(changeID, "/")
	if i <= 0 {
		return changeID, -1
	}
	n, err := strconv.ParseInt(changeID[i+1:], 10, 64)
	if err != nil {
		n = -1
	}
	return changeID[:i], n
}

// RecordID (transfer.RecordJudge): the tracking's id.
func (d *Disk) RecordID(token string) string {
	track, _ := trackOf(token)
	return track
}

// JudgeRecord (transfer.RecordJudge).
func (d *Disk) JudgeRecord(was transfer.RecordPoint) (doubt transfer.RecordDoubt, kept string) {
	defer func() { d.doubted.Store(doubt.Why != "") }()
	host, beside := "", ""
	if d.s != nil {
		host, beside = d.s.hostDoubt, d.s.beside
	}
	track, n := trackOf(d.changeID)
	wasTrack, wasN := trackOf(was.Token)
	if d.changeID == "" {
		// The configuration of a powered-off VM carries no change id; the
		// record is asked from the last copy's (AnswersWithoutToken).
		track = wasTrack
	}
	if !d.useCBT || track == "" {
		if host != "" {
			doubt = transfer.RecordDoubt{Kind: doubtHost, Why: host}
		}
		return doubt, was.Kept
	}
	var w recordWord
	if json.Unmarshal([]byte(was.Kept), &w) != nil || w.Track == "" {
		w = recordWord{Track: wasTrack} // left by a reader that kept no word
	}
	if w.Size == 0 {
		w.Size = was.Size
	}
	if wasTrack == w.Track && wasN > w.N {
		w.N = wasN
	}
	same, reverted, asked := w.Track == track, false, true
	switch {
	case host != "":
		doubt = transfer.RecordDoubt{Kind: doubtHost, Why: host}
	case beside != "":
		doubt = transfer.RecordDoubt{Kind: doubtBeside, Why: fmt.Sprintf("this tracking was switched on while the VM had snapshot %q, which leaves writes out on some releases of ESXi, without an error. "+
			"Delete that snapshot in vSphere, then reset the tracking once", beside)}
	case !same:
		// The first copy, or the tracking was started anew.
	case w.Kind == doubtHost || w.Kind == doubtHostWas:
		doubt = transfer.RecordDoubt{Kind: doubtHostWas, Why: "this tracking was in use on a host with ESXi 6.0 before build " + strconv.Itoa(esx60Cured) +
			", where it leaves writes out without an error. The VM's host is a newer one now: reset the tracking once"}
	case w.Why != "":
		doubt = transfer.RecordDoubt{Kind: w.Kind, Why: w.Why}
	case w.Size > 0 && w.Size != d.size:
		doubt = transfer.RecordDoubt{Kind: doubtResized, Why: fmt.Sprintf("%s was resized (%d to %d bytes) under the same change tracking, which on some releases of ESXi leaves writes out after that, without an error", d.info.Name, w.Size, d.size)}
	default:
		if reverted = n >= 0 && n < w.N; !reverted {
			reverted, asked = d.s.revertedSince(w.At)
		}
		if reverted {
			doubt = transfer.RecordDoubt{Kind: doubtReverted, Why: "the VM was set back to a snapshot since the last copy and kept the same change tracking, which on some releases of ESXi leaves writes out after that, without an error"}
		}
	}
	next := recordWord{Track: track, N: n, Size: d.size, Kind: doubt.Kind, Why: doubt.Why}
	if n < 0 {
		next.N = 0
		if same {
			next.N = w.N
		}
	}
	if d.s != nil {
		next.At = d.s.began
	}
	if same && (!asked || next.At == "") {
		next.At = w.At // vCenter did not say: the next copy asks about this time too
	}
	b, _ := json.Marshal(next)
	return doubt, string(b)
}

// esx60Cured: the first build of ESXi 6.0 whose tracking survives the removal
// of a snapshot (patch ESXi600-201511001).
const esx60Cured = 3247720

// hostDoubt: why the change tracking of a VM on this host is not to be
// trusted at all; "".
func (v *vmInfo) hostDoubt() string {
	build, err := strconv.Atoi(v.HostBuild)
	if err != nil || build >= esx60Cured || !strings.HasPrefix(v.HostVersion+".", "6.0.") {
		return ""
	}
	return fmt.Sprintf("the VM's host %s runs ESXi %s build %s, whose change tracking leaves writes out after a snapshot was removed, without an error (VMware KB 2136854). "+
		"Update the host to build %d or newer (patch ESXi600-201511001), or move the VM to a newer host; then reset the tracking", v.Host, v.HostVersion, v.HostBuild, esx60Cured)
}

// trackedLater is the name of a snapshot of the VM's owner that was taken
// before the VM's change tracking was switched on; "".
func (c *Client) trackedLater(ctx context.Context, v *vmInfo) string {
	if !v.CBT {
		return ""
	}
	const on = "config.changeTrackingEnabled"
	for _, sn := range v.foreign() {
		if p, err := c.props(ctx, sn.Ref, on); err == nil && p[on] != nil && !p[on].bool() {
			return sn.Name
		}
	}
	return ""
}

// serverTime is the server's clock, as it writes it; "" when it does not say.
func (c *Client) serverTime(ctx context.Context) string {
	r, err := c.call(ctx, "CurrentTime", `<_this type="ServiceInstance">ServiceInstance</_this>`)
	if err != nil {
		c.logf("vmware: the server's clock could not be read: %v", err)
		return ""
	}
	at := r.str("returnval")
	if _, err := time.Parse(time.RFC3339, at); err != nil {
		return ""
	}
	return at
}

// revertedSince: vCenter has an event that says the VM was set back to a
// snapshot since at (its own clock). false also when it cannot be asked: an
// ESXi host without vCenter keeps no such event, and there only a change
// number that went back tells. answered is false when vCenter was asked and
// did not say.
func (s *Session) revertedSince(at string) (was, answered bool) {
	if s == nil || at == "" || s.c.sc.EventManager.Value == "" {
		return false, true
	}
	s.revertMu.Lock()
	defer s.revertMu.Unlock()
	if r, asked := s.reverted[at]; asked {
		return r.was, r.answered
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	r, err := s.c.call(ctx, "QueryEvents", s.c.sc.EventManager.xml("_this")+"<filter><entity>"+s.vm.xml("entity")+tag("recursion", "self")+"</entity><time>"+
		tag("beginTime", at)+"</time>"+tag("disableFullMessage", "true")+tag("eventTypeId", "com.vmware.vc.vm.VmStateRevertedToSnapshot")+"</filter>")
	if err != nil {
		s.logf("vmware: vCenter could not be asked whether the VM was set back to a snapshot since the last copy: %v", err)
	}
	a := revertAnswer{was: err == nil && len(r.children("returnval")) > 0, answered: err == nil}
	if s.reverted == nil {
		s.reverted = map[string]revertAnswer{}
	}
	s.reverted[at] = a
	return a.was, a.answered
}

type revertAnswer struct{ was, answered bool }
