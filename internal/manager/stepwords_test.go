package manager

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// A step a machine stopped at is named in words outside the console too, and
// by the console's own name for it.
func TestStepNamesAreTheConsoles(t *testing.T) {
	b, err := os.ReadFile("web/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for step, want := range stepNames {
		// The last text of a key counts, and the English come before the Thai.
		var got string
		for _, m := range regexp.MustCompile(`'stepname\.`+regexp.QuoteMeta(step)+`': (?:'((?:[^'\\]|\\.)*)'|"([^"]*)")`).FindAllStringSubmatch(js, -1) {
			if s := strings.ReplaceAll(m[1]+m[2], `\'`, "'"); !regexp.MustCompile(`[\x{0e00}-\x{0e7f}]`).MatchString(s) {
				got = s
			}
		}
		if got != want {
			t.Errorf("%s: %q here, %q in the console", step, want, got)
		}
	}
	for key, want := range map[string]string{
		"failed:finalize.initramfs": `Stopped at the step "Rebuild initramfs (boot drivers)"`,
		"retrying:source.snapshot":  `Stopped at the step "Take a snapshot or checkpoint"; tried again by itself`,
		"failed:something.new":      `Stopped at the step "something.new"`,
		"failed:pass.done":          "The copy stopped",
	} {
		if got := causeText(key); got != want {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
}

// "Checked" is said to be a person's choice where the record is proven, and
// missed blocks are "repaired" only once a copy has ended well.
func TestRecordWordsAreTrue(t *testing.T) {
	if s := checkedWords(recordTrust{Mode: RecordChecked, Proven: true}); !strings.HasPrefix(s, "It is checked, as chosen: ") {
		t.Errorf("proven, and set to Checked: %s", s)
	}
	if s := checkedWords(recordTrust{Mode: RecordChecked}); !strings.HasPrefix(s, "Not yet proven on real systems, so it is checked: ") {
		t.Errorf("not proven: %s", s)
	}
	if a, b := missRepaired(true), missRepaired(false); a != "repaired" || !strings.HasPrefix(b, "not repaired yet") {
		t.Errorf("%q, %q", a, b)
	}
}
