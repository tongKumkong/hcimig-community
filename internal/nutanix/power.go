package nutanix

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/platform"
)

// powerPoll: Shutdown looks at least so often whether the VM is off, and five times as often
// at first.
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

// Shutdown switches a VM off: it asks the guest to shut down (ACPI) and waits up
// to wait for the VM to be off. A VM that still runs then is still's to judge
// (nil: it is powered off): it went off meanwhile (true), it is powered off
// (false), or it is left as it is (an error). One whose shutdown Prism refuses is
// powered off at once. cut says that its power was cut, and why
// (platform.CutLate, CutUnasked). An order without an answer is waited for like
// any other: the guest may be in the middle of its shutdown. A VM that is off
// already is left alone.
func (c *Client) Shutdown(ctx context.Context, uuid string, wait time.Duration, still func() (bool, error)) (cut string, err error) {
	asking, cancel := context.WithTimeout(ctx, wait+10*time.Minute)
	defer cancel()
	st, err := c.powerState(asking, uuid)
	if err != nil || st == "off" {
		return "", err
	}
	told := time.Now()
	deadline := told.Add(wait) // the guest's time runs from the order on
	if err := c.setPower(asking, uuid, "ACPI_SHUTDOWN", "asking the guest to shut down"); refused(err) {
		c.logf("nutanix: %v; powering the VM off", err)
		return c.cutFor(ctx, uuid, platform.CutUnasked)
	} else if err != nil {
		c.logf("nutanix: %v; the guest may have been asked, and gets its time", err)
	}
	for {
		looked := time.Now()
		if st, err = c.powerState(asking, uuid); err == nil && st == "off" {
			return "", nil
		}
		took := time.Since(looked)
		if !time.Now().Before(deadline) {
			break
		}
		select {
		case <-asking.Done():
			return "", asking.Err()
		case <-time.After(askonce.Ending(time.Since(told), powerPoll/5, powerPoll, took)):
		}
	}
	if still != nil {
		if gone, err := still(); gone || err != nil {
			return "", err
		}
	}
	c.logf("nutanix: VM %s still runs %s after the shutdown request; powering it off", uuid, wait)
	return c.cutFor(ctx, uuid, platform.CutLate)
}

// cutFor is CutPower for a VM that was to shut down by itself: why goes back when
// its power was cut.
func (c *Client) cutFor(ctx context.Context, uuid, why string) (string, error) {
	cut, err := c.CutPower(ctx, uuid)
	if !cut {
		why = ""
	}
	return why, err
}

// CutPower cuts the power of a VM. cut: that is why it is off; false: Prism
// refused the order, and the VM had gone off by itself in that moment.
func (c *Client) CutPower(ctx context.Context, uuid string) (cut bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// What the VM shows counts: an order without an answer may have been carried
	// out.
	off := c.setPower(ctx, uuid, "OFF", "powering the VM off")
	switch st, err := c.powerState(ctx, uuid); {
	case err == nil && st == "off":
		return !refused(off), nil
	case off != nil:
		return false, off
	case err != nil:
		return false, err
	default:
		return false, fmt.Errorf("nutanix: VM %s is %q after the power-off", uuid, st)
	}
}

// Load is what Prism shows of a VM's work. Only the first version of its API has
// these figures.
func (c *Client) Load(ctx context.Context, uuid string) (platform.Load, error) {
	l := platform.NoLoad
	var size struct {
		Sockets num `json:"num_vcpus"`
		Cores   num `json:"num_cores_per_vcpu"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(uuid), nil, nil, &size); err != nil {
		return l, fmt.Errorf("nutanix: reading VM %s: %w", uuid, err)
	}
	if l.Of = int(size.Sockets); size.Cores > 1 {
		l.Of *= int(size.Cores)
	}
	var v struct {
		Stats map[string]interface{} `json:"stats"`
	}
	if _, err := c.call(ctx, "GET", v1Base, "/vms/"+url0(uuid), nil, nil, &v); err != nil {
		return l, fmt.Errorf("nutanix: reading the figures of VM %s: %w", uuid, err)
	}
	figure := func(name string) float64 { // a text; "-1": it has none
		if f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(v.Stats[name])), 64); err == nil && f >= 0 {
			return f
		}
		return -1
	}
	if ppm := figure("hypervisor_cpu_usage_ppm"); ppm >= 0 {
		l.CPUs = ppm / 1e6 * float64(l.Of)
	}
	l.Writes = figure("controller_num_write_iops")
	return l, nil
}
