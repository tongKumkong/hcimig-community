//go:build race

package trace

// raceSlowdown: the race detector makes code 5-20 times slower; timing
// checks allow for it.
const raceSlowdown = 20
