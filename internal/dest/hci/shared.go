package hci

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"hcimig/internal/askonce"
)

// Every creation of a VM asks for the datastores and their policies, the networks, the images
// and the nodes: 14 of its 20 calls, until all creations on a session shared the answers. When
// a creation cannot go on with a list from before, or fails, the lists are read again: no VM
// is refused because of an old one.

const (
	pathStorages = "/vapi/extjs/vtpstorage/storagetree"
	pathPolicies = "/vapi/json/vapimain/storage_policy/policy_list"
	pathImages   = "/vapi/json/vtpstorage/isolist"
	pathEdges    = "/vapi/extjs/network/v1.0/evswitches"
	pathGroups   = "/vapi/extjs/network/v1.1/vlan-groups"
	pathSwitches = "/vapi/extjs/network/v1.0/assembly-line/vm-iface"
	pathNodes    = "/vapi/extjs/index/host_list"
)

// shareable: what creations share. Nothing that tells what became of an order.
var shareable = map[string]bool{pathStorages: true, pathPolicies: true, pathImages: true, pathEdges: true,
	pathGroups: true, pathSwitches: true, pathNodes: true}

// sharing is this client for a creation: a list from before serves when rule lets it.
func (c *Client) sharing(rule askonce.Rule) *Client {
	p := *c
	if c.sess != nil {
		p.share = rule
	}
	return &p
}

// shareList answers a question of shareable, with ask when HCI has to be asked.
func (c *Client) shareList(path string, form url.Values, out interface{}, ask func(raw *json.RawMessage) error) (int, string, error) {
	raw, err := c.sess.lists.Get(context.Background(), path+"?"+form.Encode(), c.share, c.wait, func() (raw json.RawMessage, err error) {
		err = ask(&raw)
		return raw, err
	})
	if err != nil || len(raw) == 0 {
		return 0, "", err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return http.StatusOK, "", fmt.Errorf("HCI answered %s with something unexpected: %w", path, err)
	}
	return http.StatusOK, "", nil
}

// vmsNow is ListVMs for a creation whose answer was lost: one list for all that look for their
// VM at the same time.
func (c *Client) vmsNow() ([]VMBrief, error) {
	if c.sess == nil {
		return c.ListVMs()
	}
	return c.sess.vms.Get(context.Background(), "", askonce.Anew, c.wait, c.ListVMs)
}

// oldLists: the lists on path ("" = all) that were asked for before then serve no more. It
// says whether there were any.
func (c *Client) oldLists(path string, then time.Time) bool {
	return c.sess != nil && c.sess.lists.Old(path, then)
}
