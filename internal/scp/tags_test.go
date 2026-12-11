package scp_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

func tagClient(t *testing.T, f *scptest.Fake) *scp.Client {
	t.Helper()
	c, err := scp.New(scp.Config{URL: f.URL(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey, Fingerprint: f.Fingerprint(),
		PollEvery: time.Millisecond, ReadsPerMinute: 600000, WritesPerMinute: 600000})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The fake follows the document (the calls were never run on a real SCP):
// a tag that exists is used, one that does not is made, the tags the VM
// had stay, and a second call sends nothing.
func TestAddTags(t *testing.T) {
	for _, bare := range []bool{false, true} {
		f := scptest.New(t)
		f.TagsBare = bare
		vm := f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:01", 2, 4096, 64)
		f.AddTag("env=prod", scptest.AdminID)
		f.AddTag("env=prod", scptest.Tenant2) // another tenant's tag of the same name: never used
		c := tagClient(t, f)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		// A tag the VM has already, put there by someone else.
		if _, _, err := c.AddTags(ctx, vm, []string{"kept"}); err != nil {
			t.Fatal(err)
		}
		added, text, err := c.AddTags(ctx, vm, []string{"env=prod", "tier=db", " env=prod ", ""})
		if err != nil {
			t.Fatalf("bare=%v: %v", bare, err)
		}
		if !reflect.DeepEqual(added, []string{"env=prod", "tier=db"}) || !strings.Contains(text, "Tags: 3") {
			t.Fatalf("bare=%v: added %v, text %q", bare, added, text)
		}
		if got := f.TagsOf("web01"); !reflect.DeepEqual(got, []string{"kept", "env=prod", "tier=db"}) {
			t.Fatalf("bare=%v: the VM has %v", bare, got)
		}
		if n := len(f.Calls("POST /janus/20180725/servers/tags")); n != 2 {
			t.Fatalf("bare=%v: %d tags made, want 2 (kept, tier=db): env=prod existed", bare, n)
		}
		edits := len(f.Calls("PUT /janus/20210725/servers/"))
		added, _, err = c.AddTags(ctx, vm, []string{"tier=db", "env=prod"})
		if err != nil || len(added) != 0 || len(f.Calls("PUT /janus/20210725/servers/")) != edits {
			t.Fatalf("bare=%v: a second call: added %v, err %v, edits %d -> %d", bare, added, err, edits, len(f.Calls("PUT /janus/20210725/servers/")))
		}
	}
}

// No tag interface, or an edit SCP refuses: an error for the caller to
// write down, and the VM as it was.
func TestAddTagsRefused(t *testing.T) {
	f := scptest.New(t)
	vm := f.AddServer("web01", scptest.PoolA, "fe:fc:fe:00:00:01", 2, 4096, 64)
	c := tagClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	f.NoTagAPI = true
	if _, _, err := c.AddTags(ctx, vm, []string{"a"}); err == nil {
		t.Fatal("no tag interface: no error")
	}
	if n := len(f.Calls("PUT ")); n != 0 {
		t.Fatalf("%d edits sent without a tag interface", n)
	}
	f.NoTagAPI, f.RefuseTags = false, "标签数量超过限制"
	if _, _, err := c.AddTags(ctx, vm, []string{"a"}); err == nil || !strings.Contains(err.Error(), "标签数量超过限制") {
		t.Fatalf("refused edit: %v", err)
	}
	if got := f.TagsOf("web01"); len(got) != 0 {
		t.Fatalf("the VM has %v after a refused edit", got)
	}
	if _, _, err := c.AddTags(ctx, "", []string{"a"}); err == nil {
		t.Fatal("no VM id accepted")
	}
}
