package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/source"
)

// exitUpdated: the agent replaced its program and exits for the service to
// start the new one (systemd Restart=on-failure; on Windows a detached
// "schtasks /Run" a few seconds later).
const exitUpdated = 4

// agentKernel: the kernel (Linux) or system version (Windows) the last
// inventory found, for the manager to pick the build (/dl/auto).
var agentKernel string

// selfUpdate fetches the manager's build from the manager this agent is
// enrolled with (the same pinned connection), checks that it runs and
// names the version the manager asked for, and puts it in place of this
// program. Only the service's own copy is replaced (servicePaths). On
// success the caller exits with exitUpdated.
func selfUpdate(c *mgrClient, want string) error {
	prog := servicePaths().program
	if prog == "" || !sameFile(prog, selfPath()) {
		return fmt.Errorf("this agent does not run from the service's program (%s): run the install command again to update it", prog)
	}
	tmp, err := fetchBuild(c, prog, want, agentKernel)
	if err != nil {
		return err
	}
	return replaceProgram(prog, tmp)
}

// fetchBuild downloads the manager's build for this machine (kernel: its
// kernel release or Windows version, for /dl/auto to pick the build) to
// prog.new, checks it against the checksum the manager sends with it and
// that it runs here and names the version want. It returns the file, which
// the caller puts in place (replaceProgram) or removes.
func fetchBuild(c *mgrClient, prog, want, kernel string) (string, error) {
	q := url.Values{"os": {runtime.GOOS}, "arch": {runtime.GOARCH}}
	if runtime.GOOS == "windows" {
		q.Set("ver", kernel)
	} else {
		q.Set("kernel", kernel)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", c.at()+"/dl/auto?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	cl := *c.hc
	cl.Timeout = 0 // the context decides: a slow WAN link may take minutes
	resp, err := cl.Do(req)
	if err != nil {
		return "", fmt.Errorf("download: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return "", fmt.Errorf("download: %s: %s", resp.Status, strings.TrimSpace(string(b)))
	}
	tmp := prog + ".new"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 512<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("download: %v", err)
	}
	// A manager that sends the checksum (since 2026-12-11): the download
	// must match it. An older manager sends none; the run below still
	// checks the program.
	if sum := strings.ToLower(strings.TrimSpace(resp.Header.Get(manager.BuildSumHeader))); sum != "" {
		if got := hex.EncodeToString(h.Sum(nil)); got != sum {
			os.Remove(tmp)
			return "", fmt.Errorf("download: the program's checksum is %s, the manager said %s (a damaged or changed download)", got, sum)
		}
	}
	// The new program must run here and be the build asked for.
	vctx, vcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer vcancel()
	out, err := exec.CommandContext(vctx, tmp, "version").CombinedOutput()
	if errors.Is(err, fs.ErrPermission) {
		os.Remove(tmp)
		return "", fmt.Errorf("this server refuses to run the new program (%v)%s", err, whyRefused("/", prog))
	}
	if err != nil || !strings.Contains(string(out), want) {
		os.Remove(tmp)
		return "", fmt.Errorf("the downloaded program does not run here or is not %s (%v: %s)", want, err, strings.TrimSpace(string(out)))
	}
	return tmp, nil
}

// replaceProgram puts tmp in place of prog. A running program cannot be
// overwritten on Windows, but it can be renamed.
func replaceProgram(prog, tmp string) error {
	if runtime.GOOS == "windows" {
		old := prog + ".old"
		os.Remove(old)
		if err := os.Rename(prog, old); err != nil {
			os.Remove(tmp)
			return err
		}
		if err := os.Rename(tmp, prog); err != nil {
			os.Rename(old, prog)
			return err
		}
		return nil
	}
	return os.Rename(tmp, prog)
}

// stopRecord ends the record of writes, for which an update waits so long at the most.
// Replaced in tests.
var stopRecord, recordEnds = source.StopTracking, 10 * time.Second

// endForUpdate ends this program: the new one is in place. Services that are being
// started again (startServicesBack) are up first, and no start of them begins now.
// The record of writes ends with it: a session of Windows, or a tracing instance of
// Linux, would go on for nobody until the next copy, which may never come.
func endForUpdate(exit func(int)) {
	svcMu.Lock()
	ended, stop := make(chan struct{}), stopRecord
	go func() {
		stop()
		close(ended)
	}()
	select {
	case <-ended:
	case <-time.After(recordEnds): // the new program stops what is left (managedAgent)
	}
	restartLater()
	exit(exitUpdated)
}

// restartLater: on Windows the startup task is started again a few
// seconds after this process ends (the task runs one instance at a time).
// systemd and the rc.local loop start the program again by themselves.
func restartLater() {
	if runtime.GOOS != "windows" {
		return
	}
	startDetached("cmd", "/c", "ping -n 6 127.0.0.1 >nul & schtasks /Run /TN "+serviceName)
}

// sameFile: a and b name the same file.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return os.SameFile(sa, sb)
}
