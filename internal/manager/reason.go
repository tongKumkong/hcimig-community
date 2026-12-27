package manager

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What went wrong with a machine, in one line for the lists: a cause that is
// a step of hcimig ("failed:copy.disk") says where it stopped, not why. The
// step stays the key that filters and notices go by.

// reasonLen: what a line of the list has room for.
const reasonLen = 160

// reasonOf: the reason of a machine that stopped, from its detail line; ""
// when its cause already says what is wrong. One that waits has a reason of its
// own only for Hyper-V's merge: the cause says "another program".
func reasonOf(cause, detail string) string {
	if cause == "retrying:"+heldWait.step && mergeLine(detail) {
		return mergeSays
	}
	step := strings.TrimPrefix(cause, "failed:")
	if step == cause || heldWhy(step) != "" {
		return ""
	}
	return firstSentence(detail, reasonLen)
}

// firstSentence is the first sentence of s without its full stop, cut at a
// word when it is longer than max characters.
func firstSentence(s string, max int) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	for i := 1; i+2 < len(s); i++ {
		if s[i] != '.' || s[i+1] != ' ' || i > 1 && s[i-2] == '.' { // not after "e.g."
			continue
		}
		if r, _ := utf8.DecodeRuneInString(s[i+2:]); unicode.IsUpper(r) || r == '(' {
			s = s[:i]
			break
		}
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), ".")
	if r := []rune(s); len(r) > max {
		s = string(r[:max])
		if i := strings.LastIndexByte(s, ' '); i > max/2 {
			s = s[:i]
		}
		s += "…"
	}
	return s
}

var reNumbers = regexp.MustCompile(`[0-9]+(?:[.,:][0-9]+)*`)

// sharedReason gathers the reasons of the machines of one cause: say is the
// one they share, leaving out what is each machine's own (its name, numbers).
type sharedReason struct {
	first, form string
	differ      bool // the same reason, with other names or numbers
	mixed       bool
}

func (s *sharedReason) add(why string, names ...string) {
	form := why
	for _, n := range names {
		if len(n) > 2 {
			form = strings.ReplaceAll(form, n, "…")
		}
	}
	form = reNumbers.ReplaceAllString(form, "…")
	switch {
	case s.first == "" && !s.mixed:
		s.first, s.form, s.mixed = why, form, why == ""
	case form != s.form:
		s.mixed = true
	case why != s.first:
		s.differ = true
	}
}

func (s *sharedReason) say() string {
	switch {
	case s.mixed:
		return ""
	case s.differ:
		return s.form
	}
	return s.first
}
