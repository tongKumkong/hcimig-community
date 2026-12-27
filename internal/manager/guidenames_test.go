package manager

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The guides send people to a setting by its name: each one they name under Settings is on the
// page by that name, in the guide's language or in English.
func TestGuidesNameTheSettingsOfTheConsole(t *testing.T) {
	js, err := os.ReadFile("web/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	plain := func(s string) string {
		return strings.ToLower(strings.TrimSuffix(strings.Join(strings.Fields(s), " "), "."))
	}
	has := map[string]bool{}
	for _, m := range regexp.MustCompile(`'((?:[^'\\\n]|\\.)*)'`).FindAllStringSubmatch(string(js), -1) {
		has[plain(strings.ReplaceAll(m[1], `\'`, "'"))] = true
	}
	path, row := regexp.MustCompile(`\*Settings → ([^*]+)\*`), regexp.MustCompile(`(?m)^\| Settings: ([^|]+?) \|`)
	names := 0
	for _, f := range []string{"operations", "after-migration", "changes", "reference", "security", "hardware"} {
		for _, lang := range []string{".md", ".th.md"} {
			b, err := os.ReadFile("../../docs/" + f + lang)
			if os.IsNotExist(err) && lang == ".th.md" {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range path.FindAllStringSubmatch(string(b), -1) {
				for _, p := range strings.Split(m[1], "→") {
					if names++; !has[plain(p)] {
						t.Errorf("docs/%s%s: Settings has no %q", f, lang, plain(p))
					}
				}
			}
			for _, m := range row.FindAllStringSubmatch(string(b), -1) {
				short, _, _ := strings.Cut(m[1], " (") // what follows is about one machine
				if names++; !has[plain(m[1])] && !has[plain(short)] {
					t.Errorf("docs/%s%s: Settings has no %q", f, lang, m[1])
				}
			}
		}
	}
	if names < 30 {
		t.Errorf("only %d names were found in the guides", names)
	}
}

// Who reads the Thai guide misses no row of a table: what hcimig changes on a platform, what a
// check looks at. A row that is in the English guide only was not noticed by anybody.
func TestGuidesHaveTheSameRowsInBothLanguages(t *testing.T) {
	section := regexp.MustCompile(`^#+ +(\d+(?:\.\d+)*[a-z]?)\b`)
	rows := func(file string) map[string]int {
		b, err := os.ReadFile("../../docs/" + file)
		if err != nil {
			t.Fatal(err)
		}
		n, at, code := map[string]int{}, "the head", false
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "```") {
				code = !code
			} else if m := section.FindStringSubmatch(l); m != nil && !code {
				at = m[1]
			} else if strings.HasPrefix(l, "|") && !code {
				n[at]++
			}
		}
		return n
	}
	for _, f := range []string{"operations", "after-migration", "changes"} {
		en, th := rows(f+".md"), rows(f+".th.md")
		if len(en) < 5 {
			t.Errorf("%s: only %d sections have a table", f, len(en))
		}
		for at, n := range en {
			if th[at] != n {
				t.Errorf("docs/%s, section %s: %d rows in English, %d in Thai", f, at, n, th[at])
			}
		}
		for at, n := range th {
			if en[at] == 0 {
				t.Errorf("docs/%s, section %s: %d rows in Thai only", f, at, n)
			}
		}
	}
}
