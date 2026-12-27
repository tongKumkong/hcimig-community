package manager

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"hcimig/internal/trace"
)

// destNameOK: a destination's name as a person gives it. It is part of
// addresses (/api/destinations/<name>/...) and of sentences.
func destNameOK(s string) error {
	switch {
	case s == "":
		return errors.New("a destination needs a name")
	case len([]rune(s)) > 64:
		return errors.New("a destination's name has at most 64 characters")
	case strings.ContainsAny(s, `/?#"\`):
		return errors.New(`a destination's name has no / ? # " or \`)
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("a destination's name has no line breaks or control characters")
		}
	}
	return nil
}

// renameDestination gives destination old the name to. Everything that
// names it moves with it: the machines that go there or went there, the
// mapping rules, site defaults and waves that send machines there, the
// accounts limited to it, and the record of boot images uploaded for it.
// Nothing on the platform changes. Archived machines keep the old name in
// their record. Returns how many machines were renamed with it. m.mu held.
func (m *Manager) renameDestination(old, to string) (int, error) {
	to = strings.TrimSpace(to)
	d := m.Dests[old]
	if d == nil {
		return 0, errNoSuchDest
	}
	if err := destNameOK(to); err != nil {
		return 0, err
	}
	if to == old {
		return 0, nil
	}
	for name := range m.Dests {
		if strings.EqualFold(name, to) && name != old {
			return 0, fmt.Errorf("there is already a destination called %q", name)
		}
	}
	// What works under the old name right now finishes under it.
	if d.checking {
		return 0, fmt.Errorf("destination %s is being checked: rename it when the check has finished (a moment)", old)
	}
	m.bt.mu.Lock()
	for _, b := range m.bt.byID {
		if b.State == "running" && (b.setup.Destination == old || (b.setup.Target != nil && b.setup.Target.Destination == old)) {
			m.bt.mu.Unlock()
			return 0, fmt.Errorf("machines are still being added to destination %s: rename it when that has finished", old)
		}
	}
	m.bt.mu.Unlock()

	delete(m.Dests, old)
	d.Name = to
	m.Dests[to] = d
	n := 0
	for _, j := range m.Jobs {
		hit := j.Destination == old
		if hit {
			j.Destination = to
		}
		if j.Target != nil && j.Target.Destination == old {
			j.Target.Destination, hit = to, true
		}
		for i := range j.LeftCopies {
			if j.LeftCopies[i].Destination == old {
				j.LeftCopies[i].Destination = to
			}
		}
		if hit {
			j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("its destination %s is called %s now", old, to), trace.F{"destination": to, "was": old})
			n++
		}
	}
	if mp := m.Mappings; mp != nil {
		for i := range mp.Rules {
			if mp.Rules[i].Target.Destination == old {
				mp.Rules[i].Target.Destination = to
			}
		}
		for _, t := range mp.Defaults {
			if t != nil && t.Destination == old {
				t.Destination = to
			}
		}
	}
	for _, w := range m.Waves {
		if w.Target != nil && w.Target.Destination == old {
			w.Target.Destination = to
		}
	}
	for _, a := range m.Accounts {
		for i, x := range a.Scope.Destinations {
			if strings.EqualFold(x, old) {
				a.Scope.Destinations[i] = to
			}
		}
	}
	for i := range m.Images {
		if m.Images[i].Destination == old {
			m.Images[i].Destination = to
		}
	}
	if b := m.toolsBack[old]; b != nil {
		m.toolsBack[to] = b
		delete(m.toolsBack, old)
	}
	return n, nil
}
