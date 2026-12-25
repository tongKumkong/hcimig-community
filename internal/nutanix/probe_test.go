package nutanix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"

	"hcimig/internal/compat"
)

func probeN(f *fake, pass string) (*compat.Report, map[string]compat.Check) {
	return probeDial(f, pass, nil)
}

func probeDial(f *fake, pass string, dial func(ctx context.Context, addr string) (net.Conn, error)) (*compat.Report, map[string]compat.Check) {
	r := Probe(Config{URL: f.srv.URL, User: testUser, Password: pass, Insecure: true, ProbeDial: dial}, "ntnx")
	m := map[string]compat.Check{}
	for _, c := range r.Checks {
		m[c.ID] = c
	}
	return r, m
}

func TestProbeAHV(t *testing.T) {
	f := newFake(t)
	r, c := probeN(f, testPass)
	if r.Verdict != compat.Ready || r.Tested || r.Version != "6.5.2" {
		t.Fatalf("%s tested=%v %q %+v", r.Verdict, r.Tested, r.Version, r.Checks)
	}
	for _, id := range []string{"signin", "prism-element", "hypervisor", "list-vms", "snapshots", "images", "v3-images"} {
		if c[id].Status != compat.OK {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if c["version"].Status != compat.Warn || !strings.Contains(c["version"].Detail, "not tested with this version") || c["role"].Status != compat.Skip {
		t.Errorf("%+v %+v", c["version"], c["role"])
	}
	if f.count("POST") != 0 || f.count("DELETE") != 0 {
		t.Fatalf("the check must not write: %v", f.calls)
	}
}

func TestProbeESXiClusterAndCentral(t *testing.T) {
	f := newFake(t)
	f.hypervisors = []string{"kVMware"}
	r, c := probeN(f, testPass)
	if r.Verdict != compat.Blocked || c["hypervisor"].Status != compat.Fail || !strings.Contains(c["hypervisor"].Fix, "VMware connection") {
		t.Fatalf("%s %+v", r.Verdict, c["hypervisor"])
	}
	f.hypervisors = []string{"kKvm"}
	f.multicluster = true
	r, c = probeN(f, testPass)
	if r.Verdict != compat.Blocked || c["prism-element"].Status != compat.Fail {
		t.Fatalf("%s %+v", r.Verdict, c["prism-element"])
	}
}

func TestProbeWrongPassword(t *testing.T) {
	f := newFake(t)
	r, c := probeN(f, "Bad-Nx-pass-77")
	if r.Verdict != compat.Blocked || c["signin"].Status != compat.Fail || c["list-vms"].Status != compat.Skip {
		t.Fatalf("%s %+v", r.Verdict, c["signin"])
	}
	if b, _ := json.Marshal(r); bytes.Contains(b, []byte("Bad-Nx-pass-77")) || bytes.Contains(b, []byte(testPass)) {
		t.Fatal("password in the report")
	}
}

// "Fast read over iSCSI": the Data Services IP on 3260 and every
// controller VM on 3205 must answer; one that does not is named.
func TestProbeISCSI(t *testing.T) {
	f := newFake(t)
	_, c := probeN(f, testPass)
	if c["iscsi"].Status != compat.Warn || !strings.Contains(c["iscsi"].Detail, "no Data Services IP") {
		t.Fatalf("no DSIP: %+v", c["iscsi"])
	}
	f.dsip = "192.0.2.19"
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			cn, err := ln.Accept()
			if err != nil {
				return
			}
			cn.Close()
		}
	}()
	blocked := "192.0.2.23:3205"
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		if addr == blocked {
			return nil, errors.New("connection timed out")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", ln.Addr().String())
	}
	_, c = probeDial(f, testPass, dial)
	if c["iscsi"].Status != compat.Warn || !strings.Contains(c["iscsi"].Detail, "controller VM(s) 192.0.2.23 do not answer on port 3205") || !strings.Contains(c["iscsi"].Fix, "or put a collector on the cluster") {
		t.Fatalf("blocked CVM: %+v", c["iscsi"])
	}
	blocked = ""
	_, c = probeDial(f, testPass, dial)
	if c["iscsi"].Status != compat.OK || !strings.Contains(c["iscsi"].Detail, "192.0.2.21, 192.0.2.23, 192.0.2.24 (port 3205)") {
		t.Fatalf("all open: %+v", c["iscsi"])
	}
	// A network of its own for iSCSI: its address is the one that is tried, and
	// named with what to do when this computer is not in that network.
	f.segIP = "192.0.2.119"
	_, c = probeDial(f, testPass, func(ctx context.Context, addr string) (net.Conn, error) {
		if addr != "192.0.2.119:3260" {
			return nil, errors.New("connection timed out")
		}
		return dial(ctx, addr)
	})
	if c["iscsi"].Status != compat.OK || !strings.Contains(c["iscsi"].Detail, "network of its own for iSCSI: its address there, 192.0.2.119, answers") {
		t.Fatalf("a network of its own: %+v", c["iscsi"])
	}
	_, c = probeDial(f, testPass, func(ctx context.Context, addr string) (net.Conn, error) {
		return nil, errors.New("connection timed out")
	})
	if c["iscsi"].Status != compat.Warn || !strings.Contains(c["iscsi"].Detail, "(192.0.2.119, 192.0.2.19)") || !strings.Contains(c["iscsi"].Fix, "a network card in that network") {
		t.Fatalf("not in that network: %+v", c["iscsi"])
	}
	if f.count("POST") != 0 || f.count("DELETE") != 0 {
		t.Fatalf("the check must not write: %v", f.calls)
	}
}
