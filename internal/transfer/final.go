package transfer

import (
	"errors"
	"strings"
)

// Refusals that no further attempt can change.
//
// A copy that was refused because of what the source or the new VM is (the
// source's disks are not those the earlier copies read, a disk does not fit
// the new VM's, the two sides speak different versions) gives the same
// answer every time it is tried again, until a person changes something.
// The reader used to try such a copy again as if the connection had
// dropped: twenty attempts over a quarter of an hour, each one checking the
// snapshot it already held (so none could succeed even after the source was
// put right), the snapshot kept on the VM all that time, and then the
// manager scheduled "connection lost — trying again (1 of 5)" on top (the
// lab, 2026-12-10).
//
// Such a refusal is final: the pass ends at once, the snapshot goes, and the
// manager does not try it again by itself. The job waits with the reason;
// the next scheduled copy, or a person's "copy now", tries again and goes
// through once the cause is removed.
//
// The errors cross a few layers (the reader's report, the manager's record)
// as text only, so a refusal is known by its words: FinalError marks one
// made here, finalTexts recognises those that come back as text.

// FinalError marks an error no further attempt of the same pass can change.
type FinalError struct{ Err error }

func (e *FinalError) Error() string { return e.Err.Error() }
func (e *FinalError) Unwrap() error { return e.Err }

// Final marks err as final (nil stays nil).
func Final(err error) error {
	if err == nil {
		return nil
	}
	return &FinalError{Err: err}
}

// finalTexts: the words of the refusals that are final when they come back
// as text (from the new VM, or through the manager's record).
var finalTexts = []string{
	DiskSetChanged,                       // diskset.go
	"disks but the destination only has", // receiver: more source disks than the new VM has
	"no destination disk is large enough",
	OtherSectors,          // receiver: a disk whose sectors have another size
	"bytes, destination ", // receiver: "source disk 0 is N bytes, destination sdb is only M"
	"speaks protocol",     // the two sides are of different versions
	"unsupported block size",
	unreadableText + " (", // a final copy that found unreadable places (UnreadableError)
	mixedText,             // a final copy that did not come to one moment (MixedError)
	notOrderedText,        // the copy is over for the new VM or the manager (passover.go)
}

// IsFinal reports whether err is a refusal that trying the same pass again
// cannot change (FinalError, or its words).
func IsFinal(err error) bool {
	if err == nil {
		return false
	}
	var fe *FinalError
	if errors.As(err, &fe) {
		return true
	}
	return IsFinalText(err.Error())
}

// IsFinalText is IsFinal for an error that is only text.
func IsFinalText(s string) bool {
	if s == "" {
		return false
	}
	for _, t := range finalTexts {
		if strings.Contains(s, t) {
			return true
		}
	}
	return false
}

// HeldText is in the error of a copy that did not begin (or was given up at
// once) because another program is at work on the source: a backup's snapshot
// is on the VM, another program is making a shadow copy. Nothing is wrong and
// nothing was read; it passes, so the manager tries such a copy again by
// itself (manager/held.go), and a final copy waits for it before anything is
// done to the source.
const HeldText = "another program is at work on this machine"

// MergeText is in such an error when what is at work is Hyper-V itself, which
// merges the files of a removed checkpoint: the manager calls that wait by its
// name (manager/held.go).
const MergeText = "Hyper-V is merging the files of a removed checkpoint"

// IsHeld reports whether s is (or carries) such an error.
func IsHeld(s string) bool { return strings.Contains(s, HeldText) }

// MovedText is in the error of a copy whose VM is not on the Hyper-V host any
// more through which it is read: its cluster, or a person, moved it to another
// one. The manager finds it in the lists of its other hosts and goes on there
// (manager/vmmoved.go).
const MovedText = "is not on this host any more"

// IsMoved reports whether s is (or carries) such an error.
func IsMoved(s string) bool { return strings.Contains(s, MovedText) }

// PausedLostText starts the error of a final copy whose connection to the
// new VM was refused or lost while the source's writes were paused, and did
// not come back within the short window the reader gives it (the agent's
// pausewin.go): the writes were let go on and the copy ended. Not final:
// a new final copy (with a new pause) can go through.
const PausedLostText = "the connection to the new VM was lost while this machine's writes were paused for the final copy"

// IsPausedLost reports whether s is (or carries) such an error.
func IsPausedLost(s string) bool { return strings.Contains(s, PausedLostText) }
