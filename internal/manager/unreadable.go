package manager

// Source ranges a copy could not read (round 10, data-path audit). They go
// over as zeros, and the copy's memo names them: the next copy reads them
// again (everything, when there are too many to name, or the source runs an
// older release). A final pass that meets them refuses the cutover
// (transfer.UnreadableError): nothing is adapted or switched, the source
// keeps running. An operator may choose to go on with zeros there
// (POST /api/jobs/{id}/accept-unreadable?arg=yes, audited); the choice is
// on the job, in cutover-check and in the migration report.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/transfer"
)

// UnreadableNote: what was found, and the operator's choice.
type UnreadableNote struct {
	Bytes      int64      `json:"bytes"` // unreadable in the last copy that met them (0: not known)
	At         time.Time  `json:"at"`
	Final      bool       `json:"final"` // a final pass refused the cutover on them
	Detail     string     `json:"detail"`
	Accepted   bool       `json:"accepted"`
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
}

func unreadableAmount(b int64) string {
	if b <= 0 {
		return "part"
	}
	return transfer.Human(b)
}

// noteUnreadable records what a pass found. m.mu held.
func (m *Manager) noteUnreadable(j *Job, p *Pass, errText string) {
	refused := transfer.IsUnreadable(errors.New(errText))
	bytes := p.ReadErrs * 4096
	if refused && bytes == 0 {
		// Only the sentence came back: it starts with the amount.
		var n float64
		var unit string
		if _, err := fmt.Sscanf(errText, "%g %s", &n, &unit); err == nil {
			switch unit {
			case "MiB":
				bytes = int64(n * (1 << 20))
			case "KiB":
				bytes = int64(n * (1 << 10))
			}
		}
	}
	switch {
	case refused || bytes > 0:
		u := j.Unreadable
		if u == nil {
			u = &UnreadableNote{}
			j.Unreadable = u
		}
		u.At, u.Final = time.Now().UTC(), refused || p.Final
		if bytes > 0 {
			u.Bytes = bytes
		}
		u.Detail = errText
		if !refused {
			again := "the whole source"
			if j.Memo != nil {
				again = "these places"
			}
			u.Detail = fmt.Sprintf("the copy of %s wrote zeros there on the new VM. The next copy reads %s again", clockAt(u.At), again)
		}
	case errText == "" && j.Unreadable != nil && !p.Final:
		// A copy that read all of it again without an error.
		j.Unreadable = nil
	}
}
