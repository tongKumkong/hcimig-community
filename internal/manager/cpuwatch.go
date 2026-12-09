package manager

import (
	"fmt"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// CPU-bound copies. The sending side reports how its time went (read the
// source, wait for the new VM, hash and compress, send). When hashing and
// compressing, the sending machine's CPU, has taken most of it for a while,
// more CPUs there would make the copy faster: the job says so, naming which
// machine that is (this manager, a collector, a Hyper-V host or the source
// machine itself), and the log gets one line per pass.

// CPUBound: a running copy held back by the sending machine's CPU.
type CPUBound struct {
	// Who: manager | collector | hyperv-host | source; Name: the
	// collector's or host's name.
	Who  string `json:"who"`
	Name string `json:"name,omitempty"`
	// Pct: the share of the sender's time spent hashing and compressing.
	Pct   int       `json:"pct"`
	Since time.Time `json:"since"`
	Pass  int       `json:"pass"`
}

const (
	// cpuBoundAfter: how long hashing and compressing must have led before
	// the copy is said to be CPU-bound (a short pass is not worth it).
	cpuBoundAfter = 3 * time.Minute
	// cpuBoundPct: the share of the sender's time it must take.
	cpuBoundPct = 50
)

// cpuWatch updates j.CPUBound from a progress report of node n. m.mu held.
func (m *Manager) cpuWatch(j *Job, n *Node, p *transfer.Progress) {
	total := p.ReadMS + p.WaitMS + p.PackMS + p.SendMS
	bound := total >= cpuBoundAfter.Milliseconds() && p.Limit() == "pack" && p.PackMS*100 >= total*cpuBoundPct
	if !bound {
		// The counters are the pass's own: a new pass, or another stage
		// taking the lead, ends it.
		j.CPUBound = nil
		return
	}
	pct := int(p.PackMS * 100 / total)
	if j.CPUBound != nil && j.CPUBound.Pass == j.PassNo {
		j.CPUBound.Pct = pct
		return
	}
	who, name := "manager", ""
	switch {
	case n.Kind == "hyperv-host":
		who, name = "hyperv-host", n.Name
	case n.Via != "":
		who, name = "collector", n.Via
	case n.Machine != nil:
		switch n.Machine.Platform {
		case "vmware", "nutanix", "scp", "hyperv":
			who = "manager"
		default:
			who = "source"
		}
	}
	j.CPUBound = &CPUBound{Who: who, Name: name, Pct: pct, Since: time.Now(), Pass: j.PassNo}
	what := map[string]string{
		"manager":     "this manager's CPU: give the manager VM more vCPUs",
		"collector":   fmt.Sprintf("the CPU of collector %s: give its VM more vCPUs on its platform (an update keeps them)", name),
		"hyperv-host": fmt.Sprintf("the CPU of Hyper-V host %s, which hashes and compresses next to its other VMs", name),
		"source":      "the source machine's own CPU, which hashes and compresses while it keeps working",
	}[who]
	msg := fmt.Sprintf("this copy is held back by %s (hashing and compressing take %d%% of the sending side's time)", what, pct)
	j.addLog(msg)
	m.jt(j).Event(trace.Warn, "transfer.cpu", msg, trace.F{"who": who, "name": name, "pct": pct, "pass": j.PassNo})
}
