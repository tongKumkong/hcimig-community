package main

import (
	"fmt"
	"os"
	"testing"
)

// TestMain: the tests get a home folder of their own. One of them uninstalls
// hcimig from "this machine"; run on a Mac, where the cache folder comes from
// HOME alone, it removed the real ~/Library/Caches/hcimig.
func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "hcimig-test-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Setenv("HOME", home)
	// Not the service of the machine that the tests run on: a new VM that had an agent of its
	// own lost it to TestUninstallRemovesExactlyWhatWasReported (lab, 2026-12-27).
	serviceRemover = func(bool) ([]string, []string) { return nil, nil }
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}
