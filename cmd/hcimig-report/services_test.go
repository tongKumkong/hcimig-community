package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/svc"
)

// svcRig is a new system with services, whose clock runs with the pauses.
type svcRig struct {
	*services
	clock  time.Time
	at     map[string]time.Duration // when it comes up after its start; none: at once
	fails  map[string]string        // what it ends with instead
	is     map[string]svc.State
	since  map[string]time.Time
	starts []string
	log    bytes.Buffer
}

func newSvcRig(t *testing.T, list string) *svcRig {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "look.services"), []byte(list), 0600)
	r := &svcRig{clock: time.Unix(5000, 0), at: map[string]time.Duration{}, fails: map[string]string{}, is: map[string]svc.State{}, since: map[string]time.Time{}}
	r.services = servicesOf(dir, &r.log)
	if r.services == nil {
		return r
	}
	for _, n := range r.auto {
		r.is[n], r.since[n] = svc.State{Up: true, Auto: true}, r.clock.Add(-time.Hour)
	}
	for _, n := range r.hand {
		r.is[n] = svc.State{}
	}
	r.now, r.sleep, r.from = func() time.Time { return r.clock }, func(d time.Duration) { r.clock = r.clock.Add(d) }, r.clock
	r.look = func(names []string) map[string]svc.State {
		out := map[string]svc.State{}
		for _, n := range names {
			s, ok := r.is[n]
			if from := r.since[n]; ok && !from.IsZero() {
				switch age := r.clock.Sub(from); {
				case age < r.at[n]:
					s.Waits = true
				case r.fails[n] != "":
					s.Error = r.fails[n]
				default:
					s.Up, s.New = true, age-r.at[n] < time.Minute
				}
			}
			if ok {
				out[n] = s
			}
		}
		return out
	}
	r.start = func(n string) error {
		r.starts = append(r.starts, n)
		if e := r.fails[n]; strings.HasPrefix(e, "refused") {
			return errors.New(e)
		}
		r.since[n] = r.clock
		return nil
	}
	return r
}

// stops: it ends now, or a person stops it.
func (r *svcRig) stops(n string) { delete(r.since, n); r.is[n] = svc.State{} }

func (r *svcRig) says(t *testing.T, want string) {
	t.Helper()
	r.clock = r.clock.Add(svcEvery)
	if b, _ := json.Marshal(r.report()); string(b) != want {
		t.Errorf("it says\n%s\nwant\n%s", b, want)
	}
}

// They are started in their order, each once the one before is up, and after those that
// start with the system.
func TestServicesStartedByHandAreStarted(t *testing.T) {
	r := newSvcRig(t, "auto db.service\nhand link one\r\nhand till.service\n\nhand\nother x\n")
	begun := r.clock
	r.is["db.service"], r.at["db.service"], r.since["db.service"] = svc.State{Auto: true}, 40*time.Second, r.clock
	r.at["link one"] = 20 * time.Second
	var when []string
	start := r.start
	r.start = func(n string) error {
		when = append(when, n+" "+r.clock.Sub(begun).String())
		return start(n)
	}
	r.startByHand()
	if want := []string{"link one 40s", "till.service 1m0s"}; !reflect.DeepEqual(when, want) {
		t.Errorf("started: %q, want %q", when, want)
	}
	r.says(t, `{"all":3,"started":["link one","till.service"]}`)
	if l := r.log.String(); strings.Count(l, "it ran on the old machine, and is set to start by hand") != 2 {
		t.Errorf("the log:\n%s", l)
	}
}

// One that does not stay up is tried twice more; one that ended by itself, one that runs
// already, and one that somebody switched off are left alone.
func TestServicesThatDoNotStayUp(t *testing.T) {
	r := newSvcRig(t, "auto gone\nauto failed\nauto off\nauto manual\nhand fails\nhand refused\nhand ends\nhand runs\nhand off2\n")
	delete(r.is, "gone")
	delete(r.since, "failed")
	r.is["failed"], r.is["off"], r.is["manual"], r.is["off2"] = svc.State{Auto: true, Error: "error 1067"}, svc.State{Gone: true}, svc.State{}, svc.State{Gone: true}
	delete(r.since, "off")
	delete(r.since, "manual")
	r.fails["fails"], r.fails["refused"] = "exit-code 3", "refused: error 1069"
	r.since["runs"] = r.clock.Add(-time.Hour)
	begun, start := r.clock, r.start
	r.start = func(n string) error {
		defer func() {
			if n == "ends" {
				r.stops(n)
			}
		}()
		return start(n)
	}
	r.startByHand()
	if want := []string{"fails", "refused", "ends", "fails", "refused", "fails", "refused"}; !reflect.DeepEqual(r.starts, want) {
		t.Errorf("started: %q, want %q", r.starts, want)
	}
	if d := r.clock.Sub(begun); d < 10*time.Minute || d > 12*time.Minute {
		t.Errorf("it took %s", d)
	}
	r.says(t, `{"all":5,"down":[{"name":"failed","error":"error 1067"},{"name":"fails","by_hand":true,"error":"exit-code 3"},{"name":"refused","by_hand":true,"error":"refused: error 1069"},{"name":"ends","by_hand":true}],"started":["fails","ends"]}`)
}

// Until all tries are over, one that is started by hand may still come; one that runs for
// less than a minute may end again.
func TestServicesThatMayStillCome(t *testing.T) {
	r := newSvcRig(t, "auto a\nhand h\n")
	r.since["a"] = r.clock.Add(-20 * time.Second).Add(-svcEvery)
	r.clock = r.clock.Add(-svcEvery)
	r.since["a"] = r.clock.Add(30 * time.Second)
	r.says(t, `{"all":2,"down":[{"name":"a","waits":true},{"name":"h","by_hand":true,"waits":true}]}`)
	// Not looked at again before a minute is over.
	r.is["h"] = svc.State{Up: true}
	if o := r.report(); len(o.Down) != 2 {
		t.Errorf("%+v", o)
	}
	r.says(t, `{"all":2}`)
	r.look = func([]string) map[string]svc.State { return nil }
	r.says(t, `{"all":2}`) // it could not be asked: what was known stays
}

// However many there are, a report stays short.
func TestServicesOfALongList(t *testing.T) {
	var list string
	for i := 0; i < 100; i++ {
		list += fmt.Sprintf("auto a%d\nhand h%d\n", i, i)
	}
	r := newSvcRig(t, list)
	for _, n := range r.auto {
		delete(r.since, n)
		r.is[n] = svc.State{Auto: true, Error: "timeout"}
	}
	r.startByHand()
	r.clock = r.clock.Add(svcEvery)
	if o := r.report(); o.All != 200 || len(o.Down) != svcSaid || o.More != 100-svcSaid || len(o.Started) != svcSaid || len(r.starts) != 100 {
		t.Errorf("%d services, %d named that do not run and %d more, %d named as started of %d", o.All, len(o.Down), o.More, len(o.Started), len(r.starts))
	}
}

// Nothing is started a second time in a later start of the system, and nothing where
// nothing was asked for.
func TestServicesAreStartedInTheFirstHour(t *testing.T) {
	r := newSvcRig(t, "hand h\n")
	r.begin(50 * time.Minute)()
	if len(r.starts) != 1 {
		t.Errorf("a restart in the first hour: %q", r.starts)
	}
	r = newSvcRig(t, "hand h\n")
	r.begin(2 * time.Hour)()
	if len(r.starts) != 0 {
		t.Errorf("a restart later: %q", r.starts)
	}
	r.says(t, `{"all":1,"down":[{"name":"h","by_hand":true}]}`)

	none := newSvcRig(t, "\n").services
	none.begin(0)()
	if none != nil || none.report() != nil {
		t.Errorf("no services: %+v", none)
	}
}

// The look sends them with its other words, at once when that changes.
func TestLookSaysWhichServicesDoNotRun(t *testing.T) {
	r, s := newLookRig(t), newSvcRig(t, "auto a\n")
	s.now, s.look = r.now, func([]string) map[string]svc.State {
		return map[string]svc.State{"a": {Auto: true, Up: r.clock.Sub(time.Unix(1000, 0)) < 5*time.Minute}}
	}
	s.from, r.own = r.clock, s.services
	var said []string
	send := r.send
	r.send = func(body []byte) (int, []byte) {
		var in struct{ Services *inventory.OwnServices }
		json.Unmarshal(body, &in)
		b, _ := json.Marshal(in.Services)
		said = append(said, r.clock.Sub(time.Unix(1000, 0)).String()+" "+string(b))
		return send(body)
	}
	r.answer = func(at time.Duration) (int, int) {
		if at > 20*time.Minute {
			return sent, 0
		}
		return sent, 1200
	}
	if rc := r.loop(); rc != sent {
		t.Fatal(rc)
	}
	if want := []string{`0s {"all":1}`, `5m0s {"all":1,"down":[{"name":"a"}],"for_s":300}`, `25m0s {"all":1,"down":[{"name":"a"}],"for_s":1500}`}; !reflect.DeepEqual(said, want) {
		t.Errorf("said %q, want %q", said, want)
	}
}
