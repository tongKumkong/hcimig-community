package manager

import (
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// This program is started a dozen times and more while a machine is off for its
// cutover (finalize.sh asks it), and once for every look at a source. What its
// packages do before main is waited for each time: it has to be far less than what one
// check of a password takes, which is slow on purpose.
func TestTheProgramIsThereAtOnce(t *testing.T) {
	from := time.Now()
	if _, err := hashPassword("a password"); err != nil {
		t.Fatal(err)
	}
	one := time.Since(from)
	from = time.Now()
	dummyVerify("a password")
	if d := time.Since(from); d < one/3 {
		t.Errorf("a name that does not exist is answered in %v, a wrong password in %v: the time tells which names there are", d, one)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "GODEBUG=inittrace=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	seen, all := 0, 0.0
	for _, m := range regexp.MustCompile(`(?m)^init (\S+) @\S+ ms, (\S+) ms clock`).FindAllStringSubmatch(string(out), -1) {
		ms, err := strconv.ParseFloat(m[2], 64)
		if err != nil {
			t.Fatal(err)
		}
		seen++
		all += ms
		if d := time.Duration(ms * float64(time.Millisecond)); d > one/4 {
			t.Errorf("%s takes %v before main; one check of a password takes %v", m[1], d, one)
		}
	}
	if seen < 20 {
		t.Fatalf("the start of %d packages was seen: %.300s", seen, out)
	}
	t.Logf("%d packages in %.0f ms; one check of a password takes %v", seen, all, one)
}
