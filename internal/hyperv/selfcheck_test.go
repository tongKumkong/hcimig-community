package hyperv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
)

func selfCheckWith(t *testing.T, answer string, err error) (*compat.Report, map[string]compat.Check) {
	t.Helper()
	ops := []string{}
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		ops = append(ops, op)
		if strings.Contains(script, "Checkpoint-VM -VM") || strings.Contains(script, "Remove-VMSnapshot") {
			t.Fatalf("the self-check must not take or remove checkpoints")
		}
		return []byte(answer), err
	})})
	r := c.SelfCheck(context.Background(), "hv01")
	if len(ops) != 1 || ops[0] != "selfcheck" {
		t.Fatalf("ops %v", ops)
	}
	m := map[string]compat.Check{}
	for _, x := range r.Checks {
		m[x.ID] = x
	}
	return r, m
}

// Hyper-V hangs, and its host agent is where it belongs: the advice is not to
// start that one, but what to look at on the host.
func TestSelfCheckOfAHostThatHangs(t *testing.T) {
	old := compat.Timeout
	compat.Timeout = 20 * time.Millisecond
	defer func() { compat.Timeout = old }()
	over := make(chan struct{})
	defer close(over)
	c := New(Config{Runner: RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) { <-over; return nil, ctx.Err() })})
	r := c.SelfCheck(context.Background(), "hv01")
	ck := r.Checks[0]
	if r.Verdict != compat.Blocked || ck.ID != "powershell" || !strings.HasPrefix(ck.Detail, "no answer within") {
		t.Fatalf("%s %+v", r.Verdict, ck)
	}
	if strings.Contains(ck.Fix, "run the hcimig host agent") || !strings.Contains(ck.Fix, "Hyper-V Manager") || !strings.Contains(ck.Fix, "System log") {
		t.Fatalf("the advice: %s", ck.Fix)
	}
	// It answers with an error: the advice is about the host agent and its rights.
	if _, m := selfCheckWith(t, "", errors.New("exit status 1: access denied")); !strings.Contains(m["powershell"].Fix, "run the hcimig host agent") {
		t.Fatalf("the advice: %s", m["powershell"].Fix)
	}
}

func TestSelfCheckReady(t *testing.T) {
	r, c := selfCheckWith(t, `WARNING: noise
{"os":"Microsoft Windows Server 2019 Standard","os_version":"10.0.17763","build":"17763","ps_version":"5.1.17763.316","module":true,"elevated":true,"hv_admin":false,"checkpoint_cmd":true,"vms":3,"space":[{"path":"C:\\","free":107374182400},{"path":"\\\\?\\Volume","error":"not a drive"}]}`, nil)
	if r.Verdict != compat.Ready || r.Tested || r.About != "Hyper-V on Microsoft Windows Server 2019 Standard" {
		t.Fatalf("%s %v %q %+v", r.Verdict, r.Tested, r.About, r.Checks)
	}
	for _, id := range []string{"powershell", "hyperv-module", "elevated", "list-vms", "checkpoint", "checkpoint-space"} {
		if c[id].Status != compat.OK {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if c["version"].Status != compat.Warn || !strings.Contains(c["list-vms"].Detail, "3 VM") || !strings.Contains(c["checkpoint-space"].Detail, "100 GB free") {
		t.Errorf("%+v %+v %+v", c["version"], c["list-vms"], c["checkpoint-space"])
	}
	// A Windows version the route was not run on: said in Windows' own
	// names, and no longer "untested as a whole".
	if d := c["version"].Detail; !strings.Contains(d, "10.0.17763: not tested with this Windows version (tested: Windows Server 2022)") || strings.Contains(d, "as a whole") {
		t.Errorf("version detail %q", d)
	}
}

// Windows Server 2022 is the host version the route was run on (the lab,
// 2026-12-06 to 2026-12-10): no warning there.
func TestSelfCheckTestedWindows(t *testing.T) {
	r, c := selfCheckWith(t, `{"os":"Microsoft Windows Server 2022 Standard","os_version":"10.0.20348","build":"20348","ubr":"2849","ps_version":"5.1.20348.2849","module":true,"elevated":true,"hv_admin":false,"checkpoint_cmd":true,"vms":3,"space":[{"path":"C:\\","free":107374182400}]}`, nil)
	if r.Verdict != compat.Ready || !r.Tested {
		t.Fatalf("%s %v %+v", r.Verdict, r.Tested, r.Checks)
	}
	if v := c["version"]; v.Status != compat.OK || v.Detail != "Microsoft Windows Server 2022 Standard 10.0.20348.2849" { // with the update that is installed
		t.Errorf("%+v", v)
	}
}

func TestSelfCheckNotElevated(t *testing.T) {
	r, c := selfCheckWith(t, `{"os":"Windows Server 2016","ps_version":"5.1","module":true,"elevated":false,"hv_admin":false,"checkpoint_cmd":true,"vms_error":"You do not have the required permission to complete this task.","space":[{"path":"D:\\","free":1073741824}]}`, nil)
	if r.Verdict != compat.Blocked || c["elevated"].Status != compat.Fail || !strings.Contains(c["elevated"].Fix, "Run as administrator") {
		t.Fatalf("%s %+v", r.Verdict, c["elevated"])
	}
	if c["list-vms"].Status != compat.Fail || c["checkpoint"].Status != compat.Fail || c["checkpoint-space"].Status != compat.Warn {
		t.Errorf("%+v %+v %+v", c["list-vms"], c["checkpoint"], c["checkpoint-space"])
	}
}

func TestSelfCheckNoPowerShell(t *testing.T) {
	r, c := selfCheckWith(t, "", errors.New("Hyper-V is read through PowerShell on the Hyper-V host itself"))
	if r.Verdict != compat.Blocked || c["powershell"].Status != compat.Fail || c["hyperv-module"].Status != compat.Skip {
		t.Fatalf("%s %+v", r.Verdict, c)
	}
}

// The replay file of a rehearsal answers the self-check too.
func TestSelfCheckReplay(t *testing.T) {
	p := filepath.Join(t.TempDir(), "replay.json")
	os.WriteFile(p, []byte(`{"selfcheck":{"os":"Windows Server 2022","ps_version":"5.1","module":true,"elevated":true,"checkpoint_cmd":true,"vms":1,"space":[]}}`), 0o600)
	rr, err := ReplayRunner(p)
	if err != nil {
		t.Fatal(err)
	}
	r := New(Config{Runner: rr}).SelfCheck(context.Background(), "hv")
	if r.Verdict != compat.Ready {
		t.Fatalf("%s %+v", r.Verdict, r.Checks)
	}
}
