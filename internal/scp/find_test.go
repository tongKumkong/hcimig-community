package scp_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hcimig/internal/platform"
	"hcimig/internal/scp"
)

// The reader of a VM that was deleted in SCP is started again and again, in case
// it comes back. Each time it read the list of all VMs too, three pages in the lab.
func TestAVMThatIsGoneIsNotLookedForInTheList(t *testing.T) {
	ctx := context.Background()
	r := newDisks(t, 1)
	asked := func(ref string) (scp.Server, error, []string) {
		n := len(r.f.Calls("GET "))
		s, err := r.c.FindVM(ctx, ref)
		return s, err, r.f.Calls("GET ")[n:]
	}
	const id = "0000beef-0000-4000-8000-0000000000ff"
	var gone platform.NoVM
	if _, err, calls := asked(id); !errors.As(err, &gone) || !strings.Contains(err.Error(), id) || len(calls) != 1 {
		t.Errorf("%v, with %v", err, calls)
	}
	if s, err, calls := asked(r.vm); err != nil || s.ID != r.vm || len(calls) != 1 {
		t.Errorf("one that is there: %+v %v, with %v", s, err, calls)
	}
	// By its name, as a person gives it, the list is what says it.
	if s, err, _ := asked("db01"); err != nil || s.ID != r.vm {
		t.Errorf("by its name: %+v %v", s, err)
	}
	if _, err, _ := asked("db02"); !errors.As(err, &gone) || !strings.Contains(err.Error(), "db02") {
		t.Errorf("a name that no VM has: %v", err)
	}

	// Not SCP's word: what answers in its place while it starts.
	for _, said := range []string{"404 page not found", `{"message":"no route"}`} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(said))
		}))
		c, err := scp.New(scp.Config{URL: srv.URL, AccessKey: "a", SecretKey: "s", Insecure: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.FindVM(ctx, id); err == nil || errors.As(err, &gone) {
			t.Errorf("%s: %v", said, err)
		}
		srv.Close()
	}
}
