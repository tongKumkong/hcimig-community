package manager

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// another gives the field v another value than it has.
func another(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.String:
		v.SetString(v.String() + "x")
	case reflect.Bool:
		v.SetBool(!v.Bool())
	case reflect.Int, reflect.Int64:
		v.SetInt(v.Int() + 1)
	case reflect.Float64:
		v.SetFloat(v.Float() + 1)
	case reflect.Pointer:
		n := reflect.New(v.Type().Elem())
		if n.Elem().Kind() == reflect.Struct && n.Elem().NumField() > 0 && n.Elem().Field(0).CanSet() {
			another(t, n.Elem().Field(0))
		}
		v.Set(n)
	case reflect.Slice:
		v.Set(reflect.Append(v, reflect.New(v.Type().Elem()).Elem()))
	case reflect.Struct:
		at, ok := v.Interface().(time.Time)
		if !ok {
			t.Fatalf("no other value for a %s", v.Type())
		}
		v.Set(reflect.ValueOf(at.Add(time.Second)))
	default:
		t.Fatalf("no other value for a %s", v.Type())
	}
}

// Whatever changes of a machine is told to the open pages, once: also a field that a later
// release gives to a copy, to its progress or to a new VM.
func TestEveryChangeIsToldOnce(t *testing.T) {
	m, js := gateRig(t, 2)
	m.mu.Lock()
	j := js[0]
	j.VM = &dest.VM{ID: "vm-1", Name: "web-1"}
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour)}, {Start: time.Now().Add(-time.Minute)}}
	j.Progress = &transfer.Progress{Link: &transfer.LinkUse{}}
	j.NextSync = time.Now().Add(time.Hour)
	src := m.Nodes[j.SourceNode]
	m.mu.Unlock()
	w := newStateLook()
	m.changedSince(w)
	told := func(what string, change func()) {
		t.Helper()
		m.mu.Lock()
		change()
		m.mu.Unlock()
		if !m.changedSince(w) {
			t.Errorf("a change of %s was not told", what)
		}
		if m.changedSince(w) {
			t.Errorf("a change of %s was told twice", what)
		}
	}
	for what, v := range map[string]interface{}{"the last copy": &j.Passes[1], "the progress": j.Progress, "the link": j.Progress.Link, "the new VM": j.VM} {
		s := reflect.ValueOf(v).Elem()
		for i := 0; i < s.NumField(); i++ {
			if f := s.Field(i); f.CanSet() && !(what == "the progress" && s.Type().Field(i).Name == "Link") && s.Type().Field(i).Tag.Get("json") != "-" {
				told(what+": "+s.Type().Field(i).Name, func() { another(t, f) })
			}
		}
	}
	told("the state", func() { j.State = "failed" })
	told("the detail", func() { j.Detail = "the source does not answer" })
	told("the log", func() { j.logf("a line") })
	told("the next copy", func() { j.NextSync = j.NextSync.Add(time.Minute) })
	told("the number of copies", func() { j.Passes = append(j.Passes, j.Passes[1]) })
	told("a source's addresses", func() { src.IPs = append(src.IPs, "192.0.2.77") })
	told("a source that is silent", func() { src.LastSeen = time.Now().Add(-time.Hour) })
	told("a connection", func() { m.Conns["c"] = &Connection{Name: "c", Kind: "vsphere"} })
	told("its check", func() { m.Conns["c"].Check = fakeReport("vsphere", "c", 2) })
	told("a line of its check", func() { m.Conns["c"].Check.Checks[1].Detail = "one datastore" })
	told("a destination", func() { m.Dests["d"] = &Destination{Name: "d", Driver: "hci"} })
	told("a destination that is gone", func() { delete(m.Dests, "d") })
	told("a source that is gone", func() { delete(m.Nodes, src.ID) })
	told("a machine that is gone", func() { delete(m.Jobs, j.ID) })
}

// The polls of a collector and of a Hyper-V host are no change, as those of any other node:
// with 30 of them every open page was read again every second, all day.
func TestThePollsOfReadersAreNoChange(t *testing.T) {
	m, _ := gateRig(t, 1)
	m.mu.Lock()
	for kind, reader := range map[string]string{"vsphere": "collector", "hyperv": "hyperv-host"} {
		n := &Node{ID: "n-" + kind, Kind: reader, Name: "reader-" + kind, LastSeen: time.Now().Add(-20 * time.Second)}
		n.Status, _ = json.Marshal(collector.Status{Collector: true, Host: &collector.HostInfo{OS: "Windows Server 2022"}})
		m.Nodes[n.ID] = n
		m.Conns[kind] = &Connection{Name: kind, Kind: kind, Collector: &Collector{Name: n.Name, NodeID: n.ID, State: "ready"}}
	}
	m.mu.Unlock()
	w := newStateLook()
	m.changedSince(w)
	for _, kind := range []string{"vsphere", "hyperv"} {
		m.mu.Lock()
		n := m.Nodes["n-"+kind]
		n.LastSeen = time.Now()
		m.mu.Unlock()
		if m.changedSince(w) {
			t.Errorf("a poll of the reader of a %s connection was told as a change", kind)
		}
		m.mu.Lock()
		n.LastSeen = time.Now().Add(-time.Hour)
		m.mu.Unlock()
		if !m.changedSince(w) {
			t.Errorf("the reader of a %s connection is silent: not told", kind)
		}
	}
}

// While a page is open the manager looks every second at every machine. Agents and orders get
// their turn in between: at 20,000 machines one look held the lock for most of a second.
func TestOthersGetTheirTurnDuringALook(t *testing.T) {
	m, _ := gateRig(t, 1)
	m.mu.Lock()
	for i := 0; i < 5*machineChunk; i++ {
		id := fmt.Sprintf("j-%d", i)
		m.Jobs[id] = &Job{ID: id, State: "synced", Passes: []Pass{{OK: true, Start: time.Now()}}, VM: &dest.VM{ID: id, Name: id}}
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, JobID: id, LastSeen: time.Now()}
	}
	m.mu.Unlock()
	w := newStateLook()
	m.changedSince(w)
	// An agent that asks again and again: how many machines w has when it gets its turn.
	turns, stop, over := 0, make(chan struct{}), make(chan struct{})
	go func() {
		defer close(over)
		for {
			select {
			case <-stop:
				return
			default:
			}
			m.mu.Lock()
			if n := len(w.jobs); n > 0 && n < len(m.Jobs) {
				turns++
			}
			m.mu.Unlock()
			time.Sleep(10 * time.Microsecond)
		}
	}()
	seen := func() bool { // on a busy machine it may miss one look
		m.mu.Lock()
		defer m.mu.Unlock()
		w = newStateLook()
		return turns > 0
	}
	for i := 0; i < 50 && !seen(); i++ {
		m.changedSince(w)
	}
	close(stop)
	<-over
	if turns == 0 {
		t.Error("nobody else got a turn before all machines were looked at")
	}
}
