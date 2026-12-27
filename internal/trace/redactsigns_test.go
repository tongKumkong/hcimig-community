package trace

import (
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// A rule runs only on a text that has its word (signs). What comes out has to be
// what all the rules make of it, whatever the text.
func TestRulesLeftOutWouldFindNothing(t *testing.T) {
	parts := []string{"authorization", "Authorization", "proxy-authorization", "cookie", "Set-Cookie", "x-hcimig-node", "X-Hcimig-Enroll",
		"--token", "--enroll", "--password", "--pass", "--secret", "-", "--", "bearer", "Bearer", "basic", "token", "HCIMIG_TOKEN",
		"password", "passwd", "secret", "ticket", "enroll", "_pass", "VSPHERE_PASS", "soap_session", "vmware_soap_session", "hcimig_admin",
		"sessionid", "ApiKey", "api_key", "sk", "psk", "pwd", "PWD", "disk", "task", "https://", "proxy://user:geheim@host", "://", "@",
		"hj1-abcde-abcde-abcde-abcde-abcde", "hj1", "<password>", "</password>", "<SessionID>", "<token>", "<key>", "</", "\"", "'", "=", ":",
		" ", "  ", "\t", "\n", "\r", "\f", "\v", ";", ",", "_", ".", "0", "7", "abc", "abcdef0123", "***", "é", "to\u212aen", "pa\u017f\u017fword",
		"di\u017fk", "\xff", "\xc5", "\xe2\x84", "x", "<", ">", "{", "}"}
	n := 30000
	if v, err := strconv.Atoi(os.Getenv("HCIMIG_TEST_TEXTS")); err == nil {
		n = v
	}
	rnd, masked := rand.New(rand.NewSource(int64(n))), 0
	for i := 0; i < n; i++ {
		var b strings.Builder
		for k := 1 + rnd.Intn(9); k > 0; k-- {
			b.WriteString(parts[rnd.Intn(len(parts))])
		}
		s := b.String()
		got, want := redact(s, 0), redact(s, signAll)
		if got != want {
			t.Fatalf("%q became %q, with every rule %q", s, got, want)
		}
		if got != s {
			masked++
		}
	}
	if masked < n/10 {
		t.Errorf("only %d of %d texts had something to mask: this test shows little", masked, n)
	}
}

// A log is masked record by record, a record of several lines as one text.
func TestALogIsMaskedRecordByRecord(t *testing.T) {
	Secret("geheim-7f3a9c")
	in := "2026-12-25T08:47:11+00:00 hcimig kernel: Command line: hcimig.token=abcdef quiet\n" +
		"2026-12-25T08:47:12+00:00 hcimig run-manager[364]: settings:\n" +
		"                                                    password:\n" +
		"                                                      hunter2 and more\n" +
		"2026-12-25T08:47:13+00:00 hcimig systemd[1]: the last word is a secret:\n" +
		"2026-12-25T08:47:14+00:00 hcimig run-manager[364]: signed in with geheim-7f3a9c\n" +
		"\n" +
		"no newline at the end, token=xyz"
	want := "2026-12-25T08:47:11+00:00 hcimig kernel: Command line: hcimig.token=*** quiet\n" +
		"2026-12-25T08:47:12+00:00 hcimig run-manager[364]: settings:\n" +
		"                                                    password:\n" +
		"                                                      *** and more\n" +
		"2026-12-25T08:47:13+00:00 hcimig systemd[1]: the last word is a secret:\n" +
		"2026-12-25T08:47:14+00:00 hcimig run-manager[364]: signed in with ***\n" +
		"\n" +
		"no newline at the end, token=***"
	if got := string(RedactLines([]byte(in))); got != want {
		t.Errorf("masked:\n%s\nwant:\n%s", got, want)
	}
	if got := RedactLines(nil); len(got) != 0 {
		t.Errorf("nothing became %q", got)
	}
}
