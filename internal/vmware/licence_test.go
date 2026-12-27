package vmware

import (
	"strings"
	"testing"
	"time"
)

// A licence says in its properties when it ends (keys expirationDate, expirationHours,
// expirationMinutes): of a vCenter host by host, of a host by itself its own.
func TestLicenceEnds(t *testing.T) {
	const vc = "0d5b7a2c-1111-4222-8333-444455556666" // about.instanceUuid of the fake
	prop := func(k, typ, v string) string {
		return `<properties><key>` + k + `</key><value xsi:type="xsd:` + typ + `">` + v + `</value></properties>`
	}
	assigned := func(id, scope, host, name, props string) string {
		return `<returnval><entityId>` + id + `</entityId><scope>` + scope + `</scope><entityDisplayName>` + host + `</entityDisplayName>` +
			`<assignedLicense><licenseKey>00000-00000-00000-00000-00000</licenseKey><editionKey>e</editionKey><name>` + name + `</name><total>0</total>` +
			prop("ProductName", "string", "VMware ESX Server") + props + `</assignedLicense></returnval>`
	}
	day := func(s string) string { return prop("expirationDate", "dateTime", s) }
	ends := func(f *fakeVC) string {
		t.Helper()
		cl, err := newClient(Config{URL: f.srv.URL, User: "admin", Password: "pw"})
		if err != nil {
			t.Fatal(err)
		}
		if err := cl.serviceContent(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := ctxTimeout(time.Minute)
		defer cancel()
		if err := cl.login(ctx); err != nil {
			t.Fatal(err)
		}
		defer cl.Close()
		l, err := cl.LicenceEnds()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(endsText(l), "; ")
	}
	sub, ev, jan := "vSphere 8 Enterprise Plus", "Evaluation Mode", day("2027-01-31T17:00:00Z")
	for _, c := range []struct{ name, assigned, want string }{
		{"no end", assigned("host-9", vc, "esx-1", sub, "") + assigned(vc, vc, "vc-1", "vCenter Server 8", ""), ""},
		{"every host", assigned("host-9", vc, "esx-1", sub, jan) + assigned("host-10", vc, "esx-2", sub, jan), sub + " ends on 2027-01-31 17:00 UTC"},
		{"one of two", assigned("host-9", vc, "esx-1", sub, "") + assigned("host-10", vc, "esx-2", ev, day("2026-12-30T10:00:00.293202Z")), ev + " ends on 2026-12-30 10:00 UTC (esx-2)"},
		{"the vCenter's own", assigned("host-9", vc, "esx-1", sub, "") + assigned(vc, vc, "vc-1", "vCenter Server 8", jan), "vCenter Server 8 ends on 2027-01-31 17:00 UTC"},
		{"evaluations of one day, and a later end", assigned("host-9", vc, "esx-1", ev, day("2026-12-30T10:00:00Z")) + assigned("host-10", vc, "esx-2", ev, day("2026-12-30T11:00:00Z")) +
			assigned("host-11", vc, "esx-3", sub, jan), ev + " ends on 2026-12-30 10:00 UTC (esx-1, esx-2); " + sub + " ends on 2027-01-31 17:00 UTC (esx-3)"},
		{"another product, a linked vCenter", assigned("host-9", vc, "esx-1", sub, "") + assigned("domain-c8", vc, "cluster", "vSAN", jan) +
			assigned("host-9", "bbbb", "other", sub, jan), ""},
	} {
		f := probeFake(t, "VirtualCenter")
		f.assigned = c.assigned
		if got := ends(f); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	f := probeFake(t, "VirtualCenter")
	if got := ends(f); got != "" {
		t.Errorf("a server without that manager: %q", got)
	}
	f = probeFake(t, "HostAgent")
	if got := ends(f); got != "" {
		t.Errorf("a host that says nothing: %q", got)
	}
	f.licProps = prop("expirationHours", "long", "48") + prop("expirationMinutes", "long", "0")
	if got, want := ends(f), ev+" ends on "+time.Now().Add(48*time.Hour).UTC().Format("2006-01-02 15:00 UTC"); got != want {
		t.Errorf("hours only: %q, want %q", got, want)
	}
	f.licProps = prop("expirationHours", "long", "0") + prop("expirationMinutes", "long", "0")
	if got := ends(f); got != "" {
		t.Errorf("no hours and no date: %q", got)
	}
	f.licProps = day("2027-01-31T17:00:00Z")
	var got []LicenceEnd
	_, c := probe(f, "pw", ProbeOptions{LicenceEnds: func(l []LicenceEnd) { got = l }})
	if want := "Evaluation Mode (eval); Evaluation Mode ends on 2027-01-31 17:00 UTC"; c["licence"].Detail != want || len(got) != 1 {
		t.Errorf("the check: %q, want %q; %v", c["licence"].Detail, want, got)
	}
}
