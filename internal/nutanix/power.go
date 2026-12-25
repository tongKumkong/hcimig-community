package nutanix

import (
	"context"
	"errors"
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

// refused: Prism said that an order is not carried out. When it did not answer,
// or nobody saw the order's task end, it may have been.
func refused(err error) bool {
	var te *TaskError
	if errors.As(err, &te) {
		return !te.TimedOut
	}
	var ae *APIError
	return errors.As(err, &ae) && ae.Method != "GET" && !transient(err)
}

// Shutdown switches a VM off: it asks the guest to shut down (ACPI) and
// waits up to wait for the VM to be off; a VM that still runs then (no
// guest answer to ACPI) is powered off, and so is one at once whose shutdown
// Prism refuses. An order without an answer is waited for like any other: the
// guest may be in the middle of its shutdown. A VM that is off already is left
// alone.
func (c *Client) Shutdown(ctx context.Context, uuid string, wait time.Duration) error {
	st, err := c.powerState(ctx, uuid)
	if err != nil {
		return err
	}
	if st == "off" {
		return nil
	}
	deadline := time.Now().Add(wait) // the guest's time runs from the order on
	if err := c.setPower(ctx, uuid, "ACPI_SHUTDOWN", "asking the guest to shut down"); refused(err) {
		c.logf("nutanix: %v; powering the VM off", err)
	} else {
		if err != nil {
			c.logf("nutanix: %v; the guest may have been asked, and gets its time", err)
		}
		for {
			if st, err = c.powerState(ctx, uuid); err == nil && st == "off" {
				return nil
			}
			if !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(powerPoll):
			}
		}
		c.logf("nutanix: VM %s still runs %s after the shutdown request; powering it off", uuid, wait)
	}
	// What the VM shows counts: an order without an answer may have been carried
	// out, and one for a VM that went off by itself in that moment is refused.
	off := c.setPower(ctx, uuid, "OFF", "powering the VM off")
	switch st, err = c.powerState(ctx, uuid); {
	case err == nil && st == "off":
		return nil
	case off != nil:
		return off
	case err != nil:
		return err
	}
	return fmt.Errorf("nutanix: VM %s is %q after the power-off", uuid, st)
}
