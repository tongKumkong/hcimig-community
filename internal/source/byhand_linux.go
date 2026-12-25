package source

import (
	"context"
	"os"
	"os/exec"
	"time"

	"hcimig/internal/inventory"
)

func localByHand(listens []inventory.Listen) []inventory.ByHand {
	return runsByHand("/", listens, systemdShow(), time.Now())
}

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
