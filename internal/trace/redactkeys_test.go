package trace

import (
	"strings"
	"testing"
)

// Field names: what is kept and what is dropped, both ways.
func TestRedactFieldNames(t *testing.T) {
	kept := F{"passes": []interface{}{map[string]interface{}{"compared": 1}}, "pass_no": 3, "lost_pass": 2, "report_pass": 4,
		"pass_s": 10, "pass": 5, "bypass_proxy": "on", "authority": "ca1", "passthrough": "scsi", "had_password": true,
		"keyed": "k", "disk": 0, "sessions": 3, "ended_sessions": 1, "vmid": "100", "token_ok": nil}
	out := RedactFields(kept)
	for k := range kept {
		if _, ok := out[k]; !ok {
			t.Errorf("field %q was dropped; it holds no secret", k)
		}
	}
	gone := F{"password": "x1", "Password": "x2", "passwd": "x3", "pwd": "x4", "secret": "x5", "secret_key": "x6",
		"secretKey": "x7", "sk": "x8", "token": "x9", "csrf_token": "x10", "CSRFPreventionToken": "x11", "cookie": "x12",
		"LoginAuthCookie": "x13", "ticket": "x14", "Authorization": "x15", "auth": "x16", "session": "x17",
		"session_id": "x18", "vmware_soap_session": "x19", "VSPHERE_PASS": "x20", "admin_pass": "x21", "pass": "x22",
		"x-auth-token": "x23", "AccessKeySecret": "x24", "enroll": "x25", "api_key": "x26", "psk": "x27",
		"secret_count": 5, "token_number": 7}
	out = RedactFields(gone)
	for k := range gone {
		if _, ok := out[k]; ok {
			t.Errorf("field %q was kept; it may hold a secret", k)
		}
	}
	if j := string(RedactJSON([]byte(`{"job":{"passes":[{"compared":1}],"pass_no":3,"lost_pass":2},"password":"zz9988"}`))); !strings.Contains(j, `"passes"`) ||
		!strings.Contains(j, `"pass_no"`) || !strings.Contains(j, `"lost_pass"`) || strings.Contains(j, "zz9988") {
		t.Errorf("RedactJSON: %s", j)
	}
}

// Text: quoted values are masked whole; short keys only as whole words.
func TestRedactQuotedAndShortKeys(t *testing.T) {
	cases := []struct{ in, mustNot string }{
		{`{"password":"Secr3t value with space","user":"a"}`, "value with space"},
		{`password: "Secr3t value"`, "value"},
		{`password='two words here'`, "words here"},
		{`login failed: {"pwd":"Hunter2222"}`, "Hunter2222"},
		{`SK=abcdefghijk`, "abcdefghijk"},
		{`sk: "abc defghijk"`, "defghijk"},
		{`psk=MyWifiKey123`, "MyWifiKey123"},
		{`passwd=letmein99`, "letmein99"},
	}
	for _, c := range cases {
		if out := Redact(c.in); strings.Contains(out, c.mustNot) || !strings.Contains(out, Mask) {
			t.Errorf("Redact(%q) = %q", c.in, out)
		}
	}
	if out := Redact(`{"password":"Secr3t value","user":"alice"}`); !strings.Contains(out, `"user":"alice"`) {
		t.Errorf("text after a masked quoted value was eaten: %q", out)
	}
	for _, s := range []string{"disk=0 task=17 desk: 3", "pass 4: compared 1.0 GiB", "risk=low"} {
		if Redact(s) != s {
			t.Errorf("Redact changed harmless text %q -> %q", s, Redact(s))
		}
	}
}
