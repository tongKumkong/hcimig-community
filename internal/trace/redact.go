package trace

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"
)

// Mask replaces every secret value.
const Mask = "***"

// secrets are found by their first secretPrefix bytes: a text is scanned
// once, whatever the number of secrets (a manager with 5,000 machines has
// over 15,000: node secrets, job tokens).
const secretPrefix = 6

var secrets struct {
	sync.RWMutex
	set      map[string]bool
	byPrefix map[string][]string
}

// Secret registers a value that must never appear in any event, file or
// bundle: tokens, enrollment secrets, passwords, session tickets. Wherever the
// literal value shows up later (also inside error strings from libraries) it
// is replaced by ***. Values shorter than 6 characters are ignored: masking
// them would garble ordinary text.
func Secret(values ...string) {
	secrets.Lock()
	defer secrets.Unlock()
	if secrets.set == nil {
		secrets.set, secrets.byPrefix = map[string]bool{}, map[string][]string{}
	}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if len(v) < secretPrefix || secrets.set[v] {
			continue
		}
		secrets.set[v] = true
		p := v[:secretPrefix]
		secrets.byPrefix[p] = append(secrets.byPrefix[p], v)
	}
}

// Secret-looking keys: a field whose name matches is dropped entirely.
//
// A key is split into words (at "_", "-", ".", spaces and lower-to-upper
// case changes) and judged by them, so that "passes", "pass_no",
// "bypass_proxy" and "authority" stay while "password", "VSPHERE_PASS",
// "secretKey", "x-auth-token" and "pwd" go. When in doubt it is a secret.
var (
	// secretParts: anywhere in the key (separators removed, lower case).
	secretParts = []string{"secret", "token", "cookie", "ticket", "password", "passwd", "passphrase", "credential",
		"apikey", "privatekey", "sessionid", "soapsession", "hcimigadmin"}
	// secretWords: a whole word of the key.
	secretWords = map[string]bool{"pwd": true, "pw": true, "sk": true, "psk": true, "auth": true, "authorization": true,
		"authentication": true, "session": true, "otp": true, "enroll": true}
	// numberWords: words that name a secret only when the value is text: a
	// number under "pass" is a pass number ("pass", "pass_no", "report_pass"),
	// text under "admin_pass" is a password.
	numberWords = map[string]bool{"pass": true}
)

// keyWords splits a key into lower-case words.
func keyWords(k string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(k)
	for i, r := range rs {
		switch {
		case r == '_' || r == '-' || r == '.' || r == ' ' || r == ':' || r == '/':
			flush()
			continue
		case unicode.IsUpper(r) && i > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1])):
			flush()
		case unicode.IsUpper(r) && i > 0 && i+1 < len(rs) && unicode.IsUpper(rs[i-1]) && unicode.IsLower(rs[i+1]):
			flush() // "CSRFPrevention": CSRF | Prevention
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// keyClass: 0 not a secret, 1 a secret only when its value is text, 2 a
// secret.
func keyClass(k string) int {
	flat := strings.ToLower(k)
	for _, sep := range []string{"_", "-", ".", " "} {
		flat = strings.ReplaceAll(flat, sep, "")
	}
	for _, p := range secretParts {
		if strings.Contains(flat, p) {
			return 2
		}
	}
	class := 0
	for _, w := range keyWords(k) {
		if secretWords[w] {
			return 2
		}
		if numberWords[w] {
			class = 1
		}
	}
	return class
}

// SecretKey reports whether a field or parameter name looks like it holds a
// secret (whatever its value).
func SecretKey(k string) bool { return keyClass(k) > 0 }

// dropField reports whether field k with value v must not be kept. A
// yes/no or empty value is never a secret, nor is a number under a key that
// only says "pass".
func dropField(k string, v interface{}) bool {
	c := keyClass(k)
	if c == 0 {
		return false
	}
	switch v.(type) {
	case nil, bool:
		return false
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return c == 2
	}
	return true
}

// secretKeyText: the key part of a key=value secret in free text.
const secretKeyText = `[a-z0-9_.-]*(?:token|password|passwd|secret|ticket|enroll|cookie|_pass|soap_session|hcimig_admin|sessionid|apikey|api_key)`

type rule struct {
	re   *regexp.Regexp
	repl string
}

var rules = []rule{
	// Authorization headers: "Authorization: Bearer xyz", "Authorization: Basic xyz".
	{regexp.MustCompile(`(?i)(authorization\s*[:=]\s*)(?:(bearer|basic|negotiate|digest)\s+)?[^\s"',;]+`), "${1}${2} " + Mask},
	// Whole cookie headers.
	{regexp.MustCompile(`(?i)((?:set-)?cookie\s*:\s*)[^\r\n]+`), "${1}" + Mask},
	// Our own node headers.
	{regexp.MustCompile(`(?i)(x-hcimig-(?:node|enroll)\s*:\s*)\S+`), "${1}" + Mask},
	// Command line flags: --token X, --enroll=X, --password X.
	{regexp.MustCompile(`(?i)(--(?:token|enroll|password|pass|secret)(?:\s+|=))("[^"]*"|'[^']*'|\S+)`), "${1}" + Mask},
	// Bearer tokens in prose.
	{regexp.MustCompile(`(?i)(\bbearer\s+)[A-Za-z0-9._~+/=-]{6,}`), "${1}" + Mask},
	// key=value, key: value, "key":"value" where the key names a secret:
	// token=, HCIMIG_TOKEN=, HCIMIG_ENROLL=, password=, VSPHERE_PASS=,
	// CSRFPreventionToken, LoginAuthCookie=, PVEAuthCookie=, ticket=,
	// vmware_soap_session=, hcimig_admin=, secret=, enroll=. A quoted value
	// is masked whole, spaces included; then an unquoted one up to the next
	// space or separator.
	{regexp.MustCompile(`(?i)\b(` + secretKeyText + `"?\s*[=:]\s*)"[^"\r\n]*"`), "${1}\"" + Mask + "\""},
	{regexp.MustCompile(`(?i)\b(` + secretKeyText + `"?\s*[=:]\s*)'[^'\r\n]*'`), "${1}'" + Mask + "'"},
	{regexp.MustCompile(`(?i)\b(` + secretKeyText + `"?\s*[=:]\s*["']?)([^\s"'&;,<>)\]}]+)`), "${1}" + Mask},
	// Short key names (sk=, psk=, pwd=, passwd=) only as whole words, so that
	// disk=0 stays.
	{regexp.MustCompile(`(?i)(\b(?:sk|psk|pwd|passwd)"?\s*[=:]\s*)"[^"\r\n]*"`), "${1}\"" + Mask + "\""},
	{regexp.MustCompile(`(?i)(\b(?:sk|psk|pwd|passwd)"?\s*[=:]\s*["']?)([^\s"'&;,<>)\]}]+)`), "${1}" + Mask},
	// Passwords in URLs (proxy settings): scheme://user:password@host.
	{regexp.MustCompile(`(?i)(\b[a-z][a-z0-9+.-]*://[^/\s:@"']*:)[^@\s/"']+(@)`), "${1}" + Mask + "${2}"},
	// Join codes (hj1-xxxxx-...), also ones this process never registered.
	{regexp.MustCompile(`(?i)\bhj1-?[a-z2-7]{5}(?:-?[a-z2-7]{1,6}){4,6}\b`), Mask},
	// Proxy credentials in headers.
	{regexp.MustCompile(`(?i)(proxy-authorization\s*:\s*)[^\r\n]+`), "${1}" + Mask},
	// XML elements carrying secrets (SOAP Login body, session ids).
	{regexp.MustCompile(`(?i)(<(?:password|sessionid|token|key)>)[^<]*(</)`), "${1}" + Mask + "${2}"},
}

// Redact masks secrets in a text: every registered secret value and every
// value that follows a secret-looking key, header or flag.
func Redact(s string) string {
	if s == "" {
		return s
	}
	var found []string
	secrets.RLock()
	if len(secrets.byPrefix) > 0 {
		for i := 0; i+secretPrefix <= len(s); i++ {
			for _, v := range secrets.byPrefix[s[i:i+secretPrefix]] {
				if strings.HasPrefix(s[i:], v) {
					found = append(found, v)
				}
			}
		}
	}
	secrets.RUnlock()
	// The longest first, as before: a secret that contains another is
	// masked whole.
	sort.Slice(found, func(a, b int) bool { return len(found[a]) > len(found[b]) })
	for _, v := range found {
		if strings.Contains(s, v) {
			s = strings.ReplaceAll(s, v, Mask)
		}
	}
	for _, r := range rules {
		s = r.re.ReplaceAllString(s, r.repl)
	}
	// "Bearer  ***" from the first rule when no scheme was given.
	s = strings.Replace(s, ":  "+Mask, ": "+Mask, -1)
	s = strings.Replace(s, "=  "+Mask, "= "+Mask, -1)
	return s
}

// RedactFields returns a copy of f without secret-looking keys and with every
// text value redacted.
func RedactFields(f map[string]interface{}) map[string]interface{} {
	if len(f) == 0 {
		return nil
	}
	out := make(map[string]interface{}, len(f))
	for k, v := range f {
		if dropField(k, v) {
			continue
		}
		out[k] = redactValue(v)
	}
	return out
}

func redactValue(v interface{}) interface{} {
	// A nil pointer in a field (a *time.Time that was never set) is nil:
	// calling its String or Error ends the program. The lab, release 144:
	// the reader that was asked whether a powered-off source runs put its
	// empty "running since" into a trace line and ended there, every time.
	if rv := reflect.ValueOf(v); rv.IsValid() {
		switch rv.Kind() {
		case reflect.Ptr, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
			if rv.IsNil() {
				return nil
			}
		}
	}
	switch x := v.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case string:
		return Redact(x)
	case error:
		return Redact(x.Error())
	case fmt.Stringer:
		return Redact(x.String())
	case []string:
		o := make([]string, len(x))
		for i, s := range x {
			o[i] = Redact(s)
		}
		return o
	case []int64, []int, []uint64, []float64:
		return x
	case map[string]interface{}:
		return RedactFields(x)
	case map[string]string:
		o := map[string]interface{}{}
		for k, s := range x {
			if !dropField(k, s) {
				o[k] = Redact(s)
			}
		}
		return o
	case []interface{}:
		o := make([]interface{}, len(x))
		for i, e := range x {
			o[i] = redactValue(e)
		}
		return o
	}
	// Anything else (structs): through JSON, so nested secret keys are
	// dropped as well.
	b, err := json.Marshal(v)
	if err != nil {
		return Redact(fmt.Sprint(v))
	}
	var g interface{}
	if json.Unmarshal(b, &g) != nil {
		return Redact(string(b))
	}
	return redactValue(g)
}

// RedactJSON masks secrets inside an encoded JSON document: values of
// secret-looking keys are dropped and registered secrets masked. Used for
// state snapshots in diagnostic bundles.
func RedactJSON(b []byte) []byte {
	var g interface{}
	if json.Unmarshal(b, &g) != nil {
		return []byte(Redact(string(b)))
	}
	out, err := json.MarshalIndent(redactValue(g), "", "  ")
	if err != nil {
		return []byte(Redact(string(b)))
	}
	return out
}
