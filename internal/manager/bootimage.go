package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"hcimig/internal/dest"
)

// siteImage is what destination drivers upload as the boot image of new
// VMs: the hcimig ISO with this manager's address, certificate fingerprint
// and enrolment secret written into its configuration slot.
//
// The name carries a short hash of exactly those values and of the base
// image, so an image left on a datastore by an earlier manager (other
// address, other certificate, other secret, older build) is never mistaken
// for the right one: a different content has a different name.
//
// The size is that of the base image (the slot is overwritten in place),
// so a driver can ask the destination whether it already has the image
// before it is opened; opening streams it from disk instead of reading
// the ~200 MB into memory.
//
// It carries the current generation of the new VMs' key (credentials.go):
// it is uploaded by the manager to a destination and never offered for
// download. Called by the drivers (dest.SetSiteImage), m.mu not held.
func (m *Manager) siteImage() (*dest.Image, error) {
	m.mu.Lock()
	key := m.receiverKey().Key
	m.mu.Unlock()
	return m.siteImageWith(key)
}

// siteImageWith: the destination image that carries this key.
func (m *Manager) siteImageWith(key string) (*dest.Image, error) {
	base := filepath.Join(m.cfg.DistDir, "hcimig-boot.iso")
	fi, err := os.Stat(base)
	if err != nil {
		return nil, fmt.Errorf("base image not found in %s: %v", m.cfg.DistDir, err)
	}
	// The public address is part of the name only when the image carries
	// one, so a manager without other sites keeps the names it had.
	id := fmt.Sprintf("%s|%s|%d|%d|%s", m.ManagerURL(), key, fi.Size(), fi.ModTime().UnixNano(), m.cfg.Version)
	if p := m.imagePublicURL(); p != "" {
		id += "|" + p
	}
	if p := m.ipURL(); p != "" {
		id += "|" + p
	}
	return m.namedImage(base, id, fi.Size(), map[string]string{"enroll": key}), nil
}

// namedImage: the base image with extra in its slot; its name stands for id, which says
// everything that is in it.
func (m *Manager) namedImage(base, id string, size int64, extra map[string]string) *dest.Image {
	h := sha256.Sum256([]byte(id))
	return &dest.Image{Name: "hcimig-site-" + hex.EncodeToString(h[:5]) + ".iso", Size: size,
		Open: func() (io.ReadCloser, error) { return m.siteISOStream(base, extra) },
		With: func(more map[string]string) *dest.Image {
			all := map[string]string{}
			for k, v := range extra {
				all[k] = v
			}
			for k, v := range more {
				all[k] = v
			}
			js, _ := json.Marshal(more)
			return m.namedImage(base, id+"|"+string(js), size, all)
		}}
}

// slotJSON is the configuration written into the image's slot. It holds no
// credential unless extra names one ("enroll"): the new VMs' key for the
// destination image, a code for everything a person downloads.
func (m *Manager) slotJSON(extra map[string]string) ([]byte, error) {
	cfg := map[string]string{"manager": m.ManagerURL()}
	for k, v := range extra {
		if v != "" {
			cfg[k] = v
		}
	}
	// A machine started from the image as a new VM or as a source may sit
	// where this manager's own address does not lead (a tenant's network
	// at a provider, another site): the image then also names the public
	// address, and the machine uses whichever answers (hcimig role).
	if p := m.imagePublicURL(); p != "" && p != cfg["manager"] && (cfg["mode"] == "" || cfg["mode"] == "receiver" || cfg["mode"] == "source") {
		cfg["manager_public"] = p
	}
	// A network without a DNS server does not lead to a name.
	if p := m.ipURL(); p != "" && cfg["manager"] == m.ManagerURL() {
		cfg["manager_ip"] = p
	}
	js, _ := json.Marshal(cfg)
	if len(js) > slotSize {
		return nil, errors.New("configuration too large for the slot")
	}
	slot := bytes.Repeat([]byte(" "), slotSize)
	copy(slot, js)
	return slot, nil
}

// checkImageNet refuses the network settings of an image that the image
// itself would not use (bootimg: net-files has the same rules and then
// falls back to DHCP on every card, which helps nobody on a server behind a
// tagged port). ip, gw and dns are left to the image as before.
func checkImageNet(c map[string]string) error {
	card := func(s string) bool {
		if s == "" || len(s) > 64 {
			return false
		}
		for _, r := range s {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.:*?-", r)) {
				return false
			}
		}
		return true
	}
	if v := c["vlan"]; v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 4094 {
			return fmt.Errorf("the VLAN tag must be a number from 1 to 4094, not %q", v)
		}
	}
	if v := c["nic"]; v != "" && !card(v) {
		return fmt.Errorf("the card is given by its name (eno1), a pattern (en*) or its MAC address, not %q", v)
	}
	switch c["bond_mode"] {
	case "", "lacp", "backup", "802.3ad", "active-backup":
	default:
		return fmt.Errorf("the bond mode is lacp or backup, not %q", c["bond_mode"])
	}
	if c["bond"] == "" {
		if c["bond_mode"] != "" {
			return errors.New("a bond mode without the cards of the bond: name the cards (bond=eno1,eno2)")
		}
		return nil
	}
	names := strings.FieldsFunc(c["bond"], func(r rune) bool { return r == ',' || r == ' ' })
	for _, n := range names {
		if !card(n) || strings.Contains(n, ":") {
			return fmt.Errorf("the cards of a bond are given by name or pattern, separated by commas (eno1,eno2), not %q", n)
		}
	}
	if len(names) < 2 && !strings.ContainsAny(c["bond"], "*?") {
		return fmt.Errorf("a bond needs two cards or more, not %q", c["bond"])
	}
	c["bond"] = strings.Join(names, ",")
	return nil
}

// siteISOStream is SiteISO as a stream: the base image read from disk with
// the slot replaced on the way.
func (m *Manager) siteISOStream(base string, extra map[string]string) (io.ReadCloser, error) {
	f, err := os.Open(base)
	if err != nil {
		return nil, fmt.Errorf("base image not found in %s: %v", m.cfg.DistDir, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	off, err := slotOffset(f, fi)
	if err != nil {
		f.Close()
		return nil, err
	}
	slot, err := m.slotJSON(extra)
	if err != nil {
		f.Close()
		return nil, err
	}
	start := off + int64(len(slotMarker))
	if start+slotSize > fi.Size() {
		f.Close()
		return nil, errors.New("the base image's config slot is cut short")
	}
	r := io.MultiReader(io.NewSectionReader(f, 0, start), bytes.NewReader(slot), io.NewSectionReader(f, start+slotSize, fi.Size()-start-slotSize))
	return struct {
		io.Reader
		io.Closer
	}{r, f}, nil
}

// slotOffset finds the slot marker in the base image (remembered per file
// size and time, so the 200 MB are scanned once).
func slotOffset(f *os.File, fi os.FileInfo) (int64, error) {
	key := fmt.Sprintf("%s|%d|%d", f.Name(), fi.Size(), fi.ModTime().UnixNano())
	if v, ok := slotOffsets.Load(key); ok {
		return v.(int64), nil
	}
	mk := []byte(slotMarker)
	buf := make([]byte, 1<<20+len(mk))
	var pos int64
	keep := 0
	for {
		n, err := f.ReadAt(buf[keep:], pos)
		if i := bytes.Index(buf[:keep+n], mk); i >= 0 {
			off := pos - int64(keep) + int64(i)
			slotOffsets.Store(key, off)
			return off, nil
		}
		if err != nil || n == 0 {
			return 0, errors.New("the base image has no config slot")
		}
		total := keep + n
		keep = len(mk) - 1
		if keep > total {
			keep = total
		}
		copy(buf, buf[total-keep:total])
		pos += int64(n)
	}
}

var slotOffsets sync.Map
