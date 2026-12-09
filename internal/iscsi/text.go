package iscsi

import (
	"bytes"
	"fmt"
	"strings"
)

// kv is one key=value pair of iSCSI text (login and text requests).
type kv struct{ key, value string }

// encodeText writes key=value pairs, each ended by a NUL byte.
func encodeText(kvs []kv) []byte {
	var b bytes.Buffer
	for _, p := range kvs {
		b.WriteString(p.key)
		b.WriteByte('=')
		b.WriteString(p.value)
		b.WriteByte(0)
	}
	return b.Bytes()
}

// decodeText splits NUL-separated key=value pairs. Empty fields (padding,
// a missing final NUL) are skipped.
func decodeText(b []byte) ([]kv, error) {
	var out []kv
	for _, f := range bytes.Split(b, []byte{0}) {
		if len(f) == 0 {
			continue
		}
		i := bytes.IndexByte(f, '=')
		if i <= 0 {
			s := string(f)
			if len(s) > 64 {
				s = s[:64] + "..."
			}
			return nil, fmt.Errorf("the target sent malformed text %q (expected key=value)", s)
		}
		out = append(out, kv{string(f[:i]), string(f[i+1:])})
	}
	return out, nil
}

func lookup(kvs []kv, key string) (string, bool) {
	for _, p := range kvs {
		if p.key == key {
			return p.value, true
		}
	}
	return "", false
}

// Target is one target from SendTargets discovery. Addresses are as the
// target lists them, "host:port,portal-group-tag"; a target that lists no
// address is reached at the portal that answered the discovery.
type Target struct {
	Name      string
	Addresses []string
}

// parseSendTargets groups the TargetName and TargetAddress keys of a
// SendTargets answer. A name listed twice is merged into one entry.
func parseSendTargets(kvs []kv) []Target {
	var out []Target
	idx := map[string]int{}
	cur := -1
	for _, p := range kvs {
		switch p.key {
		case "TargetName":
			i, ok := idx[p.value]
			if !ok {
				i = len(out)
				idx[p.value] = i
				out = append(out, Target{Name: p.value})
			}
			cur = i
		case "TargetAddress":
			if cur >= 0 {
				out[cur].Addresses = append(out[cur].Addresses, p.value)
			}
		}
	}
	return out
}

// pickTarget chooses the target whose name contains hint. Exactly one must
// match.
func pickTarget(ts []Target, hint, portal string) (string, error) {
	var match, all []string
	for _, t := range ts {
		all = append(all, t.Name)
		if hint == "" || strings.Contains(t.Name, hint) {
			match = append(match, t.Name)
		}
	}
	switch {
	case len(match) == 1:
		return match[0], nil
	case len(all) == 0:
		return "", fmt.Errorf("iscsi: the portal %s lists no targets for this initiator. Check that the volume group exists and allows this initiator name", portal)
	case len(match) == 0:
		return "", fmt.Errorf("iscsi: no target on %s has %q in its name; the portal lists: %s. Check the target hint", portal, hint, strings.Join(all, ", "))
	case hint == "":
		return "", fmt.Errorf("iscsi: the portal %s lists %d targets (%s); set the target name or a hint that picks one", portal, len(match), strings.Join(match, ", "))
	default:
		return "", fmt.Errorf("iscsi: %d targets on %s have %q in their name (%s); set the full target name instead", len(match), portal, hint, strings.Join(match, ", "))
	}
}
