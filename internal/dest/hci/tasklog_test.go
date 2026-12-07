package hci

import (
	"strings"
	"testing"
)

func TestTaskNamesAndHints(t *testing.T) {
	a, id := upidParts("UPID:host-1:00000000:0:6B10D3A3:新建虚拟机:3309900438226:admin@vtp:")
	if a != "新建虚拟机" || id != "3309900438226" || taskName(a) != `"create VM"` {
		t.Fatalf("parts %q %q, name %s", a, id, taskName(a))
	}
	if n := taskName("某任务"); !strings.Contains(n, "某任务") || !strings.Contains(n, "HCI's name") {
		t.Fatalf("unknown action: %s", n)
	}
	for msg, want := range map[string]string{
		"The guest memory size (MB) must be an integral multiple of 512.": "multiple of 512 MB",
		"Insufficient storage space on datastore":                         "free storage",
		"permission denied: insufficient privileges":                      "administrator role",
		"HCI task still running after 10m0s: 40%":                         "task list",
		"something new": "",
	} {
		if h := platformHint(msg); want == "" && h != "" || want != "" && !strings.Contains(h, want) {
			t.Errorf("hint for %q: %q", msg, h)
		}
	}
}
