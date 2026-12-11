package vmware

// vSphere tags of VMs, read through vCenter's REST interface (the "vSphere
// Automation API"): the SOAP interface this package uses for everything
// else does not carry tags.
//
// The calls, as VMware's API reference gives them. Two spellings of the
// same interface exist: /api (vCenter 7.0 and later) and /rest (6.5 and
// later, answers wrapped in {"value": …}); /api is tried first.
//
//	POST   /api/session                                   (Basic sign-in; the answer is the session id)
//	POST   /api/cis/tagging/tag-association?action=list-attached-tags-on-objects
//	GET    /api/cis/tagging/tag/{tag id}
//	GET    /api/cis/tagging/category/{category id}
//	DELETE /api/session
//
//	POST   /rest/com/vmware/cis/session
//	POST   /rest/com/vmware/cis/tagging/tag-association?~action=list-attached-tags-on-objects
//	GET    /rest/com/vmware/cis/tagging/tag/id:{tag id}
//	GET    /rest/com/vmware/cis/tagging/category/id:{category id}
//	DELETE /rest/com/vmware/cis/session
//
// NOT RUN AGAINST A REAL vCenter: written from the reference and tested
// against a fake of it (tags_test.go). The lab has a standalone ESXi host,
// which has no tags. To prove it: a vCenter 6.7 and a 7.0 or 8.0, three VMs
// with tags of two categories, one of them with two tags of one category;
// list the connection and compare the tags of each VM with the vSphere
// Client.
//
// Everything here only reads. It uses the certificate pin and the account
// of the connection, a session of its own that it ends, one question for
// up to tagBatch VMs, and one question per tag and per category in use.
// Whatever fails leaves the VMs without tags and one line that says why.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	// tagBatch: VMs asked about in one question.
	tagBatch = 500
	// tagLookupMax: tags and categories looked up by name in one listing.
	// A vCenter with more tags in use than this gets the first ones only,
	// and the line says so.
	tagLookupMax = 5000
)

// errNoTagAPI: the server does not have the interface (older than 6.5, or
// not a vCenter).
var errNoTagAPI = errors.New("this server has no tagging interface (vCenter 6.5 or later has it)")

type tagAPI struct {
	c    *Client
	rest bool // the /rest spelling (answers wrapped in "value")
	sid  string
}

type tagHTTPError struct {
	code int
	body string
}

func (e *tagHTTPError) Error() string {
	b := strings.TrimSpace(e.body)
	if len(b) > 200 {
		b = b[:200]
	}
	if b == "" {
		return fmt.Sprintf("HTTP %d", e.code)
	}
	return fmt.Sprintf("HTTP %d: %s", e.code, b)
}

func tagCode(err error) int {
	var he *tagHTTPError
	if errors.As(err, &he) {
		return he.code
	}
	return 0
}

// do sends one request and decodes the answer into out (nil: not read).
func (a *tagAPI) do(ctx context.Context, method, path string, body, out interface{}) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if a.sid != "" {
		req.Header.Set("vmware-api-session-id", a.sid)
	} else {
		req.SetBasicAuth(a.c.cfg.User, a.c.cfg.Password)
	}
	resp, err := a.c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &tagHTTPError{code: resp.StatusCode, body: string(b)}
	}
	if out == nil || len(bytes.TrimSpace(b)) == 0 {
		return nil
	}
	if a.rest {
		var w struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(b, &w); err != nil {
			return fmt.Errorf("the answer of %s is not what the reference describes: %v", path, err)
		}
		b = w.Value
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("the answer of %s is not what the reference describes: %v", path, err)
	}
	return nil
}

// tagSession signs in to the REST interface: /api first, then /rest.
//
// Any answer of /api other than a success or a refusal of the account
// tries /rest: vCenter 6.7 has no /api and answers its sign-in there with
// 500 ("Problem accessing /api/session"), not 404, and its tags were never
// read (the lab, 2026-12-10). When both fail, both answers are said.
func (c *Client) tagSession(ctx context.Context) (*tagAPI, error) {
	var errs []error
	notThere := 0
	for _, rest := range []bool{false, true} {
		a := &tagAPI{c: c, rest: rest}
		path := "/api/session"
		if rest {
			path = "/rest/com/vmware/cis/session"
		}
		var sid string
		err := a.do(ctx, http.MethodPost, path, nil, &sid)
		if err == nil && sid != "" {
			a.sid = sid
			return a, nil
		}
		if err == nil {
			err = errors.New("the sign-in gave no session")
		}
		switch tagCode(err) {
		case 401, 403:
			return nil, fmt.Errorf("the account may not sign in to vCenter's tagging interface (%v)", err)
		case 404, 405, 501:
			notThere++ // this spelling is not there
		}
		errs = append(errs, fmt.Errorf("%s: %v", path, err))
	}
	if notThere == len(errs) {
		return nil, errNoTagAPI
	}
	return nil, fmt.Errorf("%v; %v", errs[0], errs[1])
}

func (a *tagAPI) close() {
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	path := "/api/session"
	if a.rest {
		path = "/rest/com/vmware/cis/session"
	}
	a.do(ctx, http.MethodDelete, path, nil, nil)
}

func (a *tagAPI) path(kind, id string) string {
	if a.rest {
		return "/rest/com/vmware/cis/tagging/" + kind + "/id:" + url.PathEscape(id)
	}
	return "/api/cis/tagging/" + kind + "/" + url.PathEscape(id)
}

// attached asks which tags are on each of the VMs: VM id -> tag ids.
func (a *tagAPI) attached(ctx context.Context, refs []string) (map[string][]string, error) {
	type objID struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	body := struct {
		Objects []objID `json:"object_ids"`
	}{}
	for _, r := range refs {
		body.Objects = append(body.Objects, objID{ID: r, Type: "VirtualMachine"})
	}
	path := "/api/cis/tagging/tag-association?action=list-attached-tags-on-objects"
	if a.rest {
		path = "/rest/com/vmware/cis/tagging/tag-association?~action=list-attached-tags-on-objects"
	}
	var res []struct {
		Object objID    `json:"object_id"`
		Tags   []string `json:"tag_ids"`
	}
	if err := a.do(ctx, http.MethodPost, path, body, &res); err != nil {
		return nil, err
	}
	out := map[string][]string{}
	for _, r := range res {
		if len(r.Tags) > 0 {
			out[r.Object.ID] = r.Tags
		}
	}
	return out, nil
}

// vmTags reads the tags of the VMs (by managed object id). The second
// answer is the line for the record.
func (c *Client) vmTags(ctx context.Context, refs []string) (map[string][]Tag, string, error) {
	if len(refs) == 0 {
		return nil, "read: no VMs", nil
	}
	a, err := c.tagSession(ctx)
	if err != nil {
		return nil, "", err
	}
	defer a.close()
	byVM := map[string][]string{}
	for i := 0; i < len(refs); i += tagBatch {
		j := i + tagBatch
		if j > len(refs) {
			j = len(refs)
		}
		m, err := a.attached(ctx, refs[i:j])
		if err != nil {
			if c := tagCode(err); c == 401 || c == 403 {
				return nil, "", fmt.Errorf("the account may not read tags (%v)", err)
			}
			return nil, "", fmt.Errorf("asking which tags the VMs carry: %v", err)
		}
		for k, v := range m {
			byVM[k] = v
		}
	}
	// Every tag and category in use, once.
	ids := map[string]bool{}
	for _, ts := range byVM {
		for _, t := range ts {
			ids[t] = true
		}
	}
	order := make([]string, 0, len(ids))
	for id := range ids {
		order = append(order, id)
	}
	sort.Strings(order)
	cut := 0
	if len(order) > tagLookupMax {
		cut = len(order) - tagLookupMax
		order = order[:tagLookupMax]
	}
	type tagInfo struct {
		Name     string `json:"name"`
		Category string `json:"category_id"`
	}
	tags, cats, skipped := map[string]tagInfo{}, map[string]string{}, 0
	for _, id := range order {
		var t tagInfo
		if err := a.do(ctx, http.MethodGet, a.path("tag", id), nil, &t); err != nil || t.Name == "" {
			skipped++ // removed meanwhile, or not this account's to read
			continue
		}
		tags[id] = t
		if _, ok := cats[t.Category]; ok || t.Category == "" {
			continue
		}
		var cat struct {
			Name string `json:"name"`
		}
		if err := a.do(ctx, http.MethodGet, a.path("category", t.Category), nil, &cat); err != nil {
			cat.Name = "" // the tag is kept without its category's name
		}
		cats[t.Category] = cat.Name
	}
	out := map[string][]Tag{}
	n := 0
	for vm, ts := range byVM {
		var l []Tag
		for _, id := range ts {
			if t, ok := tags[id]; ok {
				l = append(l, Tag{Category: clipText(cats[t.Category], attrLenMax), Name: clipText(t.Name, attrLenMax)})
			}
		}
		if len(l) == 0 {
			continue
		}
		sort.Slice(l, func(i, j int) bool { return l[i].String() < l[j].String() })
		out[vm] = l
		n++
	}
	note := fmt.Sprintf("read: %d tag(s) in use, on %d of %d VM(s)", len(tags), n, len(refs))
	if skipped > 0 {
		note += fmt.Sprintf("; %d tag(s) could not be read by name and are left out", skipped)
	}
	if cut > 0 {
		note += fmt.Sprintf("; %d more tag(s) were not looked up (more than %d in use)", cut, tagLookupMax)
	}
	return out, note, nil
}
