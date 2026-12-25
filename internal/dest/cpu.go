package dest

import (
	"regexp"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// What a system needs of its processor, and what a CPU model has.
//
// The x86-64 levels say it in one number: 1 is the first 64-bit processors,
// 2 adds SSE4.2 and POPCNT, 3 AVX2 and BMI, 4 AVX-512. A system whose
// programs are made for a level above that of its CPU model does not start:
// Windows from build 26100 on (Windows 11 24H2, Server 2025) needs SSE4.2
// and POPCNT and restarts at its logo without them; Red Hat Enterprise Linux
// 9 and its family are made for level 2, release 10 for level 3, and every
// program of theirs ends at once below it.

// cpuLevels: the level of the platform's CPU models by the beginning of
// their names (they are QEMU's, whose manual has this table: "x86-64 ABI
// compatibility levels"). The first that fits counts.
var cpuLevels = []struct {
	name  string
	level int
}{
	{"core2duo", 1}, {"conroe", 1}, {"penryn", 1}, {"phenom", 1}, {"athlon", 1}, {"kvm64", 1}, {"qemu64", 1},
	{"opteron_g1", 1}, {"opteron_g2", 1}, {"opteron_g3", 1},
	{"nehalem", 2}, {"westmere", 2}, {"sandybridge", 2}, {"ivybridge", 2}, {"opteron_g4", 2}, {"opteron_g5", 2},
	{"denverton", 2}, {"snowridge", 2},
	{"haswell", 3}, {"broadwell", 3}, {"skylake-client", 3}, {"knightsmill", 3}, {"dhyana", 3},
	{"epyc-genoa", 4}, {"epyc-turin", 4}, {"epyc", 3},
	{"skylake-server", 4}, {"cascadelake", 4}, {"cooperlake", 4}, {"icelake", 4}, {"sapphirerapids", 4}, {"graniterapids", 4},
}

// CPULevel is the x86-64 level of a CPU model by its name; 0: not known.
func CPULevel(model string) int {
	model = strings.ToLower(strings.TrimSpace(model))
	for _, l := range cpuLevels {
		if strings.HasPrefix(model, l.name) {
			return l.level
		}
	}
	return 0
}

// CPULevelText says a level in words.
func CPULevelText(level int) string {
	switch level {
	case 2:
		return "SSE4.2 and POPCNT (x86-64-v2)"
	case 3:
		return "AVX2 (x86-64-v3)"
	}
	return "x86-64-v" + strconv.Itoa(level)
}

var (
	elKernel  = regexp.MustCompile(`\.el(\d+)`)
	elRelease = regexp.MustCompile(`(?i)(?:red hat|centos|rocky|alma|oracle)[^\d(]*(\d+)`) // not the 64 of "(64-bit)"
	winServer = regexp.MustCompile(`(?i)windows server (20\d\d)`)
)

// CPUNeed is the level m's system is known to need, 0 when nothing says so.
// The Red Hat family's kernels name their release (".el9"), Windows its
// build; read through a platform, the system's name says it.
func CPUNeed(m *inventory.Machine) int {
	if n := lastNumber(m.Kernel); strings.Contains(strings.ToLower(m.OS), "windows") {
		if g := winServer.FindStringSubmatch(m.OS); n >= 26100 || g != nil && g[1] >= "2025" {
			return 2
		}
		return 0
	}
	g := elKernel.FindStringSubmatch(m.Kernel)
	if g == nil {
		g = elRelease.FindStringSubmatch(m.OS)
	}
	if g == nil {
		return 0
	}
	switch n, _ := strconv.Atoi(g[1]); {
	case n >= 10 && n < 100:
		return 3
	case n == 9:
		return 2
	}
	return 0
}

// lastNumber is the last part of a version ("10.0.26100": 26100).
func lastNumber(v string) int {
	n, _ := strconv.Atoi(v[strings.LastIndex(v, ".")+1:])
	return n
}
