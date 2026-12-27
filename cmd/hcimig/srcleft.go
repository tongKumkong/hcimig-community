package main

// A snapshot, checkpoint or the like that a copy could not take off its
// source VM again. It grows on a production machine until it is gone: the
// report of the copy names it, and the manager has it tried again
// (internal/manager/srcleft.go).

import (
	"errors"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/vmware"
)

// leftOnSource: what err (of releasing or opening a source) says stays on the
// source VM; nil when it says nothing of the kind.
func leftOnSource(err error) *manager.LeftWord {
	var le *inventory.LeftError
	var ve *vmware.LeftError
	switch {
	case errors.As(err, &le):
		return &manager.LeftWord{Left: le.Left, Why: le.Err.Error()}
	case errors.As(err, &ve):
		return &manager.LeftWord{Left: ve.Left(), Why: ve.Why()}
	}
	return nil
}

// leftWord is leftOnSource(err) for a copy that has closed its source, with what
// the source is to be looked at for once more.
func (s *passSource) leftWord(err error) *manager.LeftWord {
	w := leftOnSource(err)
	if len(s.again) > 0 {
		if w == nil {
			w = &manager.LeftWord{}
		}
		w.Again, s.again = s.again, nil
	}
	return w
}

// tidySource carries out the manager's "tidy-source": what an earlier copy
// left on the source VM is taken away, by the names the manager got from that
// copy. Not beside a copy, which does the same when it opens the source: the
// manager asks again. Done twice, it finds nothing the second time.
func (c *mgrClient) tidySource(st *agentBusy, src *passSource, cmd manager.Command) {
	if r := src.removing(); r != nil {
		<-r.over // it is at that now
	}
	st.mu.Lock()
	if src.tidy == nil || st.running || st.uninstalling || st.updating || st.tidying {
		st.mu.Unlock()
		return
	}
	st.tidying = true
	st.mu.Unlock()
	lt := tl().With(cmd.Job, cmd.Pass)
	sp := lt.Step("source.left", trace.F{"source": src.name, "left": inventory.LeftNames(cmd.Left)})
	stay, err := src.tidy(sp, cmd.Left)
	word := &manager.LeftWord{Left: stay, Asked: true}
	if w := leftOnSource(err); w != nil {
		word.Why = w.Why
	} else if err != nil {
		word.Why = err.Error()
	}
	if len(stay) == 0 {
		err = nil
	}
	sp.EndMsg(err, "nothing of it is left on the source")
	st.mu.Lock()
	st.tidying = false
	st.mu.Unlock()
	for i := 0; i < 3; i++ {
		if c.post("/api/node/report", manager.Report{Job: cmd.Job, SourceLeft: word}, nil, false) == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
}
