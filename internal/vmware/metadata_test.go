package vmware

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeTags is vCenter's tagging interface as the API reference describes
// it, in the /api spelling or the /rest one (answers wrapped in "value").
type fakeTags struct {
	mu       sync.Mutex
	rest     bool
	deny     bool                 // the account may not read tags: sign-in works, questions answer 403
	noLogin  bool                 // sign-in answers 401
	apiCode  int                  // rest: the /api sign-in answers this (vCenter 6.7: 500)
	onVM     map[string][]string  // VM id -> tag ids
	tags     map[string][2]string // tag id -> name, category id
	cats     map[string]string
	calls    []string
	sessions int
	ended    int
	batches  []int // VMs per attached question
}

func (ft *fakeTags) handler(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		ft.calls = append(ft.calls, r.Method+" "+r.URL.Path)
		send := func(v interface{}) {
			w.Header().Set("Content-Type", "application/json")
			if ft.rest {
				v = map[string]interface{}{"value": v}
			}
			json.NewEncoder(w).Encode(v)
		}
		p := r.URL.Path
		if ft.apiCode != 0 && p == "/api/session" {
			http.Error(w, "Problem accessing /api/session. Reason: Server Error", ft.apiCode)
			return
		}
		session, base, idp := "/api/session", "/api/cis/tagging/", ""
		if ft.rest {
			session, base, idp = "/rest/com/vmware/cis/session", "/rest/com/vmware/cis/tagging/", "id:"
		}
		if p == session {
			if r.Method == http.MethodDelete {
				ft.ended++
				return
			}
			u, pw, ok := r.BasicAuth()
			if ft.noLogin || !ok || u != "admin" || pw != "pw" {
				http.Error(w, `{"error_type":"UNAUTHENTICATED"}`, 401)
				return
			}
			ft.sessions++
			send("sid-1")
			return
		}
		if !strings.HasPrefix(p, base) {
			http.NotFound(w, r) // the other spelling is not on this server
			return
		}
		if r.Header.Get("vmware-api-session-id") != "sid-1" {
			http.Error(w, `{"error_type":"UNAUTHENTICATED"}`, 401)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("%s %s: the password was sent again after the sign-in", r.Method, p)
		}
		if ft.deny {
			http.Error(w, `{"error_type":"UNAUTHORIZED"}`, 403)
			return
		}
		rest := strings.TrimPrefix(p, base)
		switch {
		case rest == "tag-association":
			act := r.URL.Query().Get("action")
			if ft.rest {
				act = r.URL.Query().Get("~action")
			}
			if r.Method != http.MethodPost || act != "list-attached-tags-on-objects" {
				http.Error(w, "bad action", 400)
				return
			}
			var body struct {
				Objects []struct{ ID, Type string } `json:"object_ids"`
			}
			b, _ := io.ReadAll(r.Body)
			if err := json.Unmarshal(b, &body); err != nil {
				http.Error(w, "bad body", 400)
				return
			}
			ft.batches = append(ft.batches, len(body.Objects))
			out := []map[string]interface{}{}
			for _, o := range body.Objects {
				if o.Type != "VirtualMachine" {
					t.Errorf("object type %q", o.Type)
				}
				if ids := ft.onVM[o.ID]; len(ids) > 0 {
					out = append(out, map[string]interface{}{"object_id": map[string]string{"id": o.ID, "type": o.Type}, "tag_ids": ids})
				}
			}
			send(out)
		case strings.HasPrefix(rest, "tag/"+idp):
			id := strings.TrimPrefix(rest, "tag/"+idp)
			tg, ok := ft.tags[id]
			if !ok {
				http.Error(w, `{"error_type":"NOT_FOUND"}`, 404)
				return
			}
			send(map[string]interface{}{"id": id, "name": tg[0], "category_id": tg[1], "description": ""})
		case strings.HasPrefix(rest, "category/"+idp):
			id := strings.TrimPrefix(rest, "category/"+idp)
			n, ok := ft.cats[id]
			if !ok {
				http.Error(w, `{"error_type":"NOT_FOUND"}`, 404)
				return
			}
			send(map[string]interface{}{"id": id, "name": n, "cardinality": "SINGLE"})
		default:
			http.NotFound(w, r)
		}
	}
}

func metaVC(t *testing.T) (*fakeVC, *fakeTags) {
	f := newFake(t)
	f.fields = map[string]string{"101": "Owner", "102": "Cost centre", "103": "Unused"}
	f.addVM(&fakeVM{id: "vm-1", name: "db01", power: "poweredOn", cpus: 2, mem: 4096,
		uuid: "4204A1B2-0000-1111-2222-333344445555", instUUID: "5004aaaa-bbbb-cccc-dddd-eeeeffff0001",
		annotation: "Finance database.\nCall the DBA team before any change.", custom: map[string]string{"101": "finance", "102": "CC-17", "999": "attribute removed"}})
	f.addVM(&fakeVM{id: "vm-2", name: "web01", power: "poweredOff", cpus: 1, mem: 1024, uuid: "4204a1b2-0000-1111-2222-333344446666"})
	f.addVM(&fakeVM{id: "vm-3", name: "tpl", power: "poweredOff", cpus: 1, mem: 1024, template: true})
	ft := &fakeTags{
		onVM: map[string][]string{"vm-1": {"urn:vmomi:InventoryServiceTag:t1:GLOBAL", "urn:vmomi:InventoryServiceTag:t2:GLOBAL", "urn:vmomi:InventoryServiceTag:gone:GLOBAL"},
			"vm-2": {"urn:vmomi:InventoryServiceTag:t2:GLOBAL"}},
		tags: map[string][2]string{"urn:vmomi:InventoryServiceTag:t1:GLOBAL": {"db", "urn:vmomi:InventoryServiceCategory:c1:GLOBAL"},
			"urn:vmomi:InventoryServiceTag:t2:GLOBAL": {"prod", "urn:vmomi:InventoryServiceCategory:c2:GLOBAL"}},
		cats: map[string]string{"urn:vmomi:InventoryServiceCategory:c1:GLOBAL": "tier", "urn:vmomi:InventoryServiceCategory:c2:GLOBAL": "env"},
	}
	return f, ft
}

func listByName(t *testing.T, c *Client) map[string]VMSummary {
	t.Helper()
	vms, err := c.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]VMSummary{}
	for _, v := range vms {
		out[v.Name] = v
	}
	return out
}

// The listing gives each VM's ids, notes and custom attributes, and the
// server's own id.
func TestListReadsIDsNotesAndAttributes(t *testing.T) {
	f, _ := metaVC(t)
	c := connect(t, f)
	if got := c.About().InstanceUUID; got != "0d5b7a2c-1111-4222-8333-444455556666" {
		t.Fatalf("the server's instance UUID: %q", got)
	}
	vms := listByName(t, c)
	db := vms["db01"]
	if db.UUID != "4204a1b2-0000-1111-2222-333344445555" || db.InstanceUUID != "5004aaaa-bbbb-cccc-dddd-eeeeffff0001" {
		t.Fatalf("ids (lower case): bios %q instance %q", db.UUID, db.InstanceUUID)
	}
	if db.Notes != "Finance database.\nCall the DBA team before any change." {
		t.Fatalf("notes: %q", db.Notes)
	}
	// An attribute whose name is gone is left out; nothing is invented.
	if want := map[string]string{"Owner": "finance", "Cost centre": "CC-17"}; !reflect.DeepEqual(db.Attrs, want) {
		t.Fatalf("custom attributes: %v", db.Attrs)
	}
	web := vms["web01"]
	if web.Notes != "" || web.Attrs != nil || web.InstanceUUID != "" || web.UUID == "" {
		t.Fatalf("a VM with nothing written about it: %+v", web)
	}
	// The interface for tags is not on this server: said once, no failure.
	if n := c.TagsNote(); !strings.HasPrefix(n, "not read: ") || !strings.Contains(n, "no tagging interface") {
		t.Fatalf("tags note without the interface: %q", n)
	}
	if db.Tags != nil {
		t.Fatalf("tags without the interface: %v", db.Tags)
	}
}

// A VM that another product made and looks after says so; a server too old to
// know that is not asked for it, or it would refuse the whole list.
func TestManagedByAnotherProductIsRead(t *testing.T) {
	f, _ := metaVC(t)
	f.addVM(&fakeVM{id: "vm-9", name: "desk-0042", power: "poweredOn", cpus: 2, mem: 4096, managedBy: "com.example.desktops"})
	c := connect(t, f)
	vms := listByName(t, c)
	if vms["desk-0042"].ManagedBy != "com.example.desktops" || vms["db01"].ManagedBy != "" {
		t.Fatalf("desk-0042 %q, db01 %q", vms["desk-0042"].ManagedBy, vms["db01"].ManagedBy)
	}
	for v, want := range map[string]bool{"4.1": false, "5.0": true, "8.0.3.0": true, "10.1": true, "": false} {
		if got := (&Client{version: v}).speaks(5); got != want {
			t.Errorf("interface %q: asked %v", v, got)
		}
	}
}

func TestNotesAreCut(t *testing.T) {
	long := strings.Repeat("ก", NotesMax+50)
	got := clipText(long, NotesMax)
	if r := []rune(got); len(r) != NotesMax || r[len(r)-1] != '…' {
		t.Fatalf("cut to %d characters, ends with %q", len(r), string(r[len(r)-1]))
	}
	if clipText("  short \n", NotesMax) != "short" {
		t.Fatal("short notes are kept, trimmed")
	}
}

// Tags, in both spellings of the interface: one question for the VMs, one
// per tag and category in use, the session ended, the password sent once.
func TestListReadsTags(t *testing.T) {
	for _, rest := range []bool{false, true} {
		t.Run(fmt.Sprintf("rest=%v", rest), func(t *testing.T) {
			f, ft := metaVC(t)
			ft.rest = rest
			f.rest = ft.handler(t)
			c := connect(t, f)
			vms := listByName(t, c)
			if got := TagStrings(vms["db01"].Tags); !reflect.DeepEqual(got, []string{"env=prod", "tier=db"}) {
				t.Fatalf("db01: %v", got)
			}
			if got := TagStrings(vms["web01"].Tags); !reflect.DeepEqual(got, []string{"env=prod"}) {
				t.Fatalf("web01: %v", got)
			}
			ft.mu.Lock()
			defer ft.mu.Unlock()
			// Templates are not asked about; the two VMs go in one question.
			if !reflect.DeepEqual(ft.batches, []int{2}) {
				t.Fatalf("questions for the VMs: %v", ft.batches)
			}
			tagGets, catGets := 0, 0
			for _, cl := range ft.calls {
				if strings.Contains(cl, "/tag/") {
					tagGets++
				}
				if strings.Contains(cl, "/category/") {
					catGets++
				}
			}
			// Three tag ids in use (one of them removed meanwhile), two categories.
			if tagGets != 3 || catGets != 2 || ft.sessions != 1 || ft.ended != 1 {
				t.Fatalf("tag reads %d, category reads %d, sessions %d, ended %d\n%v", tagGets, catGets, ft.sessions, ft.ended, ft.calls)
			}
			n := c.TagsNote()
			if !strings.HasPrefix(n, "read: 2 tag(s) in use, on 2 of 2 VM(s)") || !strings.Contains(n, "1 tag(s) could not be read by name") {
				t.Fatalf("note: %q", n)
			}
		})
	}
}

// An account that may not read tags, and one that cannot sign in there:
// the list is complete, the tags are empty, the reason is said.
func TestTagsNotReadableIsNotAFailure(t *testing.T) {
	for name, set := range map[string]func(*fakeTags){
		"no right":   func(ft *fakeTags) { ft.deny = true },
		"no sign-in": func(ft *fakeTags) { ft.noLogin = true },
	} {
		t.Run(name, func(t *testing.T) {
			f, ft := metaVC(t)
			set(ft)
			f.rest = ft.handler(t)
			c := connect(t, f)
			vms := listByName(t, c)
			if len(vms) != 3 || vms["db01"].Tags != nil || vms["db01"].Notes == "" {
				t.Fatalf("the list without tags: %d VMs, %+v", len(vms), vms["db01"])
			}
			if n := c.TagsNote(); !strings.HasPrefix(n, "not read: the account may not") {
				t.Fatalf("note: %q", n)
			}
			if strings.Contains(c.TagsNote(), "pw") {
				t.Fatal("the note carries the password")
			}
		})
	}
}

// A standalone ESXi host has no tags: its REST interface is not asked.
func TestStandaloneHostIsNotAskedForTags(t *testing.T) {
	f, ft := metaVC(t)
	f.apiType = "HostAgent"
	f.rest = ft.handler(t)
	c := connect(t, f)
	listByName(t, c)
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if len(ft.calls) != 0 || c.TagsNote() != "" {
		t.Fatalf("a standalone host was asked: %v, note %q", ft.calls, c.TagsNote())
	}
}

// Many VMs go in questions of tagBatch.
func TestTagQuestionsAreBatched(t *testing.T) {
	f, ft := metaVC(t)
	f.rest = ft.handler(t)
	c := connect(t, f)
	refs := make([]string, 0, 2*tagBatch+7)
	for i := 0; i < cap(refs); i++ {
		refs = append(refs, fmt.Sprintf("vm-%d", 1000+i))
	}
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	if _, _, err := c.vmTags(ctx, refs); err != nil {
		t.Fatal(err)
	}
	ft.mu.Lock()
	defer ft.mu.Unlock()
	if !reflect.DeepEqual(ft.batches, []int{tagBatch, tagBatch, 7}) {
		t.Fatalf("batches: %v", ft.batches)
	}
}

// vCenter 6.7 has only /rest and answers a sign-in at /api with 500, not
// 404 (the lab, 2026-12-10: its tags were never read). Any answer that is
// not a success or a refusal of the account tries /rest.
func TestTagsFallBackToRestOnAnyRefusal(t *testing.T) {
	for _, code := range []int{500, 400, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f, ft := metaVC(t)
			ft.rest, ft.apiCode = true, code
			f.rest = ft.handler(t)
			c := connect(t, f)
			vms := listByName(t, c)
			if got := TagStrings(vms["db01"].Tags); !reflect.DeepEqual(got, []string{"env=prod", "tier=db"}) {
				t.Fatalf("db01: %v (note %q)", got, c.TagsNote())
			}
		})
	}
	// Refused at /api: the account, not the spelling; /rest is not tried.
	f, ft := metaVC(t)
	ft.rest, ft.apiCode = true, 401
	f.rest = ft.handler(t)
	c := connect(t, f)
	listByName(t, c)
	if n := c.TagsNote(); !strings.HasPrefix(n, "not read: the account may not") {
		t.Fatalf("note: %q", n)
	}
	for _, cl := range ft.calls {
		if strings.Contains(cl, "/rest/") {
			t.Fatalf("/rest was tried after the account was refused: %v", ft.calls)
		}
	}
}
