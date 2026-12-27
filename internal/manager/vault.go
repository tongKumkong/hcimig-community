package manager

// Platform sign-ins kept across restarts.
//
// The passwords of connections (vCenter/ESXi, HCI, Nutanix) used to live in
// memory only: after every restart of the manager, or a start from a newer
// boot image, somebody had to type them again before a scheduled copy could
// run. They are now kept on the manager's data disk, in their own file
// (signins.json), encrypted with a key in a second file (signins.key). Both
// are private to the manager (0600) and are never part of state.json, of a
// log or of a diagnostics bundle.
//
// What this protects against, plainly: a password showing up in state.json,
// in a copy of it, in a bundle sent to support, or to someone reading files
// one at a time. It does NOT protect against somebody who can read the whole
// data disk: the key is on the same disk, because the manager has to be able
// to use the sign-ins after a restart with nobody there. Use an account made
// for the migration. The switch "Keep platform sign-ins" in Settings turns
// this off and erases what was kept.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"hcimig/internal/trace"
)

type vaultFile struct {
	V     int                  `json:"v"`
	Items map[string]vaultItem `json:"items"`
	// Secrets: what the manager holds besides platform sign-ins (the
	// addresses and shared secrets of notification destinations and cutover
	// hooks, an SMTP password: outcall.go), by name. Sealed like a sign-in.
	Secrets map[string]vaultItem `json:"secrets,omitempty"`
}

type vaultItem struct {
	URL   string    `json:"url"`
	User  string    `json:"user"`
	Box   string    `json:"box"` // base64(nonce | AES-256-GCM ciphertext)
	Saved time.Time `json:"saved"`
}

func (m *Manager) vaultPaths() (key, file string) {
	return filepath.Join(m.cfg.DataDir, "signins.key"), filepath.Join(m.cfg.DataDir, "signins.json")
}

// keepSignins: sign-ins are written to the data directory. Not when the
// operator switched it off, and not when the directory is memory anyway.
func (m *Manager) keepSignins() bool { return !m.Options.ForgetSignins && !m.cfg.DataInMemory }

func (m *Manager) vaultKey(create bool) ([]byte, error) {
	kp, _ := m.vaultPaths()
	return keyFile(kp, create)
}

// keyFile reads a key of 32 bytes, and makes it where there is none yet.
func keyFile(path string, create bool) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("%s is not a key (%d bytes)", filepath.Base(path), len(b))
		}
		return b, nil
	}
	if !os.IsNotExist(err) || !create {
		return nil, err
	}
	b = make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return nil, err
	}
	return b, os.Rename(tmp, path)
}

// vaultAAD ties a kept password to the place and account it is for: an
// entry moved to another connection, address or user does not open.
func vaultAAD(name, url, user string) []byte {
	return []byte("hcimig sign-in v1\x00" + name + "\x00" + url + "\x00" + user)
}

func vaultSeal(key []byte, name, url, user, password string) (string, error) {
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(password), vaultAAD(name, url, user))), nil
}

func vaultOpen(key []byte, name, url, user, box string) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(box)
	if err != nil {
		return "", err
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("too short")
	}
	p, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], vaultAAD(name, url, user))
	return string(p), err
}

// vaultSave writes the sign-ins of every connection that has one, or removes
// the files when sign-ins are not kept. m.mu held. A failure is reported in
// the manager's log; the sign-ins stay usable in memory.
func (m *Manager) vaultSave() {
	kp, fp := m.vaultPaths()
	if !m.keepSignins() {
		// Erase, do not just stop writing: "off" must mean nothing is left.
		for _, p := range []string{fp, kp} {
			if err := os.Remove(p); err == nil && m.tr != nil {
				m.tr.Event(trace.Info, "signins", "kept platform sign-ins erased from the data disk", trace.F{"file": filepath.Base(p)})
			}
		}
		return
	}
	out := vaultFile{V: 1, Items: map[string]vaultItem{}}
	var key []byte
	for _, c := range m.Conns {
		if c.password == "" {
			continue
		}
		if key == nil {
			k, err := m.vaultKey(true)
			if err != nil {
				m.vaultWarn("the sign-ins could not be kept on the data disk", err)
				return
			}
			key = k
		}
		box, err := vaultSeal(key, c.Name, c.URL, c.User, c.password)
		if err != nil {
			m.vaultWarn("the sign-ins could not be kept on the data disk", err)
			return
		}
		out.Items[c.Name] = vaultItem{URL: c.URL, User: c.User, Box: box, Saved: time.Now().UTC()}
	}
	for name, v := range m.secrets {
		if v == "" {
			continue
		}
		if key == nil {
			k, err := m.vaultKey(true)
			if err != nil {
				m.vaultWarn("the sign-ins could not be kept on the data disk", err)
				return
			}
			key = k
		}
		box, err := vaultSeal(key, secretAAD+name, "", "", v)
		if err != nil {
			m.vaultWarn("the sign-ins could not be kept on the data disk", err)
			return
		}
		if out.Secrets == nil {
			out.Secrets = map[string]vaultItem{}
		}
		out.Secrets[name] = vaultItem{Box: box, Saved: time.Now().UTC()}
	}
	if len(out.Items) == 0 && len(out.Secrets) == 0 {
		os.Remove(fp)
		return
	}
	b, _ := json.MarshalIndent(out, "", " ")
	tmp := fp + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		m.vaultWarn("the sign-ins could not be kept on the data disk", err)
		return
	}
	if err := os.Rename(tmp, fp); err != nil {
		m.vaultWarn("the sign-ins could not be kept on the data disk", err)
	}
}

// secretAAD: a kept secret opens only under its own name.
const secretAAD = "secret\x00"

func (m *Manager) vaultWarn(msg string, err error) {
	if m.tr != nil {
		m.tr.Event(trace.Warn, "signins", msg+": "+err.Error(), trace.F{"error": err.Error()})
	}
}

// vaultLoad gives the connections their kept sign-ins back at start-up and
// returns how many it restored. Entries that do not open (another key, a
// changed address or user, a damaged file) are skipped: that connection
// asks for its password once, as before.
func (m *Manager) vaultLoad() int {
	if !m.keepSignins() {
		m.vaultSave() // switched off earlier: make sure nothing is left
		return 0
	}
	_, fp := m.vaultPaths()
	b, err := os.ReadFile(fp)
	if err != nil {
		return 0
	}
	var vf vaultFile
	if err := json.Unmarshal(b, &vf); err != nil {
		m.vaultWarn("the kept sign-ins cannot be read; enter the passwords again", err)
		return 0
	}
	key, err := m.vaultKey(false)
	if err != nil {
		m.vaultWarn("the key of the kept sign-ins is missing; enter the passwords again", err)
		return 0
	}
	for name, it := range vf.Secrets {
		p, err := vaultOpen(key, secretAAD+name, "", "", it.Box)
		if err != nil || p == "" {
			m.vaultWarn(fmt.Sprintf("the kept secret %q does not open; enter it again (Settings, Notifications and Cutover hooks)", name), errors.New("it was written with another key or is damaged"))
			continue
		}
		trace.Secret(p)
		if m.secrets == nil {
			m.secrets = map[string]string{}
		}
		m.secrets[name] = p
	}
	n := 0
	for name, it := range vf.Items {
		c := m.Conns[name]
		if c == nil || c.URL != it.URL || c.User != it.User {
			continue
		}
		p, err := vaultOpen(key, name, it.URL, it.User, it.Box)
		if err != nil || p == "" {
			m.vaultWarn(fmt.Sprintf("the kept sign-in of %q does not open; enter its password again", name), errors.New("it was written with another key or is damaged"))
			continue
		}
		trace.Secret(p)
		c.password = p
		n++
	}
	return n
}
