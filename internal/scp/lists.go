package scp

import (
	"context"
	"encoding/json"
	"net/url"
	"time"

	"hcimig/internal/askonce"
)

// Every creation of a VM asks for the pool's datastores, networks, images and hosts: 12 of its
// 21 calls, until all creations shared the answers. A list of SCP 6.12 takes 1 to 3 s, and SCP
// lets one address ask only so often in a minute.

type sharingKey struct{}

// Sharing: a list that is asked for with ctx may be one that somebody else got before, when
// rule lets it.
func Sharing(ctx context.Context, rule askonce.Rule) context.Context {
	return context.WithValue(ctx, sharingKey{}, rule)
}

// OldLists: the lists that were asked for before then serve no more. It says whether there were
// any.
func (c *Client) OldLists(then time.Time) bool { return c.lists.Old("", then) }

// list decodes each row of a list with add.
func (c *Client) list(ctx context.Context, path string, query url.Values, add func(json.RawMessage) error) error {
	rule, _ := ctx.Value(sharingKey{}).(askonce.Rule)
	if rule == nil {
		return c.pages(ctx, path, query, add)
	}
	rows, err := c.lists.Get(ctx, path+"?"+query.Encode(), rule, patience(ctx), func() (rows []json.RawMessage, err error) {
		err = c.pages(ctx, path, query, func(row json.RawMessage) error { rows = append(rows, row); return nil })
		return rows, err
	})
	for i := 0; i < len(rows) && err == nil; i++ {
		if err = add(rows[i]); err != nil {
			err = oddRow(path, err)
		}
	}
	return err
}
