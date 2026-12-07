package manager

// Source ranges a copy could not read (round 10, data-path audit). They go
// over as zeros, and a copy that met them leaves no memo (the next copy reads
// everything again). A final pass that meets them refuses the cutover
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
			u.Detail = fmt.Sprintf("%s of the source could not be read in the copy of %s; it went over as zeros. The next copy reads the whole source again; a cutover is refused while this stays, unless you choose to go on",
				unreadableAmount(u.Bytes), u.At.Format(time.RFC3339))
		}
	case errText == "" && j.Unreadable != nil && !p.Final:
		// A copy that read everything again without an error.
		j.Unreadable = nil
	}
}
