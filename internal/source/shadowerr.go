package source

import (
	"errors"
	"fmt"
	"strings"
)

// What Windows' shadow copy service answers when it refuses, and which of the
// answers pass by themselves.

// Answers that decide what is done next (vss.h, vsserror.h).
const (
	vssProviderNotRegistered = 0x80042304
	vssProviderVeto          = 0x80042306
	vssNotByThisProvider     = 0x8004230E
	vssProviderError         = 0x8004230F
	vssFlushTimeout          = 0x80042313
	vssHoldTimeout           = 0x80042314
	vssAnotherInProgress     = 0x80042316
	vssNoRoom                = 0x8004231F
)

var vssErrors = map[uint32]string{
	0x80070005: "access denied (hcimig must run as an administrator or as the system)",
	0x80070057: "an argument was not accepted",
	0x8007000E: "out of memory",
	0x80040154: "the shadow copy service's interface is not registered on this Windows",
	0x80042301: "the shadow copy service was not in the state for this step",
	0x80042302: "the shadow copy service reported an unexpected error (see the Application event log, sources VSS and VolSnap)",
	0x80042304: "the shadow copy provider is not registered",
	0x80042306: "the shadow copy provider refused (see the Application event log, sources VSS and VolSnap)",
	0x80042308: "the object was not found",
	0x8004230C: "shadow copies are not supported for this volume",
	0x8004230D: "the volume is already in the set",
	0x8004230E: "no shadow copy provider supports this volume",
	0x8004230F: "the shadow copy provider reported an unexpected error (see the Application event log)",
	0x80042312: "the set holds as many volumes as Windows takes into one (64)",
	0x80042313: "the volumes could not be flushed in time (the machine's disks are too busy)",
	0x80042314: "the writes could not be held in time (the machine's disks are too busy)",
	0x80042315: "a writer reported an unexpected error",
	0x80042316: "another shadow copy is being made right now",
	0x80042317: "the volume already has as many shadow copies as Windows keeps",
	0x80042318: "the writers' infrastructure does not work (the services COM+ Event System and Volume Shadow Copy must be able to run)",
	0x80042319: "a writer did not answer",
	0x8004231F: "not enough free space on a volume for its shadow copy storage",
	0x80042320: "no shadow copies could be imported",
	0x80042325: "a shadow copy could not be reverted",
	0x80042327: "Windows must be restarted before a shadow copy can be made",
	0x800423F0: "the shadow copy set holds only a part of what the writer needs",
	0x800423F1: "the writer ran out of memory or another resource",
	0x800423F2: "the writer did not finish between freeze and thaw in time",
	0x800423F3: "the writer failed for now and may do better at another try",
	0x800423F4: "the writer failed for good (see the Application event log)",
}

// shadowErr is a refusal with Windows' own number for it: what is done next
// goes by the number, never by the words.
type shadowErr struct {
	code uint32
	text string
}

func (e *shadowErr) Error() string { return e.text }

// hrError: what was asked of the shadow copy service, and its answer.
func hrError(what string, hr uint32) error {
	if w := vssErrors[hr]; w != "" {
		return &shadowErr{hr, fmt.Sprintf("%s: %s (0x%08X)", what, w, hr)}
	}
	return &shadowErr{hr, fmt.Sprintf("%s: Windows answered 0x%08X", what, hr)}
}

// wmiCodes: what Win32_ShadowCopy.Create returns, as the service's own
// numbers.
var wmiCodes = map[string]uint32{
	"1": 0x80070005, "2": 0x80070057, "4": 0x8004230C, "6": vssNoRoom, "8": 0x80042317,
	"9": vssAnotherInProgress, "10": vssProviderVeto, "11": vssProviderNotRegistered, "12": vssProviderError,
}

// wmiError: Win32_ShadowCopy.Create did not make a shadow copy.
func wmiError(code string) error {
	if hr := wmiCodes[code]; hr != 0 {
		return hrError("Win32_ShadowCopy.Create returned "+code, hr)
	}
	return fmt.Errorf("Win32_ShadowCopy.Create returned %s (is the Volume Shadow Copy service enabled, and is there free space on the volume?)", code)
}

// shadowCode: the number in a refusal, 0 for any other error.
func shadowCode(err error) uint32 {
	var e *shadowErr
	if errors.As(err, &e) {
		return e.code
	}
	return 0
}

// shadowBusy: another program is making its shadow copy. Windows makes one at
// a time and refuses the second caller.
func shadowBusy(err error) bool { return shadowCode(err) == vssAnotherInProgress }

// shadowSlow: the machine was too busy to make this one. Microsoft's advice
// for these is to try again some minutes later, up to three times.
func shadowSlow(err error) bool {
	switch shadowCode(err) {
	case vssFlushTimeout, vssHoldTimeout, vssProviderVeto, vssProviderError:
		return true
	}
	return false
}

// msProvider is Microsoft's Software Shadow Copy provider, which every Windows
// has.
const msProvider = "{B5946137-7B9F-4925-AF80-51ABD60B20D5}"

// notThisProvider: the provider that was named does not do it; another one may.
func notThisProvider(err error) bool {
	c := shadowCode(err)
	return c == vssProviderNotRegistered || c == vssNotByThisProvider
}

// isMSProvider: id is Microsoft's, or not known.
func isMSProvider(id string) bool { return id == "" || strings.EqualFold(id, msProvider) }
