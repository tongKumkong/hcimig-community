package vmware

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// objContent is one object returned by the property collector.
type objContent struct {
	Ref     moRef
	Props   map[string]*node // property path -> <val>
	Missing map[string]*Fault
}

func propSpec(typ string, paths ...string) string {
	var b strings.Builder
	b.WriteString("<propSet>" + tag("type", typ))
	for _, p := range paths {
		b.WriteString(tag("pathSet", p))
	}
	b.WriteString("</propSet>")
	return b.String()
}

func objSpec(r moRef, skip bool, selectSet string) string {
	return "<objectSet>" + r.xml("obj") + tag("skip", strconv.FormatBool(skip)) + selectSet + "</objectSet>"
}

// retrieve runs RetrievePropertiesEx with the given filter spec content and
// follows ContinueRetrievePropertiesEx tokens until the result is complete.
func (c *Client) retrieve(ctx context.Context, spec string) ([]objContent, error) {
	var out []objContent
	err := c.retrieveEach(ctx, spec, func(oc objContent) error { out = append(out, oc); return nil })
	if err != nil {
		return nil, err
	}
	return out, nil
}

// retrieveEach is retrieve handing over each object as its page arrives:
// a page (100 objects) is let go before the next is asked for, so a caller
// that keeps only what it needs of each object does not hold every page's
// XML at once (20,000 VMs with their device lists: about 1 GB).
func (c *Client) retrieveEach(ctx context.Context, spec string, each func(objContent) error) error {
	pc := c.sc.PropertyCollector.xml("_this")
	first := pc + "<specSet>" + spec + "</specSet><options><maxObjects>100</maxObjects></options>"
	gen := c.generation()
	r, err := c.call(ctx, "RetrievePropertiesEx", first)
	if err != nil {
		return err
	}
	// A session that ended while this client waited (vCenter ends an idle
	// one after 30 minutes; a copy can wait longer than that for its turn)
	// does not fail this call: vCenter answers it, with every property
	// "missing" because of NotAuthenticated. Seen on vCenter 6.7. Log in
	// again and ask once more, before anything of the answer is handed on.
	if notAuthenticatedInside(r) {
		if lerr := c.relogin(ctx, gen); lerr != nil {
			return fmt.Errorf("vmware: the session ended and logging in again failed: %w", lerr)
		}
		if r, err = c.call(ctx, "RetrievePropertiesEx", first); err != nil {
			return err
		}
	}
	for pages := 0; ; pages++ {
		rv := r.child("returnval")
		if rv == nil {
			return nil
		}
		for _, o := range rv.children("objects") {
			oc := objContent{Ref: o.child("obj").ref(), Props: map[string]*node{}}
			for _, p := range o.children("propSet") {
				oc.Props[p.str("name")] = p.child("val")
			}
			for _, m := range o.children("missingSet") {
				if oc.Missing == nil {
					oc.Missing = map[string]*Fault{}
				}
				oc.Missing[m.str("path")] = localizedFault("RetrievePropertiesEx", m.child("fault"))
			}
			if err := each(oc); err != nil {
				return err
			}
		}
		tok := rv.str("token")
		if tok == "" {
			return nil
		}
		if pages > 100000 {
			return fmt.Errorf("vmware: property collector paging does not end")
		}
		r = nil // this page is let go before the next arrives
		r, err = c.call(ctx, "ContinueRetrievePropertiesEx", pc+tag("token", tok))
		if err != nil {
			return err
		}
	}
}

// notAuthenticatedInside reports whether a RetrievePropertiesEx answer
// carries a NotAuthenticated fault in place of a property.
func notAuthenticatedInside(r *node) bool {
	rv := r.child("returnval")
	if rv == nil {
		return false
	}
	for _, o := range rv.children("objects") {
		for _, m := range o.children("missingSet") {
			if f := localizedFault("RetrievePropertiesEx", m.child("fault")); f != nil && f.Type == "NotAuthenticated" {
				return true
			}
		}
	}
	return false
}

// props reads properties of one object. A property the server could not
// read because of a fault (e.g. NoPermission) is returned as that error;
// properties that are simply unset are absent from the map.
func (c *Client) props(ctx context.Context, r moRef, paths ...string) (map[string]*node, error) {
	res, err := c.retrieve(ctx, propSpec(r.Type, paths...)+objSpec(r, false, ""))
	if err != nil {
		return nil, err
	}
	for _, oc := range res {
		if oc.Ref.Value != r.Value {
			continue
		}
		for p, f := range oc.Missing {
			return nil, fmt.Errorf("reading %s of %s: %w", p, r, f)
		}
		return oc.Props, nil
	}
	return map[string]*node{}, nil
}

func ctxTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// waitTask polls a task until it finishes and returns its result element.
func (c *Client) waitTask(ctx context.Context, task moRef, what string) (*node, error) {
	delay := c.pollMin
	for {
		p, err := c.props(ctx, task, "info")
		if err != nil {
			return nil, fmt.Errorf("%s: watching task %s: %w", what, task.Value, err)
		}
		info := p["info"]
		switch info.str("state") {
		case "success":
			return info.child("result"), nil
		case "error":
			f := localizedFault("", info.child("error"))
			return nil, fmt.Errorf("%s: %w", what, f)
		}
		if !sleepCtx(ctx, delay) {
			return nil, fmt.Errorf("%s: task %s did not finish in time (state %q, %d%%): %w", what, task.Value, info.str("state"), info.int64("progress"), ctx.Err())
		}
		delay = delay * 3 / 2
		if delay > c.pollMax {
			delay = c.pollMax
		}
	}
}

// runTask starts a *_Task method and waits for it.
func (c *Client) runTask(method, body, what string, timeout time.Duration) (*node, error) {
	ctx, cancel := ctxTimeout(timeout)
	defer cancel()
	r, err := c.call(ctx, method, body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return c.waitTask(ctx, r.child("returnval").ref(), what)
}
