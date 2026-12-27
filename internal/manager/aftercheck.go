package manager

import "time"

// The check after a cutover: what hcimig knows about the new VM once it
// was started, said per statement with what the statement rests on. A
// cutover that ended with the platform taking the start order is "done";
// whether the new system came up with its addresses is this record.
//
// One rule for every row: a state and what it rests on.
const (
	// A row's state.
	rowChecked = "checked" // hcimig looked, and it was so
	rowDone    = "done"    // hcimig did or ordered it; nothing looked afterwards
	rowLook    = "look"    // a look found something wrong: needs a person
	rowUnknown = "unknown" // nothing in hcimig can tell

	// The machine's state after its cutover: the worst of its rows.
	checkOK      = "checked" // every row that can be checked is, and none is wrong
	checkPending = "pending" // started; nothing has said yet that the system is up
	checkLook    = "look"    // a row needs a person
	checkOff     = "off"     // the new VM was left off with its source: nothing to check until it is started

	// AfterCheck.Told, of what does not keep the next finding from being told: something
	// that no other machine waits for (wayRows), and something that is no longer so.
	toldWay  = "way"
	toldOver = "over"
	// toldOff: that the new VM is off, which is told also when something else was told before:
	// its users are without it.
	toldOff = "off"

	// The rows this record holds (AfterCheck.Rows[].Key), in this order.
	rowStarted = "started" // the new VM was started (the platform took the order)
	rowUp      = "up"      // the system came up (guest tools, the first-start report)
	rowAnswers = "answers" // the machine answers on its main address
	rowCards   = "cards"   // every network card has its fixed IP settings
	rowDisks   = "disks"   // the drives of the source are there (newdrives.go)
	// Only where it applies: what the cutover itself left for a person
	// (round 140): the new VM was started although the source's address
	// answered (rowAddr), the hook after the cutover could not be told
	// (rowHook). Both make the machine "look".
	rowHook = "hook.after-cutover"
)

// AfterCheck is Job.Check: the check after the cutover. Absent for a
// machine that is not cut over, and for one cut over by an older build.
type AfterCheck struct {
	// State: checked | pending | look | off (the worst of the rows).
	State string `json:"state"`
	// Since: when the new VM was started. At: when State last changed.
	Since time.Time `json:"since"`
	At    time.Time `json:"at"`
	// Why: one sentence for a person when State is look or pending (what
	// was found, or what has not been heard and where to look).
	Why   string `json:"why,omitempty"`
	WhyTH string `json:"why_th,omitempty"` // in Thai, when it is the migration report's
	// LeftOff: the new VM was not started because its source was switched off
	// (foundoff.go), and nobody had hcimig start it since.
	LeftOff bool `json:"left_off,omitempty"`
	// Rows: one per statement. Left out of answers that list many
	// machines; on the machine's own answer (GET /api/jobs/<id>).
	Rows []CheckRow `json:"rows,omitempty"`
	// Told: what a person was told about this check ("pending", "look",
	// toldWay, toldOver or toldOff), so that each is told once, also across a restart
	// of the manager.
	Told string `json:"told,omitempty"`
	// Looks: how many looks at the machine's address were made (or all of
	// them, when none is to be made). Closed: the manager no longer visits
	// this check by itself; what reports in later still changes it.
	Looks  int  `json:"looks,omitempty"`
	Closed bool `json:"closed,omitempty"`
	// Waits: ports that accepted connections before the cutover are still
	// looked for (answerports.go), in a sentence. The machine is not
	// checked while it stands, whatever says that its system is up.
	Waits string `json:"waits,omitempty"`
	// WaitsUDP: the same of the UDP ports the source had open (servesudp.go).
	WaitsUDP string `json:"waits_udp,omitempty"`
	// WaitsWeb: the same of the web sites the source had (websites.go).
	WaitsWeb string `json:"waits_web,omitempty"`
	// WaitsDrives: a drive of the source is not there yet (newdrives.go).
	WaitsDrives string `json:"waits_drives,omitempty"`
	// Net: what the new system said of the network settings its first start gave
	// back ("set: 2 of 2 card(s) have their settings"); empty until it did.
	Net string `json:"net,omitempty"`
	// UpAt: when the sign came that a checked machine works again (upAt).
	UpAt *time.Time `json:"up_at,omitempty"`
	// HeardAt: when the new system itself first reported over the network
	// after this start (unseen.go).
	HeardAt *time.Time `json:"heard_at,omitempty"`
	// Person: somebody looked at the new VM and said that it is in order
	// (checkword.go). What was found until then counts no longer; what is
	// found later does.
	Person *CheckWord `json:"person,omitempty"`
	// Settled: findings a person ticked off one by one in the migration report
	// (reportmarks.go), by the key of their statement. A tick goes when its statement
	// no longer needs a look: what is found after that counts again.
	Settled []PointMark `json:"settled,omitempty"`
	// ByWord: the machine was cut over by a version that made no check; this one is
	// there for what a person says of it, and has no statements.
	ByWord bool `json:"by_word,omitempty"`
}

// CheckRow is one statement of the check after the cutover.
type CheckRow struct {
	Key string `json:"key"`
	// State: checked | done | look | unknown.
	State string `json:"state"`
	// Text: what the statement rests on, in English, with the times
	// ("HCI says the guest tools run since 21:09:40").
	Text string    `json:"text"`
	At   time.Time `json:"at"`
	// TextTH: the same in Thai, of the row that the migration report makes (rowReport): the report has
	// its statements in both languages. The console has the Thai of the other rows itself (i18n.js).
	TextTH string `json:"text_th,omitempty"`
}

// setWhy: Why and, where the row that it is from has it, WhyTH.
func (c *AfterCheck) setWhy(why string) {
	c.Why, c.WhyTH = why, ""
	if r := c.row(rowReport); r != nil && r.Text == why {
		c.WhyTH = r.TextTH
	}
}

// waits: what keeps a machine whose system is up from being checked; "" for nothing.
func (c *AfterCheck) waits() string { return firstOf(c.WaitsDrives, c.Waits, c.WaitsUDP, c.WaitsWeb) }

// row returns the row with that key, or nil.
func (c *AfterCheck) row(key string) *CheckRow {
	if c == nil {
		return nil
	}
	for i := range c.Rows {
		if c.Rows[i].Key == key {
			return &c.Rows[i]
		}
	}
	return nil
}
