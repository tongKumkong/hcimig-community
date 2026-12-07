package proto

import "testing"

func TestPSQuoteDoublesEveryKindOfSingleQuote(t *testing.T) {
	for in, want := range map[string]string{
		"plain":           "'plain'",
		"it's":            "'it''s'",
		"x’; Remove-Item": "'x’’; Remove-Item'",
		"‘a‚b‛c":          "'‘‘a‚‚b‛‛c'",
	} {
		if got := PSQuote(in); got != want {
			t.Errorf("PSQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCSVCellEscapesFormulas(t *testing.T) {
	for in, want := range map[string]string{"=1+1": "'=1+1", "+a": "'+a", "-2": "'-2", "@x": "'@x", "\tx": "'\tx", "\rx": "'\rx", "ok": "ok", "": ""} {
		if got := CSVCell(in); got != want {
			t.Errorf("CSVCell(%q) = %q, want %q", in, got, want)
		}
	}
}
