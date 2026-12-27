package source

import (
	"context"
	"os"
	"os/exec"
	"time"

	"hcimig/internal/inventory"
)

func localByHand(listens []inventory.Listen) []inventory.ByHand {
	return runsByHand("/", listens, systemdShow(), time.Now(), UpFor())
}

// OwnServices: the services of this machine's own programs that run now: auto start
// with the system, hand were started by somebody, in that order. stopped: those that
// hcimig itself stopped for this final copy.
func OwnServices(stopped []string) (auto, hand []string) {
	show := systemdShow()
	if show == nil {
		return nil, nil
	}
	return parted(unitsRun("/", show, UpFor(), stopped), ofCluster("/"))
}

func localNotMounted() []string { return notMounted("/") }

// systemdShow asks this machine's systemd, nil where there is none.
func systemdShow() func(args ...string) string {
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return nil
	}
	return func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		b, _ := exec.CommandContext(ctx, "systemctl", args...).Output()
		return string(b)
	}
}
