package main

import (
	"errors"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The end of a final copy of a running machine (transfer/settle.go), as
// the agent runs it. The source's own part (source/settle.go) reads what was
// written meanwhile and pauses the writes for the last of it, where a pause
// was asked for; around it goes what the agent has to know of a pause:
//
//   - nothing of this program waits for a write from before the first file
//     system stops until the last one goes on, and the connection to the new
//     VM is watched tightly for as long (pausewin.go);
//   - the trail and the manager hear of it when it begins and when it ends;
//   - a pause that is to last until the machine is off the network is kept
//     when the last block has been read (hold.go).
//
// The services chosen to be stopped for the copy (services.go) are stopped
// there too, before that pause, once for the whole pass: they stay stopped
// when an attempt breaks off, and the next one goes on with them stopped.
//
// A pause that began at the end ends with the attempt that made it: when that
// attempt breaks off the writes go on at once, and the next one pauses them
// again. Only a kept one stays over that, and gets the short window of
// pausewin.go to find its connection again.
type passSettler struct {
	transfer.Settler
	lt   *trace.Logger
	src  *passSource
	pz   *pauseWatch
	keep bool // the pause outlives the copy
	ctl  *passCtl
	stop func() error // stops the chosen services; nil: none are left to stop
	// services: some are stopped for this copy, by stop or before it began.
	services bool
}

// The machines of an application group take the moments of their final copies
// tier by tier. The copy itself need not wait for that: it is ordered ahead of
// its tier's turn (Command.MomentWait), sends the disks and then only what is
// written meanwhile, and takes its moment when the manager says so
// (manager.CmdMomentGo). A stop ends the wait like everything else.
const turnText = "it is this machine's turn in its application group: its final copy is brought to one point in time now"

// turnMax: longer than people leave a group's cutover held. After it the copy
// ends, and the group says so.
var turnMax = 6 * time.Hour

func (p *passSettler) Wait(limit time.Duration) (bool, error) { return p.ctl.awaitTurn(p.lt, limit) }

// awaitTurn waits until it is this copy's turn, for limit at most; more: it is
// not yet.
func (p *passCtl) awaitTurn(lt *trace.Logger, limit time.Duration) (more bool, err error) {
	if !p.waitsTurn() {
		return false, nil
	}
	p.mu.Lock()
	if p.turnStep == nil {
		p.turnSince, p.turnStep = time.Now(), lt.Step("source.turn", nil)
		p.turnStep.Logf("this machine's final copy waits for its turn: the machines before it in its application group have not reached the point in time of their final copies yet")
	}
	sp, since := p.turnStep, p.turnSince
	p.mu.Unlock()
	if time.Since(since) > turnMax {
		return false, transfer.Final(sp.End(errors.New("it did not become this machine's turn in its application group within " + turnMax.String())))
	}
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-p.turn:
		return false, nil
	case <-p.wake:
		return false, sp.End(errStopped)
	case <-t.C:
		return true, nil
	}
}

// itsTurn: the manager says that it is. The record has it before the copy goes
// on, whose next words are of the moment that it took.
func (p *passCtl) itsTurn(lt *trace.Logger) {
	if !p.waitsTurn() {
		return // said before, or it never waited
	}
	p.mu.Lock()
	sp := p.turnStep
	p.mu.Unlock()
	if sp != nil {
		sp.EndMsg(nil, turnText)
	} else {
		lt.Log(trace.Event{Level: trace.Info, Step: "source.turn", Ph: trace.PhOK, Msg: turnText})
	}
	close(p.turn)
}

func (p *passCtl) waitsTurn() bool {
	if p == nil || p.turn == nil {
		return false
	}
	select {
	case <-p.turn:
		return false
	default:
		return true
	}
}

// turnFirst is what a pause for the whole copy waits for (source.Options.Turn):
// this machine's writes are not recorded, and its moment is the pause.
func (p *passCtl) turnFirst(lt *trace.Logger) func() error {
	if !p.waitsTurn() {
		return nil
	}
	return func() error {
		for {
			if more, err := p.awaitTurn(lt, time.Minute); err != nil || !more {
				return err
			}
		}
	}
}

// The looks around a step's moment are the source's, where its steps need them.
func (p *passSettler) Looks() bool {
	l, ok := p.Settler.(transfer.Looker)
	return ok && l.Looks()
}

func (p *passSettler) StepAround(before, after []func()) (at time.Time, areas []transfer.StepAreas, err error) {
	return p.Settler.(transfer.Looker).StepAround(before, after)
}

func (p *passSettler) WillStop() bool { return p.stop != nil }
func (p *passSettler) Stopped() bool  { return p.services && p.stop == nil }

func (p *passSettler) Stop() error {
	if err := p.stop(); err != nil {
		return notStopped{err}
	}
	p.stop = nil
	return nil
}

// notStopped is why the chosen services were not stopped, and with it the end
// of the final copy: nothing is tried again (services.go).
type notStopped struct{ error }

func (e notStopped) Unwrap() error { return e.error }

func (p *passSettler) Pause() error {
	sp := p.lt.Step("source.freeze", trace.F{"late": true})
	p.src.logTo.Store(sp)
	p.pz.begin()
	if err := p.Settler.Pause(); err != nil {
		p.pz.gone()
		return sp.End(err)
	}
	return sp.End(nil)
}

func (p *passSettler) Resume(read bool) {
	if read && p.keep {
		return
	}
	sp := p.lt.Step("source.thaw", nil)
	p.src.logTo.Store(sp)
	p.Settler.Resume(read)
	sp.End(nil)
	p.pz.gone()
}
