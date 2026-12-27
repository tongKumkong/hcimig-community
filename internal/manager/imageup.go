package manager

import (
	"fmt"
	"time"
)

// The first new VM on a destination waits until hcimig's boot image is there: a minute or
// two, and longer on a slow line. The machine stood on "new" all that time without a word
// (the lab, 2026-12-26: two and a half minutes on SCP).

// ImageUp: the boot image is being uploaded to the platform, and the machine's new VM is
// made after that.
type ImageUp struct {
	Since time.Time `json:"since"`
	// Percent: how much of it is sent. 0 also while another machine's new VM has it sent;
	// 100: the platform is making it ready.
	Percent int `json:"percent,omitempty"`
}

// imageUp takes what the destination's driver says of the upload (dest.VMSpec.ImageUp):
// percent, or -1 when the image is there. Called during a platform call, without m.mu.
func (m *Manager) imageUp(j *Job, percent int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case percent < 0:
		j.imageThere()
		m.save()
	case j.ImageUp == nil:
		j.ImageUp = &ImageUp{Since: time.Now().UTC(), Percent: percent}
		j.Detail = fmt.Sprintf("hcimig's boot image is being uploaded to %s first; the new VM is made after that, and the next ones there do not wait for it", j.Destination)
		m.save()
	default:
		j.ImageUp.Percent = percent // no save: of use only while it runs
	}
}

// imageThere: nothing waits for the upload any more.
func (j *Job) imageThere() {
	if j.ImageUp != nil {
		j.ImageUp, j.Detail = nil, ""
	}
}
