package addrlook

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestKnownOn(t *testing.T) {
	const table = `IP address       HW type     Flags       HW address            Mask     Device
192.0.2.254      0x1         0x2         02:00:00:00:00:fe     *        ens18
192.0.2.10       0x1         0x2         02:00:00:00:00:10     *        ens18
192.0.2.10       0x1         0x2         02:00:00:00:00:77     *        ens19
192.0.2.11       0x1         0x0         00:00:00:00:00:00     *        ens18
192.0.2.12       0x1         0x6         02:00:00:00:00:12     *        ens18
192.0.2.13       0x20        0x2         80:00:02:08:fe:80:00:00:00:00:00:00:00:00:00:00:00:00:00:13     *        ens18
`
	var ips []net.IP
	for _, ip := range []string{"192.0.2.10", "192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.14"} {
		ips = append(ips, net.ParseIP(ip))
	}
	got := knownOn(table, "ens18", ips)
	if len(got) != 1 || got["192.0.2.10"].String() != "02:00:00:00:00:10" {
		t.Errorf("held: %v; want only 192.0.2.10 with its MAC address on that card: the others are not known, fixed by a person or not asked for", got)
	}
	if got := knownOn("", "ens18", ips); len(got) != 0 {
		t.Errorf("without a table: %v", got)
	}
}

// A source with two cards on one network, each with an address, answers on both for either. What
// it hears from the new VM must go on arriving after the look. On real interfaces, as
// TestAskInAVLAN, but with a second machine: in a container with --privileged, or as root with
//
//	unshare -n -m env HCIMIG_LINE=1 ./addrlook.test -test.v -test.run TestALook
func TestALookLeavesTheConnectionToTheSourceAlone(t *testing.T) {
	if os.Getenv("HCIMIG_LINE") == "" {
		t.Skip("needs a container that may make interfaces")
	}
	run := func(c ...string) string {
		out, err := exec.Command(c[0], c[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v %s", strings.Join(c, " "), err, out)
		}
		return string(out)
	}
	src := exec.Command("unshare", "-n", "sleep", "60")
	if err := src.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { src.Process.Kill(); src.Wait() }()
	time.Sleep(300 * time.Millisecond)
	pid := strconv.Itoa(src.Process.Pid)
	for _, c := range []string{"link add lk0 type bridge", "link set lk0 up",
		"link add lkn type veth peer name lkn0", "link add lks type veth peer name lks0", "link add lkt type veth peer name lkt0",
		"link set lkn0 master lk0", "link set lks0 master lk0", "link set lkt0 master lk0",
		"link set lkn0 up", "link set lks0 up", "link set lkt0 up", "link set lks netns " + pid, "link set lkt netns " + pid,
		"addr add 192.0.2.156/24 dev lkn", "addr add 198.51.100.156/24 dev lkn", "link set lkn up"} {
		run(append([]string{"ip"}, strings.Fields(c)...)...)
	}
	defer exec.Command("ip", "link", "del", "lk0").Run()
	in := []string{"nsenter", "-t", pid, "-n"}
	for _, c := range []string{"ip addr add 192.0.2.242/24 dev lks", "ip addr add 198.51.100.242/24 dev lkt", "ip link set lks up", "ip link set lkt up",
		"sysctl -q -w net.ipv4.conf.lks.rp_filter=1 net.ipv4.conf.lkt.rp_filter=1"} {
		run(append(append([]string(nil), in...), strings.Fields(c)...)...)
	}
	peer := exec.Command(in[0], append(in[1:], "/proc/self/exe", "-test.run", "^TestTheSourceOfThatLook$")...)
	peer.Args[len(in)] = os.Args[0]
	var to []net.Conn
	var asked []net.IP
	var ls []net.Listener
	for _, ip := range []string{"192.0.2.156", "198.51.100.156"} {
		l, err := net.Listen("tcp", ip+":7443")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		ls = append(ls, l)
	}
	peer.Env = append(os.Environ(), "HCIMIG_LOOK_SOURCE=192.0.2.156:7443 198.51.100.156:7443")
	if err := peer.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { peer.Process.Kill(); peer.Wait() }()
	for _, l := range ls {
		l.(*net.TCPListener).SetDeadline(time.Now().Add(10 * time.Second))
		c, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		to, asked = append(to, c), append(asked, c.RemoteAddr().(*net.TCPAddr).IP)
	}
	heard := func(when string) {
		for i, c := range to {
			b := make([]byte, 1)
			c.SetDeadline(time.Now().Add(3 * time.Second))
			c.Write([]byte("x"))
			if _, err := c.Read(b); err != nil {
				t.Errorf("%s, what is sent to the source at %v does not arrive: %v", when, asked[i], err)
			}
		}
	}
	heard("before the look")
	time.Sleep(1500 * time.Millisecond) // for the first second the kernel keeps what it has just learned
	i, err := net.InterfaceByName("lkn")
	if err != nil {
		t.Fatal(err)
	}
	got, err := System().Ask(Card{Name: "lkn", MAC: i.HardwareAddr}, asked, 3, 900*time.Millisecond)
	if err != nil || len(got) != 2 {
		t.Fatalf("the source answers with %v, %v", got, err)
	}
	time.Sleep(200 * time.Millisecond) // its second card answers too
	heard("after the look")
	if b, _ := os.ReadFile("/proc/net/arp"); len(knownOn(string(b), "lkn", asked)) != 2 {
		t.Errorf("the MAC addresses stay fixed after the look:\n%s", b)
	}
}

// The source in the test above, a process in a network of its own: it sends back what it hears.
func TestTheSourceOfThatLook(t *testing.T) {
	to := strings.Fields(os.Getenv("HCIMIG_LOOK_SOURCE"))
	if len(to) == 0 {
		t.Skip("part of TestALookLeavesTheConnectionToTheSourceAlone")
	}
	done := make(chan bool)
	for _, a := range to {
		c, err := net.DialTimeout("tcp", a, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			b := make([]byte, 1)
			for {
				if _, err := c.Read(b); err != nil {
					done <- true
					return
				}
				c.Write(b)
			}
		}()
	}
	for range to {
		<-done
	}
}
