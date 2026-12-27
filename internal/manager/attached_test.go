package manager

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// agentRig: a Windows with an agent and its migration, set up as j says.
func agentRig(t *testing.T, m *Manager, mc inventory.Machine, j Job) (*Job, *Node) {
	t.Helper()
	mc.Hostname, mc.Platform, mc.OS, mc.Firmware = "app1", "windows", orText(mc.OS, "Windows Server 2019 Standard"), "bios"
	mc.Disks = []inventory.Disk{{Name: "PhysicalDrive0", Size: 8 << 30, Boot: true, Bootable: true}}
	if mc.NICs == nil {
		mc.NICs = []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:01"}, {Name: "Ethernet1", MAC: "00:50:56:00:00:02"}}
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "app1", Machine: &mc}, "192.0.2.10")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	m.mu.Unlock()
	j.SourceNode, j.Destination, j.Name = n.ID, "d", "app1"
	out, err := m.CreateJob(&j)
	if err != nil {
		t.Fatal(err)
	}
	return out, n
}

// openKeys: what the report leaves to a person on j's machine once it is cut over.
func openKeys(m *Manager, j *Job) (points, notes []string) {
	was := j.State
	j.State = "done"
	for _, p := range m.reportFacts(j).follow(reportWords["en"]) {
		if p.note {
			notes = append(notes, p.Key)
		} else {
			points = append(points, p.Key)
		}
	}
	j.State = was
	return points, notes
}

func dialogRow(l []cutoverRole, kind string) *cutoverRole {
	for i := range l {
		if l[i].Kind == kind {
			return &l[i]
		}
	}
	return nil
}

var (
	aKey    = inventory.Attached{Kind: inventory.AttachedKey, Name: "Sentinel HL (SafeNet)"}
	aReader = inventory.Attached{Kind: inventory.AttachedUSB, Name: "ACR122U (ACS)"}
	aPort   = inventory.Attached{Kind: inventory.AttachedPort, Name: "COM3", By: "labif.exe"}
	aUPS    = inventory.Attached{Kind: inventory.AttachedUPS, Name: "Smart-UPS 1500 (APC)"}
)

// Of an ordinary machine nothing is said, nowhere.
func TestNothingIsSaidOfAMachineWithoutSuchThings(t *testing.T) {
	m, _ := testManager(t)
	j, _ := agentRig(t, m, inventory.Machine{}, Job{Wave: ""})
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, l := range j.Log {
		if strings.Contains(l, "USB") || strings.Contains(l, "port") || strings.Contains(l, "licence") {
			t.Errorf("the check before starting: %s", l)
		}
	}
	c := m.cutoverCheckOf(j)
	if len(c.Roles) != 0 || c.KeepMACFor != nil || m.jobKinds(j) != nil || m.aheadViewOf(j) != (aheadView{}) {
		t.Errorf("the dialog, the list and the page: %+v %v %+v", c, m.jobKinds(j), m.aheadViewOf(j))
	}
	out := map[string]interface{}{}
	if m.putRight(out, []*Job{j}); !reflect.ValueOf(out["attached"]).IsNil() {
		t.Errorf("the wave: %+v", out)
	}
	points, notes := openKeys(m, j)
	for _, k := range append(points, notes...) {
		if strings.HasPrefix(k, "attached") || strings.HasPrefix(k, "licence.") || k == "ups" || k == "desktop" {
			t.Errorf("the report: %s", k)
		}
	}
}

// What hangs on a machine is told once, with what to do, when its migration is set up
// or when it is plugged in; what is pulled out is gone from everywhere. After the
// cutover exactly that is left to do, and nothing held the cutover.
func TestWhatHangsOnAMachineIsToldUntilItIsDone(t *testing.T) {
	m, _ := testManager(t)
	// The service of the key is not told as well: its licence is in the key.
	roles := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{"hasplms"}}.Roles()
	mc := inventory.Machine{Attached: []inventory.Attached{aKey, aPort, aUPS}, Roles: roles}
	j, n := agentRig(t, m, mc, Job{})
	m.mu.Lock()
	for part, want := range map[string]int{
		"this machine has a licence key on USB: Sentinel HL (SafeNet). Its program looks for it on the new VM too. At the cutover, plug the key into a node": 1,
		"the new VM does not get these ports of this machine: COM3 (labif.exe). For a device on one of them":                                                 1,
		"a UPS reports to this machine by cable: Smart-UPS 1500 (APC). The new VM does not see it":                                                           1,
		"licence service": 0, "Remote Desktop": 0,
	} {
		if got := preflightLines(j, part); got != want {
			t.Errorf("%d time(s) %q, want %d:\n%s", got, part, want, strings.Join(j.Log, "\n"))
		}
	}
	c := m.cutoverCheckOf(j)
	if len(c.Roles) != 2 || c.RoleHold != nil || m.cutoverHold(j) != "" {
		t.Errorf("the dialog: %+v", c.Roles)
	}
	for i, r := range c.Roles { // one line each, which says what to do
		want := []cutoverRole{{Kind: "attached", Name: "licence-key", Label: "Sentinel HL (SafeNet)", Note: "programs and data come along. The USB licence key Sentinel HL (SafeNet) does not: " +
			"after the cutover, plug it into a node of the new platform and map it to the new VM (HCI: USB Mapping), then check the program's licence"},
			{Kind: "attached", Name: "port", Label: "COM3 (labif.exe)", Note: "the new VM does not have the port COM3 (labif.exe). " +
				"If a device is connected to it, map a USB adapter with such a port to the new VM (HCI: USB Mapping). Try it before the cutover"}}
		if i < len(want) && !reflect.DeepEqual(r, want[i]) {
			t.Errorf("the dialog: %+v\nwant %+v", r, want[i])
		}
	}
	if got := m.jobKinds(j); !reflect.DeepEqual(got, []string{"licence-key", "port"}) || m.aheadViewOf(j).SeeTo != "USB licence key Sentinel HL (SafeNet); serial or parallel port COM3 (labif.exe)" {
		t.Errorf("its row in the list: %v, its page: %s", got, m.aheadViewOf(j).SeeTo)
	}
	out := map[string]interface{}{}
	m.putRight(out, []*Job{j})
	if s := out["attached"].(*someJobs); s == nil || s.Count != 1 || s.Names[0] != "app1" {
		t.Errorf("the wave: %+v", s)
	}
	m.mu.Unlock()

	// The key is pulled out, a card reader is plugged in; the key comes back.
	later := func(l ...inventory.Attached) {
		c := *n.Machine
		c.Attached = l
		m.noteMachine(n.ID, n.Secret, &c)
	}
	later(aReader, aPort, aUPS)
	if preflightLines(j, "and the new VM does not get it: ACR122U (ACS). If a program here needs it") != 1 || preflightLines(j, "COM3") != 1 || hasAttached(j.Attached, inventory.AttachedKey) {
		t.Errorf("after the change: %+v\n%s", j.Attached, strings.Join(j.Log, "\n"))
	}
	later(aKey, aReader, aPort, aUPS)
	if preflightLines(j, "Sentinel HL") != 1 || !hasAttached(j.Attached, inventory.AttachedKey) {
		t.Errorf("the key is back: %+v\n%s", j.Attached, strings.Join(j.Log, "\n"))
	}

	// From the start of the cutover on the list stands: whoever moves the key to the new
	// platform takes it out of this machine.
	m.mu.Lock()
	j.State = "cutover"
	m.mu.Unlock()
	later()
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.Attached) != 4 || m.jobKinds(j) != nil || m.aheadViewOf(j).SeeTo != "" {
		t.Errorf("during the cutover: %+v %v %s", j.Attached, m.jobKinds(j), m.aheadViewOf(j).SeeTo)
	}
	points, notes := openKeys(m, j)
	var got []string
	for _, k := range points {
		if strings.HasPrefix(k, "attached") || strings.HasPrefix(k, "licence") {
			got = append(got, k)
		}
	}
	if !reflect.DeepEqual(got, []string{"attached.licence-key", "attached.usb", "attached.port"}) || !contains(notes, "ups") {
		t.Errorf("left to do: %v, notes %v", points, notes)
	}
	j.State = "done"
	for _, lang := range []string{"en", "th"} {
		w := reportWords[lang]
		for _, p := range m.reportFacts(j).follow(w) {
			if !strings.HasPrefix(p.Key, "attached.") {
				continue
			}
			title, _ := p.title(w)
			if strings.Contains(p.T+p.Many+title, "%") || p.Many == p.T || title == "" || title == p.Many {
				t.Errorf("%s %s: %q / %q / %q", lang, p.Key, title, p.T, p.Many)
			}
			if p.Key == "attached.licence-key" && !strings.Contains(p.T, aKey.Name) || strings.Contains(p.Many, aKey.Name) {
				t.Errorf("%s: %q / %q", lang, p.T, p.Many)
			}
		}
	}
}

// Of a VM that is read through its platform the copied disks tell more. That stands
// beside what its reader says, and is not said of the disks of a later migration.
func TestTheCopiedDisksTellWhatHungOnAVM(t *testing.T) {
	m, _ := testManager(t)
	j, n := restartWaitRig(t, m, "src", "lic01")
	hosts := []inventory.LicenceHost{{Kind: inventory.LicenceMAC, Value: "00:50:56:00:00:02"}}
	look := func(l ...inventory.Attached) *inventory.GuestLook {
		return &inventory.GuestLook{Platform: "windows", OS: "Windows Server 2016 Standard", Facts: &inventory.GuestFacts{ProductType: "ServerNT", Licences: map[string]string{"AcmeFlex": "FlexNet"}, LicenceHosts: hosts, Attached: l}}
	}
	m.mu.Lock()
	n.Machine.Attached = []inventory.Attached{{Kind: inventory.AttachedPort, Name: "COM1", On: "host port"}}
	printer := inventory.Attached{Kind: inventory.AttachedPrinter, Name: "Forms", On: "LPT1"}
	at := time.Now().UTC()
	looked(m, j, at.Add(-time.Minute), look(printer, inventory.Attached{Kind: inventory.AttachedPort, Name: "COM7"}))
	if got := inventory.AttachedNames(j.Attached); got != "COM1 (host port), Forms (LPT1)" { // of ports the platform says it better
		t.Errorf("after the look: %s", got)
	}
	if preflightLines(j, "a printer that is connected to it by cable: Forms (LPT1)") != 1 || preflightLines(j, "network card eth1 (00:50:56:00:00:02)") != 1 {
		t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
	// Nothing recognised this time: that says nothing.
	looked(m, j, at, &inventory.GuestLook{})
	if !hasAttached(j.Attached, inventory.AttachedPrinter) {
		t.Error("a look that recognised no system took the printer away")
	}
	looked(m, j, at.Add(time.Minute), look())
	if hasAttached(j.Attached, inventory.AttachedPrinter) || !hasAttached(j.Attached, inventory.AttachedPort) {
		t.Errorf("the printer is gone: %+v", j.Attached)
	}
	looked(m, j, at.Add(2*time.Minute), look(printer))
	delete(m.Jobs, j.ID)
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "src", Destination: "d", Name: "lic01"})
	if err != nil {
		t.Fatal(err)
	}
	if hasAttached(j.Attached, inventory.AttachedPrinter) || preflightLines(j, "Forms") != 0 || preflightLines(j, "COM1") != 1 {
		t.Errorf("another migration of it: %+v\n%s", j.Attached, strings.Join(j.Log, "\n"))
	}
}

// A PC that somebody works at is reached by Remote Desktop once it is a VM. Of a server
// nothing is said.
func TestThePCThatBecomesAVM(t *testing.T) {
	for _, c := range []struct {
		desktop string
		key     bool
		want    []string // parts of the line; none: nothing is said
		note    bool     // in the report
	}{
		{"", true, nil, false},
		{inventory.DesktopRemote, false, nil, false},
		{inventory.DesktopRemote, true, []string{"comes in by Remote Desktop after the cutover", "Some licence keys do not allow that"}, false},
		{inventory.DesktopOff, false, []string{"Remote Desktop is switched off on this PC", "Switch it on before the cutover"}, true},
		{inventory.DesktopOff, true, []string{"is switched off", "Some licence keys"}, true},
		{inventory.DesktopNone, false, []string{"Upgrade it to Windows Pro"}, true},
	} {
		var l []inventory.Attached
		if c.key {
			l = append(l, aKey)
		}
		m, _ := testManager(t)
		j, _ := agentRig(t, m, inventory.Machine{OS: "Windows 10 Pro", Desktop: c.desktop, Attached: l}, Job{})
		m.mu.Lock()
		if n := preflightLines(j, "Remote Desktop"); (n == 1) != (len(c.want) > 0) || n > 1 {
			t.Errorf("%+v: %d line(s)", c, n)
		}
		for _, w := range c.want {
			if preflightLines(j, w) != 1 {
				t.Errorf("%+v lacks %q:\n%s", c, w, strings.Join(j.Log, "\n"))
			}
		}
		points, notes := openKeys(m, j)
		if contains(notes, "desktop") != c.note || contains(points, "desktop") {
			t.Errorf("%+v: the report: %v %v", c, points, notes)
		}
		m.mu.Unlock()
	}
	// Told also when the key is plugged in later.
	m, _ := testManager(t)
	j, n := agentRig(t, m, inventory.Machine{OS: "Windows 10 Pro", Desktop: inventory.DesktopRemote}, Job{})
	mc := *n.Machine
	mc.Attached = []inventory.Attached{aKey}
	m.noteMachine(n.ID, n.Secret, &mc)
	if preflightLines(j, "Some licence keys do not allow that") != 1 {
		t.Errorf("a key that came later:\n%s", strings.Join(j.Log, "\n"))
	}
}

// A program that PCs start from a share comes along, its registration may not: that is
// said once, stands where licences are counted, and is left to do after the cutover. An
// agent that starts anew on a Saturday does not make it forgotten.
func TestAProgramInASharedFolderIsNamedBeforeTheCutover(t *testing.T) {
	m, _ := testManager(t)
	prog := inventory.Attached{Kind: inventory.AttachedProgram, Name: "Express", On: "ExpressSoft, share ACC"}
	j, n := agentRig(t, m, inventory.Machine{Attached: []inventory.Attached{prog, aPort}}, Job{})
	const line = "PCs work with a program that lies in a shared folder of this machine: Express (ExpressSoft, share ACC). Its registration may be bound to this machine"
	later := func(l ...inventory.Attached) {
		c := *n.Machine
		c.Attached = l
		m.noteMachine(n.ID, n.Secret, &c)
	}
	for i := 0; i < 2; i++ {
		m.mu.Lock()
		if preflightLines(j, line) != 1 {
			t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
		}
		if got := m.jobKinds(j); !reflect.DeepEqual(got, []string{"port", "licence"}) || m.aheadViewOf(j).SeeTo != "serial or parallel port COM3 (labif.exe); licence (Express)" {
			t.Errorf("its row in the list: %v, its page: %s", got, m.aheadViewOf(j).SeeTo)
		}
		c := m.cutoverCheckOf(j)
		if r := dialogRow(c.Roles, "program"); r == nil || r.Label != "Express (ExpressSoft, share ACC)" || !strings.Contains(r.Note, "Ask its maker before the cutover") || m.cutoverHold(j) != "" {
			t.Errorf("the dialog: %+v", c.Roles)
		}
		if r := dialogRow(c.Roles, "attached"); r == nil || strings.Contains(r.Label, "Express") {
			t.Errorf("it is named among what does not come along: %+v", c.Roles)
		}
		m.mu.Unlock()
		later(aPort)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State = "done"
	for _, lang := range []string{"en", "th"} {
		found := false
		for _, p := range m.reportFacts(j).follow(reportWords[lang]) {
			found = found || p.Key == "attached.program" && strings.Contains(p.T, "Express (ExpressSoft, share ACC)") && !strings.Contains(p.Many, "%")
		}
		if !found {
			t.Errorf("%s: not left to do after the cutover", lang)
		}
	}
}

// A program that is set to one of several network cards: the copied disks tell it, also of
// a Windows with an agent, which does not search all its settings for it. Nothing is to be
// done for it before the cutover, so it is said once and stands in no list of what is to be
// arranged; on the new VM it is left to do.
func TestAProgramThatIsSetToOneNetworkCard(t *testing.T) {
	choice := inventory.Attached{Kind: inventory.AttachedChoice, Name: `Example Automation\Bus`, On: "Machines"}
	const line = `works with a chosen network card of this machine: Example Automation\Bus (Machines). The new VM has other cards`
	tape := inventory.Attached{Kind: inventory.AttachedTape, Name: "HP Ultrium"}
	for _, agent := range []bool{true, false} {
		m, _ := testManager(t)
		var j *Job
		var n *Node
		if agent {
			j, n = agentRig(t, m, inventory.Machine{OS: "Windows Server 2016 Standard", Attached: []inventory.Attached{aPort}}, Job{})
			m.mu.Lock()
			j.State, j.Receiver = "synced", "r-src"
			m.Nodes[j.Receiver] = &Node{ID: j.Receiver, Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
			m.mu.Unlock()
		} else {
			j, n = restartWaitRig(t, m, "src", "scada01")
		}
		look := func(l ...inventory.Attached) *inventory.GuestLook {
			return &inventory.GuestLook{Platform: "windows", OS: "Windows Server 2016 Standard", Facts: &inventory.GuestFacts{ProductType: "ServerNT", Attached: l}}
		}
		at := time.Now().UTC()
		m.mu.Lock()
		looked(m, j, at.Add(-time.Minute), look(tape, choice))
		looked(m, j, at, look(tape, choice))
		if preflightLines(j, line) != 1 {
			t.Errorf("agent %v: the check before starting:\n%s", agent, strings.Join(j.Log, "\n"))
		}
		if hasAttached(j.Attached, inventory.AttachedTape) == agent {
			t.Errorf("agent %v: of the rest it is the source that says it: %+v", agent, j.Attached)
		}
		if k := m.jobKinds(j); contains(k, inventory.AttachedChoice) || strings.Contains(m.aheadViewOf(j).SeeTo, "Automation") {
			t.Errorf("agent %v: its row says %v, its page %q", agent, k, m.aheadViewOf(j).SeeTo)
		}
		for _, r := range m.cutoverCheckOf(j).Roles {
			if strings.Contains(r.Label, "Automation") {
				t.Errorf("agent %v: the dialog asks for it: %+v", agent, r)
			}
		}
		m.mu.Unlock()
		// The next word of the agent does not take it away.
		c := *n.Machine
		c.Attached = nil
		m.noteMachine(n.ID, n.Secret, &c)
		m.mu.Lock()
		if !hasAttached(j.Attached, inventory.AttachedChoice) {
			t.Errorf("agent %v: forgotten: %+v", agent, j.Attached)
		}
		j.State = "done"
		for _, lang := range []string{"en", "th"} {
			found := false
			for _, p := range m.reportFacts(j).follow(reportWords[lang]) {
				found = found || p.Key == "attached.card-choice" && !p.note && strings.Contains(p.T, `Example Automation\Bus (Machines)`) && p.Many != "" && !strings.Contains(p.Many, "%")
			}
			if !found || reportWords[lang]["pt.attached.card-choice"] == "" {
				t.Errorf("agent %v, %s: not left to do after the cutover", agent, lang)
			}
		}
		m.mu.Unlock()
	}
}

// A driver that can encrypt files is said once, while there is time to ask the person who
// looks after it. One that lets programs do only what they may is not said: with most of
// them nothing happens. Neither asks anything of anybody at the cutover or in the report.
func TestDriversThatGuardFilesAreSaidOnce(t *testing.T) {
	guards := []inventory.Attached{{Kind: inventory.AttachedCrypt, Name: "Example File Guard", On: "exguard"}, {Kind: inventory.AttachedControl, Name: "Example Lock", On: "exlock"}}
	m, _ := testManager(t)
	j, n := agentRig(t, m, inventory.Machine{OS: "Windows Server 2019 Standard", Attached: guards}, Job{})
	m.mu.Lock()
	j.State, j.Receiver = "synced", "r-src"
	m.Nodes[j.Receiver] = &Node{ID: j.Receiver, Kind: "receiver", Name: "vm", LastSeen: time.Now(), JobID: j.ID}
	m.mu.Unlock()
	for i := 0; i < 2; i++ {
		c := *n.Machine
		m.noteMachine(n.ID, n.Secret, &c)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if all := strings.Join(j.Log, "\n"); preflightLines(j, "a program here can encrypt files: Example File Guard (exguard). ") != 1 || strings.Contains(all, "Example Lock") {
		t.Errorf("the check before starting:\n%s", all)
	}
	if k, see := m.jobKinds(j), m.aheadViewOf(j).SeeTo; len(k) > 0 || see != "" {
		t.Errorf("its row says %v, its page %q", k, see)
	}
	if !hasAttached(j.Attached, inventory.AttachedControl) {
		t.Errorf("what may refuse the first start is not known any more: %+v", j.Attached)
	}
	j.State = "done"
	for _, p := range m.reportFacts(j).follow(reportWords["en"]) {
		if strings.Contains(p.T, "Example") {
			t.Errorf("left to do: %+v", p)
		}
	}
}

// Where something fails after the cutover, such a driver is named as what may be behind it.
func TestAGuardIsNamedWhereTheNewVMFails(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	guards := []inventory.Attached{{Kind: inventory.AttachedCrypt, Name: "Example File Guard", On: "exguard"}, {Kind: inventory.AttachedControl, Name: "Example Lock", On: "exlock"}}
	const (
		noKey   = "A program on it can encrypt files (Example File Guard (exguard)) and may have got no key."
		refused = " A program on it can refuse what it does not know (Example Lock (exlock)), and hcimig's first start sets the IP addresses. Allow %SystemRoot%\\Temp\\hcimig-firstboot in it for one start and restart the new VM. hcimig looked"
		fixed   = "[finalize] RESULT network=scheduled (Office: 192.0.2.40/24 gw 192.0.2.1)"
	)
	both := []AnswerPort{{Port: 3389}, {Port: 1433}}
	for i, c := range []struct {
		name, log string
		none      bool // no such driver
		heard     bool
		before    AnswerLook
		now       AnswerLook
		says, not string
	}{
		{name: "its database does not answer", before: AnswerLook{Port: 3389, How: "accepted", Open: both}, now: AnswerLook{Port: 3389, How: "accepted", Open: both[:1]},
			says: "on port 1433, as the source did before the cutover. " + noKey + " See whether its files open there, then look at that service and at the firewall. hcimig looked", not: "Lock"},
		{name: "no such driver", none: true, before: AnswerLook{Port: 3389, How: "accepted", Open: both}, now: AnswerLook{Port: 3389, How: "accepted", Open: both[:1]},
			says: "Its system is up: look at that service on the new VM, and at its firewall", not: "encrypt"},
		{name: "it is there, and nothing accepts", before: AnswerLook{Port: 1433, How: "accepted"}, now: AnswerLook{Port: 1433, How: "refused"}, says: "its firewall. " + noKey + " hcimig looked", not: "Lock"},
		{name: "no address, and no word from its first start", log: fixed, before: AnswerLook{Port: 1433, How: "accepted"}, now: AnswerLook{How: "none"}, says: "or its firewall blocks." + refused, not: "encrypt"},
		{name: "its first start reported", log: fixed, heard: true, before: AnswerLook{Port: 1433, How: "accepted"}, now: AnswerLook{How: "none"}, says: "or its firewall blocks. hcimig looked", not: "Example"},
		{name: "its first start had no addresses to set", log: "[finalize] RESULT network=dhcp", before: AnswerLook{Port: 1433, How: "accepted"}, now: AnswerLook{How: "none"}, says: "or its firewall blocks. hcimig looked", not: "Example"},
	} {
		id := fmt.Sprintf("guard%d", i)
		r.source("src-"+id, "192.0.2.40", true, "Windows Server 2019")
		j := r.cut(t, id, c.log, func(j *Job) {
			if j.SourceAfter = "shutdown"; !c.none {
				j.Attached = guards
			}
		})
		if c.heard {
			m.heard(j)
		}
		c.before.Addr, c.before.At, c.now.Addr, c.now.At = "192.0.2.40", time.Now().Add(-10*time.Minute).UTC(), "192.0.2.40", time.Now().UTC()
		j.AnswerBefore, j.Check.Looks = &c.before, len(answerAt)
		m.answerSaid(j, c.now, len(answerAt))
		if text := j.Check.row(rowAnswers).Text; !strings.Contains(text, c.says) || strings.Contains(text, c.not) {
			t.Errorf("%s: %s", c.name, text)
		}
	}
}

// What stays behind is said in the console's own words, each kind with its name and with
// what to do: "Sentinel HL (SafeNet Inc.)" alone tells nobody that it is a USB key.
func TestWhatStaysBehindIsSaidAsTheConsoleSaysIt(t *testing.T) {
	b, err := os.ReadFile("web/i18n.js")
	if err != nil {
		t.Fatal(err)
	}
	text := func(key string) string { // the English one comes first
		m := regexp.MustCompile(`'` + regexp.QuoteMeta(key) + `': '((?:[^'\\]|\\.)*)'`).FindStringSubmatch(string(b))
		if m == nil {
			return ""
		}
		return strings.ReplaceAll(m[1], `\'`, "'")
	}
	for _, kind := range []string{inventory.AttachedKey, inventory.AttachedUSB, inventory.AttachedPort, inventory.AttachedCard, inventory.AttachedTape,
		inventory.AttachedPrinter, inventory.AttachedUPS, inventory.AttachedProgram, inventory.AttachedChoice, inventory.AttachedCrypt, inventory.AttachedControl} {
		word, cut := attachedWord[kind], attachedCut[kind]
		if told := len(attachedAhead([]inventory.Attached{{Kind: kind, Name: "x"}})) > 0; told != (word != "") || told != (cut != "") {
			t.Errorf("%s: told before the cutover: %v, named %q, said %q", kind, told, word, cut)
		} else if !told {
			continue
		}
		if got := text("see.k." + kind); got != word {
			t.Errorf("%s is %q here and %q in the console", kind, word, got)
		}
		if got, want := text("role.attached."+kind), strings.ToUpper(cut[:1])+strings.Replace(cut[1:], "%s", "{what}", 1)+"."; got != want {
			t.Errorf("%s in the dialog:\n%s\nhere:\n%s", kind, got, want)
		}
	}
}
