package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/receiver"
	"hcimig/internal/source"
)

// newDisksMain is finalize.sh's way to the disks that the new VM gets new and empty.
//
//	hcimig new-disks JOB
//	hcimig new-disks --needed ROOT JOB
//
// JOB: the job file of the adaptation. The first makes them and prints a line for each
// (receiver.NewDisks). The second makes nothing: it prints which of them the system
// whose disk is mounted at ROOT needs, as a JSON list, and nothing where none is.
func newDisksMain(args []string) {
	fs := flag.NewFlagSet("new-disks", flag.ExitOnError)
	root := fs.String("needed", "", "say which of them the system mounted here needs")
	fs.Parse(args)
	if fs.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: hcimig new-disks [--needed ROOT] JOB")
		os.Exit(2)
	}
	var err error
	if *root == "" {
		err = receiver.NewDisks(fs.Arg(0), os.Stdout)
	} else {
		var l []inventory.DiskNeed
		if l, err = neededNew(*root, fs.Arg(0)); len(l) > 0 {
			json.NewEncoder(os.Stdout).Encode(l)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// neededNew: which new and empty disks of a job the system at root needs. An agent in
// the system said it before, and knows it better: it sees what runs.
func neededNew(root, job string) ([]inventory.DiskNeed, error) {
	b, err := os.ReadFile(job)
	if err != nil {
		return nil, err
	}
	var j receiver.FinalizeJob
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	if j.Machine == nil || !platform.IsAgentless(j.Machine.Platform) {
		return nil, nil
	}
	if r := registryOn(root); r != nil {
		return j.Machine.Needed(inventory.CleanNeeds(windowsNeeds(r, root))), nil
	}
	return j.Machine.Needed(inventory.CleanNeeds(source.DiskNeeds(root))), nil
}
