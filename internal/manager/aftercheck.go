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

	// The rows this record holds (AfterCheck.Rows[].Key), in this order.
	rowStarted = "started" // the new VM was started (the platform took the order)
	rowUp      = "up"      // the system came up (guest tools, the first-start report)
	rowAnswers = "answers" // the machine answers on its main address
	rowCards   = "cards"   // every network card has its fixed IP settings
	rowDisks   = "disks"   // the data disks are online in the system
	// Only where it applies: what the cutover itself left for a person
	// (round 140): the new VM was started although the source's address
	// answered (rowAddr), the hook after the cutover could not be told
	// (rowHook). Both make the machine "look".
	rowHook = "hook.after-cutover"
)

// AfterCheck is Job.Check: the check after the cutover. Absent for a
// machine that is not cut over, and for one cut over by an older build.
type AfterCheck struct {
	// State: checked | pending | look (the worst of the rows).
	State string `json:"state"`
	// Since: when the new VM was started. At: when State last changed.
	Since time.Time `json:"since"`
	At    time.Time `json:"at"`
	// Why: one sentence for a person when State is look or pending (what
	// was found, or what has not been heard and where to look).
	Why string `json:"why,omitempty"`
	// Rows: one per statement. Left out of answers that list many
	// machines; on the machine's own answer (GET /api/jobs/<id>).
	Rows []CheckRow `json:"rows,omitempty"`
	// Told: what a person was told about this check ("pending" or "look"),
	// so that each is told once, also across a restart of the manager.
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
	// UpAt: when the sign came that a checked machine works again (upAt).
	UpAt *time.Time `json:"up_at,omitempty"`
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
}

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
