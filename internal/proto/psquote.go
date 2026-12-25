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

// PSSay stands before a script that answers line by line: Say is one line of the
// answer, Low whether PowerShell runs in its Constrained Language Mode, as it does
// where only allowed programs run (App Control).
//
// The line goes through [Console]::Out: PowerShell 2.0 (Windows 7, Server 2008 R2)
// cuts a line of its own output at 80 columns when nobody is at the console. That
// mode refuses the call, so there the line is the script's own output. The lab, 2026-12-25, Windows
// 11: a shadow copy was made, the line with its id was refused, and the copy stayed
// on the source, one more with every pass.
const PSSay = `function Low { 'ConstrainedLanguage' -eq $ExecutionContext.SessionState.LanguageMode }
function Say($x){ if(Low){ $x } else { [Console]::Out.WriteLine($x) } }
`
