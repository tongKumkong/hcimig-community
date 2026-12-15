//go:build race

package manager

// raceOn: the race detector makes everything slower; the speed limits of
// appgroup_test.go are ten times as wide under it.
const raceOn = true
