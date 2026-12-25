package main

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/proto"
)

// Where only allowed programs run, PowerShell refuses [Console] and every call on a
// service itself: the answers go through Say, and there Windows' own commands stop and
// start a service. Both ways wait as long.
func TestScriptsWorkWhereOnlyAllowedProgramsRun(t *testing.T) {
	for what, s := range map[string]string{
		"cards": windowsCardsOff,
		"look":  fmt.Sprintf(svcLookScript, "MSSQL$ERP"),
		"stop":  fmt.Sprintf(svcStopScript, "MSSQL$ERP", 90),
		"start": fmt.Sprintf(svcStartScript, "MSSQL$ERP", 90),
	} {
		body, ok := strings.CutPrefix(s, proto.PSSay)
		if !ok || strings.Contains(body, "[Console]") || strings.Contains(s, "%!") {
			t.Fatalf("%s: %s", what, s)
		}
		low, full, both := strings.Cut(body, "} else {")
		if both != (what == "stop" || what == "start") {
			t.Fatalf("%s: %s", what, s)
		}
		if both && (strings.Contains(low, ".Stop()") || strings.Contains(low, ".Start()") || strings.Contains(low, "WaitForStatus") ||
			!strings.Contains(low, "-lt 90 ") || !strings.Contains(full, "WaitForStatus") || !strings.Contains(full, "-Seconds 90)")) {
			t.Errorf("%s: %s", what, s)
		}
	}
}
