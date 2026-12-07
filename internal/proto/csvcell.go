package proto

// CSVCell makes a value safe for a CSV that a person opens in a
// spreadsheet: a cell that starts with = + - @ (or a tab or carriage
// return) would be read as a formula, so it gets a leading apostrophe
// (round 10, security review). Names come from the platforms (a VM may be
// called "=HYPERLINK(...)").
func CSVCell(s string) string {
	if s == "" {
		return s
	}
	switch s[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	}
	return s
}

// CSVRow applies CSVCell to every cell.
func CSVRow(rec []string) []string {
	out := make([]string, len(rec))
	for i, s := range rec {
		out[i] = CSVCell(s)
	}
	return out
}
