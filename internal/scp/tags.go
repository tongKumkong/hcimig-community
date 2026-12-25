package scp

// VM tags of SCP ("云主机标签"), for carrying the tags of a source VM over
// to its new VM.
//
// FROM THE DOCUMENT ONLY, NOT RUN AGAINST A REAL SCP. Every call here is
// written from the SCP 6.10 OpenAPI reference (§4.11.9 "云主机标签": create
// and list; §4.11.2 the VM edit, which takes "tags": [{"id": …}]; the VM
// read, which returns the same list). What the document does not say, and
// a real SCP has to show before this is switched on by default:
//
//   - whether the tag list is paged like other lists (the document's
//     sample is a bare list; both forms are read here);
//   - whether a tag made by the account hcimig signs in with can be put on
//     a VM that was handed to a tenant (a tag has a project_id);
//   - whether an edit that sends only "tags" leaves everything else as it
//     is (an edit that sent only group_id did, on SCP 6.12, apart from
//     what Place describes), and whether the list replaces the VM's tags
//     (taken to be so: the tags the VM has are sent back with the new);
//   - how long a tag's name may be and which characters it takes.
//
// The lab run that proves it: on a test SCP, a VM in the admin project and
// one handed to a tenant; AddTags with two names, one of which exists;
// then the VM's page in SCP's console shows both tags, its group, cards
// and CD drives are as before, and a second AddTags changes nothing.
//
// The manager calls this only when the setting carry_tags is on (default
// off), after the hand-over, and a failure here never fails a migration.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Tag is one VM tag of SCP.
type Tag struct {
	ID       string
	Name     string
	TenantID string // the project the tag belongs to
}

type tagRow struct {
	ID      str `json:"id"`
	Name    str `json:"name"`
	Project str `json:"project_id"`
}

// Tags lists the VM tags the account can see
// (GET /janus/20180725/servers/tags).
func (c *Client) Tags(ctx context.Context) ([]Tag, error) {
	const path = "/janus/20180725/servers/tags"
	var raw json.RawMessage
	if err := c.call(ctx, http.MethodGet, path, url.Values{"page_num": {"0"}, "page_size": {fmt.Sprint(maxPageSize)}}, nil, &raw); err != nil {
		return nil, err
	}
	var rows []tagRow
	if t := strings.TrimSpace(string(raw)); strings.HasPrefix(t, "[") {
		// The document's sample: a bare list.
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, fmt.Errorf("SCP's list %s is in a form this version of hcimig does not understand: %v", path, err)
		}
	} else {
		// Paged, as SCP's other lists are.
		var err error
		if rows, err = listOf[tagRow](ctx, c, path, nil); err != nil {
			return nil, err
		}
	}
	out := make([]Tag, 0, len(rows))
	for _, r := range rows {
		out = append(out, Tag{ID: string(r.ID), Name: string(r.Name), TenantID: string(r.Project)})
	}
	return out, nil
}

// CreateTag makes a VM tag (POST /janus/20180725/servers/tags). It belongs
// to the project of the account hcimig signs in with.
func (c *Client) CreateTag(ctx context.Context, name string) (Tag, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Tag{}, errors.New("scp: a tag needs a name")
	}
	var r struct {
		ID str `json:"id"`
	}
	if err := c.call(ctx, http.MethodPost, "/janus/20180725/servers/tags", nil, map[string]interface{}{"tag": map[string]string{"name": name}}, &r); err != nil {
		return Tag{}, err
	}
	if r.ID == "" {
		return Tag{}, fmt.Errorf("SCP made the tag %q but did not say its id", name)
	}
	return Tag{ID: string(r.ID), Name: name}, nil
}

// AddTags gives a VM the tags called names, beside the tags it has: a tag
// of that name is used when the VM's tenant or the admin project has one,
// and made when not. It returns the names it added (none when the VM had
// them all: then nothing is sent) and SCP's own description of the edit.
// The VM is read back: a tag SCP did not put on it is an error.
//
// One edit of the VM (PUT /janus/20210725/servers/{id}, the call Place
// uses) with nothing but "tags". Call it only after the VM boots from its
// own disk, as Place.
func (c *Client) AddTags(ctx context.Context, serverID string, names []string) (added []string, text string, err error) {
	if serverID == "" {
		return nil, "", errors.New("scp: AddTags needs the VM id")
	}
	var want []string
	seen := map[string]bool{}
	for _, n := range names {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			want = append(want, n)
		}
	}
	if len(want) == 0 {
		return nil, "", nil
	}
	srv, err := c.Server(ctx, serverID)
	if err != nil {
		return nil, "", err
	}
	all, err := c.Tags(ctx)
	if err != nil {
		return nil, "", err
	}
	admin := ""
	if adm, err := c.AdminTenant(ctx); err == nil {
		admin = adm.ID
	}
	// A tag by its name: the VM's tenant's first, then the admin project's.
	// A tag of another tenant is never used.
	find := func(name string) string {
		id := ""
		for _, t := range all {
			if t.Name != name {
				continue
			}
			if t.TenantID == srv.TenantID {
				return t.ID
			}
			if id == "" && (t.TenantID == admin || t.TenantID == "") {
				id = t.ID
			}
		}
		return id
	}
	has := map[string]bool{}
	ids := append([]string(nil), srv.TagIDs...)
	for _, id := range ids {
		has[id] = true
	}
	var newIDs []string
	for _, n := range want {
		id := find(n)
		if id == "" {
			t, err := c.CreateTag(ctx, n)
			if err != nil {
				return nil, "", fmt.Errorf("the tag %q could not be made: %v", n, err)
			}
			id = t.ID
		}
		if !has[id] {
			has[id] = true
			ids, newIDs, added = append(ids, id), append(newIDs, id), append(added, n)
		}
	}
	if len(added) == 0 {
		return nil, "", nil
	}
	list := make([]map[string]string, 0, len(ids))
	for _, id := range ids {
		list = append(list, map[string]string{"id": id})
	}
	tagged := func(s Server) bool {
		got := map[string]bool{}
		for _, id := range s.TagIDs {
			got[id] = true
		}
		for _, id := range newIDs {
			if !got[id] {
				return false
			}
		}
		return true
	}
	if text, err = c.runShown(ctx, http.MethodPut, "/janus/20210725/servers/"+url.PathEscape(serverID), map[string]interface{}{"tags": list}, c.vmEdited(serverID, tagged)); err != nil {
		return nil, text, err
	}
	after, err := c.Server(ctx, serverID)
	if err != nil {
		return nil, text, fmt.Errorf("the tags were sent, but the VM could not be read back: %v", err)
	}
	if !tagged(after) {
		return nil, text, errors.New("SCP took the edit but the VM does not show the tags")
	}
	return added, text, nil
}
