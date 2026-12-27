package source

import (
	"context"
	"os/exec"
	"time"

	"hcimig/internal/inventory"
)

func localNetByHand(nics []inventory.NIC) []inventory.ByHand {
	ip := func(args ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "ip", args...).Output()
		if err != nil {
			return ""
		}
		return string(b)
	}
	return netByHand("/", ip("-o", "-4", "addr", "show"), ip("-4", "route", "show", "proto", "boot"), nics)
}
