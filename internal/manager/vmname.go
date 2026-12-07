package manager

import (
	"strings"
	"time"
	"unicode"
)

// DefaultVMName is the name a new VM gets when nobody typed one:
// mig_<source name>_<date>-<time> (owner, 2026-12-02). The source's name
// keeps its letters (with their vowel and tone marks) and digits in any
// script and the characters . _ - ;
// everything else becomes "-". The date and time make it unique and say
// when the migration was set up; the web console proposes the same name
// with the time of the person's own clock.
func DefaultVMName(source string, now time.Time) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.TrimSpace(source) {
		if unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	name := []rune(strings.Trim(b.String(), "-."))
	if len(name) == 0 {
		name = []rune("vm")
	}
	if len(name) > 40 { // platforms limit VM names; the date must fit
		name = []rune(strings.TrimRight(string(name[:40]), "-."))
	}
	return "mig_" + string(name) + "_" + now.Format("20060102-1504")
}
