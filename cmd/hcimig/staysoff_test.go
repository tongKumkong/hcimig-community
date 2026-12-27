package main

import (
	"errors"
	"strings"
	"testing"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// A source that hcimig switched off does not start with its host any more. The
// platform's own shutdown takes care of that. A source can also be found off later:
// by an order of before that nobody waited for any longer, or although its order
// ended with an error. One that was off before the cutover, and one that runs, are
// left as they are.
func TestASourceThatIsFoundOffStaysOff(t *testing.T) {
	quickOff(t)
	lt, refused := tl().With("j1", 3), errors.New("no answer")
	for _, c := range []struct {
		name  string
		did   string // what this program did to it before
		off   []bool // what its platform says, one look after the other; the last one stays
		order error  // how the order to shut it down ends
		do    func(src *passSource)
		want  int
	}{
		{name: "an earlier try of this cutover had it shut down", did: "unknown", off: []bool{true}, want: 1,
			do: func(src *passSource) { shutJob(lt, src, "j1") }},
		{name: "it was off before the cutover", off: []bool{true},
			do: func(src *passSource) { shutJob(lt, src, "j1") }},
		{name: "the order ends with an error, and it is off", off: []bool{false, true}, order: refused, want: 1,
			do: func(src *passSource) { shutJob(lt, src, "j1") }},
		{name: "the order ends with an error, and it runs", off: []bool{false}, order: refused,
			do: func(src *passSource) { shutJob(lt, src, "j1") }},
		{name: "told before the manager was started again, and it went off since", off: []bool{true}, want: 1,
			do: func(src *passSource) {
				newOffWait(src, manager.Command{Job: "j1", OffWait: -1, OffTold: 1500}, nil).shutDown(lt.Step("power.source-off", nil))
			}},
		{name: "after the final copy: an error, and it is off", off: []bool{true}, order: refused, want: 1,
			do: func(src *passSource) { shutdownSource(src, manager.Command{Job: "j1", Pass: 3}) }},
		{name: "after the final copy: an error, and it runs", off: []bool{false}, order: refused,
			do: func(src *passSource) { shutdownSource(src, manager.Command{Job: "j1", Pass: 3}) }},
	} {
		held := 0
		src := &passSource{name: "db1", platform: "vmware", staysOff: func() { held++ }, shutdown: justShut(func() error { return c.order })}
		src.isOff = func() (bool, error) {
			off := c.off[0]
			if len(c.off) > 1 {
				c.off = c.off[1:]
			}
			return off, nil
		}
		if c.did != "" {
			src.off.done("j1", 2, c.did, nil, nil)
		}
		c.do(src)
		if held != c.want {
			t.Errorf("%s: %d times, want %d", c.name, held, c.want)
		}
	}
	(&passSource{isOff: func() (bool, error) { return true, nil }}).holdOff() // a platform that has nothing of the kind
}

// The way back finds the source running, because somebody else started it: it starts
// with its host again as before.
func TestASourceThatRunsAgainStartsWithItsHost(t *testing.T) {
	back := 0
	src := &passSource{name: "db1", platform: "vmware", isOff: func() (bool, error) { return false, nil }, start: func() error { return errors.New("started twice") }, worksAgain: func() { back++ }}
	src.off.done("j1", 3, "off", nil, nil)
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Cmd: "start-source", Job: "j1", Pass: 3}); err != nil || back != 1 {
		t.Fatalf("%v; given back %d times", err, back)
	}
}

// Hyper-V: the same of its automatic start action, with the words of the record.
func TestHypervAutomaticStartOfAVMThatWentOffLater(t *testing.T) {
	h := newHvReplay(t)
	h.answers["stays-off"] = map[string]interface{}{"state": "Off", "auto": "nothing"}
	h.answers["works-again"] = map[string]interface{}{"state": "Running", "auto": "start"}
	src, _ := h.source(t)
	src.staysOff()
	src.worksAgain()
	if said := h.said.String(); !strings.Contains(said, `this is "nothing" now, so that it does not come back`) || !strings.Contains(said, `is "always start" again`) {
		t.Fatal(said)
	}
	// Its guest went off while it was waited for: Hyper-V's own order had ended.
	h = newHvReplay(t)
	h.answers["shutdown"] = map[string]interface{}{"state": "Running", "late": "the VM did not shut down"}
	h.answers["stays-off"] = map[string]interface{}{"state": "Off", "auto": "nothing"}
	src, _ = h.source(t)
	if _, err := src.shutdown(func() (bool, error) { return true, nil }); err != nil || !strings.Contains(h.said.String(), `this is "nothing" now`) || strings.Count(h.ops(), "shutdown") != 1 {
		t.Fatalf("%v\n%s\n%s", err, h.ops(), h.said.String())
	}
}

// VMware: what the record says of the start list, and that the manager hears of a host
// that will start the VM again.
func TestOffTheStartListInTheRecord(t *testing.T) {
	for _, x := range []struct {
		a           vmware.AutoStart
		level, want string
		starts      bool
	}{
		{vmware.AutoStart{}, "", "", false},
		{vmware.AutoStart{Changed: true, Host: "esx1", Place: "place 3"}, trace.Info, "it is off that list now", false},
		{vmware.AutoStart{Changed: true, Host: "esx1", Place: "place 3", Err: "its notes could not be written"}, trace.Warn, "put it on the list again yourself", false},
		{vmware.AutoStart{Host: "esx1", Place: "place 3", Err: "permission denied"}, trace.Warn, "could not take it off (permission denied)", true},
		{vmware.AutoStart{Unseen: "permission denied"}, trace.Info, "could not be read (permission denied)", false},
	} {
		level, said, f := offListSaid("db1", x.a)
		if level != x.level || !strings.Contains(said, x.want) || (said == "") != (x.want == "") || (f["starts_with_host"] == "esx1") != x.starts || !x.starts && f["starts_with_host"] != nil {
			t.Errorf("%+v: %s %q %v", x.a, level, said, f)
		}
	}
}
