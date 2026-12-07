package proto

import "strings"

// psSingleQuotes: every character PowerShell takes as a single quote in a
// single-quoted string: the ASCII one and the typographic ones (U+2018
// left, U+2019 right, U+201A low-9, U+201B reversed-9).
var psSingleQuotes = strings.NewReplacer(
	"'", "''",
	"‘", "‘‘",
	"’", "’’",
	"‚", "‚‚",
	"‛", "‛‛",
)

// PSQuote makes s one PowerShell single-quoted literal: each quote
// character doubled, so that no name (a VM, a path) can end the string
// early and run what follows (round 10, security review).
func PSQuote(s string) string { return "'" + psSingleQuotes.Replace(s) + "'" }
