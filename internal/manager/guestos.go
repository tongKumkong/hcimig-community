package manager

// The name of the system of a source read through its platform.
//
// A reader through a platform (vSphere, Hyper-V, Nutanix, SCP, HCI) knows
// only the guest type the platform was given for the VM, set by a person
// when the VM was made: vSphere 6.5 calls a Windows Server 2022 VM "Windows
// Server 2016" (the lab, 2026-12-11). Once the boot image in the new VM has
// looked at the copied disks (roles.go, rolesFromLook), what the system
// calls itself there is taken instead (probe-guest: for Windows the year
// from the build), and the platform's words are kept beside it
// (inventory.Machine.PlatformOS).

import (
	"fmt"
	"reflect"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// osFromLook takes the system's name from a look at the copied disks.
// m.mu held.
func (m *Manager) osFromLook(j *Job, src *Node, g *inventory.GuestLook) {
	if src == nil || src.Machine == nil || g == nil || g.OS == "" || (g.Platform != "windows" && g.Platform != "linux") || !platform.IsAgentless(src.Machine.Platform) {
		return
	}
	if src.SeenOS == g.OS {
		return
	}
	said := src.Machine.OS
	if src.Machine.PlatformOS != "" {
		said = src.Machine.PlatformOS
	}
	src.SeenOS = g.OS
	src.Machine = seenOS(src, src.Machine)
	if said != g.OS {
		j.logStep(trace.Info, "guest.look", trace.PhOK, fmt.Sprintf("the copied disks say the system is %q; the source platform calls it %q. hcimig names it by the disks from now on", g.OS, said), trace.F{"os": g.OS, "platform_os": said})
	}
}

// vlansFromLook takes the VLANs that a Linux has on its cards from a look at the copied disks.
// m.mu held.
func (m *Manager) vlansFromLook(j *Job, src *Node, g *inventory.GuestLook) {
	if src == nil || src.Machine == nil || g.Facts == nil || g.Facts.Within == nil || !platform.IsAgentless(src.Machine.Platform) || reflect.DeepEqual(src.SeenWithin, g.Facts.Within) {
		return
	}
	src.SeenWithin = g.Facts.Within
	src.Machine = seenOS(src, src.Machine)
	m.sayNets(j)
}

// osFromAdapt takes the system's name from what the cutover's adaptation
// found in the guest, for a source read through its platform, the same way
// as from a look: one rule everywhere (the platform's words, "2016 or
// later", until the disks were looked at; what was found there after). The
// lab, 2026-12-11: the adaptation found "Windows Server 2022 Standard", the
// report and its CSV still said "Windows Server 2016 or later". m.mu held.
func (m *Manager) osFromAdapt(j *Job, src *Node, a *osAdapt) {
	if a == nil || a.OSName == "" || (a.System != "windows" && a.System != "linux") {
		return
	}
	m.osFromLook(j, src, &inventory.GuestLook{Platform: a.System, OS: a.OSName})
}

// adaptedOS: what the adaptation of j's last good final copy found the
// system to be ("" when it found nothing).
func adaptedOS(j *Job) string {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		p := &j.Passes[i]
		if !p.Final || !p.OK {
			continue
		}
		if a := adaptOf(p); a.OSName != "" && (a.System == "windows" || a.System == "linux") {
			return a.OSName
		}
		return ""
	}
	return ""
}

// seenOS: the machine as a reader reported it, with what its copied disks said
// when they were looked at: its name, since when it waits for a restart
// (restartwait.go), its VLANs, and what it starts by itself at certain times. mc is
// not changed.
func seenOS(n *Node, mc *inventory.Machine) *inventory.Machine {
	if n == nil || mc == nil || !platform.IsAgentless(mc.Platform) {
		return mc
	}
	c := *mc
	c.RestartWaitSince, c.Scheduled = n.SeenWait, n.SeenScheduled
	c.NICs = n.SeenWithin.OnCards(mc.NICs, func(i int) bool {
		has := mc.NICs[i].Carries
		if o := n.Origin; has == nil && o != nil && len(o.Carries) == len(mc.NICs) {
			has = o.Carries[i]
		}
		return has != nil && has.Tagged != ""
	})
	if n.SeenOS == "" || mc.OS == n.SeenOS {
		return &c
	}
	if c.PlatformOS == "" {
		c.PlatformOS = mc.OS
	}
	c.OS = n.SeenOS
	c.Notes = nil
	for _, note := range mc.Notes {
		if !strings.HasPrefix(note, inventory.NotNamed) {
			c.Notes = append(c.Notes, note)
		}
	}
	return &c
}
