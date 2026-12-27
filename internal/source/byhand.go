package source

// What runs on this machine now and does not come back with its next start.
//
// A server that has run for years runs things that somebody once started by
// hand. A migration is a restart: they are gone, and the migration is blamed.
// So the agent looks for them while the source runs. It only reads: systemd is
// asked what it would start, Docker's own files say what it starts again, on
// Windows the registry. Named is what serves a port, a container, a file
// system, and a service of the machine's own programs that has run for an
// hour (ran.go): not every small part of the system that is not enabled.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
)

const (
	// byHandMost: how many are told.
	byHandMost = 24
	// byHandAge: how long a container has run before it is named: those of a
	// build server come and go.
	byHandAge = time.Hour
)

// runsByHand: what is found below root ("/": this machine). listens: the
// ports it serves; show asks systemd ("systemctl show" with these words), nil
// where there is none. On a node of a cluster nothing is said: there the
// cluster starts and mounts, and the units are left disabled on purpose.
func runsByHand(root string, listens []inventory.Listen, show func(args ...string) string, now time.Time, up time.Duration) []inventory.ByHand {
	if ofCluster(root) {
		return nil
	}
	out := unitsByHand(listens, show)
	if show != nil {
		out = moreByHand(out, unitsRun(root, show, up, nil), func(n string) (string, string) { return n, "systemctl enable " + n })
	}
	out = append(out, containersByHand(root, now)...)
	out = append(out, mountsByHand(root)...)
	if len(out) > byHandMost {
		out = out[:byHandMost]
	}
	return out
}

// moreByHand adds to out the services of l that are set to start by hand and are
// not in it: they serve no port. Those of l keep their name as a service: the new VM
// can start them.
func moreByHand(out []inventory.ByHand, l []ran, say func(name string) (what, fix string)) []inventory.ByHand {
	runs, said := map[string]bool{}, map[string]bool{}
	for _, r := range l {
		runs[r.name] = r.hand
	}
	for i, h := range out {
		if said[h.Service] = true; !runs[h.Service] {
			out[i].Service = ""
		}
	}
	for _, r := range l {
		if r.hand && !said[r.name] {
			what, fix := say(r.name)
			out = append(out, inventory.ByHand{What: what, Fix: fix, Service: r.name})
		}
	}
	return out
}

// unitsByHand: the programs behind these ports that systemd would not start.
func unitsByHand(listens []inventory.Listen, show func(args ...string) string) (out []inventory.ByHand) {
	if show == nil {
		return nil
	}
	ports, ask := map[string]string{}, []string{}
	for _, p := range inventory.Programs(listens) {
		switch {
		case p.Unit == "", strings.HasPrefix(p.By, "sshd"):
			// A container's, or a port that somebody's SSH login forwards.
		case strings.HasSuffix(p.Unit, ".scope"):
			out = append(out, inventory.ByHand{What: "a program started in somebody's login (" + p.Named() + ")", Fix: "give it a service of its own"})
		case ports[p.Unit] != "":
			ports[p.Unit] += "; " + p.Named()
		default:
			ports[p.Unit] = p.Named()
			ask = append(ask, p.Unit)
		}
	}
	if len(ask) == 0 {
		return out
	}
	for _, p := range unitsShown(show, nil, ask) {
		if n := p["Id"]; ports[n] != "" && !startsWithSystem(p) {
			h := inventory.ByHand{What: n + " (" + ports[n] + ")", Fix: "systemctl enable " + n, Service: n}
			if !startable(p) {
				h.Fix, h.Service = "give it a service of its own", "" // there is nothing to enable
			}
			out = append(out, h)
		}
	}
	return out
}

// unitsShown asks systemd how these units are started, and more of what it knows.
func unitsShown(show func(args ...string) string, more, units []string) []map[string]string {
	ask := func(units []string, what ...string) (out []map[string]string) {
		args := []string{"show", "-p", "Id"}
		for _, w := range what {
			args = append(args, "-p", w)
		}
		for _, b := range strings.Split(show(append(args, units...)...), "\n\n") {
			p := map[string]string{}
			for _, l := range strings.Split(b, "\n") {
				if k, v, ok := strings.Cut(l, "="); ok {
					p[k] = strings.TrimSpace(v)
				}
			}
			out = append(out, p)
		}
		return out
	}
	out := ask(units, append(append([]string{"UnitFileState", "SourcePath"}, broughtBy...), more...)...)
	// The systemctl of RHEL 7 ends at the first of many units when it does not know
	// what it is asked for. So what came later (249) is asked for by itself, and only
	// where it still matters.
	var rest []string
	for _, p := range out {
		if n := p["Id"]; n != "" && !startsWithSystem(p) {
			rest = append(rest, n)
		}
	}
	if len(rest) > 0 {
		by := map[string]string{}
		for _, p := range ask(rest, upheldBy) {
			by[p["Id"]] = p[upheldBy]
		}
		for _, p := range out {
			p[upheldBy] = by[p["Id"]]
		}
	}
	return out
}

// broughtBy: a unit that is not enabled is started all the same by another
// one that stands in one of these, or in upheldBy.
var broughtBy = []string{"WantedBy", "RequiredBy", "BoundBy", "TriggeredBy"}

const upheldBy = "UpheldBy"

// servicesByHand: on Windows, the programs behind these ports that it would
// not start. look: a service's start type, and whether an event starts it;
// needed: does a service that starts with Windows depend on it? desk: is a program
// in somebody's session to be named? (deskwork.go) others: the services that run
// (ran.go).
func servicesByHand(listens []inventory.Listen, look func(name string) (start uint32, event bool), needed func(name string) bool, desk func(program string) bool, others []ran) (out []inventory.ByHand) {
	const manual = 3
	said := map[string]bool{} // one program in the sessions of many people
	line := map[string]int{}  // a service's place in out: more than one program can serve ports for it
	for _, p := range inventory.Programs(listens) {
		if p.Unit == "" {
			continue
		}
		if strings.HasPrefix(p.Unit, "session-") {
			if !said[p.By] && desk(p.By) {
				said[p.By] = true
				out = append(out, inventory.ByHand{What: "a program in somebody's session (" + p.Named() + ")", Fix: ownService, Desk: p.By})
			}
			continue
		}
		if i, ok := line[p.Unit]; ok {
			out[i].What = strings.TrimSuffix(out[i].What, ")") + "; " + p.Named() + ")"
		} else if start, event := look(p.Unit); start == manual && !event && !needed(p.Unit) {
			line[p.Unit] = len(out)
			out = append(out, inventory.ByHand{What: "service " + p.Unit + " (" + p.Named() + ")", Fix: autoFix, Service: p.Unit})
		}
	}
	out = moreByHand(out, others, func(n string) (string, string) { return "service " + n, autoFix })
	if len(out) > byHandMost {
		out = out[:byHandMost]
	}
	return out
}

const autoFix = "set its start type to automatic"

// startsWithSystem: does systemd start this unit by itself? Only a plain
// "no" counts as one: "static" and "indirect" units are started by ways that
// this does not see. "generated" is an init script; an older systemd calls
// that one, and a unit without a file, "bad" or nothing.
func startsWithSystem(p map[string]string) bool {
	switch p["UnitFileState"] {
	case "disabled", "transient", "linked", "generated", "bad", "":
	default:
		return true
	}
	for _, by := range broughtBy {
		if p[by] != "" {
			return true
		}
	}
	return p[upheldBy] != ""
}

// dockerWords: the words of the units and scripts of this system that have to
// do with Docker. The usual unit for a container leaves Docker's own restart
// policy at "no".
func dockerWords(root string) (words []string) {
	for _, p := range []string{"etc/systemd/system/*.service", "etc/systemd/system/*.service.d/*.conf", "usr/lib/systemd/system/*.service", "lib/systemd/system/*.service",
		"etc/init.d/*", "etc/rc.local", "etc/rc.d/rc.local", "etc/crontab", "etc/cron.d/*", "var/spool/cron/*", "var/spool/cron/crontabs/*"} {
		files, _ := filepath.Glob(filepath.Join(root, p))
		for _, f := range files {
			if st, err := os.Stat(f); err != nil || !st.Mode().IsRegular() || st.Size() > 1<<20 {
				continue
			}
			if t := readSmall(f); strings.Contains(t, "docker") {
				words = append(words, strings.FieldsFunc(t, func(r rune) bool { return strings.ContainsRune(" \t\r\n\"'=;", r) })...)
			}
		}
	}
	return words
}

// startedBy: is a container of this name, or of the compose project in this
// folder, named by one of these words?
func startedBy(words []string, name, project string) bool {
	for _, w := range words {
		if w == name || project != "" && (w == project || strings.HasPrefix(w, project+"/")) {
			return true
		}
	}
	return false
}

// orchestrated: the labels of containers that something else starts again.
var orchestrated = []string{"io.kubernetes.", "com.docker.swarm.", "com.hashicorp.nomad.", "com.amazonaws.ecs."}

// containersByHand: the running containers that Docker does not start again
// (its default), and nothing else either.
func containersByHand(root string, now time.Time) (out []inventory.ByHand) {
	dir := "/var/lib/docker"
	var daemon struct {
		Root  string `json:"data-root"`
		Graph string `json:"graph"` // its name before Docker 17.05
	}
	if json.Unmarshal([]byte(readSmall(filepath.Join(root, "etc/docker/daemon.json"))), &daemon) == nil {
		if daemon.Graph != "" {
			dir = daemon.Graph
		}
		if daemon.Root != "" {
			dir = daemon.Root
		}
	}
	files, _ := filepath.Glob(filepath.Join(root, dir, "containers/*/config.v2.json"))
	if len(files) == 0 {
		return nil
	}
	words := dockerWords(root)
next:
	for _, f := range files {
		var c struct {
			Name  string
			State struct {
				Running   bool
				StartedAt time.Time
			}
			Config struct {
				Image  string
				Labels map[string]string
			}
		}
		var h struct {
			RestartPolicy struct{ Name string }
			AutoRemove    bool
		}
		if json.Unmarshal([]byte(readSmall(f)), &c) != nil || !c.State.Running || now.Sub(c.State.StartedAt) < byHandAge ||
			json.Unmarshal([]byte(readSmall(filepath.Join(filepath.Dir(f), "hostconfig.json"))), &h) != nil {
			continue
		}
		name := strings.TrimPrefix(c.Name, "/")
		if p := h.RestartPolicy.Name; p != "" && p != "no" || name == "" || startedBy(words, name, c.Config.Labels["com.docker.compose.project.working_dir"]) {
			continue
		}
		for l := range c.Config.Labels {
			for _, o := range orchestrated {
				if strings.HasPrefix(l, o) {
					continue next
				}
			}
		}
		b := inventory.ByHand{What: "container " + name + " (" + c.Config.Image + ")", Fix: "docker update --restart unless-stopped " + name}
		if h.AutoRemove {
			b.Fix = "make it anew without --rm, with a restart policy" // Docker refuses to change the policy of such a one
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].What < out[j].What })
	return out
}

// diskOrShare: the file systems worth a word; the others are the system's own.
var diskOrShare = map[string]bool{"ext2": true, "ext3": true, "ext4": true, "xfs": true, "btrfs": true, "jfs": true, "reiserfs": true,
	"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "ceph": true, "fuse.glusterfs": true, "fuse.sshfs": true}

// mountsByHand: the mounted file systems that no line of /etc/fstab and no
// unit names.
func mountsByHand(root string) (out []inventory.ByHand) {
	known := map[string]bool{"/": true, "/usr": true} // mounted before the system runs
	for _, l := range strings.Split(readSmall(filepath.Join(root, "etc/fstab")), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && !strings.HasPrefix(f[0], "#") {
			known[mountName(f[1])] = true
		}
	}
	var auto []string // mount points that the automounter watches
	type mount struct{ at, dev, id string }
	var found []mount
	rootID := ""                // the file system of "/": an image-based system shows it a second time
	shares := map[string]bool{} // by mount id
	for _, l := range strings.Split(readSmall(filepath.Join(root, "proc/self/mountinfo")), "\n") {
		f := strings.Fields(l) // id parent dev root mountpoint options [optional ...] - type source options
		k := 6
		for k < len(f) && f[k] != "-" {
			k++
		}
		if k+2 >= len(f) {
			continue
		}
		at, typ := mountName(f[4]), f[k+1]
		if typ == "autofs" {
			auto = append(auto, at)
		}
		if at == "/" {
			rootID = f[2]
		}
		shares[f[0]] = strings.HasPrefix(typ, "nfs") || typ == "cifs" || typ == "smb3"
		if shares[f[0]] && shares[f[1]] {
			continue // the kernel mounts by itself what the server has below a share
		}
		// Another root than "/" is a folder shown a second time, on Btrfs a
		// subvolume when the options name it so.
		if diskOrShare[typ] && (f[3] == "/" || k+3 < len(f) && strings.Contains(","+f[k+3]+",", ",subvol="+f[3]+",")) {
			found = append(found, mount{at, mountName(f[k+2]), f[2]})
		}
	}
next:
	for _, m := range found {
		if known[m.at] || m.id == rootID || inventory.MountsItself(m.at+"/") || unitFileOf(root, m.at) {
			continue
		}
		for _, a := range auto {
			if m.at == a || strings.HasPrefix(m.at, a+"/") {
				continue next
			}
		}
		known[m.at] = true
		out = append(out, inventory.ByHand{What: "file system " + m.at + " (" + m.dev + ")", Fix: "a line in /etc/fstab"})
	}
	return out
}

// mountName: a name as /etc/fstab and mountinfo write it, with \040 for a
// blank.
func mountName(s string) string {
	s = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(s)
	if len(s) > 1 {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}

// unitFileOf: has systemd a file for this mount (data-pg\x2dmain.mount for
// /data/pg-main)?
func unitFileOf(root, at string) bool {
	var b strings.Builder
	for i, c := range []byte(strings.Trim(at, "/")) {
		switch {
		case c == '/':
			b.WriteByte('-')
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == ':', c == '_', c == '.' && i > 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x%02x`, c)
		}
	}
	for _, d := range []string{"etc/systemd/system", "run/systemd/system", "run/systemd/generator", "run/systemd/generator.late", "usr/lib/systemd/system", "lib/systemd/system"} {
		if _, err := os.Stat(filepath.Join(root, d, b.String()+".mount")); err == nil {
			return true
		}
	}
	return false
}

// notMounted: where a line of /etc/fstab mounts something at every start, and nothing is
// mounted now, as that file writes it: a line written since the last start, a mistake in
// it, a disk that was taken away. The machine works without it. Its next start tries the
// line again, and one that fails stops a Linux in its repair shell: the new VM is to
// start as this machine works now (finalize.sh, fix_absent). A share of another machine
// stops no start, and on a node of a cluster the cluster mounts.
func notMounted(root string) (out []string) {
	if ofCluster(root) {
		return nil
	}
	now := map[string]bool{}
	for _, l := range strings.Split(readSmall(filepath.Join(root, "proc/self/mountinfo")), "\n") {
		if f := strings.Fields(l); len(f) > 4 {
			now[mountName(f[4])] = true
		}
	}
	if len(now) == 0 {
		return nil // the kernel did not say it
	}
next:
	for _, l := range strings.Split(readSmall(filepath.Join(root, "etc/fstab")), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 || strings.HasPrefix(f[0], "#") || !strings.HasPrefix(f[1], "/") || f[2] == "swap" || shareTypes[f[2]] {
			continue
		}
		if len(f) > 3 {
			for _, o := range strings.Split(f[3], ",") {
				if o == "noauto" || o == "nofail" || o == "nobootwait" || o == "_netdev" || strings.HasSuffix(o, "systemd.automount") {
					continue next
				}
			}
		}
		at := mountName(f[1])
		switch real := strings.TrimPrefix(InRoot(root, at, false), strings.TrimSuffix(root, "/")); {
		case now[at] || now[real]:
		case at == "/" || at == "/boot" || at == "/boot/efi" || at == "/efi" || at == "/usr" || at == "/var": // the adaptation looks after these itself
		default:
			out = append(out, f[1])
		}
	}
	return out
}

// shareTypes: what another machine serves.
var shareTypes = map[string]bool{"nfs": true, "nfs4": true, "cifs": true, "smb3": true, "smbfs": true, "ceph": true, "glusterfs": true, "lustre": true,
	"fuse.glusterfs": true, "fuse.sshfs": true, "sshfs": true, "davfs": true, "9p": true, "beegfs": true, "ncpfs": true}

// ofCluster: a cluster starts and mounts here, and moves addresses between its nodes.
func ofCluster(root string) bool {
	for _, p := range []string{"etc/corosync/corosync.conf", "etc/cluster/cluster.conf", "etc/VRTSvcs/conf/config/main.cf", "opt/nec/clusterpro/etc/clp.conf", "opt/LifeKeeper/config"} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			return true
		}
	}
	// Oracle's own is on a single server with ASM too, and says there that it is alone.
	b, _ := os.ReadFile(filepath.Join(root, "etc/oracle/ocr.loc"))
	return strings.Contains(strings.ToLower(string(b)), "local_only=false")
}
