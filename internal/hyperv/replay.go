package hyperv

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
)

// ReplayRunner answers each operation with JSON from a file instead of
// running PowerShell: {"list": {...}, "inventory": {...}, "status": {...},
// "checkpoint": {...}, "remove-checkpoint": {...}}. A value that is a list
// is answered in turn (the last one repeats). It exists to rehearse the
// Hyper-V source on a machine without Hyper-V (hidden env
// HCIMIG_HYPERV_REPLAY); it never runs anything.
//
// A VM whose inventory says "version": "8.0" or later is read with
// resilient change tracking (rct.go) and needs these answers as well, in
// the shape Microsoft documents (NOT yet recorded from a real host; the
// fake in rct_test.go answers the same way):
//
//	"rct-checkpoint": {"checkpoint_id": "<guid>", "checkpoint_type": "Recovery", "found": [...], "drives": [...]}
//	"rct-convert":    {"ref_point": "Microsoft:<id>", "ids": ["<rct id>"], "disks": [{"path": "<file read>", "rct": "<rct id>", "matched": 1}]}
//	"rct-changes":    {"offsets": ["4096"], "lengths": ["8192"], "processed": "<disk size>", "calls": 1}
//	"rct-destroy":    {"destroyed": true, "missing": false}
//
// The record of reference points is kept in memory during a rehearsal.
func ReplayRunner(path string) (Runner, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	var mu sync.Mutex
	seen := map[string]int{}
	return RunnerFunc(func(ctx context.Context, op, script string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		v, ok := m[op]
		if !ok {
			return nil, fmt.Errorf("replay: no answer for %q", op)
		}
		var seq []json.RawMessage
		if json.Unmarshal(v, &seq) == nil && len(seq) > 0 {
			i := seen[op]
			if i >= len(seq) {
				i = len(seq) - 1
			}
			seen[op]++
			return seq[i], nil
		}
		return v, nil
	}), nil
}
