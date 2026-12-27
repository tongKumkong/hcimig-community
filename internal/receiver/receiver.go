// Package receiver is the destination side: it runs inside the boot image on
// the new VM, accepts one sender at a time and writes the VM's disks.
package receiver

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// FinalizeJob is what the finalize script receives as JSON.
type FinalizeJob struct {
	Machine *inventory.Machine    `json:"machine"`
	Targets []transfer.TargetInfo `json:"targets"`
	Options map[string]string     `json:"options"`
}

// FinalizeCommand returns a finalize step that runs an external program
// (the boot image ships /usr/lib/hcimig/finalize.sh) with the job as a JSON
// file. Keeping the guest fixes in a script lets a field engineer read and
// adjust them on site.
func FinalizeCommand(command string, logf func(string, ...interface{})) transfer.FinalizeFunc {
	f := FinalizeCommandT(command, logf, nil)
	return func(m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
		return f(nil, m, targets, opts)
	}
}

// Marker is the prefix of the machine-readable lines finalize.sh prints:
//
//	##hcimig step=<name> status=start|ok|fail|skip|warn|fact [key=<k>] [msg=<text to end of line>]
const Marker = "##hcimig "

// ParseMarker reads one marker line. ok is false for ordinary lines.
func ParseMarker(line string) (step, status, key, msg string, ok bool) {
	if !strings.HasPrefix(line, Marker) {
		return "", "", "", "", false
	}
	rest := strings.TrimSpace(line[len(Marker):])
	for rest != "" {
		if strings.HasPrefix(rest, "msg=") {
			msg = strings.TrimSpace(rest[4:])
			break
		}
		tok := rest
		if i := strings.IndexByte(rest, ' '); i >= 0 {
			tok, rest = rest[:i], strings.TrimSpace(rest[i+1:])
		} else {
			rest = ""
		}
		kv := strings.SplitN(tok, "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "step":
			step = kv[1]
		case "status":
			status = kv[1]
		case "key":
			key = kv[1]
		}
	}
	return step, status, key, msg, step != "" && status != ""
}

// FinalizeCommandT is FinalizeCommand recording the script's work in tl:
// each marker becomes a finalize.<name> event (start/ok/fail/skip of a
// sub-step, a warning, or a fact the script found) and every output line is
// also kept as a debug finalize.output event. The text returned (the human
// log) is the output without the marker lines.
func FinalizeCommandT(command string, logf func(string, ...interface{}), said func(line string)) func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
	return func(tl *trace.Logger, m *inventory.Machine, targets []transfer.TargetInfo, opts map[string]string) (string, error) {
		dir, err := os.MkdirTemp("", "hcimig-finalize")
		if err != nil {
			return "", err
		}
		defer os.RemoveAll(dir)
		job := filepath.Join(dir, "job.json")
		b, _ := json.MarshalIndent(FinalizeJob{Machine: m, Targets: targets, Options: opts}, "", "  ")
		if err := os.WriteFile(job, b, 0o600); err != nil {
			return "", err
		}
		cmd := exec.Command(command, job)
		pr, pw := io.Pipe()
		cmd.Stdout, cmd.Stderr = pw, pw
		if err := cmd.Start(); err != nil {
			return "", fmt.Errorf("%s: %v", command, err)
		}
		waitErr := make(chan error, 1)
		go func() { e := cmd.Wait(); pw.Close(); waitErr <- e }()

		start := time.Now()
		stopProg := make(chan struct{})
		var lines int64
		var lmu sync.Mutex
		go func() {
			t := time.NewTicker(trace.ProgressEvery)
			defer t.Stop()
			for {
				select {
				case <-stopProg:
					return
				case <-t.C:
					lmu.Lock()
					n := lines
					lmu.Unlock()
					tl.Log(trace.Event{Level: trace.Debug, Step: "finalize", Ph: trace.PhProgress, Msg: fmt.Sprintf("finalize still running after %s (%d lines of output)", time.Since(start).Round(time.Second), n),
						F: trace.F{"elapsed_s": int64(time.Since(start).Seconds()), "lines": n}})
				}
			}
		}()
		spans := map[string]*trace.Span{}
		var order []string
		var human strings.Builder
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), lineMost)
		sc.Split(linesOrPieces)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			lmu.Lock()
			lines++
			lmu.Unlock()
			tl.Event(trace.Debug, "finalize.output", line, nil)
			if said != nil {
				said(line)
			}
			name, status, key, msg, ok := ParseMarker(line)
			if !ok {
				human.WriteString(line + "\n")
				continue
			}
			step := "finalize." + name
			sp := spans[name]
			switch status {
			case "start":
				if sp != nil && !sp.Ended() {
					sp.End(nil)
				}
				sp = tl.Step(step, nil)
				spans[name] = sp
				order = append(order, name)
			case "ok", "fail", "skip":
				if sp == nil || sp.Ended() {
					sp = tl.Step(step, nil)
					spans[name] = sp
					order = append(order, name)
				}
				switch status {
				case "ok":
					sp.EndMsg(nil, orDefault(msg, step+" done"))
				case "fail":
					sp.EndMsg(errors.New(orDefault(msg, "failed")), step+" FAILED")
				default:
					sp.Skip(orDefault(msg, "not needed"))
				}
			case "warn":
				tl.Event(trace.Warn, step, msg, nil)
			case "fact":
				f := trace.F{}
				if key != "" {
					f[key] = msg
					if sp != nil && !sp.Ended() {
						sp.Set(key, msg)
					}
				}
				tl.Event(trace.Info, step, strings.TrimSpace(key+": "+msg), f)
			default:
				tl.Event(trace.Info, step, msg, trace.F{"status": status})
			}
		}
		err = <-waitErr
		close(stopProg)
		for _, n := range order {
			if sp := spans[n]; !sp.Ended() {
				sp.End(errors.New("the script ended before this step finished"))
			}
		}
		out := human.String()
		if logf != nil {
			logf("finalize output:\n%s", out)
		}
		if err != nil {
			return out, fmt.Errorf("%s: %v", command, err)
		}
		return out, nil
	}
}

// lineMost: a longer line of the script's output is taken in pieces.
const lineMost = 1 << 20

// linesOrPieces is bufio.ScanLines for output that may have no line ends (a
// program of the guest that draws its progress). The scanner stops at a line
// that it cannot hold; nobody would read on, and the script and the cutover
// would wait for each other for ever.
func linesOrPieces(data []byte, atEOF bool) (n int, line []byte, err error) {
	if n, line, err = bufio.ScanLines(data, atEOF); n == 0 && len(data) >= lineMost {
		return len(data), data, nil
	}
	return n, line, err
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

// Server accepts senders directly.
type Server struct {
	R     *transfer.Receiver
	Job   string
	Token string
	Logf  func(string, ...interface{})
	// Trace records the steps of each session (optional).
	Trace *trace.Logger
	// OnFinalized is called after a successful final pass.
	OnFinalized func()
	// Dial opens the relay connection (nil: TLS to host:port). A managed
	// receiver at another site reaches the relay through the manager's
	// public listener (https://...), possibly through a proxy.
	Dial func(addr string, timeout time.Duration) (net.Conn, string, error)

	mu        sync.Mutex
	relayAddr string
	pass      int
	conns     map[*proto.Conn]string // open sessions (and parked relay connections) -> job
}

// track remembers an open connection of a job until it ends.
func (s *Server) track(pc *proto.Conn, job string, open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[*proto.Conn]string{}
	}
	if open {
		s.conns[pc] = job
	} else {
		delete(s.conns, pc)
	}
}

// Drop closes the connections of job (the operator stopped the copy). The
// guest adaptation is never interrupted. Blocks already written stay.
func (s *Server) Drop(job string) (int, error) { return s.DropWhy(job, false) }

// DropWhy is Drop; paused: the manager paused the copy to go on later, and
// the session's steps end as paused, not as stopped or failed.
func (s *Server) DropWhy(job string, paused bool) (int, error) {
	return s.DropFor(job, paused, false)
}

// DropFor is DropWhy; person: a person paused the copy (it goes on when it
// is resumed), said as such by the steps that end.
func (s *Server) DropFor(job string, paused, person bool) (int, error) {
	if s.R != nil && s.R.Status().Phase == "finalizing" {
		return 0, errors.New("the guest is being adapted; that is not interrupted")
	}
	s.mu.Lock()
	var cs []*proto.Conn
	for pc, j := range s.conns {
		if j == job {
			cs = append(cs, pc)
		}
	}
	s.mu.Unlock()
	for _, pc := range cs {
		if s.R != nil && paused {
			s.R.MarkPaused(pc)
		} else if s.R != nil && person {
			s.R.MarkPersonPaused(pc)
		} else if s.R != nil {
			s.R.MarkDropped(pc)
		}
		pc.Close()
	}
	return len(cs), nil
}

// SetPass sets the pass number recorded with the events of the next session.
func (s *Server) SetPass(n int) {
	s.mu.Lock()
	s.pass = n
	s.mu.Unlock()
}

func (s *Server) tl(job string) *trace.Logger {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Trace == nil {
		return nil
	}
	return s.Trace.With(job, s.pass)
}

// SetJob changes the job this receiver accepts (managed mode: the manager
// assigns the job after the VM has booted).
func (s *Server) SetJob(job, token, relay string) {
	s.mu.Lock()
	s.Job, s.Token, s.relayAddr = job, token, relay
	s.mu.Unlock()
}

func (s *Server) current() (job, token, relay string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Job, s.Token, s.relayAddr
}

// assignWait: how long a caller waits for a new VM that has no job yet.
var assignWait = 10 * time.Second

// currentSoon is current, but gives a VM without a job a moment to get one.
// The manager tells the source and the new VM at the same time; on a fast
// network the source can be here first, and "unknown job" ended the copy
// (the lab, 2026-12-15: 3 ms).
func (s *Server) currentSoon() (job, token, relay string) {
	for end := time.Now().Add(assignWait); ; time.Sleep(50 * time.Millisecond) {
		job, token, relay = s.current()
		if job != "" || time.Now().After(end) {
			return
		}
	}
}

func (s *Server) logf(f string, a ...interface{}) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

// note records a line of the job it belongs to (so that it carries the job
// and the pass), at the level given; without a trace logger, lines above
// debug go to Logf.
func (s *Server) note(job, level, step, msg string, f trace.F) {
	if tl := s.tl(job); tl != nil {
		tl.Event(level, step, msg, f)
		return
	}
	if level != trace.Debug {
		s.logf("%s", msg)
	}
}

// relayWarnAfter: how long the relay may be out of reach before one warning
// says so (each failed try is a debug line).
var relayWarnAfter = time.Minute

// Listen serves senders on addr until the listener fails.
func (s *Server) Listen(addr string) error {
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		return err
	}
	ln, err := tls.Listen("tcp", addr, proto.ServerTLS(cert))
	if err != nil {
		return err
	}
	s.logf("listening on %s", ln.Addr())
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.handle(c, fp)
	}
}

func (s *Server) handle(c net.Conn, fp string) {
	defer c.Close()
	pc := proto.NewConn(c)
	role, job, err := proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) {
		j, t, _ := s.currentSoon()
		return t, role == proto.RoleSender && job == j && t != ""
	})
	if err != nil {
		j, _, _ := s.current()
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			// The sender opens a connection and closes it at once to learn
			// whether it can reach this VM directly: not a problem.
			s.note(j, trace.Debug, "connect", fmt.Sprintf("connection test from %s (the sender checks that it can reach this VM directly)", c.RemoteAddr()),
				trace.F{"peer": c.RemoteAddr().String()})
			return
		}
		s.note(j, trace.Info, "connect", fmt.Sprintf("refused a connection from %s: %v (not a sender of this VM's job, or an older one)", c.RemoteAddr(), err),
			trace.F{"peer": c.RemoteAddr().String()})
		return
	}
	_ = role
	s.tl(job).Done("connect", fmt.Sprintf("sender %s connected directly", c.RemoteAddr()), trace.F{"mode": "direct", "peer": c.RemoteAddr().String()})
	s.serve(pc, job)
}

// serveRelay waits for the first frame of a sender spliced through the
// relay, records the connection, then serves it.
func (s *Server) serveRelay(pc *proto.Conn, job, addr string) {
	s.tl(job).Event(trace.Debug, "connect", "waiting at the relay "+addr+" for a sender", trace.F{"mode": "relay", "relay": addr})
	s.serve(pc, job)
}

func (s *Server) serve(pc *proto.Conn, job string) {
	s.track(pc, job, true)
	defer s.track(pc, job, false)
	fin, err := s.R.ServeLogged(pc, s.tl(job))
	if errors.Is(err, transfer.ErrNoSession) {
		// The connection parked at the relay (or a direct one) that the
		// sender did not use for this pass: it took the other path.
		s.note(job, trace.Debug, "connect", "a connection closed without being used for this pass (the sender took the other path: directly or through the relay)", nil)
		return
	}
	if err != nil {
		// ServeLogged recorded the failure with its step; this only closes
		// the session.
		s.note(job, trace.Debug, "connect", fmt.Sprintf("session ended: %v", err), nil)
		if s.tl(job) == nil {
			s.logf("session failed: %v", err)
		}
		return
	}
	s.note(job, trace.Info, "", "pass complete", nil)
	if fin && s.OnFinalized != nil {
		s.OnFinalized()
	}
}

// Relay keeps one connection parked at a relay (the manager). When a sender
// for the same job arrives there, the relay splices the two and the session
// runs over it. Use it when the source cannot reach the destination VM.
func (s *Server) Relay(addr string) {
	s.mu.Lock()
	if addr != "" {
		s.relayAddr = addr
	}
	s.mu.Unlock()
	var failingSince time.Time
	warned := false
	failed := func(job, addr string, err error) {
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		s.note(job, trace.Debug, "relay", fmt.Sprintf("relay %s: %v (trying again)", addr, err), trace.F{"relay": addr})
		if !warned && time.Since(failingSince) >= relayWarnAfter {
			warned = true
			port := addr
			if _, p, e := net.SplitHostPort(addr); e == nil {
				port = p
			}
			s.note(job, trace.Warn, "relay", fmt.Sprintf("this new VM has not reached the manager's relay at %s for %s (%v). A copy still works when the source can reach this VM directly; "+
				"if it cannot, open TCP port %s from this VM to the manager in the firewall", addr, time.Since(failingSince).Round(time.Second), err, port),
				trace.F{"relay": addr, "failing_s": int64(time.Since(failingSince).Seconds())})
		}
	}
	for {
		job, token, addr := s.current()
		if addr == "" || token == "" {
			time.Sleep(3 * time.Second)
			continue
		}
		dial := s.Dial
		if dial == nil {
			dial = func(a string, t time.Duration) (net.Conn, string, error) { return proto.DialTLS(a, t) }
		}
		c, fp, err := dial(addr, 15*time.Second)
		if err != nil {
			failed(job, addr, err)
			time.Sleep(5 * time.Second)
			continue
		}
		pc := proto.NewConn(c)
		if err := proto.ClientHandshake(pc, proto.RoleReceiver, job, token, fp); err != nil {
			failed(job, addr, err)
			c.Close()
			time.Sleep(10 * time.Second)
			continue
		}
		if warned {
			s.note(job, trace.Info, "relay", fmt.Sprintf("the manager's relay at %s is reachable again", addr), trace.F{"relay": addr})
		}
		failingSince, warned = time.Time{}, false
		s.serveRelay(pc, job, addr)
		c.Close()
		time.Sleep(time.Second)
	}
}
