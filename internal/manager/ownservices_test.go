package manager

import (
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// newSvcRig: a machine that is cut over, whose new system says which services of the old one
// do not run.
func newSvcRig(t *testing.T, placed string) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-a", "192.0.2.60", true, "Microsoft Windows Server 2019")
	return r, r.cut(t, "a", placed, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		r.m.lookBefore(j)
		j.NewServices = &NewServices{}
	})
}

const servicesPlaced = lookPlaced + "\nRESULT services=placed"

// hearServices: the new system says this at now, running for so long. m.mu held.
func hearServices(m *Manager, j *Job, said string, up time.Duration, now time.Time) time.Duration {
	var s inventory.OwnServices
	if err := json.Unmarshal([]byte(said), &s); err != nil {
		panic(err)
	}
	s.For = int(up / time.Second)
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, &toolsReportIn{Services: &s}, now)
	return again
}

// A service that serves no port was missed by nobody but its users. The new system says
// which of those that ran on the old machine do not run.
func TestTheServicesOfANewSystemAreLookedAt(t *testing.T) {
	const min = time.Minute
	t.Run("all run", func(t *testing.T) {
		r, j := newSvcRig(t, servicesPlaced)
		if again := hearServices(r.m, j, `{"all":12}`, min, time.Now()); again != 0 || j.lookOpen() {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowOwn, rowChecked, "all 12 services that ran on the old machine run on the new VM")
		if j.Check.State != checkOK || logHas(j, "services that ran") {
			t.Fatalf("%s %q", j.Check.State, j.Log)
		}
		r, j = newSvcRig(t, servicesPlaced)
		hearServices(r.m, j, `{"all":1}`, min, time.Now())
		rowIs(t, j, rowOwn, rowChecked, "the service that ran on the old machine runs on the new VM")
	})
	t.Run("started by hcimig", func(t *testing.T) {
		r, j := newSvcRig(t, servicesPlaced)
		now := time.Now()
		if again := hearServices(r.m, j, `{"all":3,"down":[{"name":"Tomcat9","by_hand":true,"waits":true}]}`, min, now); again != openAgain {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowOwn, rowUnknown, "services that ran on the old machine and do not run on the new VM yet: Tomcat9 (1 of 3). hcimig looks again")
		if j.Check.State != checkOK {
			t.Fatal("the machine waits for it: ", j.Check.Why)
		}
		if again := hearServices(r.m, j, `{"all":3,"started":["Tomcat9","HotelLink"]}`, 3*min, now.Add(2*min)); again != openAgainLate {
			t.Fatalf("again after %s", again)
		}
		// A restart in the first hour starts them again. What was started is said all the same.
		hearServices(r.m, j, `{"all":3,"down":[{"name":"HotelLink","by_hand":true,"waits":true}],"started":["Tomcat9"]}`, min, now.Add(30*min))
		rowIs(t, j, rowOwn, rowUnknown, "yet: HotelLink (1 of 3)")
		hearServices(r.m, j, `{"all":3,"started":["Tomcat9"]}`, 4*min, now.Add(33*min))
		rowIs(t, j, rowOwn, rowChecked, "all 3 services that ran on the old machine run on the new VM. Set to start by hand, and started by hcimig: Tomcat9, HotelLink")
		if again := hearServices(r.m, j, `{"all":3,"started":["Tomcat9"]}`, 40*min, now.Add(70*min)); again != 0 {
			t.Fatalf("again after %s", again)
		}
	})
	t.Run("one fails", func(t *testing.T) {
		r, j := newSvcRig(t, servicesPlaced)
		now := time.Now()
		const fails = `{"all":4,"down":[{"name":"LicenceSrv","error":"error 1067"},{"name":"Import"}]}`
		hearServices(r.m, j, fails, 9*min, now)
		rowIs(t, j, rowOwn, rowUnknown, "services that ran on the old machine and do not run on the new VM yet: LicenceSrv, Import (2 of 4). hcimig looks again")
		if again := hearServices(r.m, j, fails, 10*min, now.Add(min)); again != openAgainLate {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowOwn, rowLook, "a service that ran on the old machine does not run on the new VM: LicenceSrv (error 1067). Look at its log there, and start it")
		if j.Check.State != checkLook || !j.Check.wayOnly() || j.Check.Told != toldWay {
			t.Fatalf("%s, holds others: %v, told %q", j.Check.State, !j.Check.wayOnly(), j.Check.Told)
		}
		hearServices(r.m, j, `{"all":4,"down":[{"name":"Import"}]}`, time.Hour, now.Add(51*min))
		rowIs(t, j, rowOwn, rowChecked, "3 of 4 services that ran on the old machine run on the new VM. Not running, without an error: Import")
		if j.Check.State != checkOK || logCount(j, "3 of 4 services") != 1 {
			t.Fatalf("%s %q", j.Check.State, j.Log)
		}
	})
	t.Run("many fail, some take long", func(t *testing.T) {
		r, j := newSvcRig(t, servicesPlaced)
		now := time.Now()
		var l []string
		for i := 0; i < 7; i++ {
			l = append(l, fmt.Sprintf(`{"name":"svc%d","error":"timeout"}`, i))
		}
		many := `{"all":60,"down":[` + strings.Join(l, ",") + `,{"name":"db","waits":true}],"more":3}`
		if again := hearServices(r.m, j, many, 12*min, now); again != openAgain {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowOwn, rowUnknown, "services that ran on the old machine and do not run on the new VM yet: svc0, svc1, svc2, svc3, svc4 +3 (11 of 60). hcimig looks again")
		hearServices(r.m, j, many, 20*min, now.Add(8*min))
		rowIs(t, j, rowOwn, rowLook, "8 services that ran on the old machine do not run on the new VM: svc0 (timeout), svc1 (timeout), svc2 (timeout), svc3 (timeout), svc4 (timeout) +3. Look at their logs there, and start them")
	})
	t.Run("silent after the first word", func(t *testing.T) {
		r, j := newSvcRig(t, servicesPlaced)
		now := time.Now()
		hearServices(r.m, j, `{"all":4,"down":[{"name":"LicenceSrv","error":"error 1067"}]}`, 2*min, now)
		r.m.newSvcTick(j, now.Add(9*min))
		if !j.newSvcOpen() {
			t.Fatal("judged before the next word was due")
		}
		r.m.newSvcTick(j, now.Add(11*min))
		rowIs(t, j, rowOwn, rowLook, "services that ran on the old machine and did not run on the new VM when it reported last: LicenceSrv (1 of 4). Look whether they run now")
	})
	t.Run("a boot image that does not know it", func(t *testing.T) {
		r, j := newSvcRig(t, lookPlaced)
		hearServices(r.m, j, `{"all":4,"down":[{"name":"LicenceSrv","error":"error 1067"}]}`, 20*min, time.Now())
		if j.Check.row(rowOwn) != nil {
			t.Fatalf("%+v", j.Check.Rows)
		}
	})
}

// What is set to start by hand is started on the new VM: not where another machine may do
// that work by then, not by a boot image that does not know how, and not against a
// person's word. What the new VM does not start is said before the cutover, as before.
func TestWhoStartsWhatWasStartedByHand(t *testing.T) {
	const left = "container web (example/a:1)"
	for name, c := range map[string]struct {
		set    func(m *Manager, j *Job, src, rcv *Node)
		order  string
		choice string // what the dialog has to choose
		says   bool   // the services are named among what does not start
	}{
		"as it is":             {order: "start", choice: `{"services":["Tomcat9","HotelLink"]}`},
		"a person said no":     {set: func(m *Manager, j *Job, _, _ *Node) { j.Params = map[string]string{"start_by_hand": "off"} }, order: "look", choice: `{"services":["Tomcat9","HotelLink"],"off":true}`},
		"an older boot image":  {set: func(_ *Manager, _ *Job, _, rcv *Node) { rcv.Knows = nil }, says: true},
		"its address can move": {set: func(_ *Manager, _ *Job, src, _ *Node) { src.Machine.StandIns = []inventory.StandIn{vrrpAddress} }, order: "look", says: true},
		"a node of a cluster": {set: func(_ *Manager, _ *Job, src, _ *Node) {
			src.SeenStandIns = []inventory.StandIn{{Kind: inventory.StandCluster, Name: "c1"}}
		}, order: "look", says: true},
		"a domain controller": {set: func(_ *Manager, _ *Job, src, _ *Node) {
			src.Machine.StandIns = []inventory.StandIn{{Kind: inventory.StandDomain, Name: "example.test"}}
		}, order: "start", choice: `{"services":["Tomcat9","HotelLink"]}`},
		"read through its platform": {set: func(_ *Manager, _ *Job, src, _ *Node) { src.Machine.Platform = "hyperv" }, says: true},
		"nothing by hand":           {set: func(_ *Manager, _ *Job, src, _ *Node) { src.Machine.ByHand = src.Machine.ByHand[2:] }, order: "start"},
	} {
		t.Run(name, func(t *testing.T) {
			m, j, src, rcv := retryRig(t)
			m.mu.Lock()
			defer m.mu.Unlock()
			src.Machine.ByHand = []inventory.ByHand{{What: "service Tomcat9 (tomcat9, port 8080)", Fix: "set its start type to automatic", Service: "Tomcat9"},
				{What: "service HotelLink", Fix: "set its start type to automatic", Service: "HotelLink"}, {What: left, Fix: "docker update --restart unless-stopped web"}}
			n := m.Nodes[j.Receiver]
			n.Knows = []string{KnowsOwnServices}
			_ = rcv
			if c.set != nil {
				c.set(m, j, src, n)
			}
			cmd := &Command{}
			m.ownServicesOrder(j, src, cmd)
			if cmd.OwnServices != c.order || (j.NewServices != nil) != (c.order != "") {
				t.Errorf("order %q, want %q", cmd.OwnServices, c.order)
			}
			b, _ := json.Marshal(m.cutoverCheckOf(j).StartByHand)
			if want := c.choice; string(b) != want && !(want == "" && string(b) == "null") {
				t.Errorf("to choose: %s, want %s", b, want)
			}
			roles, _ := m.cutoverRoles(j)
			said := ""
			for _, r := range roles {
				if r.Kind == "by-hand" {
					said = r.Label
				}
			}
			if !strings.Contains(said, left) || strings.Contains(said, "Tomcat9") != c.says {
				t.Errorf("named: %q", said)
			}
		})
	}
	mach := &inventory.Machine{OS: "Debian GNU/Linux 12", ByHand: []inventory.ByHand{{What: "till.service", Fix: "systemctl enable till.service", Service: "till.service"}}}
	if l := strings.Join(Preflight(mach), "\n"); strings.Contains(l, "till.service") {
		t.Errorf("before starting: %s", l)
	}
	mach.StandIns = []inventory.StandIn{vrrpAddress}
	if l := strings.Join(Preflight(mach), "\n"); !strings.Contains(l, "the new VM will not have it: till.service: systemctl enable till.service") {
		t.Errorf("before starting, where another machine can take over: %s", l)
	}
}

// The choice is kept with the machine, and goes with the order of its final copy.
func TestStartByHandIsASetting(t *testing.T) {
	m, j, src, _ := retryRig(t)
	set := func(v string) {
		t.Helper()
		if code, out := asked(t, m, "POST", "/api/jobs/"+j.ID+"/settings?arg="+url.QueryEscape(`{"start_by_hand":`+v+`}`), ""); code != 200 {
			t.Fatalf("%d %v", code, out)
		}
	}
	m.locked(func() {
		m.Nodes[j.Receiver].Knows = []string{KnowsOwnServices}
		src.Machine.ByHand = []inventory.ByHand{{What: "till.service", Fix: "x", Service: "till.service"}}
	})
	set("false")
	if !reflect.DeepEqual(j.Params["start_by_hand"], "off") || !logHas(j, "the new VM does not start the services that are set to start by hand on the source") {
		t.Fatalf("%v %q", j.Params, j.Log)
	}
	set("true")
	if _, is := j.Params["start_by_hand"]; is {
		t.Fatalf("%v", j.Params)
	}
	pollAs(t, m, src, "", nil)
	startFor(t, m, j, true)
	var got string
	for _, c := range pollAs(t, m, src, "", nil) {
		got += c.Cmd + ":" + c.OwnServices + " "
	}
	if !strings.Contains(got, ":start ") {
		t.Fatalf("ordered: %s", got)
	}
}
