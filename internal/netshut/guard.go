package netshut

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The process that keeps the network shut, and the one that has it do so.
//
// The first gets the plan as one line, answers with one line, and keeps the
// network shut for as long as it is told to go on: any byte, at least every
// Quiet. It ends, and the network is open with that, when the other end of
// the line is closed (the agent ended or was killed), when nothing came for
// Quiet (the agent hangs), or when it is killed.
//
// The network is to be shut at one certain moment, and on a machine whose
// storage is loaded the start of any program can take minutes. So the process
// is started long before (Warm): a line ahead of the plan has it load and try
// all it will need, it says that it is ready, and shuts nothing until the plan
// comes. Then nothing is started or loaded any more.
//
// Where much hangs on it, the process is asked whether Windows still has what it
// added (wordHolds). It is never added anew, so with the answer yes the network
// was shut all the time since.
//
// When the machine is told to shut down, the process is told so too (wordStay):
// from then on the network is shut without it (Block.Stay), and the end of the
// line opens nothing any more, because that is how a shutdown looks from here.
// It opens when it is told to (wordOpen), or after StayMax.

const (
	// Quiet: how long the process keeps the network shut without a word.
	Quiet = 30 * time.Second
	// Beat: how often it is to be told to go on.
	Beat = 5 * time.Second

	// StayMax: a machine that was told to shut down is off by then, or somebody
	// stopped that.
	StayMax = 15 * time.Minute

	askWarm   = "warm " // and the program's file
	saidReady = "ready"
	saidShut  = "shut"
	saidHolds = "holds"
	saidStays = "stays"
	saidNot   = "not "

	// After the plan every byte is a word. Any other: go on.
	wordOn    = '.'
	wordHolds = '?'
	wordStay  = 'S'
	wordOpen  = 'O'
)

// ErrEnded: the process ended without a word (it crashed, or was killed).
var ErrEnded = errors.New("the process that shuts it ended without a word")

// errDropped: nobody needs it any more.
var errDropped = errors.New("the process that was to shut it was ended: it was not needed any more")

// openWait: how long the process may take to end by itself before it is
// killed. stayMax: StayMax. (Variables for the tests.)
var openWait, stayMax = 3 * time.Second, StayMax

// Serve is the body of the process: prepare gets ready for it and changes
// nothing, shut does it.
func Serve(in io.Reader, out io.Writer, prepare func(program string) error, shut func(Plan) (Block, error), quiet time.Duration) {
	r := bufio.NewReader(in)
	line, err := r.ReadBytes('\n')
	if s := string(line); err == nil && strings.HasPrefix(s, askWarm) {
		if err = prepare(strings.TrimSpace(strings.TrimPrefix(s, askWarm))); err == nil {
			if _, err := fmt.Fprintln(out, saidReady); err != nil {
				return
			}
			if line, err = r.ReadBytes('\n'); err != nil {
				return // the cutover did not come to it, or the agent ended
			}
		}
	}
	var p Plan
	if err == nil {
		err = json.Unmarshal(line, &p)
	}
	var b Block
	if err == nil {
		b, err = shut(p)
	}
	not := func(err error) error {
		_, werr := fmt.Fprintln(out, saidNot+strings.ReplaceAll(err.Error(), "\n", " "))
		return werr
	}
	if err != nil {
		not(err)
		return
	}
	defer b.Open()
	if _, err := fmt.Fprintln(out, saidShut); err != nil {
		return
	}
	word, over, done := make(chan byte), make(chan struct{}), make(chan struct{})
	defer close(done)
	go func() {
		defer close(over)
		for {
			w, err := r.ReadByte()
			if err != nil {
				return
			}
			select {
			case word <- w:
			case <-done:
				return
			}
		}
	}()
	t := time.NewTimer(quiet)
	defer t.Stop()
	stays := false
	for {
		select {
		case <-over:
			if !stays {
				return
			}
			over = nil // Windows ended the agent: it goes down
		case <-t.C:
			return
		case w := <-word:
			if w == wordHolds {
				// Beside this loop: a Windows that does not answer must not
				// keep it from ending.
				go func() {
					if err := b.Holds(); err != nil {
						not(err)
						return
					}
					fmt.Fprintln(out, saidHolds)
				}()
			}
			switch {
			case w == wordOpen:
				return
			case stays:
				continue // its time runs since then
			case w == wordStay:
				if err := b.Stay(); err != nil {
					not(err)
				} else {
					stays, quiet = true, stayMax
					fmt.Fprintln(out, saidStays)
				}
			}
			if !t.Stop() {
				select {
				case <-t.C:
				default:
				}
			}
			t.Reset(quiet)
		}
	}
}

// Door is a network that is shut by a process of its own.
type Door struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	said  <-chan string
	ended chan struct{}
	once  sync.Once
	stays atomic.Bool
}

// launch starts cmd, whose body is Serve. said: its lines.
func launch(cmd *exec.Cmd) (d *Door, said <-chan string, err error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	lines := make(chan string, 4)
	d = &Door{cmd: cmd, in: in, said: lines, ended: make(chan struct{})}
	go func() {
		r := bufio.NewReader(out)
		for {
			s, err := r.ReadString('\n')
			if err != nil {
				break
			}
			select {
			case lines <- strings.TrimSpace(s):
			default: // nobody listens: it never waits for that
			}
		}
		close(lines)
		cmd.Wait()
		close(d.ended)
	}()
	return d, lines, nil
}

// refused is what the process said instead of the word it was asked for.
func refused(s string) error {
	if why := strings.TrimPrefix(s, saidNot); why != s && why != "" {
		return errors.New(why)
	}
	return ErrEnded
}

// Helper is the process before the network is shut.
type Helper struct {
	ready, drop chan struct{}

	// Set before ready is closed.
	d    *Door
	said <-chan string
	err  error

	mu            sync.Mutex
	used, dropped bool
}

// Warm starts cmd, whose body is Serve, for the program of this file, and
// returns at once: the start alone can take minutes.
func Warm(cmd *exec.Cmd, program string) *Helper {
	h := &Helper{ready: make(chan struct{}), drop: make(chan struct{})}
	go func() {
		defer close(h.ready)
		if h.d, h.said, h.err = launch(cmd); h.err != nil {
			return
		}
		go io.WriteString(h.d.in, askWarm+program+"\n") // not waited for: it may not read at all
		select {
		case s := <-h.said:
			if s != saidReady {
				h.d.Open()
				h.err = refused(s)
			}
		case <-h.drop:
			h.d.Open()
			h.err = errDropped
		}
	}()
	return h
}

// Ready is closed when the process has answered, or will not: Err says which.
func (h *Helper) Ready() <-chan struct{} { return h.ready }

// Err, once Ready is closed: why it cannot shut the network. ErrEnded: another
// one may. nil: it can.
func (h *Helper) Err() error {
	if h.err != nil {
		return h.err
	}
	select {
	case <-h.d.ended:
		return ErrEnded
	default:
		return nil
	}
}

// Shut has it shut the network, and returns when that is done. An error: the
// network is not shut, and the process is gone. Only once Ready is closed.
func (h *Helper) Shut(p Plan, wait time.Duration) (*Door, error) {
	if err := h.Err(); err != nil {
		return nil, err
	}
	h.mu.Lock()
	gone := h.dropped || h.used
	h.used = true
	h.mu.Unlock()
	if gone {
		return nil, errDropped
	}
	b, err := json.Marshal(p)
	if err != nil {
		h.d.Open()
		return nil, err
	}
	go h.d.in.Write(append(b, '\n'))
	select {
	case s := <-h.said:
		if s == saidShut {
			return h.d, nil
		}
		h.d.Open()
		return nil, refused(s)
	case <-time.After(wait):
		h.d.Open()
		return nil, fmt.Errorf("Windows did not answer within %s", wait)
	}
}

// Drop ends a process that has not been asked to shut the network, and waits
// for nothing. After Shut it does nothing: the Door is what ends it then.
func (h *Helper) Drop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.used || h.dropped {
		return
	}
	h.dropped = true
	close(h.drop)
	go func() {
		<-h.ready
		if h.d != nil {
			h.d.Open()
		}
	}()
}

// Beat tells the process to go on.
func (d *Door) Beat() error {
	_, err := d.in.Write([]byte{wordOn})
	return err
}

// Stay has the network stay shut until Windows is down, whatever happens to
// this program and that process: Windows has taken the order to shut down. An
// error: it opens when that process ends.
func (d *Door) Stay(wait time.Duration) error {
	d.stays.Store(true) // also when its answer comes too late
	return d.ask(wordStay, saidStays, wait)
}

// Holds returns nil when the network has been shut all the time since Shut:
// Windows says that it still has the block.
func (d *Door) Holds(wait time.Duration) error { return d.ask(wordHolds, saidHolds, wait) }

// ask puts a word to the process and waits for its answer. Not from two places
// at a time.
func (d *Door) ask(word byte, want string, wait time.Duration) error {
	for late := true; late; { // answers that nobody waited for any more
		select {
		case _, late = <-d.said:
		default:
			late = false
		}
	}
	if _, err := d.in.Write([]byte{word}); err != nil {
		return ErrEnded
	}
	over := time.After(wait)
	for {
		select {
		case s, ok := <-d.said:
			if s == want {
				return nil
			}
			if !ok || strings.HasPrefix(s, saidNot) {
				return refused(s)
			}
		case <-over:
			return fmt.Errorf("Windows did not answer within %s", wait)
		}
	}
}

// Ended is closed when the process is gone: the network is open then, unless
// it was told to stay shut.
func (d *Door) Ended() <-chan struct{} { return d.ended }

// Open ends the process, and returns when it is gone. The network is open then.
func (d *Door) Open() {
	defer func() {
		if d.stays.Swap(false) {
			Clear() // if the process did not come to it
		}
	}()
	d.once.Do(func() {
		d.in.Write([]byte{wordOpen})
		d.in.Close()
		select {
		case <-d.ended:
			return
		case <-time.After(openWait):
		}
		d.cmd.Process.Kill()
	})
	select {
	case <-d.ended:
	case <-time.After(10 * time.Second):
	}
}
