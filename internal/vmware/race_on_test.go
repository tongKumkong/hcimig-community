//go:build race

package vmware

// raceOn: the race detector multiplies memory; the 512 MiB measurement of
// smallpass_test.go is left out under it.
const raceOn = true
