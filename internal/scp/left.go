package scp

import (
	"context"

	"hcimig/internal/inventory"
)

// RemoveLeft tries once more to delete snapshots of hcimig that an earlier
// session could not delete, each by its id. What is not there any more is
// done. It returns what stays.
func (c *Client) RemoveLeft(ctx context.Context, serverID string, left []inventory.Left) ([]inventory.Left, error) {
	snaps, err := c.Snapshots(ctx, serverID)
	if err != nil {
		return left, err
	}
	return inventory.TidyEach(left, func(l inventory.Left) error {
		for _, sn := range snaps {
			// Without an id: SCP never said whether it had made it.
			if (sn.ID == l.ID || l.ID == "" && sn.Name == l.Name) && ownSnapRe.MatchString(sn.Name) {
				return c.DeleteSnapshot(ctx, serverID, sn.ID)
			}
		}
		return nil
	})
}
