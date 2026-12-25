// Package trace is hcimig's one event model for logging, tracing and
// troubleshooting. Every component (manager, source agent, receiver in the
// boot image) records Events through a Logger. Events are redacted before
// they are stored anywhere, kept in a bounded in-memory buffer, mirrored to
// stderr in the familiar "HH:MM:SS message" form, optionally written to a
// JSONL file, and shipped by managed nodes to the manager, which keeps one
// file per job. Standard library only; builds with Go 1.20.
package trace

import (
	"encoding/json"
	"strings"
	"time"
)

// Event is one thing that happened. Field names are short in JSON because
// the trail of a long migration holds many of them.
type Event struct {
	T  time.Time `json:"t"`            // when it happened, node clock, UTC
	RT time.Time `json:"rt,omitempty"` // when the manager stored it (manager clock)
	// Skew: how far the node's clock was behind the manager's when it sent
	// the event (ms; negative: ahead). Set by the manager when it is 2 s or
	// more; T+Skew is the event's time on the manager's clock.
	Skew   int64                  `json:"skew_ms,omitempty"`
	Seq    uint64                 `json:"seq"`            // per process (per spool stream), monotonic
	Node   string                 `json:"node,omitempty"` // node name as the manager knows it, or host name
	NodeID string                 `json:"nid,omitempty"`  // manager-assigned node id ("manager" for the manager)
	Role   string                 `json:"role,omitempty"` // manager | source | receiver
	Job    string                 `json:"job,omitempty"`
	Pass   int                    `json:"pass,omitempty"` // 0 = before the first copy
	Step   string                 `json:"step,omitempty"`
	Ph     string                 `json:"ph,omitempty"` // start | ok | fail | skip | progress (empty: a plain log line)
	Level  string                 `json:"level"`
	Msg    string                 `json:"msg"`
	DurMS  int64                  `json:"dur_ms,omitempty"`
	Err    string                 `json:"err,omitempty"`
	F      map[string]interface{} `json:"f,omitempty"`
	// InJobLog: whoever records the event has put it into the job's short
	// log too (the manager; not stored and not sent).
	InJobLog bool `json:"-"`
}

// Levels.
const (
	Debug = "debug"
	Info  = "info"
	Warn  = "warn"
	Error = "error"
)

// Phases of a step.
const (
	PhStart    = "start"
	PhOK       = "ok"
	PhFail     = "fail"
	PhSkip     = "skip"
	PhProgress = "progress"
)

// LevelRank orders levels; unknown levels count as info.
func LevelRank(l string) int {
	switch l {
	case Debug:
		return 0
	case Warn:
		return 2
	case Error:
		return 3
	}
	return 1
}

// NormLevel maps a user-supplied level name to one of the four levels.
func NormLevel(l string) string {
	switch strings.ToLower(strings.TrimSpace(l)) {
	case "debug", "all", "trace":
		return Debug
	case "warn", "warning":
		return Warn
	case "error", "err":
		return Error
	}
	return Info
}

// When is the time of the event on the manager's clock: the node's time
// corrected by its clock's skew, or the time the manager stored it.
func (e *Event) When() time.Time {
	if e.T.IsZero() {
		return e.RT
	}
	return e.T.Add(time.Duration(e.Skew) * time.Millisecond)
}

// IsSpanEnd reports whether the event closes a step.
func (e *Event) IsSpanEnd() bool { return e.Ph == PhOK || e.Ph == PhFail || e.Ph == PhSkip }

// keep reports how hard the buffer tries to keep this event when it is full:
// 0 debug (dropped first), 1 info, 2 warn/error/step start and end (dropped
// only when nothing else is left).
func (e *Event) keep() int {
	if LevelRank(e.Level) >= 2 || e.Ph == PhStart || e.IsSpanEnd() {
		return 2
	}
	if e.Level == Debug || e.Ph == PhProgress {
		return 0
	}
	return 1
}

// Redacted returns a copy of e with secrets masked in every text and field.
func (e Event) Redacted() Event {
	e.Msg = Redact(e.Msg)
	e.Err = Redact(e.Err)
	e.Node = Redact(e.Node)
	e.F = RedactFields(e.F)
	return e
}

// MarshalLine encodes an event as one JSONL line (with the newline).
func MarshalLine(e *Event) []byte {
	b, err := json.Marshal(e)
	if err != nil {
		// A field value that does not encode: keep the event, drop the fields.
		e2 := *e
		e2.F = map[string]interface{}{"fields_error": err.Error()}
		b, _ = json.Marshal(&e2)
	}
	return append(b, '\n')
}
