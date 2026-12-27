package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// What an ordinary copy read of a Windows without a shadow copy is from between its
// start and its end, also where the end of a final copy would bring it to one moment.
// Whoever starts the new VM from it has to be told.
func TestACopyThatReadVolumesLiveIsNotOfOneMoment(t *testing.T) {
	const why = " (no shadow copy is made of it: it is exFAT)"
	for name, c := range map[string]struct {
		pass string
		note *ShadowNote
		live bool
	}{
		"every volume in the set":          {"writers", &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}}, false},
		"an older agent says nothing":      {"", nil, false},
		"one without a shadow copy":        {"writers", &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Live: []string{"F:" + why}, Settles: []string{"F:"}}, true},
		"its shadow copy does not last":    {"writers", &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Live: []string{"F:" + why}, Later: []string{"F:"}}, true},
		"an agent without shadow copies":   {"volumes", &ShadowNote{Mode: "volumes", Live: []string{"C: (switched off)", "D: (switched off)"}, Settles: []string{"C:", "D:"}}, true},
		"ordered so, all else in the set":  {passLive, &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}}, true},
		"ordered so, and nothing was said": {passLive, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			g := newGoneCase(t, "windows", "shutdown")
			g.with(func(m *Manager) {
				g.j.Shadow, g.j.Passes[0].Shadow, g.j.Passes[0].Seconds = c.note, c.pass, 90
			})
			l := g.offered()
			if l == nil || (l.DataTo != nil) != c.live || c.live && l.DataTo.Sub(l.DataAt) != 90*time.Second {
				t.Fatalf("the last copy: %+v", l)
			}
			if !c.live {
				return
			}
			if err := g.m.Action("erp", "start-from-copy", ""); err == nil || !strings.Contains(err.Error(), "as the source was between ") {
				t.Errorf("before the word: %v", err)
			}
			if err := g.m.Action("erp", "start-from-copy", "yes"); err != nil {
				t.Fatal(err)
			}
			g.adapted(true, goneAdapted)
			g.wait("the check names it", func() bool {
				r := g.j.Check.row(rowFromCopy)
				return r != nil && r.State == rowLook && strings.Contains(r.Text, "read while the source was running")
			})
		})
	}
}

// An agent that was told to make no shadow copies says so before the first copy: nothing
// is promised of a shadow copy set and of the writers that close the databases.
func TestAnAgentWithoutShadowCopiesIsNotPromisedThem(t *testing.T) {
	sql := inventory.Role{Kind: inventory.RoleSQL, Evidence: "service MSSQLSERVER", Stop: []string{"MSSQLSERVER"}, State: inventory.RoleRunning}
	src := &Node{Kind: "source", Machine: &inventory.Machine{Platform: "windows", OS: "Windows Server 2022", NoShadows: true}}
	for _, j := range []*Job{
		{},
		{SourceAfter: "shutdown"},
		{Shadow: &ShadowNote{Mode: "writers", Writers: []string{"SqlServerWriter"}}}, // by the agent that was there before
		{Params: map[string]string{"stop_services": "NTDS"}, GuestRoles: &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC, Stop: []string{"NTDS"}}, sql}}},
	} {
		for _, s := range []string{roleLineOf(j, sql, src.Machine), freezeInstead(j, src)} {
			if strings.Contains(s, "shadow copy set") || strings.Contains(s, "shadow copy of its own") || strings.Contains(s, "took part") || !strings.Contains(s, "makes no shadow copies (--no-snapshot)") {
				t.Errorf("%v, %+v: %s", j.Params, j.Shadow, s)
			}
		}
	}
	j := &Job{}
	if s := roleLineOf(j, sql, src.Machine); !strings.Contains(s, "arrive as after a power cut. The server repairs that at its first start") {
		t.Error(s)
	}
	// Stopped for the final copy, they are closed, however they are read.
	j.Params = map[string]string{"stop_services": "NTDS;MSSQLSERVER"}
	j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: inventory.RoleDC, Stop: []string{"NTDS"}}, sql}}
	if _, s := roleCover(j, src, sql, src.Machine); !strings.Contains(s, "closed when they are read") {
		t.Error(s)
	}
	src.Machine.NoShadows = false
	if s := freezeInstead(&Job{}, src); !strings.Contains(s, "one shadow copy set") {
		t.Error(s)
	}
}
