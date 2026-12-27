//go:build race

package transfer

// raceOn: the race detector makes everything slower; the speed limits of
// tests do not apply under it.
const raceOn = true
