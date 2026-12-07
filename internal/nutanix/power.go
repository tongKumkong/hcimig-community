package nutanix

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// powerPoll is how often Shutdown looks whether the VM is off.
var powerPoll = 5 * time.Second

// powerState reads a VM's power state ("on", "off", ...), lower case.
func (c *Client) powerState(ctx context.Context, uuid string) (string, error) {
	var v struct {
		PowerState string `json:"power_state"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(uuid), nil, nil, &v); err != nil {
		return "", fmt.Errorf("nutanix: reading the power state of VM %s: %w", uuid, err)
	}
	return strings.ToLower(v.PowerState), nil
}

// setPower sends POST v2.0 /vms/{uuid}/set_power_state and waits for its
// task.
func (c *Client) setPower(ctx context.Context, uuid, transition, what string) error {
	id, err := c.startTask(ctx, "POST", "/vms/"+url0(uuid)+"/set_power_state", map[string]string{"transition": transition})
	if err != nil {
		return fmt.Errorf("nutanix: %s: %w", what, err)
	}
	if _, err := c.waitTask(ctx, id, what, 5*time.Minute); err != nil {
		return fmt.Errorf("nutanix: %s: %w", what, err)
	}
	return nil
}

// Shutdown switches a VM off: it asks the guest to shut down (ACPI) and
// waits up to wait for the VM to be off; a VM that still runs then (no
// guest answer to ACPI) is powered off. A VM that is off already is left
// alone.
func (c *Client) Shutdown(ctx context.Context, uuid string, wait time.Duration) error {
	st, err := c.powerState(ctx, uuid)
	if err != nil {
		return err
	}
	if st == "off" {
		return nil
	}
	if err := c.setPower(ctx, uuid, "ACPI_SHUTDOWN", "asking the guest to shut down"); err != nil {
		c.logf("nutanix: %v; powering the VM off", err)
	} else {
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(powerPoll):
			}
			if st, err = c.powerState(ctx, uuid); err == nil && st == "off" {
				return nil
			}
		}
		c.logf("nutanix: VM %s still runs %s after the shutdown request; powering it off", uuid, wait)
	}
	if err := c.setPower(ctx, uuid, "OFF", "powering the VM off"); err != nil {
		return err
	}
	if st, err = c.powerState(ctx, uuid); err != nil {
		return err
	} else if st != "off" {
		return fmt.Errorf("nutanix: VM %s is %q after the power-off", uuid, st)
	}
	return nil
}
