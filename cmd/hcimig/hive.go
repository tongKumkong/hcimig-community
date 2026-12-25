package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"hcimig/internal/hive"
)

// hiveMain: the boot image's adaptation of a copied Windows (finalize.sh,
// block winwrite) has the registry files read and written by this program:
//
//	hcimig hive settle HIVE NEW   HIVE as Windows would have it at its next
//	                              start, with what its logs beside it hold, into
//	                              NEW. Prints "clean", "applied ..." or
//	                              "lost ..." (its log could not be applied: why).
//	hcimig hive check HIVE        whether HIVE is whole.
//	hcimig hive put NEW HIVE      NEW's content into HIVE, in its place. Exit 3:
//	                              HIVE is damaged; 1: it is as it was.
//
// Any other end is a status that is not 0 and the reason on standard output.
func hiveMain(args []string) {
	line, code := hiveRun(args)
	if line != "" {
		fmt.Println(line)
	}
	os.Exit(code)
}

func hiveRun(args []string) (line string, code int) {
	fail := func(err error) (string, int) { return err.Error(), 1 }
	switch {
	case len(args) == 3 && args[0] == "settle":
		b, err := os.ReadFile(args[1])
		if err != nil {
			return fail(err)
		}
		logs, err := hiveLogs(args[1])
		if err != nil {
			return fail(err)
		}
		out, r, err := hive.Recover(b, logs)
		if err != nil {
			return fail(err)
		}
		if err := os.WriteFile(args[2], out, 0o600); err != nil {
			return fail(err)
		}
		switch r.State {
		case hive.Clean:
			return "clean", 0
		case hive.Lost:
			return "lost " + r.Why, 0
		}
		return fmt.Sprintf("applied %d change set(s), %d page(s), from %s", r.Entries, r.Pages, strings.Join(r.Logs, " and ")), 0
	case len(args) == 2 && args[0] == "check":
		b, err := os.ReadFile(args[1])
		if err == nil {
			err = hive.Check(b)
		}
		if err != nil {
			return fail(err)
		}
		return "", 0
	case len(args) == 3 && args[0] == "put":
		err := hive.Put(args[2], args[1])
		if err != nil && !errors.Is(err, hive.ErrKept) {
			return err.Error(), 3
		}
		if err != nil {
			return fail(err)
		}
		return "", 0
	}
	return "usage: hcimig hive settle HIVE NEW | check HIVE | put NEW HIVE", 2
}

// hiveLogs: the logs beside a hive, whatever capitals their names have:
// .LOG1 and .LOG2, or, when neither holds anything, the one .LOG of a Windows
// before Vista (later ones carry it as a leftover of their setup).
func hiveLogs(path string) ([]hive.Log, error) {
	names, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	var logs []hive.Log
	for _, ext := range []string{".LOG1", ".LOG2", ".LOG"} {
		if ext == ".LOG" && len(logs) > 0 {
			break
		}
		for _, e := range names {
			if !e.Type().IsRegular() || !strings.EqualFold(e.Name(), filepath.Base(path)+ext) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(filepath.Dir(path), e.Name()))
			if err != nil {
				return nil, err
			}
			if len(b) > 0 {
				logs = append(logs, hive.Log{Name: e.Name(), Data: b})
			}
		}
	}
	return logs, nil
}
