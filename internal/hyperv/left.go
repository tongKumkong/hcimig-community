package hyperv

import (
	"context"
	"errors"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// leftOn: err, with the checkpoint that stays on the VM because of it.
func (s *Session) leftOn(id string, err error) error {
	return &inventory.LeftError{Left: []inventory.Left{{Kind: "checkpoint", Name: s.CheckpointName, ID: id}}, Err: err}
}

// RemoveLeft tries once more to remove checkpoints of hcimig that an earlier
// session could not remove, each by its id, or by its name when the id was
// never learned. What is not there any more is done. One that Hyper-V may have
// made without hcimig's name (asked.go) stays, with the words for a person. It
// returns what stays.
func (c *Client) RemoveLeft(ctx context.Context, tl *trace.Logger, vm string, left []inventory.Left) ([]inventory.Left, error) {
	st, err := c.status(ctx, tl, vm)
	if err != nil {
		return left, err
	}
	return inventory.TidyEach(left, func(l inventory.Left) error {
		for _, cp := range st.Checkpoints {
			if strings.HasPrefix(cp.Name, CheckpointPrefix) && (cp.ID == l.ID || l.ID == "" && cp.Name == l.Name) {
				return c.removeCheckpoint(ctx, tl, vm, cp.ID, nil, nil, false)
			}
		}
		if l.ID != "" {
			return nil
		}
		if kinds, _ := doing(st.Ops); kinds["checkpoint"] {
			return errors.New("hyperv: Hyper-V is still at work on a checkpoint of this VM")
		}
		for _, a := range c.askedAll(vm) {
			if may := a.mayBe(st.Checkpoints); a.Name == l.Name && len(may) > 0 {
				return errors.New("hyperv: " + a.mayBeWords(may))
			}
		}
		return nil
	})
}
