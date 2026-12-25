package inventory

import (
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Redis and Valkey confirm from memory and write later: found by the unit
// each distribution gives them, or by the process.
func TestRedisIsFound(t *testing.T) {
	for _, u := range []string{"redis.service", "redis-server.service", "redis@cache.service", "redis_6379", "valkey.service", "valkey-server.service", "valkey@default.service"} {
		if r := (GuestFacts{Units: []string{u}}).Roles(); len(r) != 1 || r[0].Kind != "redis" || !reflect.DeepEqual(r[0].Stop, []string{u}) {
			t.Errorf("%s: %+v", u, r)
		}
	}
	for _, p := range []string{"redis-server", "valkey-server"} {
		if r := (GuestFacts{Procs: []string{p}}).Roles(); len(r) != 1 || r[0].Kind != "redis" {
			t.Errorf("%s: %+v", p, r)
		}
	}
	// The watcher beside it holds no data.
	if InterestingUnit("redis-sentinel.service") || InterestingProc("redis-sentinel") {
		t.Error("redis-sentinel is taken for a database")
	}
}

// The boot image's look (a shell script) knows the same units as Roles.
func TestTheLookKnowsTheSameUnits(t *testing.T) {
	b, err := os.ReadFile("../../bootimg/rootfs/usr/lib/hcimig/probe-guest")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)unit_wanted\(\) \{\s*case "\$1" in\s*(.*?)\) return 0`).FindSubmatch(b)
	if m == nil {
		t.Fatal("unit_wanted not found")
	}
	got := strings.Split(strings.Join(strings.Fields(strings.ReplaceAll(string(m[1]), "\\", "")), ""), "|")
	var want []string
	for _, d := range linuxDB {
		want = append(want, d.units...)
	}
	sort.Strings(got)
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("probe-guest %v\nroles.go    %v", got, want)
	}
}
