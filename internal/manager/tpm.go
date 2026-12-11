package manager

import (
	"hcimig/internal/inventory"
)

// The new VM's TPM. Sangfor HCI and SCP can give a VM a virtual TPM 2.0
// (HCI "Enable TPM 2.0", tpm_enabled). The new VM gets one when the source
// has a TPM; the job's setting tpm (on | off, absent = as the source)
// decides otherwise for one machine. It is set when the new VM is made.

// tpmMode is the job's choice: "source" (the default), "on" or "off".
func tpmMode(j *Job) string {
	switch j.Params["tpm"] {
	case "on", "off":
		return j.Params["tpm"]
	}
	return "source"
}

// tpmFor: whether the new VM of j gets a TPM 2.0, mach being its source.
func tpmFor(j *Job, mach *inventory.Machine) bool {
	switch tpmMode(j) {
	case "on":
		return true
	case "off":
		return false
	}
	return mach != nil && mach.HasTPM()
}

// tpmMeans is what a TPM on the new VM means, said once where it is needed.
const tpmMeans = "It is a new, empty TPM: keys that the source's TPM holds do not move. Windows with BitLocker asks for the recovery key at the first start unless BitLocker is suspended on the source before the final copy (Suspend-BitLocker -RebootCount 0) and resumed on the new VM"

// tpmLine is the pre-check's line about the new VM's TPM (when the job is
// set up), "" when neither the source nor the job has to do with a TPM.
func tpmLine(j *Job, mach *inventory.Machine) string {
	src := mach != nil && mach.HasTPM()
	v12 := ""
	if mach != nil && mach.TPM == "1.2" {
		v12 = " (the source's is a TPM 1.2; HCI and SCP offer 2.0 only)"
	}
	switch {
	case j.Spec != nil && j.Spec.TPM && tpmMode(j) == "on" && !src:
		return "the new VM gets a TPM 2.0 because this machine's setting asks for it. " + tpmMeans
	case j.Spec != nil && j.Spec.TPM:
		return "the new VM gets a TPM 2.0 of its own because the source has one" + v12 + ". " + tpmMeans
	case src:
		return "the new VM gets no TPM although the source has one: this machine's setting says off. Windows with BitLocker asks for the recovery key at the first start, and Windows 11 needs a TPM"
	}
	return ""
}

// tpmMade is the record's line when the new VM is made: short, the
// pre-check line (tpmLine) said what it means.
func tpmMade(j *Job, mach *inventory.Machine) string {
	switch {
	case j.Spec != nil && j.Spec.TPM:
		return "the new VM was made with a TPM 2.0 of its own (a new, empty TPM; Sangfor HCI: Enable TPM 2.0)"
	case mach != nil && mach.HasTPM():
		return "the new VM was made without a TPM, as this machine's setting says, although the source has one"
	}
	return ""
}

// tpmOf: the source's TPM as its reader said it ("" not known).
func tpmOf(mach *inventory.Machine) string {
	if mach == nil {
		return ""
	}
	return mach.TPM
}
