package hyperv

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The look the manager asks before a held cutover goes on (manager/
// srclook.go): state, since when it runs, the adapters on a switch. It
// changes nothing.
func TestLookAt(t *testing.T) {
	out := `{"state":"Running","uptime_s":199,"cards_on":"Network Adapter (00155D016286) on virtual switch \"LAN\""}`
	var script string
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, s string) ([]byte, error) {
		script = s
		return []byte(out), nil
	})})
	l, err := c.LookAt(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	if l.State != "Running" || l.Since == nil || time.Since(*l.Since) < 198*time.Second || time.Since(*l.Since) > 210*time.Second || len(l.CardsOn) != 1 {
		t.Fatalf("running: %+v", l)
	}
	for _, bad := range []string{"Stop-VM", "Start-VM", "Set-VM", "Connect-", "Disconnect-", "Remove-"} {
		if strings.Contains(script, bad) {
			t.Fatalf("the look changes something (%s):\n%s", bad, script)
		}
	}
	if strings.Count(script, "{") != strings.Count(script, "}") || strings.Count(script, "(") != strings.Count(script, ")") {
		t.Fatalf("unbalanced script:\n%s", script)
	}
	out = `{"state":"Off","uptime_s":0,"cards_on":null}`
	if l, err = c.LookAt(context.Background(), vmID); err != nil || l.Since != nil || len(l.CardsOn) != 0 || l.State != "Off" {
		t.Fatalf("off: %+v %v", l, err)
	}
	if _, err := c.LookAt(context.Background(), "x'; Stop-VM *"); err == nil {
		t.Fatal("non-id accepted")
	}
}
