package source

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

// One shadow copy set for all volumes of a Windows source.
//
// Until 2026-12-10 every volume got a shadow copy of its own, one after
// the other, through WMI (Win32_ShadowCopy.Create, "ClientAccessible"): the
// volumes were from moments seconds apart, and no application was told. A
// database with its data on D: and its log on E: could arrive with a log
// that did not fit its data, with no word of it.
//
// Now a pass asks Windows' Volume Shadow Copy Service for ONE set of all
// volumes, as a backup program does (the requester is vss_windows.go; this
// file holds every decision and is tested with a fake one):
//
//	(a) a set with the applications' writers: SQL Server, Exchange, Active
//	    Directory and the others close their data for a backup, every
//	    volume is taken at the same moment, and they go on. The backup type
//	    is "copy": no log is truncated and no differential base moves. An
//	    application may still note the copy in its own history (SQL Server
//	    writes a copy-only row to msdb.dbo.backupset: seen in the lab on
//	    2026-12-10 with Windows Internal Database).
//
//	    When the pass is over the writers are told that no backup of theirs
//	    was made (AbortBackup), not that one completed (BackupComplete).
//	    Until 2026-12-11 they were told it completed, and on a domain
//	    controller Active Directory took every copy for a backup of itself
//	    (its backup time moved, DS event 1917, ESENT "Full shadow copy"; the
//	    lab, 2026-12-10, with backup type copy): a migration copy reset the
//	    warnings about a directory without a backup. The freeze, the
//	    snapshot and what the writers did for it are over before that
//	    call; only what an application does after a completed backup is
//	    left out (truncating logs, noting the time of the backup).
//	(b) when the writers cannot be gathered or prepared, or the set cannot
//	    be made with them: once more, then a set of all volumes without
//	    writers: still one moment, as after a power cut at that moment.
//	(c) when no set can be made at all: the old way, volume by volume, and
//	    the record says that the volumes are seconds apart and what that
//	    means.
//
// A set made with writers of which some failed is kept on the second try:
// the writers that did take part have their data closed, and the failed
// ones are named (their data is as after a power cut, which is what a set
// without writers gives for every application).
//
// Which writers took part is judged from two answers of Windows: before the
// snapshot (after the writers prepared) and after it. A writer took part
// only when, after the snapshot, the same run of it that prepared is there
// in a good state (waiting for the end of the backup, or stable) and says
// no failure. A writer gone after the snapshot, one in another state, or a
// new run of it (its program ended and was started again during the copy)
// did not: it is named as failed. Seen on the lab (2026-12-10): the SQL
// Server writer's program was ended during a set, SQL Server logged that
// its backup failed and never froze, and the record still named the writer
// among those that took part. Seen again on release 141 (2026-12-11): the
// set's own session reports a writer whose program ended as it last was,
// so the answer after the snapshot alone cannot tell. Since release 142
// the writers are asked once more in a session of their own, without a
// snapshot (WritersNow); a run of the set that is not among those that
// answer there did not take part ("its program ended during the copy").
// When that question fails, the record says it could not be confirmed and
// the copy goes on as judged before. A writer found so is failed like any
// other: the first try's set is given up, the second keeps it.
//
// At the end of a set with writers they are asked their state once more
// and the record says it (endWritersLine).
//
// A volume Windows does not take into a set is left out of it, said, and
// gets a shadow copy of its own. So is one without room for it (shadowroom.go).

// How the volumes were held for a pass (ShadowNote.Mode).
const (
	ShadowWriters = "writers" // one set, with the applications' writers
	ShadowSet     = "set"     // one set, without writers
	ShadowVolumes = "volumes" // a shadow copy per volume, one after the other
)

// ShadowNote is what a pass says of the shadow copies it read from: for the
// trail, the pass's report to the manager and the migration report.
type ShadowNote struct {
	Mode    string   `json:"mode"`
	Volumes []string `json:"volumes,omitempty"` // in the set (or, mode volumes: every volume)
	// Apart: volumes that got a shadow copy of their own beside a set.
	Apart []string `json:"apart,omitempty"`
	// Writers that took part; Failed: writers that were asked and failed,
	// each with the state it failed in.
	Writers []string `json:"writers,omitempty"`
	Failed  []string `json:"failed,omitempty"`
	// LeftOut: writers that are kept out of the set on purpose (leaveOut).
	LeftOut []string `json:"left_out,omitempty"`
	// Why the step above was not taken ("" for mode writers with none failed).
	Why string `json:"why,omitempty"`
	// Live: volumes read while Windows was running, WITHOUT a shadow copy
	// (none could be made or opened, or a volume of several pieces could
	// not be laid onto its disks), each as "D: (why)". What was being
	// written at that time may not fit together on the new VM. At most
	// shadowLiveMax; an agent older than 2026-12-11 sends none.
	Live []string `json:"live,omitempty"`
	// Later: the volumes among Live that are read so only because their
	// shadow copy does not last through a long copy (shadowloss.go): the
	// final copy reads what was written since from one. By label ("D:").
	Later []string `json:"later,omitempty"`
	// ByRecord: volumes that this copy read while Windows ran because it was
	// ordered so (Options.ReadLive); none of them is among Live.
	ByRecord []string `json:"by_record,omitempty"`
	// Settles: the volumes among Live ("D:") that the end of the final copy brings
	// to one moment (livesettle.go), so that no person has to accept how they are
	// read. At a final copy: those it set out to; its Moment says whether it did.
	Settles []string `json:"settles,omitempty"`
	// At: when the first of its shadow copies was made, by this machine's
	// clock. What was written here after it is on no shadow copy.
	At time.Time `json:"-"`
}

// madeAt takes the moment of one more shadow copy. given: as Windows says
// (zero: it did not), and only where that lies within the call that made it;
// the beginning of that call otherwise, which is never too late.
func (n *ShadowNote) madeAt(given, began, ended time.Time) {
	if given.Before(began) || given.After(ended) {
		given = began
	}
	if n.At.IsZero() || given.Before(n.At) {
		n.At = given
	}
}

// shadowLiveMax bounds ShadowNote.Live, as the manager bounds its lists.
const shadowLiveMax = 64

// errNoSnapshot is why no volume has a shadow copy when the agent runs with
// --no-snapshot (Options.NoSnapshot): each is then read live and named in
// ShadowNote.Live, like a volume no shadow copy can be made of.
var errNoSnapshot = errors.New("shadow copies are switched off for this agent (--no-snapshot)")

// readLive notes that a volume is read live: it is no longer counted among
// the volumes with a shadow copy.
func (n *ShadowNote) readLive(label, why string) {
	drop := func(l []string) []string {
		var out []string
		for _, v := range l {
			if v != label {
				out = append(out, v)
			}
		}
		return out
	}
	n.Volumes, n.Apart = drop(n.Volumes), drop(n.Apart)
	for _, v := range n.Live {
		if liveIs(v, label) {
			return // said once
		}
	}
	if len(n.Live) < shadowLiveMax {
		n.Live = append(n.Live, label+" ("+clip(strings.Join(strings.Fields(why), " "), 200)+")")
	}
}

// VSSWriter is one application's writer as Windows reports it in a session.
type VSSWriter struct {
	Name string
	// Instance: the id of this run of the writer ("" when not known). A
	// writer whose program was started again has a new one.
	Instance string
	State    int    // VSS_WRITER_STATE
	Failed   string // "" or why (the writer's own failure code, in words)
}

// vssSession is one backup session with Windows' shadow copy service: what
// the decisions below need of it. Close ends it and, when the set was not
// deleted, lets Windows remove the set (it lives only as long as the
// session).
type vssSession interface {
	// GatherWriters: the writers identify themselves. leftOut: those that
	// are kept out of the session from here on (leaveOut).
	GatherWriters() (leftOut []string, err error)
	// Recovering: the writers among them that will write into the shadow copy
	// after it was made, and where (recovers.go). What could be read is there
	// with an error too.
	Recovering() ([]recovering, error)
	Start() error // a new, empty set
	// Add: provider is the id of the shadow copy provider asked for, "" for
	// the one Windows chooses.
	Add(volume, provider string) (id string, err error)
	Prepare() error                     // the writers prepare for the backup
	WriterStatus() ([]VSSWriter, error) // what each writer says now
	Do() error                          // the set is made: freeze, snapshot, thaw
	Device(id string) (shadowProps, error)
	// WritersNow: the instances (runs) of the writers that answer Windows
	// now, asked in a session of their own (no snapshot): a writer whose
	// program ended is not among them. The session of the set may still
	// report such a writer as it last was.
	WritersNow() ([]string, error)
	// Kept: every shadow copy that Windows holds, whoever made it, asked in a
	// session of its own (versions.go).
	Kept() ([]keptShadow, error)
	// End tells the writers the copy is over and was no backup of theirs
	// (an abort), then asks them their state once more (what they say at
	// the end, for the record; nil when they could not be asked).
	End() ([]VSSWriter, error)
	Delete() error // the set is removed
	Close()
}

// shadowProps is what Windows says of a shadow copy that it made.
type shadowProps struct {
	dev      string // \\?\GLOBALROOT\Device\HarddiskVolumeShadowCopyN
	provider string // the id of the provider that made it
	readOnly bool   // since it was made (readOnlySet)
	at       time.Time
}

// oracleWriter is the class of Oracle's writer ("Oracle VSS Writer - ORCL", one
// for each database).
const oracleWriter = "{26D02976-B909-43AD-AF7E-62A4F625E372}"

// leaveOut: is this a writer that must have no part in a copy that is never
// restored through it? Oracle's puts the data files into backup mode while the
// set is prepared, and takes them out of it on the running database only. In
// the shadow copy they stay in that mode until a restore calls the writer
// (Oracle's guide: "imperative"), which nobody does on a new VM: Oracle then
// mounts the database and does not open it (ORA-01113, ORA-10873). Without its
// writer the database is on the copy as after a power cut, at one moment on all
// volumes, and recovers from that by itself. Nor is a production database put
// into backup mode for every copy, and one without archived logs, which that
// writer refuses while it is open, no longer fails each set.
func leaveOut(name, class string) bool {
	return strings.EqualFold(class, oracleWriter) || strings.HasPrefix(name, "Oracle VSS Writer")
}

// vssOpener opens a session, with the writers or without.
type vssOpener func(writers bool) (vssSession, error)

// shadowVol is one volume to be read from a shadow copy.
type shadowVol struct {
	name  string // \\?\Volume{...}\
	label string // C: (for the record)
	path  bool   // it has a drive letter or a folder
	// size and free space; size 0: not known (shadowroom.go).
	size, free int64
}

// madeShadow is one volume's shadow copy.
type madeShadow struct{ id, dev string }

// shadowSet is the result: the set (nil session: none) and each volume's
// shadow copy in it.
type shadowSet struct {
	note          ShadowNote
	session       vssSession
	writers       bool
	by            map[string]madeShadow // by lower-case volume name
	recovers      []recovering          // the writers that wrote into its shadow copies
	recoversKnown bool                  // every writer said whether it does
	readOnly      bool                  // its shadow copies are read-only since they were made (readOnlySet)
	lines         []string              // for the pass's record, in order
	warn          bool                  // the first line is a warning
	times         *stepTimes            // how long its calls took (the debug record)
}

// writtenInto: the applications' writers may have written into the set's
// shadow copies, where no record of writes sees it (writerareas.go).
func (s *shadowSet) writtenInto() bool { return s.note.Mode == ShadowWriters && !s.readOnly }

// optimizationWriter is Windows' own writer that deletes files inside a shadow
// copy (fnts.go), as Windows names it.
const optimizationWriter = "Shadow Copy Optimization Writer"

// emptied: that writer took part in the set, although every session leaves it
// out.
func (s *shadowSet) emptied() bool {
	return s.writtenInto() && contains(s.note.Writers, optimizationWriter)
}

func (s *shadowSet) of(name string) (madeShadow, bool) {
	if s == nil {
		return madeShadow{}, false
	}
	m, ok := s.by[strings.ToLower(name)]
	return m, ok
}

// holds: each of vols is in the set. One without a letter or a folder does not
// count: no program keeps its files there, and the start-up volume of many a
// machine has no room for a shadow copy (shadowroom.go).
func (s *shadowSet) holds(vols []shadowVol) bool {
	for _, v := range vols {
		if _, ok := s.of(v.name); !ok && v.path {
			return false
		}
	}
	return true
}

// errOpenAgain: Options.Apart was called when some volumes had their shadow
// copies already. Those show what it stopped as it still wrote, so all are made
// anew.
var errOpenAgain = errors.New("the source is opened again")

// notOneMoment calls Options.Apart, once: not every volume comes from set.
func (o *Options) notOneMoment(set *shadowSet) error {
	f := o.Apart
	if f == nil {
		return nil
	}
	o.Apart = nil
	if err := f(); err != nil {
		return err
	}
	if len(set.ids()) > 0 {
		o.logf("the shadow copies made before that are given up, and every volume gets a new one")
		return errOpenAgain
	}
	return nil
}

// ids of the shadow copies in the set, for the record of what to clean up.
func (s *shadowSet) ids() []string {
	var out []string
	if s == nil {
		return nil
	}
	for _, m := range s.by {
		out = append(out, m.id)
	}
	sort.Strings(out)
	return out
}

// errShadowsGone: a set that is to be deleted, or a part of it, is no longer
// there.
var errShadowsGone = errors.New("Windows had removed it, or a part of it, before")

// release ends the set after the pass: the writers are told the backup is
// over, the set is deleted, the session closed. Safe on nil and twice.
func (s *shadowSet) release() (said string) {
	if s == nil || s.session == nil {
		return ""
	}
	sess := s.session
	s.session = nil
	var errs []string
	end, told := "", false
	if s.writers {
		ws, err := sess.End()
		if told = err == nil; !told {
			errs = append(errs, "telling the writers that the copy is over: "+err.Error())
		}
		end = endWritersLine(ws)
	}
	said = "shadow copy set released"
	if err := sess.Delete(); errors.Is(err, errShadowsGone) {
		if !told { // (when they are told, Windows removes the set itself)
			said += " (" + err.Error() + ")"
		}
	} else if err != nil {
		gone := "when this program ends"
		if noAnswer(err) {
			gone = "when that call comes back, or " + gone
		}
		errs = append(errs, "deleting the set: "+err.Error()+" (Windows removes it "+gone+")")
	}
	sess.Close()
	if len(errs) > 0 {
		said += "; " + strings.Join(errs, "; ")
	}
	if end != "" {
		said += ". " + end
	}
	return said
}

// endWritersLine: the writers' states once they were told the copy is
// over ("" when not known). Since release 141 the copy ends with an abort,
// not "backup complete", so that Active Directory does not take a
// migration copy for its own backup; a writer then stays "waiting for the
// end of the backup" (vssadmin list writers: "[5] Waiting for completion")
// until the next session of any backup program, this one's next copy
// included. That is said here, so that a backup monitor's flag can be
// placed.
func endWritersLine(ws []VSSWriter) string {
	if len(ws) == 0 {
		return ""
	}
	by := map[string][]string{}
	var order []string
	waiting := 0
	for _, w := range ws {
		k := writerStates[w.State]
		if k == "" {
			k = fmt.Sprintf("state %d", w.State)
		}
		if w.Failed != "" {
			k += ": " + w.Failed
		}
		if _, ok := by[k]; !ok {
			order = append(order, k)
		}
		by[k] = append(by[k], w.Name)
		if w.State == 5 && w.Failed == "" {
			waiting++
		}
	}
	sort.Strings(order)
	var parts []string
	for _, k := range order {
		names := by[k]
		sort.Strings(names)
		parts = append(parts, fmt.Sprintf("%d %s (%s)", len(names), k, strings.Join(names, ", ")))
	}
	l := "The writers at the end of the copy: " + strings.Join(parts, "; ")
	if waiting > 0 {
		l += fmt.Sprintf(". The %d waiting for the end of the backup (vssadmin list writers: \"[5] Waiting for completion\") stay so until the next backup session on this machine: the copy is not reported to them as a completed backup, so that Active Directory and the others do not take it for their own backup", waiting)
	}
	return l
}

// writerFailed is the state of a writer that did not do its part.
func writerFailed(w VSSWriter) bool {
	// VSS_WS_FAILED_AT_IDENTIFY (6) .. VSS_WS_FAILED_AT_BACKUPSHUTDOWN (15)
	return w.Failed != "" || (w.State >= 6 && w.State <= 15)
}

var writerStates = map[int]string{
	0: "unknown", 1: "stable", 2: "waiting for the freeze", 3: "waiting for the thaw", 4: "waiting after the snapshot", 5: "waiting for the end of the backup",
	6: "failed when asked to identify itself", 7: "failed while preparing for the backup", 8: "failed while preparing for the snapshot", 9: "failed at the freeze", 10: "failed at the thaw",
	11: "failed after the snapshot", 12: "failed at the end of the backup", 13: "failed before a restore", 14: "failed after a restore", 15: "failed at the end of the session",
}

func writerWords(w VSSWriter) string {
	s := writerStates[w.State]
	if s == "" {
		s = fmt.Sprintf("state %d", w.State)
	}
	if w.Failed != "" {
		s += ": " + w.Failed
	}
	return w.Name + " (" + s + ")"
}

func splitWriters(ws []VSSWriter) (ok, failed []string) {
	for _, w := range ws {
		if writerFailed(w) {
			failed = append(failed, writerWords(w))
		} else {
			ok = append(ok, w.Name)
		}
	}
	sort.Strings(ok)
	sort.Strings(failed)
	return ok, failed
}

// writerDone: the state of a writer that did its part in a snapshot that
// was made: VSS_WS_WAITING_FOR_BACKUP_COMPLETE (5), or VSS_WS_STABLE (1).
// Waiting for the freeze, the thaw or the end of the snapshot (2 to 4), or
// a state Windows does not name (0), after the set was made, means it never
// finished its part.
func writerDone(w VSSWriter) bool {
	return !writerFailed(w) && (w.State == 1 || w.State == 5)
}

// writerKey matches a writer's answers before and after the snapshot: the
// run (instance) when Windows named it, else the name.
func writerKey(w VSSWriter) string {
	if w.Instance != "" {
		return "i:" + strings.ToLower(w.Instance)
	}
	return "n:" + w.Name
}

// judgeWriters says which writers took part in a set that was made: after
// is what they say after the snapshot, before what they said once they had
// prepared (nil: not known; after alone decides then).
func judgeWriters(before, after []VSSWriter) (ok, failed []string) {
	okW, failed := judgeWritersW(before, after, nil)
	for _, w := range okW {
		ok = append(ok, w.Name)
	}
	sort.Strings(ok)
	return ok, failed
}

// writerGoneWords: a writer of the set that took part by what the set's
// session says, and whose run no longer answers in a session of its own
// (WritersNow).
const writerGoneWords = " (its program ended during the copy: its data was not closed for it)"

// failedLate tells the writers that did their part and failed after it: they
// closed their data, held it closed while the snapshot was made and opened it
// again (each of these has a failed state of its own), and only what they do
// after it went wrong. SQL Server 2008 and 2008 R2 end so at every backup that
// names no components, as this one, and every version does with a database
// that closes itself (Microsoft KB 4504103, 4504104). Until 2026-12-24 such a
// set was thrown away and made again, which froze every application twice, and
// the record then said of whole data that it was as after a power cut.
//
// Not a writer that recovers its database inside the shadow copy: that is
// what failed. Nor any writer when that could not be read. But every writer of
// a set that nobody writes into: such a recovery is not wanted there.
func (s *shadowSet) failedLate(w VSSWriter) bool {
	if w.State != writerFailedPostSnapshot {
		return false
	}
	if s.readOnly {
		return true
	}
	if !s.recoversKnown {
		return false
	}
	for _, r := range s.recovers {
		if r.Writer == w.Name || (r.Instance != "" && strings.EqualFold(r.Instance, w.Instance)) {
			return false
		}
	}
	return true
}

const writerFailedPostSnapshot = 11 // VSS_WS_FAILED_AT_POST_SNAPSHOT

// stillRunning checks the writers that took part (ok, as judgeWritersW
// gives them) against the runs that answer Windows now (now, from
// WritersNow, or its error): one whose run is not among them did not take
// part after all. The session of the set reports a writer as it last was:
// on the lab (2026-12-11) the SQL Server writer's program was ended 156 ms
// into the set, SQL Server logged "BACKUP failed" and never froze, and the
// set's session still listed the writer among those that took part.
// note: a line for the record when it could not be confirmed ("" else);
// the copy goes on as judged then.
func stillRunning(ok []VSSWriter, failed []string, now []string, nowErr error) (okNames, failedOut []string, note string) {
	failedOut = append([]string(nil), failed...)
	keep := ok
	switch {
	case nowErr != nil:
		note = "whether the programs of the writers that took part still ran after the snapshot could not be confirmed (" + nowErr.Error() + "): they are counted as the set's session reports them"
	case len(now) == 0:
		note = "whether the programs of the writers that took part still ran after the snapshot could not be confirmed (Windows named no writer when asked again): they are counted as the set's session reports them"
	default:
		there := map[string]bool{}
		for _, id := range now {
			there[strings.ToLower(id)] = true
		}
		keep = nil
		for _, w := range ok {
			if w.Instance != "" && !there[strings.ToLower(w.Instance)] {
				failedOut = append(failedOut, w.Name+writerGoneWords)
				continue
			}
			keep = append(keep, w)
		}
	}
	for _, w := range keep {
		okNames = append(okNames, w.Name)
	}
	sort.Strings(okNames)
	sort.Strings(failedOut)
	return okNames, failedOut, note
}

func anyInstance(ws []VSSWriter) bool {
	for _, w := range ws {
		if w.Instance != "" {
			return true
		}
	}
	return false
}

// judgeWritersW is judgeWriters with the writers that took part as Windows
// named them (their runs, for stillRunning).
//
// whole says of a writer that failed when the snapshot had been made that
// nothing is missing for it (failedLate; nil: of none).
func judgeWritersW(before, after []VSSWriter, whole func(VSSWriter) bool) (ok []VSSWriter, failed []string) {
	prepared := map[string]int{}
	for _, w := range before {
		prepared[writerKey(w)]++
	}
	anew := map[string]int{} // by name: new runs, each of which stands for one run gone
	for _, w := range after {
		k := writerKey(w)
		switch {
		case whole != nil && whole(w) && prepared[k] > 0:
			ok = append(ok, w)
		case writerFailed(w):
			failed = append(failed, writerWords(w))
		case !writerDone(w):
			failed = append(failed, writerWords(w)+" after the snapshot was made: it did not finish its part")
		case before != nil && prepared[k] == 0:
			failed = append(failed, w.Name+" (not the run of it that prepared for the copy: its program was started again during the copy, so its data was not closed for it)")
			anew[w.Name]++
		default:
			ok = append(ok, w)
		}
		if prepared[k] > 0 {
			prepared[k]--
		}
	}
	for _, w := range before {
		if k := writerKey(w); prepared[k] > 0 {
			prepared[k]--
			if anew[w.Name] > 0 {
				anew[w.Name]-- // said already, as started again
				continue
			}
			failed = append(failed, w.Name+" (no longer answered after the snapshot: its program may have ended)")
		}
	}
	sort.Strings(failed)
	return ok, failed
}

// errWritersFailed: the set could be made, or prepared, and writers failed.
type errWritersFailed struct{ failed []string }

func (e *errWritersFailed) Error() string {
	return "these writers failed: " + strings.Join(e.failed, "; ")
}

// errNoSession: a session for a set is not possible on this machine at all
// (a 32-bit program on a 64-bit Windows, a Windows without the calls).
// Trying again a moment later does not change that. Only the requester
// says so; any other failure to open a session (the service refusing a
// step for now, as right after services were stopped: 0x80042301, the lab
// 2026-12-11) is tried again like every other step.
type errNoSession struct{ err error }

func (e *errNoSession) Error() string { return e.err.Error() }

// stepTimes notes how long each call of a set took, for the debug record
// (release 143: the shadow copy step grew from 14-17 s to 23-39 s per copy
// on the lab with release 142, and the record did not say where).
type stepTimes struct {
	prefix string
	parts  []string
}

func (s *stepTimes) took(what string, t0 time.Time) {
	if s == nil {
		return
	}
	s.parts = append(s.parts, fmt.Sprintf("%s%s %.1fs", s.prefix, what, time.Since(t0).Seconds()))
}

func (s *stepTimes) String() string {
	if s == nil {
		return ""
	}
	return strings.Join(s.parts, ", ")
}

// timedSession is a session whose calls are timed (stepTimes).
type timedSession struct {
	vssSession
	t *stepTimes
}

func (s timedSession) GatherWriters() ([]string, error) {
	t0 := time.Now()
	defer s.t.took("gather", t0)
	return s.vssSession.GatherWriters()
}
func (s timedSession) Prepare() error {
	t0 := time.Now()
	defer s.t.took("prepare", t0)
	return s.vssSession.Prepare()
}
func (s timedSession) WriterStatus() ([]VSSWriter, error) {
	t0 := time.Now()
	defer s.t.took("status", t0)
	return s.vssSession.WriterStatus()
}
func (s timedSession) Do() error {
	t0 := time.Now()
	defer s.t.took("snapshot", t0)
	return s.vssSession.Do()
}
func (s timedSession) Recovering() ([]recovering, error) {
	defer s.t.took("the writers' descriptions", time.Now())
	return s.vssSession.Recovering()
}
func (s timedSession) WritersNow() ([]string, error) {
	t0 := time.Now()
	defer s.t.took("writers asked again", t0)
	return s.vssSession.WritersNow()
}
func (s timedSession) Kept() ([]keptShadow, error) {
	t0 := time.Now()
	defer s.t.took("list", t0)
	return s.vssSession.Kept()
}
func (s timedSession) End() ([]VSSWriter, error) {
	t0 := time.Now()
	defer s.t.took("end", t0)
	return s.vssSession.End()
}

// tryShadowSet makes one set. keepFailed: a set that was made is kept
// although writers failed (they are named in the result); otherwise it is
// given up and the failure returned. readOnly: open asks for shadow copies that
// nobody writes into, and the set is given up unless Windows says that each is
// one (readOnlySet).
func tryShadowSet(open vssOpener, vols []shadowVol, writers, keepFailed, readOnly bool, times *stepTimes) (*shadowSet, error) {
	t0 := time.Now()
	sess, err := open(writers)
	times.took("open", t0)
	if err != nil {
		return nil, err // an errNoSession only when the requester says it is not a matter of a moment
	}
	sess = timedSession{sess, times}
	ok := false
	defer func() {
		if !ok {
			sess.Close() // gives up whatever was begun
		}
	}()
	set := &shadowSet{session: sess, writers: writers, readOnly: readOnly, by: map[string]madeShadow{}}
	if writers {
		left, err := sess.GatherWriters()
		if err != nil {
			return nil, fmt.Errorf("the applications' writers could not be gathered: %w", err)
		}
		if set.note.LeftOut = left; len(left) > 0 {
			set.lines = append(set.lines, fmt.Sprintf("left out of the shadow copy set on purpose: %s. It would put the files of its database into backup mode, which only a restore through it ends, and Oracle on the new VM would not open the database. So the database is on the copy as after a power cut, of the same point in time as the other volumes of the set, and recovers by itself when it starts", strings.Join(left, ", ")))
		}
		set.recovers, err = sess.Recovering()
		if set.recoversKnown = err == nil; err != nil {
			set.lines = append(set.lines, fmt.Sprintf("not every writer's description could be read (%v): the databases that recover inside the shadow copy are also looked for where the registry names them", err))
		}
	}
	if err := sess.Start(); err != nil {
		return nil, fmt.Errorf("Windows did not start a shadow copy set: %w", err)
	}
	ids := map[string]string{}
	var in []shadowVol
	for _, v := range vols {
		// Windows' own provider by name. With none named Windows takes an
		// array's first, then any other maker's (what a storage kit or a
		// backup product left behind among them), and its own last; what
		// hcimig knows of a shadow copy's free space and storage is true of
		// its own.
		id, err := sess.Add(v.name, msProvider)
		if notThisProvider(err) {
			id, err = sess.Add(v.name, "")
		}
		if shadowBusy(err) {
			return nil, fmt.Errorf("Windows did not take volume %s into the set: %w", v.label, err)
		}
		if err != nil {
			set.note.Apart = append(set.note.Apart, v.label)
			set.lines = append(set.lines, fmt.Sprintf("WARNING: volume %s is not taken into the shadow copy set (%v): it gets a shadow copy of its own, made at another time", v.label, err))
			continue
		}
		ids[v.name] = id
		in = append(in, v)
	}
	if len(in) == 0 {
		return nil, errors.New("Windows took none of the volumes into a shadow copy set")
	}
	var prepared []VSSWriter
	if writers {
		if err := sess.Prepare(); err != nil {
			return nil, fmt.Errorf("the applications' writers could not prepare for the copy: %w", err)
		}
		ws, err := sess.WriterStatus()
		if err != nil {
			return nil, fmt.Errorf("the applications' writers did not say whether they are ready: %v", err)
		}
		if _, failed := splitWriters(ws); len(failed) > 0 && !keepFailed {
			return nil, &errWritersFailed{failed}
		}
		prepared = append([]VSSWriter{}, ws...) // not nil: known, if empty
	}
	began := time.Now()
	if err := sess.Do(); err != nil {
		return nil, fmt.Errorf("the shadow copy set was not made: %w", err)
	}
	ended := time.Now()
	if writers {
		ws, err := sess.WriterStatus()
		if err != nil {
			if !keepFailed {
				return nil, fmt.Errorf("the applications' writers did not say how the snapshot went for them: %v", err)
			}
			set.note.Failed = []string{"not known: the writers did not say how the snapshot went for them (" + err.Error() + ")"}
		} else {
			okW, failed := judgeWritersW(prepared, ws, set.failedLate)
			if len(failed) > 0 && !keepFailed {
				sess.Delete()
				return nil, &errWritersFailed{failed}
			}
			// Asked again in a session of their own: a writer whose program
			// ended is still reported by this one as it last was.
			// Not asked when no writer took part, or none was named by its
			// run (nothing to compare the answer with).
			var note string
			if anyInstance(okW) {
				now, nerr := sess.WritersNow()
				set.note.Writers, set.note.Failed, note = stillRunning(okW, failed, now, nerr)
			} else {
				set.note.Writers, set.note.Failed = nil, failed
				for _, w := range okW {
					set.note.Writers = append(set.note.Writers, w.Name)
				}
				sort.Strings(set.note.Writers)
			}
			if note != "" {
				set.lines = append(set.lines, note)
			}
			for _, w := range okW {
				if set.failedLate(w) && contains(set.note.Writers, w.Name) {
					set.lines = append(set.lines, "a failure from after the moment of the shadow copies is reported by "+writerWords(w)+". It had closed its data for that moment, so the data is whole on the copy. SQL Server 2008 and 2008 R2 report this at every copy of whole volumes, later versions when a database closes itself (AUTO_CLOSE)")
				}
			}
			if len(set.note.Failed) > 0 && !keepFailed {
				sess.Delete()
				return nil, &errWritersFailed{set.note.Failed}
			}
		}
	}
	for _, v := range in {
		made, err := sess.Device(ids[v.name])
		if err != nil || made.dev == "" {
			// Without its device the copy of this volume cannot be read:
			// the set is of no use as a set.
			sess.Delete()
			return nil, fmt.Errorf("Windows did not name the device of the shadow copy of %s (%v)", v.label, err)
		}
		if !isMSProvider(made.provider) {
			set.lines = append(set.lines, fmt.Sprintf("the shadow copy of %s was made by another provider than Windows' own, which does not take this volume: %s (vssadmin list providers names it)", v.label, made.provider))
		}
		if readOnly && !made.readOnly {
			sess.Delete()
			return nil, fmt.Errorf("the shadow copy that Windows made of %s can be written into", v.label)
		}
		set.note.madeAt(made.at, began, ended)
		set.by[strings.ToLower(v.name)] = madeShadow{id: ids[v.name], dev: made.dev}
		set.note.Volumes = append(set.note.Volumes, v.label)
	}
	ok = true
	return set, nil
}

// readOnlySet makes a set with the writers whose shadow copies are read-only
// from the moment they are made (Options.ReadOnlySet; openRO opens a session
// that asks for them). A writer then recovers no database in them and Windows
// deletes no files in them: each is the disk as it was at the set's moment and
// nothing else, so the record of writes names every difference between two of
// them, and nothing has to be read again for what it cannot see
// (writerareas.go). What an earlier copy read from shadow copies that were
// written into is read once more by the first copy after it (freeHist).
//
// Only what Windows says of the finished shadow copies counts, not what was
// asked for, and there is one try: when it does not come to that, the set is
// made as always (open) and the record says why.
//
// Not the default, as two things are not known of real systems: whether every
// writer keeps to it, and whether NTFS leaves such a shadow copy alone when it
// is first opened.
func readOnlySet(openRO, open vssOpener, vols []shadowVol, w *shadowWait) *shadowSet {
	times := &stepTimes{prefix: "read-only: "}
	set, err := tryShadowSet(openRO, vols, true, false, true, times)
	if err != nil {
		set = makeShadowSet(open, vols, "", w)
		set.lines = append(set.lines, fmt.Sprintf("shadow copies that are read-only from the start were asked for (shadow_set=read-only) and are not used: %v", err))
		return set
	}
	w.vain.Store(false)
	set.note.Mode, set.times = ShadowWriters, times
	set.lines = append([]string{writersLine(set.note)}, append(set.lines,
		"these shadow copies are read-only since they were made (shadow_set=read-only): nobody has written into them, and nothing is read again for that")...)
	return set
}

// noSetWhy says why no set is tried on this machine at all ("": it is). off: a
// person switched it off. product, directory: what Windows calls itself, and
// whether its directory service runs (1, 0; -1: not known, or none).
//
// While the directory service of a domain controller is stopped, Windows makes no
// set there, with the writers or without (InitializeForBackup answers 0x80042301,
// event 26 of the source VSS). A try would only cost the wait for what passes by
// itself, with everything on the machine stopped. A shadow copy of a single
// volume is made there all the same (Windows Server 2025, the lab, 2026-12-25).
func noSetWhy(off bool, product string, directory int) string {
	switch {
	case off:
		return "switched off for this machine (shadow_set=off)"
	case directory == 0 && strings.EqualFold(strings.TrimSpace(product), "LanmanNT"):
		return "this domain controller's directory service (" + inventory.DirectoryService + ") is stopped, and until it runs again Windows makes none and asks no application's writer"
	}
	return ""
}

// makeShadowSet takes the volumes into one shadow copy set, stepping down
// as the comment at the top says. It never fails: a result without a
// session means no set, and the caller makes a shadow copy per volume. off:
// why no set is tried at all ("" to try). w: how long what passes by itself is
// waited for; when it says that the copy was stopped, the result is of no use.
func makeShadowSet(open vssOpener, vols []shadowVol, off string, w *shadowWait) *shadowSet {
	all := vols
	labels := func() []string {
		var l []string
		for _, v := range all {
			l = append(l, v.label)
		}
		return l
	}
	none := func(why string) *shadowSet {
		s := &shadowSet{note: ShadowNote{Mode: ShadowVolumes, Volumes: labels(), Why: why}, by: map[string]madeShadow{}}
		s.lines = []string{perVolumeLine(len(all), why)}
		if shadowAnswers() != nil {
			s.lines = []string{"WARNING: no shadow copy set could be made (" + why + "), nor any other shadow copy while that is so"}
		}
		s.warn = true
		return s
	}
	if len(vols) == 0 {
		return &shadowSet{note: ShadowNote{Mode: ShadowVolumes}, by: map[string]madeShadow{}}
	}
	if off != "" {
		return none(off)
	}
	if open == nil {
		return none("this build of hcimig cannot ask Windows for a shadow copy set")
	}
	var why []string
	times := &stepTimes{}
	// busy: err is another program's shadow copy. The try it broke off never
	// began and does not count: again says to make it anew.
	busy := func(err error) (is, again bool) {
		if !shadowBusy(err) {
			return false, false
		}
		return true, !shadowBusy(w.free(err, func() error { return askShadow(open) }))
	}
	var full []shadowVol // left out for want of room (shadowroom.go)
	leave := func(err error) bool {
		f, rest := noRoom(err, vols)
		full, vols = append(full, f...), rest
		return len(f) > 0
	}
	var failedBefore []string // writers that failed at an earlier try
	// (a) with the writers: twice, and once more on a machine that was too
	// busy to make a shadow copy.
	slow := false
	for try, last := 1, 2; try <= last; try++ {
		times.prefix = fmt.Sprintf("try %d: ", try)
		set, err := tryShadowSet(open, vols, true, try == last, false, times)
		if err == nil {
			w.vain.Store(false)
			set.note.Mode = ShadowWriters
			if try > 1 {
				set.note.Why = nth(try) + " try; before: " + dedupe(why)
				set.note.Failed = append(set.note.Failed, missingWriters(failedBefore, set.note)...)
				sort.Strings(set.note.Failed)
			}
			set.lines = append([]string{writersLine(set.note)}, set.lines...)
			set.leftOut(full)
			set.warn = len(set.note.Failed) > 0
			set.times = times
			return set
		}
		if is, again := busy(err); again {
			try--
			continue
		} else if is {
			return none(err.Error())
		}
		if leave(err) {
			try-- // at once, without them: that is another set
			continue
		}
		why = append(why, err.Error())
		var wf *errWritersFailed
		if errors.As(err, &wf) {
			failedBefore = append(failedBefore, wf.failed...)
		}
		var noSession *errNoSession
		if errors.As(err, &noSession) {
			break // not a matter of a moment: no wait, no second try
		}
		wait := shadowRetryWait
		if slow = shadowSlow(err); slow {
			if d, ok := w.slowWait(try + 1); ok {
				wait, last = d, try+1
				w.say(fmt.Sprintf("%v. Tried again in %s: this passes when the machine has less to do", err, wait))
			}
		}
		if try < last && !w.pause(wait) {
			return none(err.Error())
		}
	}
	// (b) without them.
	times.prefix = "without writers: "
	set, err := tryShadowSet(open, vols, false, false, false, times)
	for err != nil {
		is, again := busy(err)
		if is && !again {
			return none(err.Error())
		}
		if !is && !leave(err) {
			break
		}
		set, err = tryShadowSet(open, vols, false, false, false, times)
	}
	if err == nil {
		w.vain.Store(false)
		set.note.Mode = ShadowSet
		set.note.Why = dedupe(why)
		set.lines = append([]string{noWritersLine(set.note)}, set.lines...)
		set.leftOut(full)
		set.warn = true
		set.times = times
		return set
	}
	if slow {
		w.vain.Store(true)
	}
	// (c) volume by volume. The same reason both times (no session at all,
	// as for the 32-bit program on a 64-bit Windows) is said once.
	if len(why) == 1 && why[0] == err.Error() {
		return none(why[0])
	}
	return none(dedupe(why) + "; and without the writers: " + err.Error())
}

// missingWriters: the writers that failed at the first try (as named then:
// "Name (why)") and are neither among those that took part in the second
// set nor named failed by it. Seen on the lab (release 142, 2026-12-11):
// sqlwriter.exe was ended during the first set, which was given up; the
// second set was taken without SqlServerWriter (its program no longer ran),
// and the copy said its data had been "closed as for a backup": the reason
// was only in the debug field shadow.why. Now each is named failed in this
// copy's set, with what that means for its application: the weak-shadow
// rules (the record line's warning, the final copy's source.vss warning,
// the report's row) then apply as for any writer that failed.
func missingWriters(first []string, n ShadowNote) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range first {
		name, reason := f, ""
		if i := strings.Index(f, " ("); i > 0 {
			name, reason = f[:i], strings.TrimSuffix(f[i+2:], ")")
		}
		if seen[name] || contains(n.Writers, name) {
			continue
		}
		named := false
		for _, g := range n.Failed {
			if g == name || strings.HasPrefix(g, name+" (") {
				named = true
			}
		}
		if named {
			continue
		}
		seen[name] = true
		w := name + " (failed at the first try"
		if reason != "" {
			w += ": " + reason
		}
		out = append(out, w+"; this copy's set was taken without it: "+writerMeaning(name)+")")
	}
	return out
}

// writerMeaning: what a set without a writer means for its application.
func writerMeaning(name string) string {
	switch {
	case strings.EqualFold(name, "SqlServerWriter"):
		return "SQL Server's databases are as after a power cut; SQL Server recovers them at its start"
	case strings.EqualFold(name, "NTDS"):
		return "Active Directory's database is as after a power cut; it recovers it at its start"
	case strings.HasPrefix(strings.ToLower(name), "microsoft exchange"):
		return "Exchange's databases are as after a power cut; Exchange replays its logs when it mounts them"
	case strings.EqualFold(name, "WIDWriter"):
		return "its databases are as after a power cut; it recovers them at its start"
	}
	return "its application's data is as after a power cut; it repairs it at its first start"
}

func dedupe(why []string) string {
	for _, w := range why {
		if w != why[0] {
			return strings.Join(why, "; then: ")
		}
	}
	switch len(why) {
	case 0:
		return ""
	case 1:
		return why[0]
	case 2:
		return why[0] + " (twice)"
	}
	return fmt.Sprintf("%s (%d times)", why[0], len(why))
}

func writersLine(n ShadowNote) string {
	s := fmt.Sprintf("one shadow copy set of %s (%s), of one point in time, with the applications' writers", volCount(len(n.Volumes)), strings.Join(n.Volumes, ", "))
	if len(n.Failed) == 0 {
		return s + fmt.Sprintf(": %d writer(s) took part (%s). The data these applications had open is on the copy closed as for a backup (a database that was not open, such as an idle one SQL Server Express closed, is on it as it lies on disk). They were told that this is a copy, not their backup (backup type: copy): no log is truncated, their differential backups go on as before, and Active Directory does not count it as a backup. An application may note the copy in its own history (SQL Server adds a row marked copy-only)",
			len(n.Writers), strings.Join(n.Writers, ", "))
	}
	return "WARNING: " + s + fmt.Sprintf(", but not all of them did their part: %s. %d other writer(s) took part (%s). What the failed writers keep is on the copy as after a power cut: their application repairs it at its first start",
		strings.Join(n.Failed, "; "), len(n.Writers), strings.Join(n.Writers, ", "))
}

func noWritersLine(n ShadowNote) string {
	return fmt.Sprintf("WARNING: one shadow copy set of %s (%s), of one point in time, but without the applications' writers (%s). The data is on the copy as after a power cut: an application repairs it at its first start. "+
		"To have it closed as for a backup, see why the writers failed (vssadmin list writers on this machine), or stop the applications for the final copy (this machine's setting \"Services to stop for the final copy\")",
		volCount(len(n.Volumes)), strings.Join(n.Volumes, ", "), n.Why)
}

func perVolumeLine(n int, why string) string {
	if n <= 1 {
		return fmt.Sprintf("WARNING: no shadow copy set with the applications' writers could be made (%s): the volume gets a plain shadow copy, without the writers. The data is on the copy as after a power cut: an application repairs it at its first start", why)
	}
	return fmt.Sprintf("WARNING: no shadow copy set could be made (%s): each of the %d volumes gets a shadow copy of its own, one after the other, without the applications' writers. The volumes are seconds apart on the copy. "+
		"The data of an application on more than one volume (a database with its log on another drive) may not fit together on the new VM. Stop such applications for the final copy (this machine's setting \"Services to stop for the final copy\"), or stop them yourself before the cutover",
		why, n)
}

func volCount(n int) string {
	if n == 1 {
		return "1 volume"
	}
	return fmt.Sprintf("%d volumes", n)
}

// The record of sets that were begun and not ended (shadowTry): the
// requester talks to Windows through raw calls that this program's own
// tests cannot run. Should one of them bring the program down on some
// Windows, the same would happen at every copy. So a try is written down
// before it starts and struck out when it ends, whatever its result; two
// tries in a row that never ended mean no set is tried again by this build
// on this machine, and the record of the next copy says so.

// shadowTryLimit: this many tries in a row that did not end stop the tries.
const shadowTryLimit = 2

// shadowTryState is the content of the record: "<build> <unfinished tries>".
func shadowTryState(content, build string) (unfinished int) {
	f := strings.Fields(content)
	if len(f) != 2 || f[0] != tryBuild(build) {
		return 0 // none, or another build's: that one may do better
	}
	fmt.Sscanf(f[1], "%d", &unfinished)
	if unfinished < 0 {
		unfinished = 0
	}
	return unfinished
}

func tryBuild(build string) string {
	build = strings.Join(strings.Fields(build), "_")
	if build == "" {
		build = "unknown"
	}
	return build
}

// shadowTryBegin: what to write before a try, and why not to try at all.
func shadowTryBegin(content, build string) (write string, off string) {
	n := shadowTryState(content, build)
	if n >= shadowTryLimit {
		return "", fmt.Sprintf("the last %d tries of this build of hcimig to make a shadow copy set on this machine never ended (the program stopped in the middle), so none is tried until hcimig is updated; delete %%ProgramData%%\\hcimig\\shadowset-try.txt to try again", n)
	}
	return fmt.Sprintf("%s %d", tryBuild(build), n+1), ""
}
