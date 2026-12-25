package source

import (
	"strings"
	"testing"

	"hcimig/internal/proto"
)

// Where only allowed programs run, PowerShell refuses [Console]: what these scripts
// answer goes through Say alone, or a shadow copy that was made stays on the source.
func TestShadowScriptsAnswerWhereOnlyAllowedProgramsRun(t *testing.T) {
	for what, s := range map[string]string{"make": shadowMakeScript(`\\?\Volume{0}\`), "room": shadowRoomScript} {
		body, ok := strings.CutPrefix(s, proto.PSSay)
		if !ok || strings.Contains(body, "[Console]") || !strings.Contains(body, "Say (") {
			t.Errorf("%s: %s", what, s)
		}
	}
}
