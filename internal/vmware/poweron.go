package vmware

import (
	"fmt"
	"time"
)

// PowerOn starts the VM and waits up to timeout. A VM that is already
// running is left alone.
func (c *Client) PowerOn(vm string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	st, err := c.PowerState(vm)
	if err != nil {
		return err
	}
	if st == "poweredOn" {
		return nil
	}
	if _, err := c.runTask("PowerOnVM_Task", vmRef(vm).xml("_this"), "powering on "+vm, timeout); err != nil {
		return fmt.Errorf("vmware: %w", err)
	}
	return nil
}
