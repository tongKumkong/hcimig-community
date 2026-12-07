package manager

import (
	"strings"
	"testing"

	"hcimig/internal/trace"
)

// TLS errors of the admin listener reach the trail: a refused certificate
// as a warning with what to do, at most once a minute per address.
func TestAdminListenerErrorsInTrail(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	w := &adminErrLog{m: m}
	w.Write([]byte("http: TLS handshake error from 192.0.2.44:51000: remote error: tls: bad certificate\n"))
	w.Write([]byte("http: TLS handshake error from 192.0.2.44:51001: remote error: tls: bad certificate\n"))
	n := 0
	for _, e := range m.tr.Recent(50) {
		if e.Step == "api.tls" {
			n++
			if e.Level != trace.Warn || !strings.Contains(e.Msg, "fingerprint the console shows") {
				t.Fatalf("event: %+v", e)
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d events, want 1 (the second within the minute is counted, not logged)", n)
	}
}
