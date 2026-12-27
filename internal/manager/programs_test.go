package manager

import (
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// hcimig's list of applications is never complete: what serves other
// machines and is on no list is named, so that no line means nothing found.
func TestProgramsWithoutAdviceAreNamed(t *testing.T) {
	roles := inventory.GuestFacts{Procs: []string{"postgres"}}.Roles()
	line := func(listens []inventory.Listen) (out string) {
		for _, l := range Preflight(&inventory.Machine{Platform: "linux", Roles: roles, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}}, NICs: []inventory.NIC{{Name: "eth0"}}, Listens: listens}) {
			if strings.Contains(l, "no advice of its own") {
				out += l
			} else if l != "no problems found" && !strings.HasPrefix(l, "this machine runs PostgreSQL (") {
				t.Errorf("also said: %q", l)
			}
		}
		return out
	}
	own := []inventory.Listen{{Port: 22, By: "sshd", Unit: "sshd.service"}, {Port: 2049}, {Port: 5432, By: "postgres", Unit: "postgresql.service"}}
	if l := line(own); l != "" {
		t.Errorf("a system's own programs and a known database: %q", l)
	}
	if l := line(append(own, inventory.Listen{Port: 3306, By: "mysqld"})); !strings.Contains(l, "other machines use: mysqld, port 3306.") {
		t.Errorf("a database that no role tells of: %q", l)
	}
	if l := line(append(own, inventory.Listen{Port: 8080, By: "java", Unit: "shop.service"}, inventory.Listen{Port: 9000, By: "minio"}, inventory.Listen{Port: 9001, By: "node", Unit: "session-4.scope"})); !strings.Contains(l, "which other machines use: shop.service (java, port 8080); minio, port 9000; node, port 9001. After the cutover") {
		t.Errorf("%q", l)
	}
	var many []inventory.Listen
	for i := 0; i < programsMost+3; i++ {
		many = append(many, inventory.Listen{Port: 8000 + i, By: fmt.Sprintf("app%d", i)})
	}
	if l := line(many); !strings.Contains(l, "app7, port 8007; 3 more. After") {
		t.Errorf("many: %q", l)
	}
}

// Windows' own services that others depend on: what the source gives out
// after the final copy, the new VM does not know, and that is said with the
// service to stop.
func TestServicesThatHandSomethingOut(t *testing.T) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine.Platform = "windows"
	for service, want := range map[string][]string{
		"DHCPServer": {"has the role DHCP server", "gives them to other machines as well", "(DHCPServer)"},
		"CertSvc":    {"has the role certificate authority", "cannot be revoked there", "(CertSvc)"},
		"WINS":       {"has the role WINS server", "its replication partners remember the numbers", "(WINS)"},
		"ADAM_shop":  {"has the role AD LDS (shop)", "the other servers of its configuration set remember the numbers", "(ADAM_shop)"},
	} {
		roles := inventory.GuestFacts{ProductType: "ServerNT", Services: []string{service}}.Roles()
		src.Machine.Roles = roles
		j.GuestRoles, j.Params = &GuestRoles{Roles: roles, From: "source"}, map[string]string{}
		line := roleLineOf(j, roles[0], src.Machine)
		for _, w := range append(want, "Services to stop for the final copy", "Do not start the source again") {
			if !strings.Contains(line, w) {
				t.Errorf("%s: the check before starting lacks %q: %s", service, w, line)
			}
		}
		if r, _ := m.cutoverRoles(j); len(r) != 1 || !strings.Contains(r[0].Note, "the new VM does not have. Have it stopped for the final copy") {
			t.Errorf("%s: the dialog: %+v", service, r)
		}
		j.Params["stop_services"] = service
		if r, _ := m.cutoverRoles(j); len(r) != 1 || !strings.Contains(r[0].Note, "stopped on the source for the final copy") {
			t.Errorf("%s, stopped: %+v", service, r)
		}
	}
}
