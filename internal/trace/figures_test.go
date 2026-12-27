package trace

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestALittleIsNotSaidToBeNothing(t *testing.T) {
	for _, c := range []struct {
		f        float64
		decimals int
		say      string
		field    float64
	}{
		{0, 0, "0", 0},
		{0, 1, "0.0", 0},
		{0.0000421, 0, "0.000042", 0.000042},
		{0.04, 1, "0.04", 0.04},
		{0.424, 0, "0.42", 0.42},
		{0.5, 0, "0.5", 0.5},
		{0.9999, 0, "1", 1},
		{1, 1, "1.0", 1},
		{3.04, 1, "3.0", 3},
		{38.46, 0, "38", 38},
		{38.46, 1, "38.5", 38.5},
		{104.449, 2, "104.45", 104.45},
		{math.Inf(1), 1, "+Inf", 0},
		{math.NaN(), 1, "NaN", 0},
	} {
		if say, field := Num(c.f, c.decimals), Round(c.f, c.decimals); say != c.say || field != c.field {
			t.Errorf("%v with %d decimals: %q and %v, want %q and %v", c.f, c.decimals, say, field, c.say, c.field)
		}
	}
}

// No line of the program writes a rate with a verb that makes 0 of a small one.
func TestRatesAreWrittenWithNum(t *testing.T) {
	bad, files := regexp.MustCompile(`%[.\d]*f Mi?B(/s| per | a second)`), 0
	for _, dir := range []string{"../../internal", "../../cmd"} {
		err := filepath.Walk(dir, func(p string, _ os.FileInfo, err error) error {
			if err != nil || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			files++
			for i, l := range strings.Split(string(b), "\n") {
				if bad.MatchString(l) {
					t.Errorf("%s:%d: %%s with trace.Num: this says 0 MB/s of a copy that crawls", p, i+1)
				}
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 100 {
		t.Errorf("only %d files were looked at", files)
	}
}
