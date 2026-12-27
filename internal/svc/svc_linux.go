package svc

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Look says how these units are; a unit of which systemd says nothing is not in it.
func Look(names []string) map[string]State {
	args := []string{"show"}
	for _, p := range []string{"Id", "LoadState", "UnitFileState", "SourcePath", "WantedBy", "RequiredBy", "ActiveState", "SubState", "ActiveEnterTimestampMonotonic",
		"Job", "ConditionTimestampMonotonic", "Result", "ExecMainStatus"} {
		args = append(args, "-p", p)
	}
	said, _ := systemctl(append(args, names...)...)
	return unitStates(said, upFor())
}

// Start asks systemd to start this unit, and does not wait until it is up.
func Start(name string) error {
	said, err := systemctl("start", "--no-block", name)
	if err != nil && said != "" {
		return errors.New(said)
	}
	return err
}

func systemctl(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// upFor: how long this system has been running.
func upFor() time.Duration {
	b, _ := os.ReadFile("/proc/uptime")
	first, _, _ := strings.Cut(string(b), " ")
	s, _ := strconv.ParseFloat(first, 64)
	return time.Duration(s * float64(time.Second))
}

// unitStates reads what "systemctl show" says of several units.
func unitStates(said string, up time.Duration) map[string]State {
	out := map[string]State{}
	for _, b := range strings.Split(said, "\n\n") {
		p := map[string]string{}
		for _, l := range strings.Split(b, "\n") {
			if k, v, ok := strings.Cut(l, "="); ok {
				p[k] = strings.TrimSpace(v)
			}
		}
		if p["Id"] != "" && p["ActiveState"] != "" {
			out[p["Id"]] = unitState(p, up)
		}
	}
	return out
}

func unitState(p map[string]string, up time.Duration) (s State) {
	by := " " + p["WantedBy"] + " " + p["RequiredBy"] + " "
	atStart := strings.Contains(by, " multi-user.target ") || strings.Contains(by, " graphical.target ") || strings.Contains(by, " default.target ")
	s.Auto = strings.HasPrefix(p["UnitFileState"], "enabled") || p["SourcePath"] != "" && strings.Contains(by, ".target ") // (an init script)
	s.Gone = p["LoadState"] == "not-found" || strings.HasPrefix(p["LoadState"], "masked")
	never := func(k string) bool { return p[k] == "" || p[k] == "0" }
	failed := ""
	switch r := p["Result"]; r {
	case "", "success":
	case "exit-code", "signal", "core-dump":
		failed = r + " " + p["ExecMainStatus"]
	default:
		failed = r
	}
	switch p["ActiveState"] {
	case "active", "reloading":
		at, _ := strconv.ParseInt(p["ActiveEnterTimestampMonotonic"], 10, 64)
		s.Up = true
		s.New = p["SubState"] != "exited" && up-time.Duration(at)*time.Microsecond < steady
		return s
	case "activating":
		s.Waits, s.Error = true, failed // (what it failed with the last time, when it is started again)
		return s
	}
	switch {
	case !never("Job"):
		s.Waits = true
	case failed != "":
		s.Error = failed
	case atStart && never("ConditionTimestampMonotonic"):
		s.Error = "dependency" // its turn came, and something that it needs was not there
	}
	// (Where a condition of its own is not met, the unit itself says that it is not for a
	// machine like this one.)
	return s
}
