package manager

// Limits and guarantees that somebody set for a machine on its old platform
// (inventory.Limit). hcimig does not carry them over, and says which there were: in the
// record when the new VM is made, beside the machine's facts, in the hand-off record and in
// the report's Excel file, where a provider finds those of all machines in one column.

import (
	"fmt"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// limitWords: l in the words w ("CPU at most 2,000 MHz · Hard disk 1 at most 500 IOPS").
func limitWords(l []inventory.Limit, w map[string]string) string {
	var out []string
	for _, x := range l {
		of := orText(x.Name, w["lim."+x.Of])
		if x.Max > 0 {
			out = append(out, fmt.Sprintf(w["lim.max"], of, thousands(x.Max), x.Unit))
		}
		if x.Min > 0 {
			out = append(out, fmt.Sprintf(w["lim.min"], of, thousands(x.Min), x.Unit))
		}
		if x.Shares != "" {
			out = append(out, fmt.Sprintf(w["lim.shares"], of, orText(w["lim."+x.Shares], x.Shares)))
		}
	}
	return strings.Join(out, " · ")
}

// thousands: n with its digits in groups of three ("16,000").
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0 && s[i-1] != '-'; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
