package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/ioutil"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// self: the program writes the report as well as sending it, for a Windows
// without PowerShell 2.0 or newer (Vista, and a Server 2008 or a Server Core
// where that feature is not installed). With PowerShell there, the script
// hcimig-report.ps1 writes it; it knows more about the system.
//
// Usage: hcimig-report self EVENT TRY [EXIT [STAGE [START-OF-WINDOWS]]]
// "na" stands for nothing to say. The settings are report.conf beside the
// program. Like the script, it never fails the caller.

type report struct {
	Job       string            `json:"job"`
	Event     string            `json:"event"`
	Try       *int              `json:"try"`
	Exit      *int              `json:"exit"`
	Seconds   *int              `json:"seconds"`
	Wrapper   string            `json:"wrapper"`
	Stage     string            `json:"stage"`
	TLS       string            `json:"tls"`
	Tool      string            `json:"tool"`
	Installer string            `json:"installer"`
	Env       map[string]string `json:"env"`
	Text      string            `json:"text"`
}

// selfFiles: where things are; replaced in tests.
type selfFiles struct{ dir, log, result string }

func selfMain(args []string, out io.Writer) {
	dir := filepath.Dir(os.Args[0])
	if p, err := os.Executable(); err == nil {
		dir = filepath.Dir(p)
	}
	temp := filepath.Join(os.Getenv("SystemRoot"), "Temp")
	f := selfFiles{dir: dir, log: filepath.Join(temp, "hcimig-vmtools.log"), result: filepath.Join(temp, "VMOptimizationToolsInstallResult")}
	selfReport(args, f, systemFacts(), out, time.Sleep)
}

func selfReport(args []string, f selfFiles, env map[string]string, out io.Writer, sleep func(time.Duration)) int {
	arg := func(i int) string {
		if i < len(args) && args[i] != "na" && args[i] != "-" {
			return args[i]
		}
		return ""
	}
	conf := filepath.Join(f.dir, "report.conf")
	confText, err := readFile(conf)
	if err != nil || arg(0) == "" {
		return notSent
	}
	c := parseConf(confText)
	r := report{Job: c["job"], Event: arg(0), Try: number(arg(1)), Exit: number(arg(2)), Stage: arg(3),
		TLS: "pinned", Tool: "hcimig", Env: env}
	if b := arg(4); b != "" {
		r.Wrapper = "start of Windows " + b
	}
	r.Seconds = sinceTry(filepath.Join(f.dir, "hcimig-try.txt"), r.Event)
	keep := 20
	failed := r.Event == "failed" || r.Event == "gave-up"
	if failed {
		keep = 60
	}
	lines := lastLines(f.log, keep)
	if failed {
		if res := printable(lastLines(f.result, 20)); len(res) > 0 {
			lines = append(append(lines, "--- VMOptimizationToolsInstallResult:"), res...)
		}
	}
	r.Text = strings.Join(lines, "\n")
	body, err := json.Marshal(r)
	if err != nil {
		return notSent
	}
	say := func(s string) {
		for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
			fmt.Fprintf(out, "%s hcimig: report '%s': %s\r\n", time.Now().Format("2006-01-02 15:04:05"), r.Event, strings.TrimSpace(l))
		}
	}
	// What has to arrive is written down before it is tried (later.go).
	mark := filepath.Join(f.dir, "later-"+r.Event)
	if lastWord(r.Event) {
		ioutil.WriteFile(mark, []byte(strings.Join(args, "\n")+"\n"), 0600)
	}
	// As in the script: a report that reached nobody is tried again.
	waits := []time.Duration{0}
	if os.Getenv("HCIMIG_REP_LATE") != "" {
		c["retry"] = ""
	}
	for _, x := range strings.Fields(c["retry"]) {
		if n, err := strconv.Atoi(x); err == nil && n >= 0 && n <= 999 {
			waits = append(waits, time.Duration(n)*time.Second)
		}
	}
	rc := notSent
	for i, w := range waits {
		if i > 0 {
			say(fmt.Sprintf("nobody reached; trying again in %d s", int(w/time.Second)))
			sleep(w)
		}
		var o strings.Builder
		rc, _ = deliver(c, body, &o)
		say(o.String())
		if rc != notSent {
			os.Remove(mark)
			break
		}
	}
	return rc
}

func number(s string) *int {
	if n, err := strconv.Atoi(s); err == nil {
		return &n
	}
	return nil
}

// sinceTry: how long the installer took. "try" notes the time, what comes
// after it counts from there.
func sinceTry(p, event string) *int {
	if event == "try" {
		if f, err := os.OpenFile(p, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600); err == nil {
			fmt.Fprint(f, time.Now().Unix())
			f.Close()
		}
		return nil
	}
	if event == "start" || event == "up" {
		return nil
	}
	b, err := readFile(p)
	if err != nil {
		return nil
	}
	t0, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return nil
	}
	n := int(time.Now().Unix() - t0)
	if n < 0 || n > 999999 {
		return nil
	}
	return &n
}

func lastLines(p string, n int) []string {
	b, err := readFile(p)
	if err != nil {
		return nil
	}
	l := strings.Split(strings.TrimRight(strings.Replace(string(b), "\r", "", -1), "\n"), "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	for i, s := range l {
		if len(s) > 200 {
			l[i] = s[:200]
		}
	}
	return l
}

// printable leaves out lines without a letter or digit: the platform's
// installer writes a single byte 2 as its whole result on Vista.
func printable(l []string) []string {
	var o []string
	for _, s := range l {
		if strings.IndexFunc(s, func(r rune) bool {
			return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z'
		}) >= 0 {
			o = append(o, s)
		}
	}
	return o
}

// systemFacts: what this Windows is and the addresses it has now, per card
// "mac=address/prefix" (for the hand-off record). Read, nothing changed.
func systemFacts() map[string]string {
	e := map[string]string{"system": "windows"}
	if a := os.Getenv("PROCESSOR_ARCHITEW6432"); a != "" {
		e["arch"] = a
	} else if a := os.Getenv("PROCESSOR_ARCHITECTURE"); a != "" {
		e["arch"] = a
	}
	reg := filepath.Join(os.Getenv("SystemRoot"), "System32", "reg.exe")
	if o, err := exec.Command(reg, "query", `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`).Output(); err == nil {
		regFacts(string(o), e)
	}
	if a := addresses(); a != "" {
		e["addrs"] = a
	}
	return e
}

func regFacts(out string, e map[string]string) {
	names := map[string]string{"ProductName": "os_name", "CurrentBuildNumber": "build", "EditionID": "edition"}
	for _, l := range strings.Split(out, "\n") {
		w := strings.Fields(l)
		if len(w) < 3 || w[1] != "REG_SZ" || names[w[0]] == "" {
			continue
		}
		e[names[w[0]]] = strings.Join(w[2:], " ")
	}
}

func addresses() string {
	var l []string
	cards, _ := net.Interfaces()
	for _, c := range cards {
		if c.Flags&net.FlagLoopback != 0 || c.Flags&net.FlagUp == 0 || len(c.HardwareAddr) != 6 {
			continue
		}
		as, _ := c.Addrs()
		for _, a := range as {
			n, ok := a.(*net.IPNet)
			if !ok || n.IP.IsLinkLocalUnicast() && n.IP.To4() == nil {
				continue
			}
			l = append(l, c.HardwareAddr.String()+"="+n.String())
		}
	}
	s := strings.Join(l, ";")
	for len(s) > 600 {
		l = l[:len(l)-1]
		s = strings.Join(l, ";")
	}
	return s
}
