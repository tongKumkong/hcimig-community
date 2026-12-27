package source

import (
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// LicenceHosts reads from the licence files of a FlexNet server what its
// licences are bound to. files: the files, or folders with them, by their paths
// in the system; at leads to each ("" where it does not lie on these disks).
func LicenceHosts(files []string, host string, at func(string) string) []inventory.LicenceHost {
	var all []string
	for _, f := range files {
		p := at(f)
		if in, _ := filepath.Glob(filepath.Join(p, "*.[lL][iI][cC]")); p != "" && len(in) > 0 {
			all = append(all, in...)
		} else if p != "" {
			all = append(all, p)
		}
	}
	var out []inventory.LicenceHost
	seen := map[inventory.LicenceHost]bool{}
	for i, p := range all {
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() || i == 40 {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(f, 64<<10)) // the lines that are read stand at its head
		f.Close()
		hosts, _ := inventory.FlexNetHosts(string(b), host)
		for _, h := range hosts {
			if !seen[h] {
				seen[h] = true
				out = append(out, h)
			}
		}
	}
	return inventory.CleanHosts(out)
}

// liveHosts is LicenceHosts for the running system. A licence file may lie on
// storage of the network that does not answer: the inventory does not wait for
// that, and says what was read before.
var liveHosts = &hostsReader{wait: 3 * time.Second}

type hostsReader struct {
	wait time.Duration
	sync.Mutex
	busy bool
	last []inventory.LicenceHost
}

func (r *hostsReader) read(files []string, host string, at func(string) string) []inventory.LicenceHost {
	r.Lock()
	if r.busy {
		defer r.Unlock()
		return r.last
	}
	r.busy = true
	r.Unlock()
	done := make(chan struct{})
	go func() {
		got := LicenceHosts(files, host, at)
		r.Lock()
		r.busy, r.last = false, got
		r.Unlock()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(r.wait):
	}
	r.Lock()
	defer r.Unlock()
	return r.last
}
