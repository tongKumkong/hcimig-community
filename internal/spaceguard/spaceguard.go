// Package spaceguard keeps hcimig's own snapshot from filling a production
// datastore.
//
// A running VM is read from a snapshot (VMware, Nutanix, SCP) or a checkpoint
// (Hyper-V). While it is held, everything the VM writes goes into a file that grows
// on the datastore of its disks, for as long as the copy runs: hours for a
// first copy of a large VM. A datastore that fills up stops every VM on it,
// not only the one being copied. So a reader looks at the free space of
// those datastores before it takes the snapshot and at intervals while it
// holds it, and gives the snapshot up before the space is gone.
//
// The package holds the rule and no platform call: a reader hands it what
// the platform says of each store (Store), and gets back either nothing or
// a *LowError that names the store and the numbers.
package spaceguard

import (
	"fmt"
	"strings"
	"time"
)

// Defaults: first values, not measured on a real site. The floor is the
// larger of a share of the store and a fixed amount; VMware's own datastore
// alarms warn at 75 % used and alert at 85 %, and many production
// datastores sit above that, so the share is small enough not to refuse
// those and large enough to leave room for a snapshot's removal.
const (
	DefaultSharePct  = 5  // per cent of the store's capacity
	DefaultAmountGiB = 10 // and at least this much, in GiB
	MaxSharePct      = 50
	MaxAmountGiB     = 100000
)

// Timing of the looks during a pass (first values).
var (
	// Interval: between two looks when nothing says to look sooner.
	Interval = 2 * time.Minute
	// MinInterval, MaxInterval: the bounds of what the guard chooses by
	// itself (sooner near the floor, later when the platform is slow).
	MinInterval = 30 * time.Second
	MaxInterval = 10 * time.Minute
	// Lead: a store that would reach its floor within this time, at the
	// rate it is losing space, ends the copy now (when the copy needs
	// longer than that): stopping and removing a snapshot takes time, and
	// the store keeps losing space while it is removed.
	Lead = 10 * time.Minute
	// SlowAnswer: a look that took the platform longer than this makes the
	// next ones rarer.
	SlowAnswer = 5 * time.Second
	// rateWindow: the fall rate is measured over the looks of this long.
	rateWindow = 15 * time.Minute
	// rateMinSpan: two looks closer than this say nothing about a rate.
	rateMinSpan = 45 * time.Second
)

// Config is the floor a reader keeps. The zero value is the default floor.
type Config struct {
	// SharePct: per cent of a store's capacity kept free (0: DefaultSharePct).
	SharePct int `json:"share_pct,omitempty"`
	// AmountGiB: and at least this many GiB (0: DefaultAmountGiB, which on
	// a small store is never more than a quarter of it).
	AmountGiB int `json:"amount_gib,omitempty"`
	// Need: bytes this VM's snapshot is expected to grow by during the
	// copy that is about to start (what the VM wrote per second between
	// its last copies, times how long its copies take), when known. Added
	// to the floor for the look before the snapshot only.
	Need int64 `json:"need,omitempty"`
}

func (c Config) share() int {
	if c.SharePct <= 0 {
		return DefaultSharePct
	}
	if c.SharePct > MaxSharePct {
		return MaxSharePct
	}
	return c.SharePct
}

func (c Config) amount() int64 {
	if c.AmountGiB <= 0 {
		return DefaultAmountGiB << 30
	}
	if c.AmountGiB > MaxAmountGiB {
		return MaxAmountGiB << 30
	}
	return int64(c.AmountGiB) << 30
}

// Floor is the free space kept on a store of this capacity.
func (c Config) Floor(capacity int64) int64 {
	if capacity <= 0 {
		return c.amount()
	}
	f := capacity / 100 * int64(c.share())
	a := c.amount()
	if q := capacity / 4; a > q && c.AmountGiB <= 0 {
		// A small store: the default amount would be most of it. An amount
		// a person set is kept as set, whatever the size of the store, as
		// Settings says (it was cut to a quarter of every store: 335 GiB
		// set on a 931 GiB datastore kept 233; lab r139, vmware 7).
		a = q
	}
	if a > f {
		f = a
	}
	return f
}

// Rule says the floor in words: "5 % of the datastore, at least 10 GiB".
func (c Config) Rule() string {
	return fmt.Sprintf("%d %% of it, at least %d GiB", c.share(), c.amount()>>30)
}

// floorOf and ruleOf are Floor and Rule for a store that stops taking writes
// before it is full.
func (c Config) floorOf(s Store) int64 { return c.Floor(s.Capacity) + s.ReadOnly }

func (c Config) ruleOf(s Store) string {
	if s.ReadOnly <= 0 {
		return c.Rule()
	}
	return fmt.Sprintf("%s, above the %s at which it takes no writes any more", c.Rule(), Human(s.ReadOnly))
}

// Store is what the platform says of one datastore (or volume) a snapshot
// of the VM grows on.
type Store struct {
	Name     string
	Kind     string // the platform's word: "datastore", "volume", "storage container"
	Capacity int64
	Free     int64
	// Stale: the platform's numbers may be old and could not be refreshed.
	Stale bool
	// Memory: a standard checkpoint of a running VM writes the VM's memory
	// here when it is taken.
	Memory int64
	// ReadOnly: free space that is of no use, because the platform takes no
	// writes any more once less is left. The floor lies above it.
	ReadOnly int64
	// Merge: the most that removing the checkpoint can need here before it
	// gives anything back, because its files are merged into disk files that
	// grow on demand (0: nothing, or not known).
	Merge int64
}

func (s Store) kind() string {
	if s.Kind == "" {
		return "datastore"
	}
	return s.Kind
}

// named: the store's kind and name as a reason says them. Not %q: the name
// of a Windows volume is a path, and its backslashes are not doubled.
func (s Store) named() string { return s.kind() + ` "` + s.Name + `"` }

// grows: what grows on a store of this kind while a running VM is copied.
func (s Store) grows() string {
	if s.Kind == "volume" {
		return "checkpoint"
	}
	return "snapshot"
}

// When a store was found short.
const (
	Before   = "before"   // before the snapshot: none was taken
	During   = "during"   // while the snapshot was held: under the floor
	Forecast = "forecast" // while it was held: would reach the floor too soon
	Merge    = "merge"    // while it was held: its removal can need more than is free
)

// ShortText marks every refusal of this package; the manager knows a
// refusal by it (the error crosses layers that keep only its text).
const ShortText = "is short of free space for the copy of a running VM"

// StoppedText marks the refusals that ended a running copy.
const StoppedText = "the copy was stopped early"

// LowError: a store is under its floor, or about to be.
type LowError struct {
	When     string
	VM       string
	Store    Store
	Floor    int64
	Rule     string
	Need     int64         // Before: the part of the floor that is this VM's expected growth
	PerMin   int64         // Forecast: bytes the store loses a minute
	In       time.Duration // Forecast: until the floor at that rate
	Left     time.Duration // Forecast, Merge: what the copy still needs (0: not known)
	Final    bool          // the copy was the final copy of a cutover
	SnapWord string        // "snapshot" or "checkpoint"
}

func (e *LowError) snap() string {
	if e.SnapWord == "" {
		return "snapshot"
	}
	return e.SnapWord
}

func (e *LowError) Error() string {
	k := e.Store.kind()
	what := fmt.Sprintf("%s has %s free of %s", e.Store.named(), Human(e.Store.Free), Human(e.Store.Capacity))
	keeps := fmt.Sprintf("hcimig keeps %s free on it (%s)", Human(e.Floor), e.Rule)
	plus := ""
	if e.Need > 0 {
		plus += fmt.Sprintf(", plus %s this VM is expected to write while it is copied", Human(e.Need))
	}
	if e.When == Before && e.Store.Memory > 0 {
		plus += fmt.Sprintf(", plus %s for the memory of this VM, which its checkpoint writes there", Human(e.Store.Memory))
	}
	if plus != "" {
		keeps = fmt.Sprintf("hcimig keeps %s free on it (%s%s)", Human(e.Floor), e.Rule, plus)
	}
	move := " (or move the VM to one with room)"
	if e.Store.ReadOnly > 0 {
		move = "" // the storage containers of a cluster share its storage
	}
	cure := fmt.Sprintf("Free space on the %s%s, or lower the floor in Settings; the copy is tried again by itself", k, move)
	if e.Final {
		cure = fmt.Sprintf("The cutover did not happen and nothing was switched. Free space on the %s (or lower the floor in Settings), then cut over again", k)
	}
	switch e.When {
	case Before:
		return fmt.Sprintf("the source %s %s: %s; %s. No %s of %q was taken and the VM was not touched. %s",
			k, ShortText, what, keeps, e.snap(), e.VM, cure)
	case Forecast:
		left := ""
		if e.Left > 0 {
			left = fmt.Sprintf(", and this copy needs about %s more", mins(e.Left))
		}
		return fmt.Sprintf("the source %s %s, so %s and its %s is removed: %s and is losing %s a minute; at that rate it reaches the %s hcimig keeps free (%s) in about %s%s. What was copied is kept. %s",
			k, ShortText, StoppedText, e.snap(), what, Human(e.PerMin), Human(e.Floor), e.Rule, mins(e.In), left, cure)
	}
	if e.When == Merge {
		// The floor has no part in this one: nor has it in the cure.
		return fmt.Sprintf("the source %s %s, so %s and its %s is removed: %s, and merging the %s into the VM's disks can need up to %s of that, besides what the VM writes until it is done. What was copied is kept. Free space on the %s%s; the copy is tried again by itself",
			k, ShortText, StoppedText, e.snap(), what, e.snap(), Human(e.Store.Merge), k, move)
	}
	return fmt.Sprintf("the source %s %s, so %s and its %s is removed: %s while hcimig's %s of %q was held; %s. What was copied is kept. %s",
		k, ShortText, StoppedText, e.snap(), what, e.snap(), e.VM, keeps, cure)
}

// IsShort reports whether text is (or carries) a refusal of this package.
func IsShort(text string) bool { return strings.Contains(text, ShortText) }

// IsStopped reports whether text says a running copy was ended.
func IsStopped(text string) bool { return IsShort(text) && strings.Contains(text, StoppedText) }

// CheckBefore looks at the stores before a snapshot is taken: nil, or the
// store that is furthest under its floor (the floor here includes Need and the
// memory the snapshot writes at once).
func CheckBefore(c Config, vm string, stores []Store) *LowError {
	var worst *LowError
	var short int64
	for _, s := range stores {
		if s.Capacity <= 0 {
			continue // the platform gave no numbers for it: nothing to judge
		}
		fl := c.floorOf(s) + c.Need + s.Memory
		if s.Free >= fl {
			continue
		}
		if d := fl - s.Free; worst == nil || d > short {
			short = d
			worst = &LowError{When: Before, VM: vm, Store: s, Floor: fl, Rule: c.ruleOf(s), Need: c.Need}
		}
	}
	return worst
}

type sample struct {
	at   time.Time
	free int64
}

// Guard watches the stores while a snapshot is held. Not safe for use from
// several goroutines.
type Guard struct {
	cfg  Config
	vm   string
	hist map[string][]sample
	// LowestFree and its store: the least headroom seen, for one closing
	// line of the pass.
	Looks      int
	Lowest     Store
	LowestRoom int64 // free minus floor at that look
	seen       bool
}

// NewGuard starts a watch for one held snapshot.
func NewGuard(c Config, vm string) *Guard {
	return &Guard{cfg: c, vm: vm, hist: map[string][]sample{}}
}

// Look judges one reading of the stores. left is what the copy still needs
// (0: not known); took is how long the platform needed to answer. It gives
// the refusal that ends the copy, or nil and when to look next.
func (g *Guard) Look(now time.Time, stores []Store, left, took time.Duration) (*LowError, time.Duration) {
	g.Looks++
	next := Interval
	var stop *LowError
	for _, s := range stores {
		if s.Capacity <= 0 {
			continue
		}
		fl := g.cfg.floorOf(s)
		room := s.Free - fl
		if !g.seen || room < g.LowestRoom {
			g.seen, g.Lowest, g.LowestRoom = true, s, room
		}
		if room < 0 {
			if stop == nil || stop.When != During {
				stop = &LowError{When: During, VM: g.vm, Store: s, Floor: fl, Rule: g.cfg.ruleOf(s)}
			}
			continue
		}
		if s.Merge+s.Merge/2 > s.Free && (left <= 0 || left >= Lead) && stop == nil {
			// Its removal may need the room there is, and the longer it is held the
			// more that is. Half as much again: the VM writes on until the merge is
			// over, and at the worst that is new as well. Not when the copy is
			// through in a moment: ending it would cost another whole round.
			stop = &LowError{When: Merge, VM: g.vm, Store: s, Floor: fl, Rule: g.cfg.ruleOf(s), Left: left}
		}
		h := append(g.hist[s.Name], sample{now, s.Free})
		for len(h) > 2 && now.Sub(h[0].at) > rateWindow {
			h = h[1:]
		}
		g.hist[s.Name] = h
		first := h[0]
		span := now.Sub(first.at)
		if span < rateMinSpan || first.free <= s.Free {
			continue // no rate yet, or the store is not losing space
		}
		perSec := float64(first.free-s.Free) / span.Seconds()
		secs := float64(room) / perSec
		if secs > MaxInterval.Seconds()*1000 {
			continue // far off; some centuries would be more than a Duration holds, and come out below zero
		}
		in := time.Duration(secs * float64(time.Second))
		if in < Lead && (left <= 0 || in < left) && stop == nil {
			stop = &LowError{When: Forecast, VM: g.vm, Store: s, Floor: fl, Rule: g.cfg.ruleOf(s),
				PerMin: int64(perSec * 60), In: in, Left: left}
		}
		// Four looks before the floor at this rate.
		if q := in / 4; q < next {
			next = q
		}
	}
	if next < MinInterval {
		next = MinInterval
	}
	// A platform that answers slowly is asked more rarely: the look must
	// stay a small share of what it is asked to do.
	if took > SlowAnswer {
		if slow := 20 * took; slow > next {
			next = slow
		}
	}
	if next > MaxInterval {
		next = MaxInterval
	}
	return stop, next
}

// Summary is one quiet line for the pass's record: how many looks, and the
// least room that was seen.
func (g *Guard) Summary() string {
	if !g.seen {
		return ""
	}
	return fmt.Sprintf("free space of the source %s was looked at %d time(s) while the %s was held: least room %s above the floor on \"%s\" (%s free of %s)",
		g.Lowest.kind(), g.Looks, g.Lowest.grows(), Human(g.LowestRoom), g.Lowest.Name, Human(g.Lowest.Free), Human(g.Lowest.Capacity))
}

// Note is the line of a store that is under the floor when nothing is being
// copied yet (a machine's notes when it is added, a connection's check).
func Note(c Config, s Store) string {
	fl, rule := c.floorOf(s)+s.Memory, c.ruleOf(s)
	if s.Capacity <= 0 || s.Free >= fl {
		return ""
	}
	if s.Memory > 0 {
		rule += fmt.Sprintf(", plus %s for the memory of the VM", Human(s.Memory))
	}
	return fmt.Sprintf("%s has %s free of %s, less than the %s hcimig keeps free on a source %s (%s): while it is so, a running VM on it is not copied (a copy takes a %s that grows there). Free space on it first, or lower the floor in Settings",
		s.named(), Human(s.Free), Human(s.Capacity), Human(fl), s.kind(), rule, s.grows())
}

func mins(d time.Duration) string {
	if d < time.Minute {
		return "a minute"
	}
	if d < 2*time.Hour {
		return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%.1f h", d.Hours())
}

// Human formats bytes the way the rest of hcimig does.
func Human(n int64) string {
	neg := ""
	if n < 0 {
		neg, n = "-", -n
	}
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%s%d B", neg, n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%s%.1f %ciB", neg, float64(n)/float64(div), "KMGTPE"[exp])
}
