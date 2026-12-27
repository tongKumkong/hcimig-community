package transfer

import (
	"bytes"
	"crypto/tls"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// muteConn sends nothing any more once it is mute, and says nothing of it: a firewall forgot the
// connection.
type muteConn struct {
	net.Conn
	mute atomic.Bool
}

func (c *muteConn) Write(p []byte) (int, error) {
	if c.mute.Load() {
		return len(p), nil
	}
	return c.Conn.Write(p)
}

// While the new VM adapts the system, the source only waits. When its connection dies then, it
// asks again soon and gets the answer that is there. (The lab, 2026-12-27: it noticed after 60
// seconds, 35 of them after the end of the adaptation, and its new VM started so much later.)
func TestAConnectionThatDiesWhileTheNewVMAdapts(t *testing.T) {
	defer func(a, b, c, d time.Duration) { PingEvery, PingIdle, AdaptIdle, proto.TightPingEvery = a, b, c, d }(PingEvery, PingIdle, AdaptIdle, proto.TightPingEvery)
	PingEvery, PingIdle, AdaptIdle, proto.TightPingEvery = 4*time.Second, 6*time.Second, 400*time.Millisecond, 40*time.Millisecond
	for _, dies := range []bool{false, true} {
		src := &memSource{data: make([]byte, 1<<20)}
		src.write(0, bytes.Repeat([]byte("x"), 1<<20))
		var line *muteConn
		r := &Receiver{Disks: []TargetDisk{&memTarget{name: "/dev/vda", data: make([]byte, 1<<20)}}}
		runs := 0
		r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
			runs++
			line.mute.Store(dies)
			time.Sleep(time.Second) // longer than the source takes silence for
			return "adapted", nil
		}
		cert, fp, err := proto.SelfSigned()
		if err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan struct{}, 4)
		go func() {
			for {
				raw, err := ln.Accept()
				if err != nil {
					return
				}
				l := &muteConn{Conn: raw}
				if line == nil {
					line = l
				}
				go func() {
					defer func() { served <- struct{}{} }()
					pc := proto.NewConn(tls.Server(l, proto.ServerTLS(cert)))
					defer pc.Close()
					if _, _, err := proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return "secret", true }); err == nil {
						r.Serve(pc)
					}
				}()
			}
		}()
		pass := func(o SendOptions) (*SendResult, error) {
			t.Helper()
			raw, seen, err := proto.DialTLS(ln.Addr().String(), 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			c := proto.NewConn(raw)
			defer c.Close()
			if err := proto.ClientHandshake(c, proto.RoleSender, "job1", "secret", seen); err != nil {
				t.Fatal(err)
			}
			return Send(c, &inventory.Machine{Hostname: "t", OS: "test", Firmware: "bios"}, []SourceDisk{src.open("sda", 0, nil, "d")}, o)
		}
		began := time.Now()
		o := SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, FinalID: "f1", Logf: t.Logf}
		res, err := pass(o)
		if dies {
			if err == nil {
				t.Fatal("the answer arrived over a dead connection")
			}
			o.ResumeFinal, o.SourceReleased = true, true
			res, err = pass(o)
			<-served
		}
		if err != nil || !res.FinalizeOK || res.FinalizeLog != "adapted" || runs != 1 {
			t.Errorf("dies %v: %v %+v, adapted %d times", dies, err, res, runs)
		}
		if took := time.Since(began); took > 2500*time.Millisecond {
			t.Errorf("dies %v: over after %s", dies, took)
		}
		ln.Close()
		<-served
	}
}
