package inventory

import (
	"reflect"
	"strings"
	"testing"
)

const (
	guidOffice   = "{6F1A2B3C-0001-4D4E-8F90-A1B2C3D4E5F6}"
	guidMachines = "{6F1A2B3C-0002-4D4E-8F90-A1B2C3D4E5F6}"
	guidListen   = "{6F1A2B3C-0003-4D4E-8F90-A1B2C3D4E5F6}"
	guidGone     = "{6F1A2B3C-0004-4D4E-8F90-A1B2C3D4E5F6}"
	guidTunnel   = "{6F1A2B3C-0005-4D4E-8F90-A1B2C3D4E5F6}"
)

// cardReg: a Windows with a card for the office, one for the machines, one that only
// listens and has no address, one that is no longer there, and the adapter of a tunnel.
func cardReg() winReg {
	r := winReg{}.devices(`[PCI\VEN_15AD&DEV_07B0\FF01] here
friendly=vmxnet3 Ethernet Adapter
mfg=VMware, Inc.
[PCI\VEN_15AD&DEV_07B0\FF02] here
friendly=vmxnet3 Ethernet Adapter #2
mfg=VMware, Inc.
[PCI\VEN_15AD&DEV_07B0\FF03] here
friendly=vmxnet3 Ethernet Adapter #3
mfg=VMware, Inc.
[PCI\VEN_8086&DEV_100F\OLD1] gone
friendly=Intel(R) PRO/1000 MT Network Connection
mfg=Intel
[ROOT\NET\0000] here
friendly=Example Tunnel Adapter
mfg=Example Tunnel`, true)
	for _, c := range [][4]string{
		{guidOffice, "Office", `PCI\VEN_15AD&DEV_07B0\FF01`, "192.0.2.10"}, {guidMachines, "Machines", `PCI\VEN_15AD&DEV_07B0\FF02`, "198.51.100.10"},
		{guidListen, "Mirror port", `PCI\VEN_15AD&DEV_07B0\FF03`, "0.0.0.0"}, {guidGone, "Old", `PCI\VEN_8086&DEV_100F\OLD1`, "192.0.2.9"},
		{guidTunnel, "Tunnel", `ROOT\NET\0000`, "203.0.113.5"}} {
		r.set(winNets+`\`+c[0]+`\Connection`, "Name", sz(c[1]))
		r.set(winNets+`\`+c[0]+`\Connection`, "PnpInstanceID", sz(c[2]))
		r.set(winIPs+`\`+c[0], "IPAddress", sz(c[3]))
	}
	return r
}

// Three channels of a server were bound to the card of the machines' network. Both
// addresses came back with the new VM and everything answered a ping, and the channels
// stayed silent: their settings named a card that was gone.
func TestProgramsThatNameOneCard(t *testing.T) {
	r := cardReg()
	r.set(`SOFTWARE\WOW6432Node\Example Automation\Bus\Names\ONLINE`, "Device", sz("vmxnet3 Ethernet Adapter #2.TCPIP.Auto.1"))
	r.set(`SOFTWARE\Example Backup\Agent\Settings`, "Nic", []byte("x"+strings.ToLower(guidOffice)))
	r.at(`SOFTWARE\Example Recorder\Capture\Devices\\Device\NPF_` + guidListen) // without an address: that is a choice as well
	// Those that list the cards have chosen none: all of them, or all with an address.
	r.at(`SOFTWARE\Example Scan\Engine\Adapters\` + guidOffice)
	r.at(`SOFTWARE\Example Scan\Engine\Adapters\` + guidMachines)
	r.set(`SOFTWARE\Example Stock\List`, "All", sz("vmxnet3 Ethernet Adapter", "vmxnet3 Ethernet Adapter #2", "vmxnet3 Ethernet Adapter #3"))
	// Windows' own, those of the card's maker, one that names a card that was gone long
	// before, and one that names an adapter that comes along.
	r.set(`SOFTWARE\Microsoft\Windows NT\CurrentVersion\NetworkCards\2`, "ServiceName", sz(guidOffice))
	r.set(`SOFTWARE\WOW6432Node\Microsoft\Example`, "Card", sz(guidOffice))
	r.set(`SOFTWARE\VMware, Inc.\Tools`, "Card", sz("vmxnet3 Ethernet Adapter #2"))
	r.set(`SOFTWARE\Example Old\Tool`, "Card", sz(guidGone))
	r.set(`SOFTWARE\Example Old\Tunnel`, "Card", sz(guidTunnel))
	got := WindowsCardChoices(r, LastRun(r))
	want := []Attached{{Kind: AttachedChoice, Name: `Example Automation\Bus`, On: "Machines"}, {Kind: AttachedChoice, Name: `Example Backup\Agent`, On: "Office"},
		{Kind: AttachedChoice, Name: `Example Recorder\Capture`, On: "Mirror port"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
	if s := AttachedNames(got); s != `Example Automation\Bus (Machines), Example Backup\Agent (Office), Example Recorder\Capture (Mirror port)` {
		t.Fatal(s)
	}
	if again := CleanAttached(got); !reflect.DeepEqual(again, want) {
		t.Fatalf("as it comes from another machine: %+v", again)
	}
	if got := WindowsCardChoices(r, nil); got != nil {
		t.Fatalf("nobody knows which cards are there: %+v", got)
	}

	// Where one card only has an address, a program that names it may as well list those
	// that have one. The one that names the card without an address has chosen it.
	r.set(winIPs+`\`+guidMachines, "IPAddress", sz("0.0.0.0"))
	r.at(winIPs + `\` + guidMachines).values["ipaddress"] = sz("0.0.0.0")
	if got := WindowsCardChoices(r, LastRun(r)); len(got) != 2 || got[0].On != "Machines" || got[1].On != "Mirror port" {
		t.Fatalf("one card with an address: %+v", got)
	}
	r.set(winIPs+`\`+guidMachines, "DhcpIPAddress", sz("198.51.100.77"))
	if got := WindowsCardChoices(r, LastRun(r)); len(got) != 3 {
		t.Fatalf("an address from DHCP: %+v", got)
	}
}

// VMware Tools keep a list of the cards that they have seen, and a card that was added
// later is not in it. Nobody chose that, and these tools do not stay on the new VM.
func TestTheToolsOfTheOldPlatformHaveNoChoice(t *testing.T) {
	r := winReg{}.devices(`[PCI\VEN_8086&DEV_100F\01] here
friendly=Intel(R) PRO/1000 MT Network Connection
mfg=Intel
[PCI\VEN_8086&DEV_100F\02] here
friendly=Intel(R) PRO/1000 MT Network Connection #2
mfg=Intel`, true)
	for i, g := range []string{guidOffice, guidMachines} {
		r.set(winNets+`\`+g+`\Connection`, "PnpInstanceID", sz(`PCI\VEN_8086&DEV_100F\0`+string(rune('1'+i))))
		r.set(winIPs+`\`+g, "IPAddress", sz("192.0.2.1"+string(rune('0'+i))))
	}
	r.set(`SOFTWARE\VMware, Inc.\VMware Tools\VMUpgradeHelper\Adapters\00:50:56:AA:BB:01`, "InterfaceGuid", sz(guidOffice))
	r.set(`SOFTWARE\VMware, Inc.\Example Desktop\Settings`, "Card", sz(guidMachines))
	if got := WindowsCardChoices(r, LastRun(r)); len(got) != 1 || got[0].Name != `VMware, Inc.\Example Desktop` {
		t.Fatalf("%+v", got)
	}
}

// The on-board cards of many servers are behind the bus driver of their maker. The USB card
// of a management controller is none that a program would list.
func TestCardsBehindTheirMakersBusDriver(t *testing.T) {
	r := winReg{}.devices(`[B06BDRV\L2ND&PCI_163914E4\01] here
friendly=Example NetXtreme II Client
mfg=Example Networks
[B06BDRV\L2ND&PCI_163914E4\02] here
friendly=Example NetXtreme II Client #2
mfg=Example Networks
[USB\VID_1234&PID_0001\03] here
friendly=Remote NDIS Compatible Device
mfg=Microsoft
[{1A3E09BE-1E45-494B-9174-D7385B45BBF5}\NVNET_DEV0373\04] here
friendly=Example nForce Networking Controller
mfg=Example Boards`, true)
	const guidBoard = "{44444444-5555-6666-7777-888888888888}"
	r.set(winNetClass+`\0009`, "NetCfgInstanceId", sz(guidBoard))
	r.set(winNetClass+`\0009`, "Characteristics", []byte{0x84, 0, 0, 0})
	for i, c := range [][2]string{{guidOffice, `B06BDRV\L2ND&PCI_163914E4\01`}, {guidMachines, `B06BDRV\L2ND&PCI_163914E4\02`}, {guidListen, `USB\VID_1234&PID_0001\03`}, {guidBoard, `{1A3E09BE-1E45-494B-9174-D7385B45BBF5}\NVNET_DEV0373\04`}} {
		r.set(winNets+`\`+c[0]+`\Connection`, "PnpInstanceID", sz(c[1]))
		r.set(winNets+`\`+c[0]+`\Connection`, "Name", sz("Card "+string(rune('1'+i))))
		r.set(winIPs+`\`+c[0], "IPAddress", sz("192.0.2.1"+string(rune('0'+i))))
	}
	r.set(`SOFTWARE\Example Automation\Bus`, "Device", sz("Example NetXtreme II Client #2"))
	r.set(`SOFTWARE\Example Stock\List`, "All", sz("Example NetXtreme II Client", "Example NetXtreme II Client #2", "Example nForce Networking Controller"))
	r.set(`SOFTWARE\Example Storage\Path`, "Interface", sz("Example nForce Networking Controller"))
	if s := AttachedNames(WindowsCardChoices(r, LastRun(r))); s != `Example Automation\Bus (Card 2), Example Storage\Path (Card 4)` {
		t.Fatal(s)
	}
}

// A machine with one card has nothing to choose, whatever its programs name.
func TestAProgramWithOneCardHasNoChoice(t *testing.T) {
	r := winReg{}.devices(`[PCI\VEN_15AD&DEV_07B0\FF01] here
friendly=vmxnet3 Ethernet Adapter`, true)
	r.set(winNets+`\`+guidOffice+`\Connection`, "PnpInstanceID", sz(`PCI\VEN_15AD&DEV_07B0\FF01`))
	r.set(`SOFTWARE\Example Automation\Bus`, "Device", sz("vmxnet3 Ethernet Adapter"))
	if got := WindowsCardChoices(r, LastRun(r)); got != nil {
		t.Fatalf("%+v", got)
	}
}

func TestWhichCardATextNames(t *testing.T) {
	first, second, tenth := winNIC{id: "6f1a", shown: "vmxnet3 ethernet adapter"}, winNIC{id: "6f1b", shown: "vmxnet3 ethernet adapter #2"}, winNIC{id: "6f1c", shown: "pv network device #1"}
	for _, c := range []struct {
		text                 string
		first, second, tenth bool
	}{
		{"vmxnet3 ethernet adapter", true, false, false}, {"vmxnet3 ethernet adapter [192.0.2.10]", true, false, false}, {"vmxnet3 ethernet adapter 192.0.2.10", true, false, false},
		{"vmxnet3 ethernet adapter #2", false, true, false}, {"vmxnet3 ethernet adapter #2.tcpip.1", false, true, false}, {"vmxnet3 ethernet adapter #21", false, false, false},
		{"vmxnet3 ethernet adapter #2; vmxnet3 ethernet adapter", true, true, false}, {`\network interface(vmxnet3 ethernet adapter _2)\bytes`, false, false, false},
		{"pv network device #1", false, false, true}, {"pv network device #10", false, false, false}, {`\device\npf_{6f1b}`, false, true, false}, {"", false, false, false},
	} {
		if first.in(c.text) != c.first || second.in(c.text) != c.second || tenth.in(c.text) != c.tenth {
			t.Errorf("%q: %v %v %v", c.text, first.in(c.text), second.in(c.text), tenth.in(c.text))
		}
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{{"VMware, Inc.", "VMware, Inc.", true}, {"RedHat", "Red Hat, Inc.", true}, {"Intel", "Intel(R) PRO/1000 MT Network Connection", true}, {"Red Lion", "Red Hat, Inc.", false},
		{"Network Example", "Intel(R) PRO/1000 MT Network Connection", false}, {"", "Intel", false}, {"Intel", "", false}} {
		if sameMaker(c.a, c.b) != c.same {
			t.Errorf("%q and %q: %v", c.a, c.b, !c.same)
		}
	}
}

// A registry that is damaged can lead in a circle.
func TestTheWalkThroughTheSettingsEnds(t *testing.T) {
	n, left := 0, 1000
	eachSetting(circle{}, `SOFTWARE\Example`, 0, &left, func(string) { n++ })
	if n == 0 || n > 1000+settingsDeep {
		t.Fatal(n)
	}
}

type circle struct{}

func (circle) Keys(string) []string        { return []string{"a", "b"} }
func (circle) Names(string) []string       { return nil }
func (circle) Value(string, string) []byte { return nil }
