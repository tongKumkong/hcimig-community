package manager

// Whether the Windows of a new VM is still activated.
//
// To its licence the new VM is another machine. Windows runs on without activation and
// says so to whoever signs in, which on a server can take months; of an activation server
// (KMS) nobody hears before the PCs that it activated ask in vain. So the program that
// brings the new system's first reports says how Windows' own licence service has it
// (cmd/hcimig-report, internal/activation). There is a row only where somebody has
// something to do, and it goes by itself. Windows gives the reason as well: where that is
// not the other hardware, it was not activated on the old machine either, and nothing is
// said. hcimig activates nothing, and reads no key.

import (
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// rowActivation: the Windows of the new VM is activated. Only where it was not.
const rowActivation = "activation"

const (
	// licenceSlow: for so long after the start an answer of Windows' licence service is
	// waited for.
	licenceSlow = 10 * time.Minute
	// kmsTries: a Windows that gets its activation from a server of the site, or from its
	// domain, asks for it every two hours. Nobody has to do anything before that.
	kmsTries = 3 * time.Hour
	// licenceSure: one that hangs on the hardware is asked for so long, although it says
	// that it is activated: Windows may look at the hardware later than at its first word.
	licenceSure = time.Hour
	// activationAgain: how often it says the same again. What changes it says at once.
	activationAgain = 30 * time.Minute
)

// WindowsActivation is Job.Activation: what the Windows of the new VM said last.
type WindowsActivation struct {
	inventory.Activation
	SaidAt time.Time `json:"said_at"`
}

// activationSaid takes its word, and returns when it is to say it again; 0: it need not.
// m.mu held.
func (m *Manager) activationSaid(j *Job, in *inventory.Activation, now time.Time) time.Duration {
	a, age := inventory.CleanActivation(in), now.Sub(j.newFrom())
	switch {
	case a == nil: // no Windows, or one that does not say it
		return 0
	case a.State == inventory.ActivationAsked:
		if age < licenceSlow {
			return openAgain
		}
		return 0
	}
	j.Activation = &WindowsActivation{Activation: *a, SaidAt: now.UTC()}
	again, text, server := activationAgain, "", a.Key == inventory.KeyKMSHost || activatesOthers(j)
	switch {
	case a.Key == inventory.KeyFromHost: // also while it still says that it is activated
		text = "its Windows has a product key that is good only on a Hyper-V host (AVMA), and does not stay activated here. Put in a key of its own on the new VM (slmgr /ipk)"
	case a.State == inventory.Activated:
		if a.Key == inventory.KeyKMSClient || age >= licenceSure {
			again = 0
		}
	case server:
		text = "its Windows is not activated, so it activates no other PC. Run \"slmgr /ato\" on the new VM"
	case !a.OtherHardware():
		if j.Check.row(rowActivation) == nil {
			again = 0
		}
	case a.Key == inventory.KeyKMSClient:
		if age >= kmsTries {
			text = "its Windows is not activated (" + a.Why + "). It asks the activation server of the site (KMS) or its domain by itself, and has had no answer since the new VM started. Run \"slmgr /ato\" on the new VM: its answer says what is in the way"
		}
	case strings.HasPrefix(a.Key, "OEM"):
		text = "its Windows is no longer activated (" + a.Why + "): its licence came with the old machine (OEM) and stays with that. Put in the key of another licence on the new VM (slmgr /ipk)"
	default:
		text = "its Windows is no longer activated (" + a.Why + "): to its licence the new VM is another machine. Run \"slmgr /ato\" on the new VM"
	}
	f := trace.F{"state": a.State, "why": a.Why, "key_kind": a.Key}
	if text == "" && a.State != inventory.Activated && wantsKey(j) && !strings.HasPrefix(a.Key, "OEM") {
		text = "its Windows has another product key now, and is not activated with it yet (" + a.Why + "). Run \"slmgr /ato\" on the new VM: its answer says what is in the way"
	}
	if text != "" {
		m.wayRow(j, rowActivation, rowLook, text, false, f)
	} else if a.State == inventory.Activated && j.Check.row(rowActivation) != nil {
		m.wayRow(j, rowActivation, rowChecked, "its Windows is activated", false, f)
	}
	return again
}

// wantsKey: what the page of j says asks a person to put another key into its Windows.
func wantsKey(j *Job) bool {
	r := j.Check.row(rowActivation)
	return r != nil && r.State == rowLook && strings.Contains(r.Text, "slmgr /ipk")
}

// activatesOthers: is the machine of j an activation server (KMS)?
func activatesOthers(j *Job) bool {
	for _, r := range rolesOf(j) {
		if r.Kind == inventory.RoleLicence && boundOf(r, nil).To == boundSelf {
			return true
		}
	}
	return false
}
