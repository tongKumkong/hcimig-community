package manager

import (
	"strings"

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

// tpmMeans is what a TPM on the new VM means, said once where it is
// needed, by the route the machine is read on (the lab and the owner's
// decision, 2026-12-11: the agent inside Windows copies BitLocker volumes
// decrypted; read through the platform a BitLocker system volume asks for
// its recovery key at the first start, which is expected).
func tpmMeans(mach *inventory.Machine) string {
	if byWindowsAgent(mach) {
		return "It is a new, empty TPM: keys that the source's TPM holds do not move. The agent inside Windows copies BitLocker volumes decrypted: turn BitLocker on again on the new VM, with this TPM" + tpmOfAPC(mach)
	}
	return "It is a new, empty TPM: keys that the source's TPM holds do not move. A Windows system volume under BitLocker read through the platform arrives encrypted, and Windows asks for the recovery key at its first start, with this TPM or without: have the recovery key at hand. Suspended on the source before the final copy (Suspend-BitLocker -MountPoint C: -RebootCount 0; a data volume without -RebootCount, which Windows refuses for it), it started without a key on a lab run, and Resume-BitLocker on the new VM sealed it to this TPM" + tpmOfAPC(mach)
}

// tpmOfAPC: what else the TPM of a PC holds, as its people notice it on their
// first day ("": this is no PC). Whether it is joined to Entra ID is not looked
// up: the line says for which PC the step is.
func tpmOfAPC(mach *inventory.Machine) string {
	if mach == nil || !strings.Contains(mach.OS, "Windows") || strings.Contains(mach.OS, "Server") {
		return ""
	}
	return ". This is a PC: when it is joined to Entra ID and to no domain, nobody can sign in to Microsoft 365 on the new VM until an administrator has run \"dsregcmd /forcerecovery\" there; Windows Hello PINs are set up again; files under Personal Data Encryption cannot be opened there. See the guide after-migration.md, section 11"
}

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
		return "the new VM gets a TPM 2.0 because this machine's setting asks for it. " + tpmMeans(mach)
	case j.Spec != nil && j.Spec.TPM:
		return "the new VM gets a TPM 2.0 of its own because the source has one" + v12 + ". " + tpmMeans(mach)
	case src:
		if byWindowsAgent(mach) {
			return "the new VM gets no TPM although the source has one: this machine's setting says off. BitLocker, turned on again on the new VM, cannot use a TPM protector there, and Windows 11 needs a TPM" + tpmOfAPC(mach)
		}
		return "the new VM gets no TPM although the source has one: this machine's setting says off. Windows with BitLocker asks for the recovery key at the first start, and Windows 11 needs a TPM" + tpmOfAPC(mach)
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
